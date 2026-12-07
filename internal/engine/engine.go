// Package engine runs every strategy in its own loop and pushes their
// intents through claim → risk → execution → ledger.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/IVPRTRGo/prediction-market-bot/internal/exec"
	"github.com/IVPRTRGo/prediction-market-bot/internal/ledger"
	"github.com/IVPRTRGo/prediction-market-bot/internal/market"
	"github.com/IVPRTRGo/prediction-market-bot/internal/risk"
	"github.com/IVPRTRGo/prediction-market-bot/internal/strategy"
)

// Config holds loop intervals and adaptive-statistics settings.
type Config struct {
	MarketTTL   time.Duration // market snapshots are shared between loops for this long
	SettleEvery time.Duration
	LearnEvery  time.Duration
	Gate        risk.GateConfig
	Hours       risk.HoursConfig
}

// Engine wires the components together.
type Engine struct {
	Feed       market.Feed
	Strategies []strategy.Strategy
	Shadow     strategy.Strategy // optional; books virtual bets only
	Risk       *risk.Manager
	Exec       exec.Executor
	Ledger     *ledger.Ledger
	ShadowBook *ledger.Ledger
	Log        *slog.Logger
	Now        func() time.Time
	Cfg        Config

	cache   marketCache
	claims  claimSet
	learned atomic.Pointer[Learned]
	Metrics Metrics
}

// Learned is the latest output of the adaptive statistics.
type Learned struct {
	Gate         risk.GateState `json:"gate"`
	BlockedHours []int          `json:"blocked_hours"`
	blocked      map[int]bool
	At           time.Time `json:"at"`
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now().UTC()
}

// Learned returns the current adaptive state.
func (e *Engine) LearnedState() Learned {
	if l := e.learned.Load(); l != nil {
		return *l
	}
	return Learned{}
}

// Run starts all loops and blocks until ctx is cancelled and every loop
// has returned.
func (e *Engine) Run(ctx context.Context) error {
	if e.Feed == nil || e.Risk == nil || e.Exec == nil || e.Ledger == nil {
		return errors.New("engine: feed, risk, exec and ledger are required")
	}
	if e.Log == nil {
		e.Log = slog.Default()
	}
	e.cache.ttl = e.Cfg.MarketTTL
	e.cache.feed = e.Feed

	var wg sync.WaitGroup
	start := func(name string, every time.Duration, fn func(context.Context) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.loop(ctx, name, every, fn)
		}()
	}
	for _, s := range e.Strategies {
		start(s.Name(), s.Interval(), e.strategyTick(s, false))
	}
	if e.Shadow != nil && e.ShadowBook != nil {
		start(e.Shadow.Name(), e.Shadow.Interval(), e.strategyTick(e.Shadow, true))
	}
	start("settle", e.Cfg.SettleEvery, e.settleTick)
	start("learn", e.Cfg.LearnEvery, e.learnTick)
	wg.Wait()
	return ctx.Err()
}

// loop runs fn now and then on every tick. A panic or error in one loop is
// logged and the loop carries on; it never takes the other strategies down.
func (e *Engine) loop(ctx context.Context, name string, every time.Duration, fn func(context.Context) error) {
	log := e.Log.With("loop", name)
	run := func() {
		defer func() {
			if v := recover(); v != nil {
				e.Metrics.Inc("panic." + name)
				log.Error("panic", "value", v, "stack", string(debug.Stack()))
			}
		}()
		if err := fn(ctx); err != nil && ctx.Err() == nil {
			e.Metrics.Inc("error." + name)
			log.Warn("tick failed", "err", err)
		}
	}
	run()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}

// strategyTick builds a snapshot for one strategy and handles its intents.
// Each strategy keeps its own cursor into the wallet-trade stream.
func (e *Engine) strategyTick(s strategy.Strategy, shadow bool) func(context.Context) error {
	cursor := e.now()
	return func(ctx context.Context) error {
		markets, err := e.cache.get(ctx)
		if err != nil {
			return fmt.Errorf("markets: %w", err)
		}
		now := e.now()
		trades, err := e.Feed.WalletTrades(ctx, cursor)
		if err != nil {
			return fmt.Errorf("wallet trades: %w", err)
		}
		cursor = now
		learned := e.LearnedState()
		book := e.Ledger
		if shadow {
			book = e.ShadowBook
		}
		snap := strategy.Snapshot{
			Now: now, Markets: markets, Trades: trades, Positions: book.Views(),
			RestrictWeak: learned.Gate.RestrictWeak, RestrictAll: learned.Gate.RestrictAll,
			BlockedHours: learned.blocked,
		}
		byID := make(map[string]market.Market, len(markets))
		for _, m := range markets {
			byID[m.ID] = m
		}
		for _, in := range s.Evaluate(snap) {
			e.Metrics.Inc("intent." + s.Name())
			if shadow {
				e.bookShadow(in, byID, now)
				continue
			}
			if err := e.handle(ctx, in, byID); err != nil {
				e.Metrics.Inc("rejected." + reasonKey(err))
				e.Log.Debug("intent rejected", "strategy", in.Strategy, "err", err)
			}
		}
		return nil
	}
}

// ErrMarketBusy means another strategy is acting on or holds the market.
var ErrMarketBusy = errors.New("market busy")

