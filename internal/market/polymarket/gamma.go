// Package polymarket is a read-only Feed over Polymarket's public Gamma API.
// It needs no credentials and never places orders; execution in this
// project is paper-only.
package polymarket

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/IVPRTRGo/prediction-market-bot/internal/market"
)

// DefaultBaseURL is the public Gamma API.
const DefaultBaseURL = "https://gamma-api.polymarket.com"

// Client reads markets from the Gamma API.
type Client struct {
	BaseURL string
	HTTP    *http.Client
	Limit   int // events per request
}

// New returns a client with sane timeouts.
func New() *Client {
	return &Client{BaseURL: DefaultBaseURL, HTTP: &http.Client{Timeout: 20 * time.Second}, Limit: 100}
}

type gammaMarket struct {
	ID            string  `json:"id"`
	Slug          string  `json:"slug"`
	Question      string  `json:"question"`
	EndDate       string  `json:"endDate"`
	BestBid       float64 `json:"bestBid"`
	BestAsk       float64 `json:"bestAsk"`
	LiquidityNum  float64 `json:"liquidityNum"`
	Closed        bool    `json:"closed"`
	OutcomePrices string  `json:"outcomePrices"` // JSON array encoded as a string
}

type gammaEvent struct {
	ID      string        `json:"id"`
	NegRisk bool          `json:"negRisk"`
	Markets []gammaMarket `json:"markets"`
}

func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	u := c.BaseURL + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("gamma: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return fmt.Errorf("gamma: %s: status %d: %s", path, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Markets returns open markets from the most active events. Markets of a
// negRisk event share a BracketID (mutually exclusive outcomes).
func (c *Client) Markets(ctx context.Context) ([]market.Market, error) {
	q := url.Values{"closed": {"false"}, "limit": {strconv.Itoa(c.Limit)}, "order": {"volume24hr"}, "ascending": {"false"}}
	var events []gammaEvent
	if err := c.get(ctx, "/events", q, &events); err != nil {
		return nil, err
	}
	var out []market.Market
	for _, e := range events {
		open := 0
		for _, gm := range e.Markets {
			if !gm.Closed {
				open++
			}
		}
		for _, gm := range e.Markets {
			if gm.Closed || gm.BestAsk <= 0 || gm.BestAsk >= 1 {
				continue
			}
			end, err := time.Parse(time.RFC3339, gm.EndDate)
			if err != nil {
				continue
			}
			m := market.Market{
				ID: gm.ID, Slug: gm.Slug, Question: gm.Question, EndTime: end,
				BestBid: gm.BestBid, BestAsk: gm.BestAsk, LiquidityUSD: gm.LiquidityNum,
			}
			if e.NegRisk && open > 1 {
				m.BracketID, m.BracketSize = "event-"+e.ID, open
			}
			out = append(out, m)
		}
	}
	return out, nil
}

// WalletTrades is not implemented for the read-only client: tracked wallets
// are a user choice and none are configured here.
func (c *Client) WalletTrades(context.Context, time.Time) ([]market.WalletTrade, error) {
	return nil, nil
}

// Resolution reads a market's final outcome prices once it has closed.
func (c *Client) Resolution(ctx context.Context, id string) (market.Resolution, error) {
	var gm gammaMarket
	if err := c.get(ctx, "/markets/"+url.PathEscape(id), nil, &gm); err != nil {
		return market.Resolution{}, err
	}
	if !gm.Closed {
		return market.Resolution{}, nil
	}
	var prices []string
	if err := json.Unmarshal([]byte(gm.OutcomePrices), &prices); err != nil || len(prices) != 2 {
		return market.Resolution{}, fmt.Errorf("gamma: market %s: bad outcomePrices %q", id, gm.OutcomePrices)
	}
	yes, err1 := strconv.ParseFloat(prices[0], 64)
	no, err2 := strconv.ParseFloat(prices[1], 64)
	switch {
	case err1 != nil || err2 != nil:
		return market.Resolution{}, fmt.Errorf("gamma: market %s: bad outcomePrices %q", id, gm.OutcomePrices)
	case yes > 0.99:
		return market.Resolution{Resolved: true, Winner: market.Yes}, nil
	case no > 0.99:
		return market.Resolution{Resolved: true, Winner: market.No}, nil
	}
	return market.Resolution{}, nil // closed but not yet settled
}
