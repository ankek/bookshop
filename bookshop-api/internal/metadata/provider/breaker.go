package provider

import (
	"sync"
	"time"
)

// Breaker defaults (DEC-070, FR-023).
const (
	BreakerThreshold = 5
	BreakerCooldown  = 10 * time.Minute
)

// BreakerState is the circuit state.
type BreakerState int

const (
	// Closed: calls flow; consecutive failures are counted.
	Closed BreakerState = iota
	// Open: calls are refused until the cool-down ends.
	Open
	// HalfOpen: the cool-down ended; one probe call decides the next state.
	HalfOpen
)

func (s BreakerState) String() string {
	switch s {
	case Open:
		return "OPEN"
	case HalfOpen:
		return "HALF_OPEN"
	default:
		return "CLOSED"
	}
}

// Breaker is a consecutive-failure circuit breaker. It opens for Cooldown
// after Threshold consecutive failures or any rate-limit answer, then
// half-opens: exactly one probe is let through, and its outcome closes the
// circuit or opens it for another cool-down. It is safe for concurrent use and
// takes the current time from its callers so tests drive it with a fake clock.
type Breaker struct {
	threshold int
	cooldown  time.Duration

	mu        sync.Mutex
	failures  int       // consecutive failures while closed
	openUntil time.Time // zero when closed
	probing   bool      // a half-open probe is in flight
}

// NewBreaker returns a closed breaker; zero arguments select the defaults.
func NewBreaker(threshold int, cooldown time.Duration) *Breaker {
	if threshold <= 0 {
		threshold = BreakerThreshold
	}
	if cooldown <= 0 {
		cooldown = BreakerCooldown
	}
	return &Breaker{threshold: threshold, cooldown: cooldown}
}

// state is called with mu held.
func (b *Breaker) state(now time.Time) BreakerState {
	switch {
	case b.openUntil.IsZero():
		return Closed
	case now.Before(b.openUntil):
		return Open
	default:
		return HalfOpen
	}
}

// State reports the state at now.
func (b *Breaker) State(now time.Time) BreakerState {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state(now)
}

// HalfOpenAt is the time the breaker half-opens, or the zero time when it is
// closed. A bulk run whose providers are all open waits for the earliest of
// these (A41).
func (b *Breaker) HalfOpenAt() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.openUntil
}

// Admits reports, without claiming anything, whether Allow would let a call
// through at now. Guarded uses it to fail fast before queueing on the limiter.
func (b *Breaker) Admits(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state(now) {
	case Closed:
		return true
	case HalfOpen:
		return !b.probing
	default:
		return false
	}
}

// Allow reports whether a call may proceed at now, and whether it is the
// half-open probe. When ok is true the caller must report the outcome with
// exactly one of Success, Failure or Release, passing probe back.
func (b *Breaker) Allow(now time.Time) (probe, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state(now) {
	case Closed:
		return false, true
	case HalfOpen:
		if b.probing {
			return false, false
		}
		b.probing = true
		return true, true
	default:
		return false, false
	}
}

// Success records a successful call: the circuit closes.
func (b *Breaker) Success() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failures = 0
	b.openUntil = time.Time{}
	b.probing = false
}

// Failure records a failed call and reports whether it opened the circuit. A
// rate-limit answer opens it at once; a failed half-open probe re-opens it.
func (b *Breaker) Failure(now time.Time, probe, rateLimited bool) (opened bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if probe {
		b.probing = false
	} else if !b.openUntil.IsZero() {
		// A call admitted before the circuit opened finished late; the
		// circuit is already open, keep its schedule.
		return false
	}
	b.failures++
	if rateLimited || probe || b.failures >= b.threshold {
		b.openUntil = now.Add(b.cooldown)
		b.failures = 0
		return true
	}
	return false
}

// Release ends an admitted call without a verdict (the caller cancelled). A
// half-open probe slot is freed so the next call can probe.
func (b *Breaker) Release(probe bool) {
	if !probe {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.probing = false
}
