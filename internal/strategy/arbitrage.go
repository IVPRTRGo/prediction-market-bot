package strategy

import (
	"fmt"
	"sort"
	"time"

	"github.com/IVPRTRGo/prediction-market-bot/internal/market"
)

// BracketArb trades mutually exclusive brackets whose prices don't add up.
//
// In a bracket of n outcomes exactly one resolves YES. One share of every
// NO therefore pays n-1 for sure, and one share of every YES pays 1 for sure.
// If buying a full set costs less than its guaranteed payoff (after fees),
// the difference is locked in regardless of the outcome.
type BracketArb struct {
	Every           time.Duration
	FeePct          float64 // cost added on top of prices
	MinEdgePct      float64 // required profit relative to cost
	BudgetUSD       float64 // spent per opportunity
	MinLiquidityUSD float64 // per leg
}

// NewBracketArb returns a strategy with illustrative defaults.
func NewBracketArb(every time.Duration) *BracketArb {
	return &BracketArb{Every: every, FeePct: 0.01, MinEdgePct: 0.01, BudgetUSD: 10, MinLiquidityUSD: 100}
}

func (a *BracketArb) Name() string            { return "bracket_arb" }
func (a *BracketArb) Interval() time.Duration { return a.Every }

// Opportunity describes a mispriced bracket.
type Opportunity struct {
	BracketID string
	Side      market.Side // side bought on every leg
	SetCost   float64     // price of one share on every leg
	Payoff    float64     // guaranteed payout per set
	EdgePct   float64     // (payoff - cost*(1+fee)) / cost
}

// Scan finds opportunities without sizing them.
func (a *BracketArb) Scan(markets []market.Market) []Opportunity {
	groups := map[string][]market.Market{}
	for _, m := range markets {
		if m.BracketID != "" {
			groups[m.BracketID] = append(groups[m.BracketID], m)
		}
	}
	var out []Opportunity
	for id, legs := range groups {
		n := len(legs)
		if n < 2 || n != legs[0].BracketSize {
			continue // incomplete bracket: the guarantee does not hold
		}
		thin := false
		costYes, costNo := 0.0, 0.0
		for _, m := range legs {
			if m.LiquidityUSD < a.MinLiquidityUSD {
				thin = true
			}
			costYes += m.Ask(market.Yes)
			costNo += m.Ask(market.No)
		}
		if thin {
			continue
		}
		for _, c := range []struct {
			side         market.Side
			cost, payoff float64
		}{{market.No, costNo, float64(n - 1)}, {market.Yes, costYes, 1}} {
			edge := (c.payoff - c.cost*(1+a.FeePct)) / c.cost
			if edge >= a.MinEdgePct {
				out = append(out, Opportunity{BracketID: id, Side: c.side, SetCost: c.cost, Payoff: c.payoff, EdgePct: edge})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].EdgePct > out[j].EdgePct })
	return out
}

func (a *BracketArb) Evaluate(s Snapshot) []Intent {
	var out []Intent
	for _, op := range a.Scan(s.Markets) {
		sets := a.BudgetUSD / op.SetCost
		var orders []Order
		held := false
		for _, m := range s.Markets {
			if m.BracketID != op.BracketID {
				continue
			}
			if _, ok := s.Positions[m.ID]; ok {
				held = true
			}
			p := m.Ask(op.Side)
			orders = append(orders, Order{MarketID: m.ID, Side: op.Side, Price: p, SizeUSD: sets * p})
		}
		if held {
			continue
		}
		sort.Slice(orders, func(i, j int) bool { return orders[i].MarketID < orders[j].MarketID })
		out = append(out, Intent{
			Strategy: a.Name(),
			Reason: fmt.Sprintf("bracket %s: buy %s on all %d legs, set costs %.3f, pays %.0f, edge %.1f%%",
				op.BracketID, op.Side, len(orders), op.SetCost, op.Payoff, op.EdgePct*100),
			Orders: orders,
		})
	}
	return out
}
