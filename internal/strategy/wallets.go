package strategy

import (
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/IVPRTRGo/prediction-market-bot/internal/market"
)

// WhaleFollow copies large trades of tracked wallets quickly and small.
type WhaleFollow struct {
	Every         time.Duration
	MinTradeUSD   float64
	CopyRatio     float64 // fraction of the wallet's size
	MinUSD        float64
	MaxUSD        float64
	MaxEntryPrice float64       // skip if the price has already run away
	MaxAge        time.Duration // copy only fresh trades
}

// NewWhaleFollow returns a strategy with illustrative defaults.
func NewWhaleFollow(every time.Duration) *WhaleFollow {
	return &WhaleFollow{Every: every, MinTradeUSD: 500, CopyRatio: 0.005, MinUSD: 1, MaxUSD: 5, MaxEntryPrice: 0.85, MaxAge: time.Minute}
}

func (w *WhaleFollow) Name() string            { return "whale_follow" }
func (w *WhaleFollow) Interval() time.Duration { return w.Every }

func (w *WhaleFollow) Evaluate(s Snapshot) []Intent {
	ms := byID(s.Markets)
	done := map[string]bool{}
	var out []Intent
	for _, t := range s.Trades {
		if t.SizeUSD < w.MinTradeUSD || s.Now.Sub(t.At) > w.MaxAge || done[t.MarketID] {
			continue
		}
		m, ok := ms[t.MarketID]
		if !ok || m.HoursLeft(s.Now) <= 0 {
			continue
		}
		price := m.Ask(t.Side)
		if price > w.MaxEntryPrice {
			continue
		}
		done[t.MarketID] = true
		size := clamp(t.SizeUSD*w.CopyRatio, w.MinUSD, w.MaxUSD)
		out = append(out, Intent{
			Strategy: w.Name(),
			Reason:   fmt.Sprintf("tracked wallet bought %s for $%.0f, copying $%.2f", t.Side, t.SizeUSD, size),
			Orders:   []Order{{MarketID: m.ID, Side: t.Side, Price: price, SizeUSD: size}},
		})
	}
	return out
}

// InsiderCluster enters when several tracked wallets independently buy the
// same side of the same market within a short window. Very large crowds are
// ignored: that is usually the public reacting to news, not information.
type InsiderCluster struct {
	Every         time.Duration
	Window        time.Duration
	MinWallets    int
	HerdSize      int
	PerWalletUSD  float64
	MaxUSD        float64
	MaxEntryPrice float64

	mu      sync.Mutex
	history []market.WalletTrade
}

// NewInsiderCluster returns a strategy with illustrative defaults.
func NewInsiderCluster(every time.Duration) *InsiderCluster {
	return &InsiderCluster{Every: every, Window: time.Hour, MinWallets: 2, HerdSize: 25, PerWalletUSD: 2, MaxUSD: 10, MaxEntryPrice: 0.85}
}

func (c *InsiderCluster) Name() string            { return "insider_cluster" }
func (c *InsiderCluster) Interval() time.Duration { return c.Every }

func (c *InsiderCluster) Evaluate(s Snapshot) []Intent {
	c.mu.Lock()
	c.history = append(c.history, s.Trades...)
	kept := c.history[:0]
	for _, t := range c.history {
		if s.Now.Sub(t.At) <= c.Window {
			kept = append(kept, t)
		}
	}
	c.history = kept
	type key struct {
		market string
		side   market.Side
	}
	wallets := map[key]map[string]bool{}
	for _, t := range c.history {
		k := key{t.MarketID, t.Side}
		if wallets[k] == nil {
			wallets[k] = map[string]bool{}
		}
		wallets[k][t.Wallet] = true
	}
	c.mu.Unlock()

	ms := byID(s.Markets)
	var out []Intent
	for k, ws := range wallets {
		n := len(ws)
		if n < c.MinWallets || n >= c.HerdSize {
			continue
		}
		if len(wallets[key{k.market, k.side.Opposite()}]) >= c.MinWallets {
			continue // smart money disagrees: no signal
		}
		m, ok := ms[k.market]
		if !ok || m.HoursLeft(s.Now) <= 0 || m.Ask(k.side) > c.MaxEntryPrice {
			continue
		}
		size := clamp(c.PerWalletUSD*float64(n), c.PerWalletUSD, c.MaxUSD)
		out = append(out, Intent{
			Strategy: c.Name(),
			Reason:   fmt.Sprintf("%d tracked wallets bought %s within %s", n, k.side, c.Window),
			Orders:   []Order{{MarketID: m.ID, Side: k.side, Price: m.Ask(k.side), SizeUSD: size}},
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Orders[0].MarketID < out[j].Orders[0].MarketID })
	return out
}

// PairLock builds a position on both sides of a short market. The first
// leg buys the cheap side; a second leg on the other side is bought only if
// it makes the position profitable whatever the outcome: the smaller side's
// share count (the guaranteed payout) must exceed the total cost.
type PairLock struct {
	Every      time.Duration
	MaxHours   float64 // only short markets
	EntryMax   float64 // first leg price cap
	LegUSD     float64
	MaxLockUSD float64 // the locking leg may cost at most this
}

// NewPairLock returns a strategy with illustrative defaults.
func NewPairLock(every time.Duration) *PairLock {
	return &PairLock{Every: every, MaxHours: 1, EntryMax: 0.40, LegUSD: 2, MaxLockUSD: 8}
}

func (p *PairLock) Name() string            { return "pair_lock" }
func (p *PairLock) Interval() time.Duration { return p.Every }

// LockedProfit is the guaranteed profit of a two-sided position (may be negative).
func LockedProfit(yes, no, cost float64) float64 { return min(yes, no) - cost }

func (p *PairLock) Evaluate(s Snapshot) []Intent {
	var out []Intent
	for _, m := range s.Markets {
		h := m.HoursLeft(s.Now)
		if m.BracketID != "" || h <= 0 || h > p.MaxHours {
			continue
		}
		pos, held := s.Positions[m.ID]
		if held && pos.Strategy != p.Name() {
			continue
		}
		if !held {
			side := market.Yes
			if m.Ask(market.No) < m.Ask(market.Yes) {
				side = market.No
			}
			if price := m.Ask(side); price <= p.EntryMax {
				out = append(out, Intent{
					Strategy: p.Name(), Reason: fmt.Sprintf("open pair: cheap %s at %.2f", side, price),
					Orders: []Order{{MarketID: m.ID, Side: side, Price: price, SizeUSD: p.LegUSD}},
				})
			}
			continue
		}
		if LockedProfit(pos.YesShares, pos.NoShares, pos.Cost) > 0 {
			continue // already locked
		}
		side := market.Yes
		if pos.NoShares < pos.YesShares {
			side = market.No
		}
		price := m.Ask(side)
		// Buy just enough of the short side to match the long side.
		need := pos.YesShares - pos.NoShares
		if side == market.Yes {
			need = pos.NoShares - pos.YesShares
		}
		if need <= 0 {
			continue
		}
		cost := need * price
		if cost > p.MaxLockUSD {
			continue
		}
		yes, no := pos.YesShares, pos.NoShares
		if side == market.Yes {
			yes += need
		} else {
			no += need
		}
		if profit := LockedProfit(yes, no, pos.Cost+cost); profit > 0 {
			out = append(out, Intent{
				Strategy: p.Name(), AddToPosition: true,
				Reason: fmt.Sprintf("lock pair: buy %s at %.2f, guaranteed profit $%.2f", side, price, profit),
				Orders: []Order{{MarketID: m.ID, Side: side, Price: price, SizeUSD: cost}},
			})
		}
	}
	return out
}
