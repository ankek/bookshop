package enrich

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A52: the decode semaphore holds two slots; a third caller waits and gives up
// with its request context instead of decoding.
func TestValidateCoverWaitsOnSemaphore(t *testing.T) {
	if cap(decodeSlots) != 2 {
		t.Fatalf("decode slots = %d, want 2", cap(decodeSlots))
	}
	decodeSlots <- struct{}{}
	decodeSlots <- struct{}{}
	defer func() { <-decodeSlots; <-decodeSlots }()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := validateCover(ctx, []byte("irrelevant"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context deadline", err)
	}
	if time.Since(start) < 40*time.Millisecond {
		t.Error("validateCover did not wait for a slot")
	}
}
