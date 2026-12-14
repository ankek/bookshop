package provider

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)

func TestBreakerTransitions(t *testing.T) {
	type step struct {
		at      time.Duration // offset from t0
		op      string        // allow | ok | fail | fail429 | release
		want    BreakerState  // state after the step, at the same instant
		allowed bool          // for allow
	}
	tests := []struct {
		name  string
		steps []step
	}{
		{"four failures stay closed, fifth opens", []step{
			{0, "fail", Closed, false}, {0, "fail", Closed, false}, {0, "fail", Closed, false},
			{0, "fail", Closed, false}, {0, "fail", Open, false}, {0, "allow", Open, false},
		}},
		{"a success resets the consecutive count", []step{
			{0, "fail", Closed, false}, {0, "fail", Closed, false}, {0, "fail", Closed, false},
			{0, "fail", Closed, false}, {0, "ok", Closed, false}, {0, "fail", Closed, false},
		}},
		{"any 429 opens at once", []step{{0, "fail429", Open, false}, {time.Minute, "allow", Open, false}}},
		{"half-opens after ten minutes, probe success closes", []step{
			{0, "fail429", Open, false},
			{BreakerCooldown - time.Second, "allow", Open, false},
			{BreakerCooldown, "allow", HalfOpen, true},
			{BreakerCooldown, "ok", Closed, false},
			{BreakerCooldown, "allow", Closed, true},
		}},
		{"failed probe re-opens for another cool-down", []step{
			{0, "fail429", Open, false},
			{BreakerCooldown, "allow", HalfOpen, true},
			{BreakerCooldown, "fail", Open, false},
			{2*BreakerCooldown - time.Second, "allow", Open, false},
			{2 * BreakerCooldown, "allow", HalfOpen, true},
		}},
		{"only one probe at a time; release frees the slot", []step{
			{0, "fail429", Open, false},
			{BreakerCooldown, "allow", HalfOpen, true},
			{BreakerCooldown, "allow", HalfOpen, false},
			{BreakerCooldown, "release", HalfOpen, false},
			{BreakerCooldown, "allow", HalfOpen, true},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b := NewBreaker(0, 0)
			probe := false
			for i, s := range tc.steps {
				now := t0.Add(s.at)
				switch s.op {
				case "allow":
					admits := b.Admits(now)
					p, ok := b.Allow(now)
					if ok != s.allowed || admits != s.allowed {
						t.Fatalf("step %d: allow = %v admits = %v, want %v", i, ok, admits, s.allowed)
					}
					if ok {
						probe = p
					}
				case "ok":
					b.Success()
					probe = false
				case "fail":
					b.Failure(now, probe, false)
					probe = false
				case "fail429":
					b.Failure(now, probe, true)
					probe = false
				case "release":
					b.Release(probe)
					probe = false
				}
				if got := b.State(now); got != s.want {
					t.Fatalf("step %d (%s): state = %v, want %v", i, s.op, got, s.want)
				}
			}
		})
	}
}

func TestBreakerHalfOpenAtAndLateFailure(t *testing.T) {
	b := NewBreaker(2, time.Minute)
	if !b.HalfOpenAt().IsZero() {
		t.Fatal("closed breaker has a half-open time")
	}
	if opened := b.Failure(t0, false, false); opened {
		t.Fatal("first of two failures opened")
	}
	if opened := b.Failure(t0, false, false); !opened {
		t.Fatal("threshold failure did not open")
	}
	if got := b.HalfOpenAt(); !got.Equal(t0.Add(time.Minute)) {
		t.Fatalf("HalfOpenAt = %v", got)
	}
	// A call admitted before the circuit opened fails late: the schedule holds.
	if opened := b.Failure(t0.Add(30*time.Second), false, true); opened {
		t.Fatal("late failure re-opened")
	}
	if got := b.HalfOpenAt(); !got.Equal(t0.Add(time.Minute)) {
		t.Fatalf("late failure moved HalfOpenAt to %v", got)
	}
	b.Release(false) // no-op for a non-probe
	if b.State(t0.Add(time.Minute)) != HalfOpen {
		t.Fatal("want half-open")
	}
}

func TestBreakerStateString(t *testing.T) {
	for s, want := range map[BreakerState]string{Closed: "CLOSED", Open: "OPEN", HalfOpen: "HALF_OPEN"} {
		if s.String() != want {
			t.Errorf("%d.String() = %q, want %q", s, s.String(), want)
		}
	}
}

func TestStatsRing(t *testing.T) {
	tests := []struct {
		name               string
		events             []time.Duration // offsets; negative values are failures (abs offset)
		at                 time.Duration
		wantReq, wantFails int
	}{
		{"empty", nil, 0, 0, 0},
		{"same hour", []time.Duration{0, time.Minute, -2 * time.Minute}, 3 * time.Minute, 3, 1},
		{"23 hours ago still counts", []time.Duration{0}, 23 * time.Hour, 1, 0},
		{"24 hours ago has left the window", []time.Duration{0, -time.Hour}, 24 * time.Hour, 1, 1},
		{"ring slot reused after a day", []time.Duration{0, 0, 24 * time.Hour}, 24 * time.Hour, 1, 0},
		{"spread over the day", []time.Duration{0, time.Hour, -5 * time.Hour, 12 * time.Hour, -23 * time.Hour}, 23 * time.Hour, 5, 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var s Stats
			for _, e := range tc.events {
				if e < 0 {
					s.Failure(t0.Add(-e), CodeTimeout)
				} else {
					s.Success(t0.Add(e))
				}
			}
			got := s.Snapshot(t0.Add(tc.at))
			if got.Requests24h != tc.wantReq || got.Failures24h != tc.wantFails {
				t.Fatalf("snapshot = %d/%d, want %d/%d", got.Requests24h, got.Failures24h, tc.wantReq, tc.wantFails)
			}
		})
	}

	t.Run("last success and error", func(t *testing.T) {
		var s Stats
		s.Success(t0)
		s.Failure(t0.Add(time.Minute), CodeRateLimited)
		got := s.Snapshot(t0.Add(time.Minute))
		if !got.LastSuccessAt.Equal(t0) || !got.LastErrorAt.Equal(t0.Add(time.Minute)) || got.LastError != CodeRateLimited {
			t.Fatalf("snapshot = %+v", got)
		}
	})
}
