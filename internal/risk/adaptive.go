package risk

import (
	"math"
	"time"
)

// Outcome of a settled trade, timestamped by when it was OPENED.
//
// Using the open time matters: expired positions are often settled in bulk,
// so settlement times cluster and would fake a sudden losing streak.
type Outcome struct {
	OpenedAt time.Time
	Win      bool
}

// PValue is the two-sided p-value that `wins` out of `n` came from a coin
// with win probability p0 (normal approximation to the binomial).
func PValue(wins, n int, p0 float64) float64 {
	if n == 0 || p0 <= 0 || p0 >= 1 {
		return 1
	}
	se := math.Sqrt(p0 * (1 - p0) / float64(n))
	z := (float64(wins)/float64(n) - p0) / se
	return math.Erfc(math.Abs(z) / math.Sqrt2)
}

// GateConfig configures the rolling win-rate brake.
type GateConfig struct {
	Window    time.Duration
	MinN      int     // fewer trades: not enough evidence, gate open
	WeakWR    float64 // below: require extra confirmation for entries
	BlockWR   float64 // below: block directional entries
	BreakEven float64 // win rate that just pays the spread
	Alpha     float64 // significance level
}

// DefaultGateConfig returns illustrative defaults.
func DefaultGateConfig() GateConfig {
	return GateConfig{Window: 6 * time.Hour, MinN: 50, WeakWR: 0.47, BlockWR: 0.42, BreakEven: 0.5, Alpha: 0.05}
}

// GateState is the brake's decision.
type GateState struct {
	RestrictWeak bool    `json:"restrict_weak"`
	RestrictAll  bool    `json:"restrict_all"`
	WinRate      float64 `json:"win_rate"`
	N            int     `json:"n"`
}

// EvaluateGate looks at trades opened within the window.
//
// The window is time-based on purpose. A count-based window ("last 50
// trades") deadlocks: once it blocks trading, no new trades arrive to push
// the bad ones out, so it never reopens. A time window empties by itself.
// Restrictions also require statistical significance, so a short unlucky
// run does not stop the bot.
func EvaluateGate(cfg GateConfig, outcomes []Outcome, now time.Time) GateState {
	wins, n := 0, 0
	for _, o := range outcomes {
		if now.Sub(o.OpenedAt) <= cfg.Window {
			n++
			if o.Win {
				wins++
			}
		}
	}
	st := GateState{N: n, WinRate: 0.5}
	if n > 0 {
		st.WinRate = float64(wins) / float64(n)
	}
	if n < cfg.MinN {
		return st
	}
	significant := PValue(wins, n, cfg.BreakEven) < cfg.Alpha
	st.RestrictWeak = significant && st.WinRate < cfg.WeakWR
	st.RestrictAll = significant && st.WinRate < cfg.BlockWR
	return st
}

// HoursConfig configures time-of-day blocking.
type HoursConfig struct {
	MinN      int
	MaxWR     float64 // block only hours below this
	BreakEven float64
	Alpha     float64
}

// DefaultHoursConfig returns illustrative defaults.
func DefaultHoursConfig() HoursConfig {
	return HoursConfig{MinN: 30, MaxWR: 0.45, BreakEven: 0.5, Alpha: 0.05}
}

// BlockedHours returns UTC hours whose win rate is significantly below
// break-even. It is meant to run on shadow data, which has many more
// samples than real trades.
func BlockedHours(cfg HoursConfig, outcomes []Outcome) map[int]bool {
	var wins, n [24]int
	for _, o := range outcomes {
		h := o.OpenedAt.UTC().Hour()
		n[h]++
		if o.Win {
			wins[h]++
		}
	}
	out := map[int]bool{}
	for h := range 24 {
		if n[h] < cfg.MinN {
			continue
		}
		wr := float64(wins[h]) / float64(n[h])
		if wr < cfg.MaxWR && PValue(wins[h], n[h], cfg.BreakEven) < cfg.Alpha {
			out[h] = true
		}
	}
	return out
}
