package polymarket

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/IVPRTRGo/prediction-market-bot/internal/market"
)

const events = `[
 {"id":"1","negRisk":true,"markets":[
   {"id":"11","slug":"a","question":"A?","endDate":"2026-12-31T00:00:00Z","bestBid":0.40,"bestAsk":0.42,"liquidityNum":1000,"closed":false},
   {"id":"12","slug":"b","question":"B?","endDate":"2026-12-31T00:00:00Z","bestBid":0.55,"bestAsk":0.57,"liquidityNum":1000,"closed":false},
   {"id":"13","slug":"c","question":"C?","endDate":"2026-12-31T00:00:00Z","bestBid":0,"bestAsk":0,"liquidityNum":0,"closed":true}]},
 {"id":"2","negRisk":false,"markets":[
   {"id":"21","slug":"d","question":"D?","endDate":"not a date","bestBid":0.5,"bestAsk":0.51,"liquidityNum":10,"closed":false},
   {"id":"22","slug":"e","question":"E?","endDate":"2027-01-31T00:00:00Z","bestBid":0.5,"bestAsk":0.51,"liquidityNum":10,"closed":false}]}
]`

func server(t *testing.T) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/events":
			if r.URL.Query().Get("closed") != "false" {
				t.Errorf("query = %v", r.URL.Query())
			}
			io.WriteString(w, events)
		case "/markets/11":
			io.WriteString(w, `{"id":"11","closed":true,"outcomePrices":"[\"1\", \"0\"]"}`)
		case "/markets/12":
			io.WriteString(w, `{"id":"12","closed":false,"outcomePrices":"[\"0.5\", \"0.5\"]"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c := New()
	c.BaseURL = srv.URL
	return c
}

func TestMarkets(t *testing.T) {
	ms, err := server(t).Markets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 3 {
		t.Fatalf("markets = %+v", ms)
	}
	for _, m := range ms[:2] {
		if m.BracketID != "event-1" || m.BracketSize != 2 {
			t.Fatalf("neg-risk grouping: %+v", m)
		}
	}
	if ms[2].BracketID != "" {
		t.Fatal("non-negRisk event must not form a bracket")
	}
}

func TestResolution(t *testing.T) {
	c := server(t)
	res, err := c.Resolution(context.Background(), "11")
	if err != nil || !res.Resolved || res.Winner != market.Yes {
		t.Fatalf("res = %+v, %v", res, err)
	}
	res, err = c.Resolution(context.Background(), "12")
	if err != nil || res.Resolved {
		t.Fatalf("open market resolved: %+v, %v", res, err)
	}
	if _, err := c.Resolution(context.Background(), "99"); err == nil {
		t.Fatal("expected error for 404")
	}
}
