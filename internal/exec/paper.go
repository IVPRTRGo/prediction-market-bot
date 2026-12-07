// Package exec executes intents. Only paper execution is implemented: a
// live executor would sign and post orders, which this project deliberately
// leaves out.
package exec

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/IVPRTRGo/prediction-market-bot/internal/market"
	"github.com/IVPRTRGo/prediction-market-bot/internal/strategy"
)

// Fill is an executed order.
type Fill struct {
	MarketID string      `json:"market_id"`
	Side     market.Side `json:"side"`
	Price    float64     `json:"price"`
	Shares   float64     `json:"shares"`
	CostUSD  float64     `json:"cost_usd"`
}

// Executor turns an approved intent into fills.
type Executor interface {
	Execute(ctx context.Context, in strategy.Intent, markets map[string]market.Market) ([]Fill, error)
}

// ErrRejected means the intent could not be filled as a whole.
var ErrRejected = errors.New("execution rejected")

// Paper simulates fills against the current book.
type Paper struct {
	SlippageBps       float64 // price impact added to every fill
	MaxLiquidityShare float64 // an order may take at most this share of liquidity
}

// NewPaper returns a paper executor with modest slippage.
func NewPaper() *Paper { return &Paper{SlippageBps: 50, MaxLiquidityShare: 0.05} }

// Execute fills all legs or none. Legs are checked against the live book
// first, so a multi-leg arbitrage never ends up half-built.
func (p *Paper) Execute(ctx context.Context, in strategy.Intent, markets map[string]market.Market) ([]Fill, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fills := make([]Fill, 0, len(in.Orders))
	for _, o := range in.Orders {
		m, ok := markets[o.MarketID]
		if !ok {
			return nil, fmt.Errorf("%w: market %s not in book", ErrRejected, o.MarketID)
		}
		if p.MaxLiquidityShare > 0 && o.SizeUSD > m.LiquidityUSD*p.MaxLiquidityShare {
			return nil, fmt.Errorf("%w: $%.2f too large for liquidity $%.0f", ErrRejected, o.SizeUSD, m.LiquidityUSD)
		}
		// Fill at the current ask, not the intent's price: the book may have
		// moved between decision and execution.
		price := math.Min(m.Ask(o.Side)*(1+p.SlippageBps/10_000), 0.999)
		shares := o.SizeUSD / price
		fills = append(fills, Fill{MarketID: o.MarketID, Side: o.Side, Price: price, Shares: shares, CostUSD: o.SizeUSD})
	}
	return fills, nil
}
