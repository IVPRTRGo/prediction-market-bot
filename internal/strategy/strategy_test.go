package strategy

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/IVPRTRGo/prediction-market-bot/internal/market"
)

var now = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func mkt(id string, bid, ask float64, hours float64) market.Market {
	return market.Market{ID: id, BestBid: bid, BestAsk: ask, EndTime: now.Add(time.Duration(hours * float64(time.Hour))), LiquidityUSD: 5000, LastTradeAt: now.Add(-time.Minute)}
}

func TestFilter(t *testing.T) {
	f := DefaultFilter()
	cases := []struct {
		name string
		m    market.Market
		ok   bool
		want string
	}{
		{"fast with conviction", mkt("a", 0.74, 0.76, 2), true, ""},
		{"standard", mkt("a", 0.49, 0.50, 48), true, ""},
		{"expired", mkt("a", 0.74, 0.76, -1), false, "expired"},
		{"gray zone", mkt("a", 0.74, 0.76, 10), false, "between"},
		{"too far", mkt("a", 0.74, 0.76, 24*60), false, "too far"},
		{"wide spread", mkt("a", 0.60, 0.80, 2), false, "spread"},
		{"coin flip", mkt("a", 0.50, 0.51, 2), false, "conviction"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := f.Check(c.m, now)
			if v.OK != c.ok || !strings.Contains(v.Reason, c.want) {
				t.Fatalf("got %+v", v)
			}
		})
	}
	thin := mkt("a", 0.74, 0.76, 2)
	thin.LiquidityUSD = 10
	if f.Check(thin, now).OK {
		t.Fatal("thin market passed")
	}
	stale := mkt("a", 0.74, 0.76, 2)
	stale.LastTradeAt = now.Add(-time.Hour)
	if f.Check(stale, now).OK {
		t.Fatal("stale market passed")
	}
}

func TestDirectionalBuysFavoriteAndRespectsGate(t *testing.T) {
	d := NewDirectional(time.Second)
	snap := Snapshot{Now: now, Markets: []market.Market{mkt("yes-fav", 0.74, 0.76, 2), mkt("no-fav", 0.24, 0.26, 2)}}
	got := d.Evaluate(snap)
	if len(got) != 2 {
		t.Fatalf("intents = %d", len(got))
	}
	sides := map[string]market.Side{}
	for _, in := range got {
		sides[in.Orders[0].MarketID] = in.Orders[0].Side
	}
	if sides["yes-fav"] != market.Yes || sides["no-fav"] != market.No {
		t.Fatalf("sides = %v", sides)
	}

	snap.Trades = []market.WalletTrade{{MarketID: "yes-fav", Side: market.Yes, SizeUSD: 1000}}
	snap.RestrictWeak = true
	got = d.Evaluate(snap)
	if len(got) != 1 || got[0].Orders[0].SizeUSD != d.ConfirmedUSD {
		t.Fatalf("restricted: %+v", got)
	}
	snap.RestrictAll = true
	if len(d.Evaluate(snap)) != 0 {
		t.Fatal("RestrictAll must block everything")
	}
	snap.RestrictAll, snap.RestrictWeak = false, false
	snap.BlockedHours = map[int]bool{12: true}
	if len(d.Evaluate(snap)) != 0 {
		t.Fatal("blocked hour must block entries")
	}
}

type fixedP float64

func (p fixedP) Estimate(market.Market, market.Side) (float64, bool) { return float64(p), true }

type halfKelly struct{}

func (halfKelly) Size(p, price float64) float64 { return math.Round((p-price)/(1-price)*100) / 10 }

func TestDirectionalUsesEstimatorAndSizer(t *testing.T) {
	d := NewDirectional(time.Second)
	d.Estimator, d.Sizer = fixedP(0.9), halfKelly{}
	got := d.Evaluate(Snapshot{Now: now, Markets: []market.Market{mkt("a", 0.74, 0.76, 2)}})
	if len(got) != 1 || got[0].Orders[0].SizeUSD != 5.8 {
		t.Fatalf("got %+v", got)
	}
}

func bracket(id string, asks []float64, bids []float64) []market.Market {
	var out []market.Market
	for i := range asks {
		m := mkt(id+"-"+string(rune('a'+i)), bids[i], asks[i], 2)
		m.BracketID, m.BracketSize = id, len(asks)
		out = append(out, m)
	}
	return out
}

func TestBracketArbFindsOverpricedYes(t *testing.T) {
	a := NewBracketArb(time.Second)
	// YES bids sum to 1.12: every NO is cheap. Set of NO costs 3 - 1.12 = 1.88, pays 2.
	ms := bracket("b1", []float64{0.42, 0.37, 0.37}, []float64{0.40, 0.36, 0.36})
	ops := a.Scan(ms)
	if len(ops) != 1 || ops[0].Side != market.No || math.Abs(ops[0].SetCost-1.88) > 1e-9 {
		t.Fatalf("ops = %+v", ops)
	}
	in := a.Evaluate(Snapshot{Now: now, Markets: ms})
	if len(in) != 1 || len(in[0].Orders) != 3 {
		t.Fatalf("intents = %+v", in)
	}
	shares := in[0].Orders[0].Shares()
	for _, o := range in[0].Orders {
		if math.Abs(o.Shares()-shares) > 1e-9 {
			t.Fatal("every leg must buy the same number of shares")
		}
	}
	if math.Abs(in[0].Cost()-a.BudgetUSD) > 1e-9 {
		t.Fatalf("cost = %v", in[0].Cost())
	}
}

