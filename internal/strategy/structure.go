package strategy

import (
	"fmt"
	"math"
	"time"

	"github.com/IVPRTRGo/prediction-market-bot/internal/market"
)

// Class of a market by time to resolution.
type Class string

const (
	ClassFast     Class = "fast"
	ClassStandard Class = "standard"
)

// Filter is the market-structure gate every directional entry must pass:
// a tradeable horizon, a tight spread, enough liquidity, recent activity and,
// for short markets, a price far enough from 50/50 to carry an edge.
type Filter struct {
	FastMaxHours     float64 // (0, FastMaxHours] is a fast market
	StandardMinHours float64 // [StandardMinHours, StandardMaxHours] is standard
	StandardMaxHours float64 // the gap between fast and standard is skipped
	MaxSpread        float64 // in probability points (0.03 = 3 cents)
	MinLiquidityUSD  float64
	MaxStaleness     time.Duration // since last trade (skipped when unknown)
	MinVelocity      int           // trades per 5 min (0 disables)
	MinConviction    float64       // |mid - 0.5| required for fast markets
}

// DefaultFilter returns illustrative defaults; tune them on your own data.
func DefaultFilter() Filter {
	return Filter{
		FastMaxHours: 4, StandardMinHours: 24, StandardMaxHours: 24 * 30,
		MaxSpread: 0.03, MinLiquidityUSD: 500, MaxStaleness: 10 * time.Minute,
		MinConviction: 0.15,
	}
}

// Verdict is the result of a filter check.
type Verdict struct {
	OK     bool
	Class  Class
	Reason string
}

// Check evaluates one market at time now.
func (f Filter) Check(m market.Market, now time.Time) Verdict {
	h := m.HoursLeft(now)
	var class Class
	switch {
	case h <= 0:
		return Verdict{Reason: "expired"}
	case h <= f.FastMaxHours:
		class = ClassFast
	case h >= f.StandardMinHours && h <= f.StandardMaxHours:
		class = ClassStandard
	case h > f.StandardMaxHours:
		return Verdict{Reason: fmt.Sprintf("resolves in %.0f days, too far", h/24)}
	default:
		return Verdict{Reason: fmt.Sprintf("resolves in %.1fh, between fast and standard windows", h)}
	}
	if s := m.Spread(); s >= f.MaxSpread {
		return Verdict{Class: class, Reason: fmt.Sprintf("spread %.3f >= %.3f", s, f.MaxSpread)}
	}
	if m.LiquidityUSD < f.MinLiquidityUSD {
		return Verdict{Class: class, Reason: fmt.Sprintf("liquidity $%.0f < $%.0f", m.LiquidityUSD, f.MinLiquidityUSD)}
	}
	if f.MaxStaleness > 0 && !m.LastTradeAt.IsZero() && now.Sub(m.LastTradeAt) > f.MaxStaleness {
		return Verdict{Class: class, Reason: fmt.Sprintf("last trade %s ago", now.Sub(m.LastTradeAt).Round(time.Second))}
	}
	if f.MinVelocity > 0 && m.Velocity < f.MinVelocity {
		return Verdict{Class: class, Reason: fmt.Sprintf("velocity %d < %d", m.Velocity, f.MinVelocity)}
	}
	// Without conviction the favourite is a coin flip, and paying the spread
	// on a coin flip is negative expected value.
	if class == ClassFast && math.Abs(m.Mid()-0.5) < f.MinConviction {
		return Verdict{Class: class, Reason: fmt.Sprintf("no conviction: mid %.2f", m.Mid())}
	}
	return Verdict{OK: true, Class: class}
}

// Favorite is the side the market considers more likely.
func Favorite(m market.Market) market.Side {
	if m.Mid() >= 0.5 {
		return market.Yes
	}
	return market.No
}

// Features is the snapshot recorded with shadow bets for later analysis.
func Features(m market.Market, now time.Time) map[string]float64 {
	stale := -1.0
	if !m.LastTradeAt.IsZero() {
		stale = now.Sub(m.LastTradeAt).Minutes()
	}
	return map[string]float64{
		"hours_left":     m.HoursLeft(now),
		"spread":         m.Spread(),
		"liquidity_usd":  m.LiquidityUSD,
		"conviction":     math.Abs(m.Mid() - 0.5),
		"velocity":       float64(m.Velocity),
		"stale_minutes":  stale,
		"hour_utc":       float64(now.UTC().Hour()),
		"favorite_price": m.Ask(Favorite(m)),
	}
}
