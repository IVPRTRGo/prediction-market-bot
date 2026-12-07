// Package sim is a synthetic market feed for demos and tests.
//
// Every market has a hidden true probability. Prices wander noisily around
// it, a few brackets are deliberately mispriced so the arbitrage strategy has
// something to find, some tracked wallets are "informed" (they mostly trade
// the side that will win) and markets resolve by drawing from the hidden
// probability when they expire.
package sim

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/IVPRTRGo/prediction-market-bot/internal/market"
)

// Config tunes the simulation.
type Config struct {
	Seed           uint64
	Markets        int           // standalone markets alive at any time
	Brackets       int           // mutually exclusive groups alive at any time
	MinLife        time.Duration // market lifetime range
	MaxLife        time.Duration
	Wallets        []string // tracked wallet addresses (any strings)
	InformedShare  float64  // share of wallets that know the outcome
	TradesPerPoll  int      // wallet trades generated per WalletTrades call
	MispricedShare float64  // share of brackets created with a sum-of-asks edge
}

// DefaultConfig runs a lively demo where markets live a few minutes.
func DefaultConfig() Config {
	return Config{
		Seed: 1, Markets: 30, Brackets: 4,
		MinLife: 2 * time.Minute, MaxLife: 8 * time.Minute,
		Wallets:       []string{"wallet-a", "wallet-b", "wallet-c", "wallet-d", "wallet-e", "wallet-f"},
		InformedShare: 0.5, TradesPerPoll: 3, MispricedShare: 0.5,
	}
}

type simMarket struct {
	market.Market
	trueP    float64
	winner   market.Side
	resolved bool
}

// Feed is a concurrency-safe simulated market.Feed.
type Feed struct {
	cfg      Config
	now      func() time.Time
	mu       sync.Mutex
	rng      *rand.Rand
	markets  map[string]*simMarket
	informed map[string]bool
	seq      int
}

// New creates a feed. now is injectable so tests can control time.
func New(cfg Config, now func() time.Time) *Feed {
	if now == nil {
		now = time.Now
	}
	f := &Feed{cfg: cfg, now: now, rng: rand.New(rand.NewPCG(cfg.Seed, cfg.Seed^0x9e3779b97f4a7c15)), markets: map[string]*simMarket{}, informed: map[string]bool{}}
	for i, w := range cfg.Wallets {
		if float64(i) < cfg.InformedShare*float64(len(cfg.Wallets)) {
			f.informed[w] = true
		}
	}
	return f
}

func (f *Feed) life() time.Duration {
	span := f.cfg.MaxLife - f.cfg.MinLife
	if span <= 0 {
		return f.cfg.MinLife
	}
	return f.cfg.MinLife + time.Duration(f.rng.Int64N(int64(span)))
}

