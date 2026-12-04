// Package backoff holds the unified retry backoff knobs (agent-core layer ①, ~60 lines).
// It consolidates the scattered retry timing code: a fixed interval to start, doubling each attempt
// with a cap; Initial>=Max degenerates to a constant interval like the existing two-stage timing.
// The wait is interruptible by ctx. Zero business logic, zero platform branching, zero third-party deps.
package backoff

import (
	"context"
	"time"
)

const defaultInitial = time.Second

// Policy holds the backoff parameters: Initial is the first wait, Max the capped interval.
// With Max<=Initial the sequence is always Initial (constant interval); a zero Initial falls back to defaultInitial.
type Policy struct {
	Initial time.Duration
	Max     time.Duration
}

// Iterator is the backoff sequence generator: Next returns Initial, 2*Initial,
// 4*Initial, capped at Max, and stays at Max afterwards.
type Iterator struct {
	policy  Policy
	current time.Duration
}

// Start creates the backoff sequence generator.
func Start(p Policy) *Iterator {
	it := &Iterator{policy: p, current: p.Initial}
	if it.current <= 0 {
		it.current = defaultInitial
	}
	return it
}

// Next returns the next wait duration and advances the sequence by one step (unchanged once capped).
func (it *Iterator) Next() time.Duration {
	d := it.current
	if max := it.policy.Max; max > d {
		if next := d * 2; next > max {
			it.current = max
		} else {
			it.current = next
		}
	}
	return d
}

// Wait blocks for d or until ctx is cancelled; returning false means ctx was cancelled (not fully waited).
func Wait(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
