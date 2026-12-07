// Package market defines the domain types of a binary prediction market and
// the Feed interface every data source implements.
package market

import (
	"context"
	"time"
)

// Side of a binary contract. A share of the winning side pays 1 USD.
type Side string

const (
	Yes Side = "YES"
	No  Side = "NO"
)

// Opposite returns the other side.
func (s Side) Opposite() Side {
	if s == Yes {
		return No
	}
	return Yes
}

// Market is a snapshot of one binary market. Prices are for the YES token;
// NO prices follow from the YES book (buying NO = selling YES).
type Market struct {
	ID       string    `json:"id"`
	Slug     string    `json:"slug"`
	Question string    `json:"question"`
	EndTime  time.Time `json:"end_time"`
	// BracketID groups mutually exclusive markets (exactly one resolves YES),
	// for example "who wins the election" split into one market per candidate.
	BracketID    string    `json:"bracket_id,omitempty"`
	BracketSize  int       `json:"bracket_size,omitempty"`
	BestBid      float64   `json:"best_bid"`
	BestAsk      float64   `json:"best_ask"`
	LiquidityUSD float64   `json:"liquidity_usd"`
	LastTradeAt  time.Time `json:"last_trade_at,omitempty"` // zero if unknown
	// Velocity is the number of trades in the last five minutes (0 if unknown).
	Velocity int `json:"velocity"`
}

// Ask returns the price to buy one share of side.
func (m Market) Ask(side Side) float64 {
	if side == Yes {
		return m.BestAsk
	}
	return 1 - m.BestBid
}

// Mid is the YES mid price.
func (m Market) Mid() float64 { return (m.BestBid + m.BestAsk) / 2 }

// Spread is the bid-ask spread in probability points. It is the same for
// both sides, unlike a spread relative to the YES price, which would make
// cheap YES (expensive NO) markets look illiquid.
func (m Market) Spread() float64 { return m.BestAsk - m.BestBid }

// HoursLeft until resolution.
func (m Market) HoursLeft(now time.Time) float64 { return m.EndTime.Sub(now).Hours() }

// WalletTrade is a public trade made by a tracked wallet.
type WalletTrade struct {
	Wallet   string    `json:"wallet"`
	MarketID string    `json:"market_id"`
	Side     Side      `json:"side"`
	SizeUSD  float64   `json:"size_usd"`
	Price    float64   `json:"price"`
	At       time.Time `json:"at"`
}

// Resolution of a market.
type Resolution struct {
	Resolved bool `json:"resolved"`
	Winner   Side `json:"winner,omitempty"`
}

// Feed is a source of market data.
type Feed interface {
	Markets(ctx context.Context) ([]Market, error)
	// WalletTrades returns trades by tracked wallets made after since.
	WalletTrades(ctx context.Context, since time.Time) ([]WalletTrade, error)
	Resolution(ctx context.Context, marketID string) (Resolution, error)
}