func clamp(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

func (f *Feed) newStandalone(now time.Time) {
	f.seq++
	p := clamp(f.rng.Float64(), 0.05, 0.95)
	m := &simMarket{trueP: p}
	m.ID = fmt.Sprintf("m%04d", f.seq)
	m.Slug = fmt.Sprintf("sim-market-%04d", f.seq)
	m.Question = fmt.Sprintf("Synthetic event #%d?", f.seq)
	m.EndTime = now.Add(f.life())
	m.LiquidityUSD = 200 + f.rng.Float64()*5000
	f.reprice(m, now)
	f.markets[m.ID] = m
}

func (f *Feed) newBracket(now time.Time) {
	f.seq++
	n := 3 + f.rng.IntN(3)
	id := fmt.Sprintf("b%04d", f.seq)
	// Split probability mass with random weights.
	w := make([]float64, n)
	sum := 0.0
	for i := range w {
		w[i] = 0.2 + f.rng.Float64()
		sum += w[i]
	}
	winner := f.pick(w, sum)
	end := now.Add(f.life())
	mispriced := f.rng.Float64() < f.cfg.MispricedShare
	for i := range n {
		m := &simMarket{trueP: w[i] / sum}
		m.ID = fmt.Sprintf("%s-%d", id, i)
		m.Slug = fmt.Sprintf("sim-bracket-%04d-outcome-%d", f.seq, i)
		m.Question = fmt.Sprintf("Bracket #%d: outcome %d wins?", f.seq, i)
		m.BracketID, m.BracketSize = id, n
		m.EndTime = end
		m.LiquidityUSD = 500 + f.rng.Float64()*3000
		m.winner = market.No
		if i == winner {
			m.winner = market.Yes
		}
		f.reprice(m, now)
		if mispriced {
			// Overpriced YES across the bracket: buying every NO locks a profit.
			m.BestBid = clamp(m.BestBid+0.03, 0.01, 0.98)
			m.BestAsk = clamp(m.BestAsk+0.03, m.BestBid+0.005, 0.99)
		}
		f.markets[m.ID] = m
	}
}

func (f *Feed) pick(w []float64, sum float64) int {
	r := f.rng.Float64() * sum
	for i, x := range w {
		if r < x {
			return i
		}
		r -= x
	}
	return len(w) - 1
}

// reprice moves the mid toward the true probability with noise.
func (f *Feed) reprice(m *simMarket, now time.Time) {
	mid := clamp(m.trueP+f.rng.NormFloat64()*0.06, 0.02, 0.98)
	half := 0.002 + f.rng.Float64()*0.02
	m.BestBid = clamp(mid-half, 0.01, 0.98)
	m.BestAsk = clamp(mid+half, m.BestBid+0.002, 0.99)
	m.LastTradeAt = now.Add(-time.Duration(f.rng.IntN(600)) * time.Second)
	m.Velocity = f.rng.IntN(30)
}

// refresh tops up the market population and resolves expired markets.
func (f *Feed) refresh(now time.Time) {
	standalone, brackets := 0, map[string]bool{}
	for _, m := range f.markets {
		if !m.resolved && !now.Before(m.EndTime) {
			m.resolved = true
			if m.BracketID == "" {
				m.winner = market.No
				if f.rng.Float64() < m.trueP {
					m.winner = market.Yes
				}
			}
		}
		if m.resolved {
			continue
		}
		if m.BracketID == "" {
			standalone++
		} else {
			brackets[m.BracketID] = true
		}
	}
	for ; standalone < f.cfg.Markets; standalone++ {
		f.newStandalone(now)
	}
	for n := len(brackets); n < f.cfg.Brackets; n++ {
		f.newBracket(now)
	}
}

// Markets returns live markets with fresh prices.
func (f *Feed) Markets(ctx context.Context) ([]market.Market, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	f.refresh(now)
	out := make([]market.Market, 0, len(f.markets))
	for _, m := range f.markets {
		if m.resolved {
			continue
		}
		if m.BracketID == "" {
			f.reprice(m, now)
		}
		out = append(out, m.Market)
	}
	return out, nil
}

// WalletTrades generates trades by tracked wallets.
func (f *Feed) WalletTrades(ctx context.Context, since time.Time) ([]market.WalletTrade, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.cfg.Wallets) == 0 {
		return nil, nil
	}
	now := f.now()
	var live []*simMarket
	for _, m := range f.markets {
		if !m.resolved && m.BracketID == "" {
			live = append(live, m)
		}
	}
	if len(live) == 0 {
		return nil, nil
	}
	var out []market.WalletTrade
	for range f.cfg.TradesPerPoll {
		m := live[f.rng.IntN(len(live))]
		w := f.cfg.Wallets[f.rng.IntN(len(f.cfg.Wallets))]
		side := market.Yes
		if f.informed[w] {
			// Informed wallets lean to the likelier side.
			if f.rng.Float64() > m.trueP {
				side = market.No
			}
		} else if f.rng.IntN(2) == 0 {
			side = market.No
		}
		out = append(out, market.WalletTrade{
			Wallet: w, MarketID: m.ID, Side: side,
			SizeUSD: 100 + f.rng.Float64()*2000, Price: m.Ask(side), At: now,
		})
	}
	return out, nil
}

// Resolution reports whether a market has resolved.
func (f *Feed) Resolution(ctx context.Context, id string) (market.Resolution, error) {
	if err := ctx.Err(); err != nil {
		return market.Resolution{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refresh(f.now())
	m, ok := f.markets[id]
	if !ok {
		return market.Resolution{}, fmt.Errorf("sim: unknown market %s", id)
	}
	if !m.resolved {
		return market.Resolution{}, nil
	}
	return market.Resolution{Resolved: true, Winner: m.winner}, nil
}
