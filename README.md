# prediction-market-bot

A concurrent trading engine for binary prediction markets (Polymarket-style), written in Go. Several independent strategies run in parallel loops and push their intents through one pipeline: **claim → risk → execution → ledger**. A shadow sampler records virtual bets on every eligible market to build a labelled dataset, and adaptive statistics brake trading when recent results are significantly bad.

Execution in this repository is **paper only**. A read-only client for Polymarket's public Gamma API is included, so the engine can run against real market data; order signing and posting are intentionally not part of it.

```
                ┌───────────── strategies, each in its own goroutine + ticker ─────────────┐
 market feed ──▶│ directional  bracket_arb  whale_follow  insider_cluster  pair_lock  shadow│
 (sim | gamma)  └──────┬──────────────────────────────────────────────────────────────┬────┘
   shared TTL cache    │ intents                                                      │ virtual bets
                       ▼                                                              ▼
            claim markets (atomic) ─▶ one strategy per market ─▶ risk manager     shadow ledger
                       │                                          │                   │
                       ▼                                          ▼                   ▼
               paper executor (all-or-nothing legs) ─────────▶ ledger           dataset.csv
                                                                  │
      settle loop: resolutions ─▶ P&L ─▶ consecutive-loss tracking │
      learn loop:  rolling win-rate gate (real) + blocked hours (shadow) ─▶ next snapshots
```

## Strategies

| Strategy | Idea |
|---|---|
| `directional` | Buy the market favourite when the market structure is healthy: tradeable horizon, tight spread, enough liquidity, recent trades and — for short markets — a price far enough from 50/50 to carry an edge. A large same-side trade by a tracked wallet confirms the entry and doubles its size. Optional `Estimator` + fractional-Kelly sizing hook. |
| `bracket_arb` | In a set of mutually exclusive outcomes exactly one resolves YES, so one share of every NO pays `n−1` for sure and one share of every YES pays `1`. If a full set costs less than its payout after fees, the profit is locked in whatever happens. Legs are filled all-or-nothing. |
| `whale_follow` | Copy fresh, large trades of tracked wallets — small, capped, and only if the price hasn't run away. |
| `insider_cluster` | Enter when several tracked wallets independently buy the same side within a window. Ignore it when they disagree, or when the crowd is so large it's the public reacting to news. |
| `pair_lock` | On short markets, buy the cheap side first; add the other side only when that makes the position profitable for either outcome (`min(yes, no) shares > total cost`). |
| `shadow` | Record a $1 virtual bet with a feature snapshot on every market that passes the filter. Never touches risk limits or balance; produces `GET /shadow/dataset.csv` for training a win-probability model. |

Strategies are pure functions of a `Snapshot` (`Evaluate(snapshot) []Intent`), which makes each one unit-testable without a network or a clock.

## Risk and adaptation

- **Hard limits**: per-order and per-intent size, total open exposure, and a daily loss limit that counts **open positions as already lost** (worst case).
- **Consecutive losses** trigger a cooldown, followed by a conservative period at reduced size.
- **Kill switch / pause** over HTTP.
- **Rolling win-rate gate**: over the last N hours, a win rate significantly below break-even (binomial test) first requires extra confirmation, then blocks directional entries. The window is **time-based on purpose**: a count-based window ("last 50 trades") deadlocks, because once it blocks trading no new trades arrive to push the bad ones out.
- Trades are timestamped by **open time**, not settlement time: expired positions settle in bulk, and settlement timestamps would fake a sudden losing streak.
- **Blocked hours**: UTC hours with significantly poor results, computed from the shadow ledger, which has many more samples than real trades.
- Hedged positions (arbitrage legs, pair locks) are excluded from the win-rate statistics: they are not bets on a direction.

## Concurrency design

- One goroutine + ticker per strategy; a panic or error in one loop is recovered and logged, the others keep running.
- A shared market cache with TTL: concurrent loops wait for a single fetch instead of hammering the API.
- An atomic **claim set**: an intent claims all its markets at once or none, so two strategies can never enter the same market at the same moment. Tested with 50 concurrent intents → exactly one position.
- One strategy per market: a market held by one strategy is closed to the others; a strategy can add to its own position only when it says so explicitly (`AddToPosition`).
- Each strategy keeps its own cursor into the wallet-trade stream.
- Graceful shutdown via context: loops stop, the HTTP server drains, a final report is printed.
- `go test -race` across all packages.

## Quick start

```bash
make sim     # synthetic markets that live a few minutes; control API on :8090
make test
make live    # real public market data from the Gamma API, paper execution
```

```bash
curl -s localhost:8090/status | jq '.strategies, .risk, .adaptive'
curl -s localhost:8090/positions | jq '.[0]'
curl -s localhost:8090/shadow/dataset.csv | head
curl -s -X POST localhost:8090/control/pause
curl -s -X POST localhost:8090/control/kill
curl -s -X POST localhost:8090/control/resume
```

The simulator gives every market a hidden true probability, quotes noisy prices around it, deliberately misprices some brackets, makes some tracked wallets "informed", and resolves markets by drawing from the hidden probability. Simulated P&L shows that the mechanics work (arbitrage is profitable by construction, positions settle, limits bite); it says nothing about real-market profitability.

Note on per-strategy statistics: P&L and win rate are counted per position. A bracket arbitrage opens one position per leg, so most legs "lose" while the set as a whole is profitable — read its P&L, not its win rate.

## Layout

```
cmd/pmbot/                   wiring, intervals per feed, control API, final report
internal/market/             domain types (Market, Side, WalletTrade, Resolution), Feed interface
internal/market/sim/         synthetic feed with hidden probabilities and mispriced brackets
internal/market/polymarket/  read-only Gamma API client (events, negRisk brackets, resolutions)
internal/strategy/           structure filter and all strategies (pure functions)
internal/risk/               risk manager, Kelly sizing, win-rate gate, blocked hours, p-values
internal/exec/               paper executor (current ask + slippage, liquidity cap, all-or-nothing)
internal/ledger/             positions, P&L, outcomes, shadow dataset export
internal/engine/             loops, claim set, market cache, settlement, learning, metrics
internal/api/                HTTP control plane
```

Defaults in this repository (thresholds, sizes, limits) are illustrative, chosen for the simulator.
