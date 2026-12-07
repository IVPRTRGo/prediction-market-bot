// Package risk holds the pre-trade risk manager, position sizing and the
// statistics that adapt trading to recent results.
package risk

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/IVPRTRGo/prediction-market-bot/internal/strategy"
)

// Rejection reasons. Each is a sentinel so callers can count them.
var (
	ErrKilled      = errors.New("kill switch active")
	ErrPaused      = errors.New("trading paused")
	ErrDailyLoss   = errors.New("daily loss limit reached")
	ErrCooldown    = errors.New("cooling down after consecutive losses")
	ErrOrderSize   = errors.New("order size out of bounds")
	ErrIntentSize  = errors.New("intent cost above limit")
	ErrExposure    = errors.New("total exposure limit reached")
	ErrInvalidLegs = errors.New("intent has no valid orders")
)

// Book is the read side of the ledger the manager needs.
type Book interface {
	OpenExposure() float64
	RealizedSince(t time.Time) float64
}

// Config holds hard limits.
type Config struct {
	MaxOrderUSD          float64
	MaxIntentUSD         float64
	MaxExposureUSD       float64
	MaxDailyLossUSD      float64
	MaxConsecutiveLosses int
	Cooldown             time.Duration
	// After a cooldown the bot trades smaller for a while.
	ConservativeFor     time.Duration
	ConservativeSizeMul float64
}

// DefaultConfig returns conservative paper-trading limits.
func DefaultConfig() Config {
	return Config{
		MaxOrderUSD: 10, MaxIntentUSD: 25, MaxExposureUSD: 60, MaxDailyLossUSD: 80,
		MaxConsecutiveLosses: 5, Cooldown: 2 * time.Minute,
		ConservativeFor: 5 * time.Minute, ConservativeSizeMul: 0.5,
	}
}

// Manager approves or rejects intents. Safe for concurrent use.
type Manager struct {
	cfg  Config
	book Book

	mu                sync.Mutex
	killed, paused    bool
	consecutive       int
	cooldownUntil     time.Time
	conservativeUntil time.Time
}

// NewManager builds a manager over a book.
func NewManager(cfg Config, book Book) *Manager { return &Manager{cfg: cfg, book: book} }

// Approve checks an intent against every limit. In conservative mode the
// returned intent is scaled down. Checks run in order of severity.
func (m *Manager) Approve(in strategy.Intent, now time.Time) (strategy.Intent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	switch {
	case m.killed:
		return in, ErrKilled
	case m.paused:
		return in, ErrPaused
	case now.Before(m.cooldownUntil):
		return in, fmt.Errorf("%w until %s", ErrCooldown, m.cooldownUntil.Format(time.TimeOnly))
	}
	if len(in.Orders) == 0 {
		return in, ErrInvalidLegs
	}

	// Worst case: every open position goes to zero today.
	dayStart := now.UTC().Truncate(24 * time.Hour)
	effective := m.book.RealizedSince(dayStart) - m.book.OpenExposure()
	if effective <= -m.cfg.MaxDailyLossUSD {
		return in, fmt.Errorf("%w: effective P&L $%.2f", ErrDailyLoss, effective)
	}

	if now.Before(m.conservativeUntil) && m.cfg.ConservativeSizeMul > 0 {
		scaled := in
		scaled.Orders = make([]strategy.Order, len(in.Orders))
		for i, o := range in.Orders {
			o.SizeUSD *= m.cfg.ConservativeSizeMul
			scaled.Orders[i] = o
		}
		scaled.Reason += fmt.Sprintf(" [conservative x%.1f]", m.cfg.ConservativeSizeMul)
		in = scaled
	}

	for _, o := range in.Orders {
		if o.SizeUSD <= 0 || o.SizeUSD > m.cfg.MaxOrderUSD || o.Price <= 0 || o.Price >= 1 {
			return in, fmt.Errorf("%w: $%.2f at %.3f", ErrOrderSize, o.SizeUSD, o.Price)
		}
	}
	cost := in.Cost()
	if cost > m.cfg.MaxIntentUSD {
		return in, fmt.Errorf("%w: $%.2f > $%.2f", ErrIntentSize, cost, m.cfg.MaxIntentUSD)
	}
	if exp := m.book.OpenExposure(); exp+cost > m.cfg.MaxExposureUSD {
		return in, fmt.Errorf("%w: $%.2f + $%.2f > $%.2f", ErrExposure, exp, cost, m.cfg.MaxExposureUSD)
	}
	return in, nil
}

// RecordOutcome updates the consecutive-loss counter with a settled P&L.
func (m *Manager) RecordOutcome(pnl float64, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case pnl < 0:
		m.consecutive++
		if m.cfg.MaxConsecutiveLosses > 0 && m.consecutive >= m.cfg.MaxConsecutiveLosses {
			m.cooldownUntil = now.Add(m.cfg.Cooldown)
			m.conservativeUntil = m.cooldownUntil.Add(m.cfg.ConservativeFor)
			m.consecutive = 0
		}
	case pnl > 0:
		m.consecutive = 0
	}
}

// Kill stops all trading until Resume.
func (m *Manager) Kill() { m.mu.Lock(); m.killed = true; m.mu.Unlock() }

// Pause stops new entries until Resume.
func (m *Manager) Pause() { m.mu.Lock(); m.paused = true; m.mu.Unlock() }

// Resume clears kill and pause.
func (m *Manager) Resume() { m.mu.Lock(); m.killed, m.paused = false, false; m.mu.Unlock() }

// State is a read-only view for the API.
type State struct {
	Killed            bool      `json:"killed"`
	Paused            bool      `json:"paused"`
	ConsecutiveLosses int       `json:"consecutive_losses"`
	CooldownUntil     time.Time `json:"cooldown_until,omitzero"`
	ConservativeUntil time.Time `json:"conservative_until,omitzero"`
	OpenExposureUSD   float64   `json:"open_exposure_usd"`
}

// State returns the current state.
func (m *Manager) State() State {
	m.mu.Lock()
	defer m.mu.Unlock()
	return State{
		Killed: m.killed, Paused: m.paused, ConsecutiveLosses: m.consecutive,
		CooldownUntil: m.cooldownUntil, ConservativeUntil: m.conservativeUntil,
		OpenExposureUSD: m.book.OpenExposure(),
	}
}
