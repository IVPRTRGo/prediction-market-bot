// Command pmbot runs the prediction-market engine in paper mode.
//
//	pmbot -feed sim                 # synthetic markets, results within minutes
//	pmbot -feed polymarket          # real public market data, paper execution
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"syscall"
	"time"

	"github.com/IVPRTRGo/prediction-market-bot/internal/api"
	"github.com/IVPRTRGo/prediction-market-bot/internal/engine"
	"github.com/IVPRTRGo/prediction-market-bot/internal/exec"
	"github.com/IVPRTRGo/prediction-market-bot/internal/ledger"
	"github.com/IVPRTRGo/prediction-market-bot/internal/market"
	"github.com/IVPRTRGo/prediction-market-bot/internal/market/polymarket"
	"github.com/IVPRTRGo/prediction-market-bot/internal/market/sim"
	"github.com/IVPRTRGo/prediction-market-bot/internal/risk"
	"github.com/IVPRTRGo/prediction-market-bot/internal/strategy"
)

func main() {
	feedName := flag.String("feed", "sim", "sim | polymarket")
	addr := flag.String("addr", ":8090", "control API address")
	seed := flag.Uint64("seed", 1, "simulation seed")
	verbose := flag.Bool("v", false, "debug logging")
	flag.Parse()

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}))

	if err := run(*feedName, *addr, *seed, log); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// intervals differ by feed: the simulation compresses hours into minutes,
// the real API is polled politely.
type intervals struct {
	directional, arb, whale, cluster, pair, shadow, settle, learn, ttl time.Duration
}

func run(feedName, addr string, seed uint64, log *slog.Logger) error {
	var feed market.Feed
	var iv intervals
	switch feedName {
	case "sim":
		cfg := sim.DefaultConfig()
		cfg.Seed = seed
		feed = sim.New(cfg, nil)
		iv = intervals{3 * time.Second, 5 * time.Second, 2 * time.Second, 5 * time.Second, 3 * time.Second, 3 * time.Second, 3 * time.Second, 10 * time.Second, time.Second}
	case "polymarket":
		feed = polymarket.New()
		iv = intervals{time.Minute, 5 * time.Minute, time.Minute, 5 * time.Minute, time.Minute, time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Second}
	default:
		return fmt.Errorf("unknown feed %q", feedName)
	}

	book := ledger.New()
	shadowFilter := strategy.DefaultFilter()
	eng := &engine.Engine{
		Feed: feed,
		Strategies: []strategy.Strategy{
			strategy.NewDirectional(iv.directional),
			strategy.NewBracketArb(iv.arb),
			strategy.NewWhaleFollow(iv.whale),
			strategy.NewInsiderCluster(iv.cluster),
			strategy.NewPairLock(iv.pair),
		},
		Shadow:     &strategy.ShadowSampler{Filter: shadowFilter, Every: iv.shadow},
		Risk:       risk.NewManager(risk.DefaultConfig(), book),
		Exec:       exec.NewPaper(),
		Ledger:     book,
		ShadowBook: ledger.New(),
		Log:        log,
		Cfg: engine.Config{
			MarketTTL: iv.ttl, SettleEvery: iv.settle, LearnEvery: iv.learn,
			Gate: risk.DefaultGateConfig(), Hours: risk.DefaultHoursConfig(),
		},
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := &http.Server{Addr: addr, Handler: api.Handler(eng), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		log.Info("control API", "addr", addr, "feed", feedName, "execution", "paper")
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("http", "err", err)
			stop()
		}
	}()
	go summary(ctx, eng, log)

	err := eng.Run(ctx)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	printFinal(eng)
	return err
}

func summary(ctx context.Context, eng *engine.Engine, log *slog.Logger) {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			st := eng.Risk.State()
			log.Info("summary", "exposure", fmt.Sprintf("%.2f", st.OpenExposureUSD),
				"realized", fmt.Sprintf("%.2f", eng.Ledger.RealizedSince(time.Time{})),
				"gate", eng.LearnedState().Gate)
		}
	}
}

func printFinal(eng *engine.Engine) {
	fmt.Println("\n== paper results by strategy ==")
	stats := eng.Ledger.Stats()
	names := make([]string, 0, len(stats))
	for n := range stats {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		s := stats[n]
		fmt.Printf("%-16s open=%-3d settled=%-4d win=%5.1f%%  pnl=%+8.2f\n", n, s.Open, s.Settled, s.WinRate*100, s.PnL)
	}
	sh := eng.ShadowBook.Stats()["shadow"]
	fmt.Printf("%-16s open=%-3d settled=%-4d win=%5.1f%%  (virtual)\n", "shadow", sh.Open, sh.Settled, sh.WinRate*100)
}
