package risk

import "math"

// KellyFraction is the bankroll fraction that maximises long-run growth
// when buying a binary contract at price (paying 1) with win probability p:
//
//	f* = (p - price) / (1 - price)
//
// It is zero when there is no edge.
func KellyFraction(p, price float64) float64 {
	if price <= 0 || price >= 1 || p <= price {
		return 0
	}
	return (p - price) / (1 - price)
}

// ExpectedValue is the expected profit per dollar staked.
func ExpectedValue(p, price float64) float64 {
	if price <= 0 {
		return 0
	}
	return p/price - 1
}

// Kelly sizes bets with fractional Kelly. Full Kelly is far too aggressive
// when p is only an estimate, so a quarter of it is a common choice.
type Kelly struct {
	Bankroll func() float64
	Fraction float64 // e.g. 0.25
	MinEV    float64 // skip bets with a smaller edge
	MinUSD   float64 // exchange minimum
	MaxUSD   float64
}

// Size returns the stake in USD, or 0 to skip.
func (k Kelly) Size(p, price float64) float64 {
	if ExpectedValue(p, price) < k.MinEV {
		return 0
	}
	stake := k.Bankroll() * k.Fraction * KellyFraction(p, price)
	if stake < k.MinUSD {
		return 0
	}
	return math.Min(stake, k.MaxUSD)
}
