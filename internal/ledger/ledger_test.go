package ledger

import (
	"bytes"
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/IVPRTRGo/prediction-market-bot/internal/exec"
	"github.com/IVPRTRGo/prediction-market-bot/internal/market"
	"github.com/IVPRTRGo/prediction-market-bot/internal/strategy"
)

var now = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func TestRecordAndSettle(t *testing.T) {
	l := New()
	in := strategy.Intent{Strategy: "s", Features: map[string]float64{"spread": 0.01}}
	l.Record(in, []exec.Fill{{MarketID: "a", Side: market.Yes, Shares: 10, CostUSD: 6}}, now)
	l.Record(in, []exec.Fill{{MarketID: "a", Side: market.No, Shares: 10, CostUSD: 3}}, now)

	if got := l.OpenExposure(); got != 9 {
		t.Fatalf("exposure = %v", got)
	}
	if v := l.Views()["a"]; v.YesShares != 10 || v.NoShares != 10 {
		t.Fatalf("view = %+v", v)
	}
	settled := l.Settle("a", market.No, now.Add(time.Hour))
	if len(settled) != 1 || settled[0].PnL != 1 { // 10 NO pay 10, cost 9
		t.Fatalf("settled = %+v", settled)
	}
	if l.OpenExposure() != 0 || l.RealizedSince(now) != 1 || len(l.OpenMarkets()) != 0 {
		t.Fatal("ledger not updated after settlement")
	}
	if len(l.Outcomes()) != 0 {
		t.Fatal("hedged positions must not count as directional outcomes")
	}
}

func TestOutcomesAndDataset(t *testing.T) {
	l := New()
	feat := map[string]float64{"conviction": 0.3, "hour_utc": 12}
	l.Record(strategy.Intent{Strategy: "shadow", Features: feat}, []exec.Fill{{MarketID: "a", Side: market.Yes, Shares: 2, CostUSD: 1}}, now)
	l.Record(strategy.Intent{Strategy: "shadow", Features: feat}, []exec.Fill{{MarketID: "b", Side: market.Yes, Shares: 2, CostUSD: 1}}, now)
	l.Settle("a", market.Yes, now)
	l.Settle("b", market.No, now)

	outs := l.Outcomes()
	wins := 0
	for _, o := range outs {
		if o.Win {
			wins++
		}
	}
	if len(outs) != 2 || wins != 1 {
		t.Fatalf("outcomes = %+v", outs)
	}
	var buf bytes.Buffer
	if err := l.WriteDataset(&buf); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 3 || !strings.HasSuffix(lines[0], ",win") {
		t.Fatalf("csv:\n%s", buf.String())
	}
	s := l.Stats()["shadow"]
	if s.Settled != 2 || s.Wins != 1 || math.Abs(s.PnL) > 1e-9 {
		t.Fatalf("stats = %+v", s)
	}
}

func TestPaperIsAllOrNothing(t *testing.T) {
	p := exec.NewPaper()
	ms := map[string]market.Market{
		"a": {ID: "a", BestBid: 0.4, BestAsk: 0.42, LiquidityUSD: 10000},
		"b": {ID: "b", BestBid: 0.4, BestAsk: 0.42, LiquidityUSD: 10},
	}
	in := strategy.Intent{Orders: []strategy.Order{{MarketID: "a", Side: market.No, Price: 0.6, SizeUSD: 5}, {MarketID: "b", Side: market.No, Price: 0.6, SizeUSD: 5}}}
	if fills, err := p.Execute(context.Background(), in, ms); !errors.Is(err, exec.ErrRejected) || fills != nil {
		t.Fatalf("thin leg must reject the whole intent: %v %v", fills, err)
	}
	fills, err := p.Execute(context.Background(), strategy.Intent{Orders: in.Orders[:1]}, ms)
	if err != nil {
		t.Fatal(err)
	}
	// NO ask = 1 - 0.40 = 0.60, plus 50 bps slippage.
	if math.Abs(fills[0].Price-0.603) > 1e-9 {
		t.Fatalf("fill price = %v", fills[0].Price)
	}
}
