package main

import (
	"errors"
	"sync"
	"time"
)

var ErrCircuitOpen = errors.New("circuit breaker is open")

type CircuitBreaker struct {
	mu                 sync.Mutex
	threshold          int
	cooldown           time.Duration
	failures           int
	openUntil          time.Time
	halfOpenProbeInFly bool
	epoch              uint64
}

func NewCircuitBreaker(threshold int, cooldown time.Duration) *CircuitBreaker {
	if threshold < 1 {
		threshold = 1
	}
	return &CircuitBreaker{threshold: threshold, cooldown: cooldown}
}

func (b *CircuitBreaker) Execute(fn func() error) error {
	return b.ExecuteContext(context.Background(), fn)
}

// ExecuteContext excludes caller cancellation from downstream health accounting.
// The operation's own timeout errors still count when the caller context remains active.
func (b *CircuitBreaker) ExecuteContext(ctx context.Context, fn func() error) error {
	b.mu.Lock()
	now := time.Now()
	probe := false
	epoch := b.epoch
	if !b.openUntil.IsZero() {
		if now.Before(b.openUntil) || b.halfOpenProbeInFly {
			b.mu.Unlock()
			return ErrCircuitOpen
		}
		// Exactly one caller is allowed to probe after the cooldown. Other
		// callers remain rejected until this probe succeeds or fails.
		b.halfOpenProbeInFly = true
		probe = true
	}
	b.mu.Unlock()

	err := fn()

	b.mu.Lock()
	defer b.mu.Unlock()
	if probe {
		b.halfOpenProbeInFly = false
	} else if epoch != b.epoch {
		// Ignore completions from requests that started before the breaker
		// transitioned to Open; a late success must not close a newer Open state.
		return err
	}
	// A disconnected client says nothing about downstream health. In
	// particular, a canceled half-open probe must leave the breaker eligible
	// for another probe rather than counting as a downstream failure.
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		if err != nil {
			return err
		}
		return ctx.Err()
	}
	if err != nil {
		b.failures++
		if b.failures >= b.threshold {
			b.openUntil = time.Now().Add(b.cooldown)
			b.epoch++
		}
		return err
	}
	b.failures = 0
	if !b.openUntil.IsZero() {
		b.epoch++
	}
	b.openUntil = time.Time{}
	return nil
}
