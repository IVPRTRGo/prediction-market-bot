// Package strategy turns market snapshots into trade intents. Strategies are
// pure: they read a Snapshot and return Intents; risk checks, execution and
// bookkeeping happen elsewhere, which keeps every strategy unit-testable.
package strategy

import (
	"time"

	"github.com/IVPRTRGo/prediction-market-bot/internal/market"
)

// Order is one leg of an intent: buy SizeUSD worth of Side at Price.
type Order struct {
	MarketID string      `json:"market_id"`
	Side     market.Side `json:"side"`
	Price    float64     `json:"price"`
	SizeUSD  float64     `json:"size_usd"`
}

// Shares bought by the order.
func (o Order) Shares() float64 { return o.SizeUSD / o.Price }

// Intent is what a strategy wants to do. Multi-leg intents (arbitrage) are
// all-or-nothing.
type Intent struct {
	Strategy string  `json:"strategy"`
	Reason   string  `json:"reason"`
	Orders   []Order `json:"orders"`
	// AddToPosition allows adding to an existing position of the same
	// strategy (pair lock builds positions leg by leg).
	AddToPosition bool `json:"add_to_position,omitempty"`
	// Features describe the market at decision time (shadow dataset).
	Features map[string]float64 `json:"features,omitempty"`
}

// Cost is the total USD the intent spends.
func (in Intent) Cost() float64 {
	c := 0.0
	for _, o := range in.Orders {
		c += o.SizeUSD
	}
	return c
}

// Markets lists the distinct markets touched by the intent.
func (in Intent) Markets() []string {
	seen := map[string]bool{}
	var out []string
	for _, o := range in.Orders {
		if !seen[o.MarketID] {
			seen[o.MarketID] = true
			out = append(out, o.MarketID)
		}
	}
	return out
}

// PositionView is the part of an open position strategies may look at.
type PositionView struct {
	Strategy  string
	YesShares float64
	NoShares  float64
	Cost      float64
}

// Snapshot is everything a strategy sees on one evaluation.
type Snapshot struct {
	Now     time.Time
	Markets []market.Market
	// Trades by tracked wallets since this strategy's previous evaluation.
	Trades []market.WalletTrade
	// Positions currently open, by market ID.
	Positions map[string]PositionView
	// Adaptive restrictions computed from recent results.
	RestrictWeak bool         // block entries without extra confirmation
	RestrictAll  bool         // block directional entries entirely
	BlockedHours map[int]bool // UTC hours with significantly poor results
}

// Strategy produces intents on its own schedule.
type Strategy interface {
	Name() string
	Interval() time.Duration
	Evaluate(s Snapshot) []Intent
}

func byID(ms []market.Market) map[string]market.Market {
	out := make(map[string]market.Market, len(ms))
	for _, m := range ms {
		out[m.ID] = m
	}
	return out
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
