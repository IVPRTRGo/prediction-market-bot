package risk

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/IVPRTRGo/prediction-market-bot/internal/market"
	"github.com/IVPRTRGo/prediction-market-bot/internal/strategy"
)

type fakeBook struct{ exposure, realized float64 }

func (b *fakeBook) OpenExposure() float64           { return b.exposure }
func (b *fakeBook) RealizedSince(time.Time) float64 { return b.realized }

var now = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func intent(sizes ...float64) strategy.Intent {
	in := strategy.Intent{Strategy: "t"}
	for _, s := range sizes {
		in.Orders = append(in.Orders, strategy.Order{MarketID: "m", Side: market.Yes, Price: 0.5, SizeUSD: s})
	}
	return in
}

func TestManagerLimits(t *testing.T) {
	cfg := DefaultConfig()
	cases := []struct {
		name string
		book fakeBook
		in   strategy.Intent
		want error
	}{
		{"ok", fakeBook{}, intent(5), nil},
		{"order too big", fakeBook{}, intent(cfg.MaxOrderUSD + 1), ErrOrderSize},
		{"intent too big", fakeBook{}, intent(9, 9, 9), ErrIntentSize},
		{"exposure", fakeBook{exposure: cfg.MaxExposureUSD - 1}, intent(5), ErrExposure},
		{"daily loss counts open exposure as lost", fakeBook{exposure: 50, realized: -cfg.MaxDailyLossUSD + 40}, intent(1), ErrDailyLoss},
		{"no orders", fakeBook{}, strategy.Intent{}, ErrInvalidLegs},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := NewManager(cfg, &c.book)
			_, err := m.Approve(c.in, now)
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
}

func TestKillPauseResume(t *testing.T) {
	m := NewManager(DefaultConfig(), &fakeBook{})
	m.Kill()
	if _, err := m.Approve(intent(1), now); !errors.Is(err, ErrKilled) {
		t.Fatal(err)
	}
	m.Resume()
	m.Pause()
	if _, err := m.Approve(intent(1), now); !errors.Is(err, ErrPaused) {
		t.Fatal(err)
	}
	m.Resume()
	if _, err := m.Approve(intent(1), now); err != nil {
		t.Fatal(err)
	}
}

func TestConsecutiveLossesCooldownThenConservative(t *testing.T) {
	cfg := DefaultConfig()
	m := NewManager(cfg, &fakeBook{})
	for range cfg.MaxConsecutiveLosses - 1 {
		m.RecordOutcome(-1, now)
	}
	m.RecordOutcome(+1, now) // a win resets the streak
	for range cfg.MaxConsecutiveLosses {
		m.RecordOutcome(-1, now)
	}
	if _, err := m.Approve(intent(4), now.Add(time.Second)); !errors.Is(err, ErrCooldown) {
		t.Fatalf("err = %v", err)
	}
	afterCooldown := now.Add(cfg.Cooldown + time.Second)
	got, err := m.Approve(intent(4), afterCooldown)
	if err != nil || got.Orders[0].SizeUSD != 4*cfg.ConservativeSizeMul {
		t.Fatalf("conservative: %+v %v", got, err)
	}
	normal, err := m.Approve(intent(4), afterCooldown.Add(cfg.ConservativeFor))
	if err != nil || normal.Orders[0].SizeUSD != 4 {
		t.Fatalf("normal: %+v %v", normal, err)
	}
}

func TestKelly(t *testing.T) {
	if f := KellyFraction(0.6, 0.5); math.Abs(f-0.2) > 1e-12 {
		t.Fatalf("f = %v", f)
	}
	if KellyFraction(0.4, 0.5) != 0 {
		t.Fatal("no edge must give zero")
	}
	k := Kelly{Bankroll: func() float64 { return 100 }, Fraction: 0.25, MinEV: 0.05, MinUSD: 1, MaxUSD: 10}
	if got := k.Size(0.8, 0.5); got != 10 { // 100 * 0.25 * 0.6 = 15, capped
		t.Fatalf("size = %v", got)
	}
	if got := k.Size(0.52, 0.5); got != 0 { // EV 4% < 5%
		t.Fatalf("size = %v", got)
	}
}

func outcomes(n, wins int, at time.Time) []Outcome {
	out := make([]Outcome, n)
	for i := range out {
		out[i] = Outcome{OpenedAt: at, Win: i < wins}
	}
	return out
}

func TestPValue(t *testing.T) {
	if p := PValue(50, 100, 0.5); p != 1 {
		t.Fatalf("p = %v", p)
	}
	if p := PValue(30, 100, 0.5); p > 0.001 {
		t.Fatalf("30/100 should be significant, p = %v", p)
	}
	if p := PValue(46, 100, 0.5); p < 0.3 {
		t.Fatalf("46/100 is noise, p = %v", p)
	}
}

func TestGate(t *testing.T) {
	cfg := DefaultGateConfig()
	recent := now.Add(-time.Hour)
	if st := EvaluateGate(cfg, outcomes(20, 2, recent), now); st.RestrictWeak {
		t.Fatal("too few trades must not restrict")
	}
	if st := EvaluateGate(cfg, outcomes(200, 92, recent), now); st.RestrictWeak {
		t.Fatalf("46%% over 200 is not significant: %+v", st)
	}
	st := EvaluateGate(cfg, outcomes(200, 70, recent), now)
	if !st.RestrictWeak || !st.RestrictAll {
		t.Fatalf("35%% over 200 must block: %+v", st)
	}
	// The same losses outside the window no longer count: no deadlock.
	if st := EvaluateGate(cfg, outcomes(200, 70, now.Add(-cfg.Window-time.Minute)), now); st.RestrictWeak || st.N != 0 {
		t.Fatalf("old trades must age out: %+v", st)
	}
}

func TestBlockedHours(t *testing.T) {
	cfg := DefaultHoursConfig()
	bad := outcomes(100, 30, time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC))
	good := outcomes(100, 55, time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC))
	got := BlockedHours(cfg, append(bad, good...))
	if !got[3] || got[15] || len(got) != 1 {
		t.Fatalf("blocked = %v", got)
	}
}
