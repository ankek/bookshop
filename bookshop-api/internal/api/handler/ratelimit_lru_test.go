package handler

import (
	"fmt"
	"testing"
	"time"
)

func TestKeyedLimiterBoundedUnderRotation(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)}
	k := newKeyedLimiter(10, 10, 100, clk.now)
	for i := range 5000 {
		k.allow(fmt.Sprintf("ip:10.0.%d.%d", i/250, i%250))
		if n := k.len(); n > 100 {
			t.Fatalf("after %d keys len = %d, want <= 100", i+1, n)
		}
	}
	if n := k.len(); n != 100 {
		t.Fatalf("len = %d, want 100", n)
	}
}

func TestKeyedLimiterEvictsLeastRecentlyUsed(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)}
	k := newKeyedLimiter(10, 2, 2, clk.now)
	k.allow("a")
	k.allow("b")
	k.allow("a") // a is now most recent; a has used 2 of 2 tokens
	k.allow("c") // evicts b
	if _, ok := k.items["b"]; ok {
		t.Fatal("b should have been evicted")
	}
	if k.allow("a") {
		t.Fatal("a kept its (empty) bucket, so a third call must be refused")
	}
}

func TestKeyedLimiterSweepDropsIdleBuckets(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)}
	k := newKeyedLimiter(10, 10, 1000, clk.now) // full refill takes 60s
	for i := range 50 {
		k.allow(fmt.Sprintf("old%d", i))
	}
	clk.advance(30 * time.Second)
	k.allow("fresh")
	clk.advance(45 * time.Second) // old* idle 75s >= 60s, fresh idle 45s
	k.allow("trigger")            // past sweepEvery, so sweeps
	if n := k.len(); n != 2 {
		t.Fatalf("len after sweep = %d, want 2 (fresh, trigger)", n)
	}
	if _, ok := k.items["fresh"]; !ok {
		t.Fatal("recently used bucket must survive the sweep")
	}
}
