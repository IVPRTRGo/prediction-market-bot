package strategy

import (
	"fmt"
	"time"

	"github.com/IVPRTRGo/prediction-market-bot/internal/market"
)

// Estimator optionally supplies a win probability for a side. When set,
// Directional sizes with fractional Kelly instead of fixed amounts.
type Estimator interface {
	Estimate(m market.Market, side market.Side) (p float64, ok bool)
}

// Sizer turns a probability and a price into a bet size (0 = skip).
type Sizer interface {
	Size(p, price float64) float64
}

// Directional buys the favourite of markets that pass the structure filter.
// A recent large trade by a tracked wallet on the same side confirms the
// entry and doubles its size.
type Directional struct {
	Filter        Filter
	Every         time.Duration
	MaxEntryPrice float64 // no edge left above this price
	BaseUSD       float64
	ConfirmedUSD  float64
	ConfirmMinUSD float64 // minimum wallet trade that counts as confirmation
	Estimator     Estimator
	Sizer         Sizer
}

// NewDirectional returns a strategy with illustrative defaults.
func NewDirectional(every time.Duration) *Directional {
	return &Directional{Filter: DefaultFilter(), Every: every, MaxEntryPrice: 0.85, BaseUSD: 1, ConfirmedUSD: 2, ConfirmMinUSD: 200}
}

func (d *Directional) Name() string            { return "directional" }
func (d *Directional) Interval() time.Duration { return d.Every }

func (d *Directional) Evaluate(s Snapshot) []Intent {
	if s.RestrictAll || s.BlockedHours[s.Now.UTC().Hour()] {
		return nil
	}
	confirmed := map[string]market.Side{}
	for _, t := range s.Trades {
		if t.SizeUSD >= d.ConfirmMinUSD {
			confirmed[t.MarketID] = t.Side
		}
	}
	var out []Intent
	for _, m := range s.Markets {
		if m.BracketID != "" {
			continue // bracket outcomes are handled by the arbitrage strategy
		}
		v := d.Filter.Check(m, s.Now)
		if !v.OK {
			continue
		}
		side := Favorite(m)
		price := m.Ask(side)
		if price > d.MaxEntryPrice {
			continue
		}
		isConfirmed := confirmed[m.ID] == side
		if s.RestrictWeak && !isConfirmed {
			continue
		}
		size := d.BaseUSD
		reason := fmt.Sprintf("%s market, favourite %s at %.2f", v.Class, side, price)
		if isConfirmed {
			size = d.ConfirmedUSD
			reason += ", confirmed by tracked wallet"
		}
		if d.Estimator != nil && d.Sizer != nil {
			p, ok := d.Estimator.Estimate(m, side)
			if !ok {
				continue
			}
			if size = d.Sizer.Size(p, price); size <= 0 {
				continue
			}
			reason += fmt.Sprintf(", p=%.2f kelly size", p)
		}
		out = append(out, Intent{
			Strategy: d.Name(), Reason: reason,
			Orders:   []Order{{MarketID: m.ID, Side: side, Price: price, SizeUSD: size}},
			Features: Features(m, s.Now),
		})
	}
	return out
}

// ShadowSampler records a virtual bet on every market that passes the
// filter. Shadow bets never touch real risk limits or balances; they build
// a large labelled dataset (features + outcome) far faster than real trading.
type ShadowSampler struct {
	Filter Filter
	Every  time.Duration
}

func (s *ShadowSampler) Name() string            { return "shadow" }
func (s *ShadowSampler) Interval() time.Duration { return s.Every }

func (s *ShadowSampler) Evaluate(snap Snapshot) []Intent {
	var out []Intent
	for _, m := range snap.Markets {
		if m.BracketID != "" {
			continue
		}
		if _, held := snap.Positions[m.ID]; held {
			continue
		}
		if !s.Filter.Check(m, snap.Now).OK {
			continue
		}
		side := Favorite(m)
		out = append(out, Intent{
			Strategy: s.Name(), Reason: "shadow sample",
			Orders:   []Order{{MarketID: m.ID, Side: side, Price: m.Ask(side), SizeUSD: 1}},
			Features: Features(m, snap.Now),
		})
	}
	return out
}
