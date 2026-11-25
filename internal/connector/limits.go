package connector

import (
	"time"

	"github.com/duchoang/wolong/internal/contract"
)

// bucket is a token bucket: Burst tokens, refilled at RPM per minute. It is
// owned by one worker goroutine and is not safe for concurrent use.
type bucket struct {
	cfg    contract.RateLimitConfig
	tokens float64
	last   time.Time
}

func newBucket(cfg contract.RateLimitConfig, now time.Time) *bucket {
	return &bucket{cfg: cfg, tokens: float64(cfg.Burst), last: now}
}

// configure applies new settings, keeping the tokens already earned.
func (b *bucket) configure(cfg contract.RateLimitConfig) {
	if cfg == b.cfg {
		return
	}
	b.cfg = cfg
	if b.tokens > float64(cfg.Burst) {
		b.tokens = float64(cfg.Burst)
	}
}

func (b *bucket) refill(now time.Time) {
	if d := now.Sub(b.last); d > 0 {
		b.tokens += d.Minutes() * float64(b.cfg.RPM)
		if b.tokens > float64(b.cfg.Burst) {
			b.tokens = float64(b.cfg.Burst)
		}
		b.last = now
	}
}

// take spends one token when one is available.
func (b *bucket) take(now time.Time) bool {
	b.refill(now)
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// available reports whether a token could be taken right now (without taking it).
func (b *bucket) available(now time.Time) bool {
	b.refill(now)
	return b.tokens >= 1
}

// breaker is a per-connection circuit breaker: closed -> open after
// ConsecutiveFailures failures in a row, open -> half_open once CooldownSec has
// passed, half_open -> closed on a success or back to open on a failure. It is
// owned by one worker goroutine.
type breaker struct {
	cfg      contract.CircuitBreakerConfig
	state    contract.CircuitState
	failures int
	openedAt time.Time
	lastErr  string
}

func newBreaker(cfg contract.CircuitBreakerConfig) *breaker {
	return &breaker{cfg: cfg, state: contract.CircuitClosed}
}

// restore seeds the breaker from the state Core persisted for the connection.
// changedAtMs is when that state last changed (unix ms, Core's clock); an open
// circuit's cooldown runs from then. An unknown state is treated as closed.
func (b *breaker) restore(h contract.ConnectionHealth, changedAtMs int64) {
	if !h.CircuitState.Valid() {
		return
	}
	b.state, b.failures, b.lastErr = h.CircuitState, h.ConsecutiveFailures, h.LastError
	if h.CircuitState == contract.CircuitOpen {
		b.openedAt = time.UnixMilli(changedAtMs)
	}
}

// allow reports whether an attempt may start now, moving open -> half_open when
// the cooldown has elapsed. A half_open breaker admits one probe at a time; the
// worker is sequential, so every call between outcomes is that one probe.
func (b *breaker) allow(now time.Time) bool {
	if b.state == contract.CircuitOpen && now.Sub(b.openedAt) >= time.Duration(b.cfg.CooldownSec)*time.Second {
		b.state = contract.CircuitHalfOpen
	}
	return b.state != contract.CircuitOpen
}

func (b *breaker) success() {
	b.state, b.failures, b.lastErr = contract.CircuitClosed, 0, ""
}

func (b *breaker) failure(now time.Time, msg string) {
	b.failures++
	b.lastErr = msg
	if b.state == contract.CircuitHalfOpen || b.failures >= b.cfg.ConsecutiveFailures {
		b.state, b.openedAt = contract.CircuitOpen, now
	}
}

func (b *breaker) health() contract.ConnectionHealth {
	return contract.ConnectionHealth{CircuitState: b.state, ConsecutiveFailures: b.failures, LastError: b.lastErr}
}
