// Package ledger keeps positions and realised P&L in memory.
package ledger

import (
	"encoding/csv"
	"fmt"
	"io"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/IVPRTRGo/prediction-market-bot/internal/exec"
	"github.com/IVPRTRGo/prediction-market-bot/internal/market"
	"github.com/IVPRTRGo/prediction-market-bot/internal/risk"
	"github.com/IVPRTRGo/prediction-market-bot/internal/strategy"
)

// Position is one strategy's holding in one market.
type Position struct {
	ID        int                `json:"id"`
	Strategy  string             `json:"strategy"`
	MarketID  string             `json:"market_id"`
	Reason    string             `json:"reason"`
	YesShares float64            `json:"yes_shares"`
	NoShares  float64            `json:"no_shares"`
	Cost      float64            `json:"cost"`
	OpenedAt  time.Time          `json:"opened_at"`
	Settled   bool               `json:"settled"`
	Winner    market.Side        `json:"winner,omitempty"`
	PnL       float64            `json:"pnl"`
	SettledAt time.Time          `json:"settled_at,omitzero"`
	Features  map[string]float64 `json:"features,omitempty"`
}

// Ledger is safe for concurrent use.
type Ledger struct {
	mu        sync.RWMutex
	positions []*Position
	open      map[string][]*Position // market -> open positions
	nextID    int
}

// New returns an empty ledger.
func New() *Ledger { return &Ledger{open: map[string][]*Position{}} }

// Record books fills, adding to the strategy's open position in the same
// market when there is one.
func (l *Ledger) Record(in strategy.Intent, fills []exec.Fill, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, f := range fills {
		var pos *Position
		for _, p := range l.open[f.MarketID] {
			if p.Strategy == in.Strategy {
				pos = p
				break
			}
		}
		if pos == nil {
			l.nextID++
			pos = &Position{ID: l.nextID, Strategy: in.Strategy, MarketID: f.MarketID, Reason: in.Reason, OpenedAt: now, Features: in.Features}
			l.positions = append(l.positions, pos)
			l.open[f.MarketID] = append(l.open[f.MarketID], pos)
		}
		if f.Side == market.Yes {
			pos.YesShares += f.Shares
		} else {
			pos.NoShares += f.Shares
		}
		pos.Cost += f.CostUSD
	}
}

// Holder returns the strategy holding an open position in the market.
func (l *Ledger) Holder(marketID string) (string, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if ps := l.open[marketID]; len(ps) > 0 {
		return ps[0].Strategy, true
	}
	return "", false
}

// OpenMarkets lists markets with open positions.
func (l *Ledger) OpenMarkets() []string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]string, 0, len(l.open))
	for id := range l.open {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// Views returns open positions for strategies, by market.
func (l *Ledger) Views() map[string]strategy.PositionView {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := map[string]strategy.PositionView{}
	for id, ps := range l.open {
		p := ps[0]
		out[id] = strategy.PositionView{Strategy: p.Strategy, YesShares: p.YesShares, NoShares: p.NoShares, Cost: p.Cost}
	}
	return out
}

// Settle closes every open position in a resolved market and returns them.
func (l *Ledger) Settle(marketID string, winner market.Side, now time.Time) []Position {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Position
	for _, p := range l.open[marketID] {
		payout := p.NoShares
		if winner == market.Yes {
			payout = p.YesShares
		}
		p.Settled, p.Winner, p.SettledAt = true, winner, now
		p.PnL = payout - p.Cost
		out = append(out, *p)
	}
	delete(l.open, marketID)
	return out
}

// OpenExposure is the cost of all open positions.
func (l *Ledger) OpenExposure() float64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	total := 0.0
	for _, ps := range l.open {
		for _, p := range ps {
			total += p.Cost
		}
	}
	return total
}

// RealizedSince sums P&L of positions settled at or after t.
func (l *Ledger) RealizedSince(t time.Time) float64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	total := 0.0
	for _, p := range l.positions {
		if p.Settled && !p.SettledAt.Before(t) {
			total += p.PnL
		}
	}
	return total
}

// Outcomes returns settled single-direction positions for the adaptive
// statistics. Hedged positions (arbitrage, pair locks) are not bets on a
// direction, so they are excluded.
func (l *Ledger) Outcomes() []risk.Outcome {
	l.mu.RLock()
	defer l.mu.RUnlock()
	var out []risk.Outcome
	for _, p := range l.positions {
		if p.Settled && (p.YesShares == 0) != (p.NoShares == 0) {
			out = append(out, risk.Outcome{OpenedAt: p.OpenedAt, Win: p.PnL > 0})
		}
	}
	return out
}

// Positions returns copies of all positions, newest first.
func (l *Ledger) Positions() []Position {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]Position, len(l.positions))
	for i, p := range l.positions {
		out[len(l.positions)-1-i] = *p
	}
	return out
}

// StrategyStats summarises one strategy.
type StrategyStats struct {
	Open    int     `json:"open"`
	Settled int     `json:"settled"`
	Wins    int     `json:"wins"`
	WinRate float64 `json:"win_rate"`
	PnL     float64 `json:"pnl"`
	Cost    float64 `json:"cost"`
}

// Stats groups positions by strategy.
func (l *Ledger) Stats() map[string]StrategyStats {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := map[string]StrategyStats{}
	for _, p := range l.positions {
		s := out[p.Strategy]
		s.Cost += p.Cost
		if p.Settled {
			s.Settled++
			s.PnL += p.PnL
			if p.PnL > 0 {
				s.Wins++
			}
		} else {
			s.Open++
		}
		if s.Settled > 0 {
			s.WinRate = float64(s.Wins) / float64(s.Settled)
		}
		out[p.Strategy] = s
	}
	return out
}

var featureCols = []string{"hours_left", "spread", "liquidity_usd", "conviction", "velocity", "stale_minutes", "hour_utc", "favorite_price"}

// WriteDataset writes settled positions with features as CSV, one row per
// sample with a 0/1 label: the training set for a win-probability model.
func (l *Ledger) WriteDataset(w io.Writer) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(append(append([]string{"market_id", "opened_at"}, featureCols...), "win")); err != nil {
		return err
	}
	for _, p := range l.Positions() {
		if !p.Settled || p.Features == nil {
			continue
		}
		row := []string{p.MarketID, p.OpenedAt.Format(time.RFC3339)}
		for _, c := range featureCols {
			row = append(row, strconv.FormatFloat(p.Features[c], 'f', 4, 64))
		}
		win := "0"
		if p.PnL > 0 {
			win = "1"
		}
		if err := cw.Write(append(row, win)); err != nil {
			return fmt.Errorf("dataset: %w", err)
		}
	}
	cw.Flush()
	return cw.Error()
}