// handle runs one real intent through claim, risk, execution and booking.
func (e *Engine) handle(ctx context.Context, in strategy.Intent, byID map[string]market.Market) error {
	ids := in.Markets()
	// Claim every market of the intent atomically so two loops can never
	// enter the same market at the same moment.
	if !e.claims.claim(ids) {
		return fmt.Errorf("%w: claimed by a concurrent intent", ErrMarketBusy)
	}
	defer e.claims.release(ids)

	for _, id := range ids {
		if holder, ok := e.Ledger.Holder(id); ok && !(in.AddToPosition && holder == in.Strategy) {
			return fmt.Errorf("%w: held by %s", ErrMarketBusy, holder)
		}
	}
	approved, err := e.Risk.Approve(in, e.now())
	if err != nil {
		return err
	}
	fills, err := e.Exec.Execute(ctx, approved, byID)
	if err != nil {
		return err
	}
	e.Ledger.Record(approved, fills, e.now())
	e.Metrics.Inc("filled." + in.Strategy)
	e.Log.Info("filled", "strategy", in.Strategy, "cost", fmt.Sprintf("%.2f", approved.Cost()), "reason", approved.Reason)
	return nil
}

// bookShadow records a virtual bet at the current ask without slippage,
// risk checks or claims: it can never block or influence real trading.
func (e *Engine) bookShadow(in strategy.Intent, byID map[string]market.Market, now time.Time) {
	fills := make([]exec.Fill, 0, len(in.Orders))
	for _, o := range in.Orders {
		if _, ok := byID[o.MarketID]; !ok {
			return
		}
		fills = append(fills, exec.Fill{MarketID: o.MarketID, Side: o.Side, Price: o.Price, Shares: o.Shares(), CostUSD: o.SizeUSD})
	}
	e.ShadowBook.Record(in, fills, now)
}

// settleTick resolves markets with open real or shadow positions.
func (e *Engine) settleTick(ctx context.Context) error {
	seen := map[string]bool{}
	ids := e.Ledger.OpenMarkets()
	if e.ShadowBook != nil {
		ids = append(ids, e.ShadowBook.OpenMarkets()...)
	}
	var errs []error
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		res, err := e.Feed.Resolution(ctx, id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !res.Resolved {
			continue
		}
		now := e.now()
		for _, p := range e.Ledger.Settle(id, res.Winner, now) {
			e.Risk.RecordOutcome(p.PnL, now)
			e.Metrics.Inc("settled." + p.Strategy)
			e.Log.Info("settled", "strategy", p.Strategy, "market", id, "winner", res.Winner, "pnl", fmt.Sprintf("%.2f", p.PnL))
		}
		if e.ShadowBook != nil {
			e.ShadowBook.Settle(id, res.Winner, now)
		}
	}
	return errors.Join(errs...)
}

// learnTick recomputes the win-rate gate (from real trades) and blocked
// hours (from shadow trades, which are far more numerous).
func (e *Engine) learnTick(context.Context) error {
	now := e.now()
	l := &Learned{Gate: risk.EvaluateGate(e.Cfg.Gate, e.Ledger.Outcomes(), now), At: now, blocked: map[int]bool{}}
	if e.ShadowBook != nil {
		l.blocked = risk.BlockedHours(e.Cfg.Hours, e.ShadowBook.Outcomes())
	}
	for h := range l.blocked {
		l.BlockedHours = append(l.BlockedHours, h)
	}
	sort.Ints(l.BlockedHours)
	e.learned.Store(l)
	return nil
}

func reasonKey(err error) string {
	for _, s := range []error{risk.ErrKilled, risk.ErrPaused, risk.ErrDailyLoss, risk.ErrCooldown, risk.ErrOrderSize,
		risk.ErrIntentSize, risk.ErrExposure, ErrMarketBusy, exec.ErrRejected} {
		if errors.Is(err, s) {
			return s.Error()
		}
	}
	return "other"
}

// marketCache shares one market snapshot between loops for ttl. The mutex
// is held during the fetch, so concurrent callers wait for one request
// instead of all hitting the API at once.
type marketCache struct {
	feed market.Feed
	ttl  time.Duration
	mu   sync.Mutex
	at   time.Time
	data []market.Market
}

func (c *marketCache) get(ctx context.Context) ([]market.Market, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.data != nil && time.Since(c.at) < c.ttl {
		return c.data, nil
	}
	data, err := c.feed.Markets(ctx)
	if err != nil {
		return nil, err
	}
	c.data, c.at = data, time.Now()
	return data, nil
}

// claimSet is a set of markets currently being acted on.
type claimSet struct {
	mu  sync.Mutex
	ids map[string]bool
}

func (c *claimSet) claim(ids []string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ids == nil {
		c.ids = map[string]bool{}
	}
	for _, id := range ids {
		if c.ids[id] {
			return false
		}
	}
	for _, id := range ids {
		c.ids[id] = true
	}
	return true
}

func (c *claimSet) release(ids []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range ids {
		delete(c.ids, id)
	}
}

// Metrics are simple named counters. Safe for concurrent use.
type Metrics struct {
	mu sync.Mutex
	m  map[string]int
}

// Inc increments a counter.
func (m *Metrics) Inc(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.m == nil {
		m.m = map[string]int{}
	}
	m.m[name]++
}

// Snapshot copies the counters.
func (m *Metrics) Snapshot() map[string]int {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]int, len(m.m))
	for k, v := range m.m {
		out[k] = v
	}
	return out
}