func TestBracketArbFindsUnderpricedYes(t *testing.T) {
	a := NewBracketArb(time.Second)
	ms := bracket("b2", []float64{0.30, 0.30, 0.30}, []float64{0.29, 0.29, 0.29})
	ops := a.Scan(ms)
	if len(ops) != 1 || ops[0].Side != market.Yes {
		t.Fatalf("ops = %+v", ops)
	}
}

func TestBracketArbIgnoresFairOrIncomplete(t *testing.T) {
	a := NewBracketArb(time.Second)
	fair := bracket("b3", []float64{0.34, 0.34, 0.34}, []float64{0.33, 0.33, 0.33})
	if len(a.Scan(fair)) != 0 {
		t.Fatal("fair bracket flagged")
	}
	partial := bracket("b4", []float64{0.42, 0.37, 0.37}, []float64{0.40, 0.36, 0.36})[:2]
	if len(a.Scan(partial)) != 0 {
		t.Fatal("incomplete bracket flagged: the guarantee needs every leg")
	}
}

func TestWhaleFollow(t *testing.T) {
	w := NewWhaleFollow(time.Second)
	ms := []market.Market{mkt("a", 0.50, 0.52, 2), mkt("b", 0.94, 0.96, 2)}
	trades := []market.WalletTrade{
		{MarketID: "a", Side: market.Yes, SizeUSD: 2000, At: now},
		{MarketID: "a", Side: market.Yes, SizeUSD: 3000, At: now},                 // same market: once
		{MarketID: "b", Side: market.Yes, SizeUSD: 2000, At: now},                 // too expensive
		{MarketID: "a", Side: market.No, SizeUSD: 100, At: now},                   // too small
		{MarketID: "a", Side: market.Yes, SizeUSD: 5000, At: now.Add(-time.Hour)}, // stale
	}
	got := w.Evaluate(Snapshot{Now: now, Markets: ms, Trades: trades})
	if len(got) != 1 || got[0].Orders[0].SizeUSD != 5 {
		t.Fatalf("got %+v", got)
	}
}

func TestInsiderCluster(t *testing.T) {
	c := NewInsiderCluster(time.Second)
	ms := []market.Market{mkt("a", 0.50, 0.52, 2), mkt("b", 0.50, 0.52, 2)}
	first := c.Evaluate(Snapshot{Now: now, Markets: ms, Trades: []market.WalletTrade{
		{Wallet: "w1", MarketID: "a", Side: market.Yes, At: now},
	}})
	if len(first) != 0 {
		t.Fatal("one wallet is not a cluster")
	}
	got := c.Evaluate(Snapshot{Now: now.Add(time.Minute), Markets: ms, Trades: []market.WalletTrade{
		{Wallet: "w2", MarketID: "a", Side: market.Yes, At: now.Add(time.Minute)},
		{Wallet: "w3", MarketID: "a", Side: market.Yes, At: now.Add(time.Minute)},
		// b: smart money disagrees
		{Wallet: "w1", MarketID: "b", Side: market.Yes, At: now}, {Wallet: "w2", MarketID: "b", Side: market.Yes, At: now},
		{Wallet: "w3", MarketID: "b", Side: market.No, At: now}, {Wallet: "w4", MarketID: "b", Side: market.No, At: now},
	}})
	if len(got) != 1 || got[0].Orders[0].MarketID != "a" || got[0].Orders[0].SizeUSD != 6 {
		t.Fatalf("got %+v", got)
	}
	// Trades older than the window are forgotten.
	later := c.Evaluate(Snapshot{Now: now.Add(3 * time.Hour), Markets: ms})
	if len(later) != 0 {
		t.Fatalf("expired cluster still active: %+v", later)
	}
}

func TestPairLock(t *testing.T) {
	p := NewPairLock(time.Second)
	m := mkt("a", 0.64, 0.66, 0.5) // NO costs 0.36: cheap side
	open := p.Evaluate(Snapshot{Now: now, Markets: []market.Market{m}})
	if len(open) != 1 || open[0].Orders[0].Side != market.No {
		t.Fatalf("open = %+v", open)
	}
	// Holding 2/0.36 = 5.56 NO for $2. YES now costs 0.30: buying 5.56 YES
	// costs $1.67, total $3.67 < $5.56 guaranteed payout.
	m2 := mkt("a", 0.28, 0.30, 0.4)
	pos := PositionView{Strategy: p.Name(), NoShares: 2 / 0.36, Cost: 2}
	lock := p.Evaluate(Snapshot{Now: now, Markets: []market.Market{m2}, Positions: map[string]PositionView{"a": pos}})
	if len(lock) != 1 || lock[0].Orders[0].Side != market.Yes || !lock[0].AddToPosition {
		t.Fatalf("lock = %+v", lock)
	}
	// If YES is expensive, locking would lose money: do nothing.
	m3 := mkt("a", 0.70, 0.72, 0.4)
	if got := p.Evaluate(Snapshot{Now: now, Markets: []market.Market{m3}, Positions: map[string]PositionView{"a": pos}}); len(got) != 0 {
		t.Fatalf("unprofitable lock: %+v", got)
	}
	if LockedProfit(10, 8, 7) != 1 {
		t.Fatal("LockedProfit")
	}
}
