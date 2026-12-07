package engine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/IVPRTRGo/prediction-market-bot/internal/exec"
	"github.com/IVPRTRGo/prediction-market-bot/internal/ledger"
	"github.com/IVPRTRGo/prediction-market-bot/internal/market"
	"github.com/IVPRTRGo/prediction-market-bot/internal/market/sim"
	"github.com/IVPRTRGo/prediction-market-bot/internal/risk"
	"github.com/IVPRTRGo/prediction-market-bot/internal/strategy"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time          { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Advance(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func newEngine(t *testing.T, feed market.Feed, clk *clock, strategies ...strategy.Strategy) *Engine {
	t.Helper()
	book := ledger.New()
	e := &Engine{
		Feed: feed, Strategies: strategies,
		Shadow:     &strategy.ShadowSampler{Filter: strategy.DefaultFilter(), Every: time.Second},
		Risk:       risk.NewManager(risk.DefaultConfig(), book),
		Exec:       exec.NewPaper(),
		Ledger:     book,
		ShadowBook: ledger.New(),
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:        clk.Now,
		Cfg:        Config{Gate: risk.DefaultGateConfig(), Hours: risk.DefaultHoursConfig()},
	}
	e.cache.feed = feed // ttl 0: every tick sees fresh prices
	return e
}

func TestEndToEndOnSimulation(t *testing.T) {
	clk := &clock{t: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}
	cfg := sim.DefaultConfig()
	cfg.Seed = 42
	feed := sim.New(cfg, clk.Now)
	e := newEngine(t, feed, clk,
		strategy.NewDirectional(time.Second), strategy.NewBracketArb(time.Second),
		strategy.NewWhaleFollow(time.Second), strategy.NewInsiderCluster(time.Second), strategy.NewPairLock(time.Second))

	ctx := context.Background()
	ticks := []func(context.Context) error{}
	for _, s := range e.Strategies {
		ticks = append(ticks, e.strategyTick(s, false))
	}
	ticks = append(ticks, e.strategyTick(e.Shadow, true))

	for range 40 {
		for _, tick := range ticks {
			if err := tick(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if err := e.settleTick(ctx); err != nil {
			t.Fatal(err)
		}
		clk.Advance(15 * time.Second)
	}
	clk.Advance(time.Hour) // let everything expire
	if err := e.settleTick(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.learnTick(ctx); err != nil {
		t.Fatal(err)
	}

	stats := e.Ledger.Stats()
	settled := 0
	for _, s := range stats {
		settled += s.Settled
		if s.Open != 0 {
			t.Errorf("positions left open after expiry: %+v", stats)
		}
	}
	if settled == 0 {
		t.Fatalf("nothing traded: %+v, counters %v", stats, e.Metrics.Snapshot())
	}
	if e.Ledger.OpenExposure() != 0 {
		t.Fatal("exposure must be zero once everything settled")
	}
	for name, s := range stats {
		t.Logf("%-16s settled=%-3d win=%5.1f%% pnl=%+.2f", name, s.Settled, s.WinRate*100, s.PnL)
	}
	if arb := stats["bracket_arb"]; arb.Settled == 0 || arb.PnL <= 0 {
		t.Fatalf("bracket arbitrage must be profitable whatever the outcome: %+v", arb)
	}
	if e.ShadowBook.Stats()["shadow"].Settled == 0 {
		t.Fatal("shadow sampler recorded nothing")
	}
	if e.LearnedState().At.IsZero() {
		t.Fatal("learn tick did not publish state")
	}
}

type fixedFeed struct{ ms []market.Market }

func (f fixedFeed) Markets(context.Context) ([]market.Market, error) { return f.ms, nil }
func (fixedFeed) WalletTrades(context.Context, time.Time) ([]market.WalletTrade, error) {
	return nil, nil
}
func (fixedFeed) Resolution(context.Context, string) (market.Resolution, error) {
	return market.Resolution{}, nil
}

func buy(strat, id string) strategy.Intent {
	return strategy.Intent{Strategy: strat, Orders: []strategy.Order{{MarketID: id, Side: market.Yes, Price: 0.6, SizeUSD: 1}}}
}

func TestOneStrategyPerMarket(t *testing.T) {
	clk := &clock{t: time.Now()}
	m := market.Market{ID: "a", BestBid: 0.59, BestAsk: 0.6, LiquidityUSD: 1e5, EndTime: clk.t.Add(time.Hour)}
	e := newEngine(t, fixedFeed{[]market.Market{m}}, clk)
	byID := map[string]market.Market{"a": m}

	if err := e.handle(context.Background(), buy("one", "a"), byID); err != nil {
		t.Fatal(err)
	}
	if err := e.handle(context.Background(), buy("two", "a"), byID); !errors.Is(err, ErrMarketBusy) {
		t.Fatalf("second strategy entered a held market: %v", err)
	}
	if err := e.handle(context.Background(), buy("one", "a"), byID); !errors.Is(err, ErrMarketBusy) {
		t.Fatalf("same strategy stacked without AddToPosition: %v", err)
	}
	add := buy("one", "a")
	add.AddToPosition = true
	if err := e.handle(context.Background(), add, byID); err != nil {
		t.Fatalf("AddToPosition by the holder must pass: %v", err)
	}
}

func TestClaimsAreExclusive(t *testing.T) {
	var c claimSet
	if !c.claim([]string{"a", "b"}) {
		t.Fatal("first claim failed")
	}
	if c.claim([]string{"b", "c"}) {
		t.Fatal("overlapping claim succeeded")
	}
	if !c.claim([]string{"c"}) {
		t.Fatal("disjoint claim failed: a failed claim must not leave partial state")
	}
	c.release([]string{"a", "b"})
	if !c.claim([]string{"b"}) {
		t.Fatal("released market not claimable")
	}
}

func TestConcurrentIntentsNeverDoubleEnter(t *testing.T) {
	clk := &clock{t: time.Now()}
	m := market.Market{ID: "a", BestBid: 0.59, BestAsk: 0.6, LiquidityUSD: 1e5, EndTime: clk.t.Add(time.Hour)}
	e := newEngine(t, fixedFeed{[]market.Market{m}}, clk)
	byID := map[string]market.Market{"a": m}
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = e.handle(context.Background(), buy(string(rune('a'+i%5)), "a"), byID)
		}()
	}
	wg.Wait()
	if n := len(e.Ledger.Positions()); n != 1 {
		t.Fatalf("positions = %d, want exactly 1", n)
	}
}

type panicky struct{}

func (panicky) Name() string                                 { return "panicky" }
func (panicky) Interval() time.Duration                      { return 5 * time.Millisecond }
func (panicky) Evaluate(strategy.Snapshot) []strategy.Intent { panic("boom") }

func TestRunSurvivesPanicsAndStops(t *testing.T) {
	clk := &clock{t: time.Now()}
	e := newEngine(t, fixedFeed{}, clk, panicky{}, strategy.NewDirectional(5*time.Millisecond))
	e.Cfg.SettleEvery, e.Cfg.LearnEvery = 5*time.Millisecond, 5*time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := e.Run(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	m := e.Metrics.Snapshot()
	if m["panic.panicky"] < 2 {
		t.Fatalf("panicking loop should keep running: %v", m)
	}
}
