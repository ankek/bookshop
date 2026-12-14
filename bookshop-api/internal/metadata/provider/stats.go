package provider

import (
	"sync"
	"time"
)

// statsHours is the stats window: 24 hourly buckets (contract
// settings-providers.md, in memory, reset on restart).
const statsHours = 24

type bucket struct {
	hour     int64 // unix hour the bucket holds; stale buckets are ignored
	requests int
	failures int
}

// Stats is a fixed ring of hourly request/failure counters plus the last
// success and error. It is safe for concurrent use; times come from callers.
type Stats struct {
	mu            sync.Mutex
	ring          [statsHours]bucket
	lastSuccessAt time.Time
	lastErrorAt   time.Time
	lastError     string
}

// StatsSnapshot is a point-in-time copy of Stats.
type StatsSnapshot struct {
	Requests24h   int
	Failures24h   int
	LastSuccessAt time.Time // zero if none since start
	LastErrorAt   time.Time // zero if none since start
	LastError     string    // short failure code, never a URL or key
}

func unixHour(t time.Time) int64 { return t.Unix() / 3600 }

func (s *Stats) slot(now time.Time) *bucket {
	h := unixHour(now)
	b := &s.ring[int(((h%statsHours)+statsHours)%statsHours)]
	if b.hour != h {
		*b = bucket{hour: h}
	}
	return b
}

// Success counts one request that reached the provider and succeeded (a
// not-found answer is a success: the provider is healthy).
func (s *Stats) Success(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.slot(now).requests++
	s.lastSuccessAt = now
}

// Failure counts one failed request with its short code.
func (s *Stats) Failure(now time.Time, code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.slot(now)
	b.requests++
	b.failures++
	s.lastErrorAt = now
	s.lastError = code
}

// Snapshot sums the buckets of the 24 hours ending at now.
func (s *Stats) Snapshot(now time.Time) StatsSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := unixHour(now)
	out := StatsSnapshot{LastSuccessAt: s.lastSuccessAt, LastErrorAt: s.lastErrorAt, LastError: s.lastError}
	for _, b := range s.ring {
		if b.hour > cur-statsHours && b.hour <= cur {
			out.Requests24h += b.requests
			out.Failures24h += b.failures
		}
	}
	return out
}
