package archive

import (
	"context"
	"fmt"
	"runtime"
	"testing"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
)

// Red in T006; green in T008.

func TestSessionBound(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("counts fds via /proc/self/fd")
	}
	body := pseudoBody(1500, 11)
	zips := map[string][]byte{}
	for i := range 7 {
		zips[fmt.Sprintf("z%d.zip", i)] = archivetest.Build(spec{Name: "b.epub", Body: body})
	}
	f := newFixture(t, nil, zips)
	ctx, release := f.o.WithSession(context.Background())
	maxOpen := 0
	for range 2 {
		for i := range 7 {
			r, rel, err := f.o.Materialize(ctx, fmt.Sprintf("z%d.zip", i), "b.epub", wantOf(body))
			if err != nil || r == nil {
				t.Fatalf("Materialize z%d = %v, %v", i, r, err)
			}
			rel()
			if n := len(fdsUnder(t, f.lib)); n > maxOpen {
				maxOpen = n
			}
		}
	}
	if maxOpen == 0 {
		t.Fatal("session holds no open zip: nothing is cached")
	}
	if maxOpen > 4 {
		t.Fatalf("session held %d open zips, want at most 4", maxOpen)
	}
	release()
	if n := len(fdsUnder(t, f.lib)); n != 0 {
		t.Fatalf("%d fds still open after release", n)
	}
}

func TestSessionReleaseIsIdempotentAndCtxWithoutSessionWorks(t *testing.T) {
	body := pseudoBody(1500, 12)
	f := newFixture(t, nil, map[string][]byte{"a.zip": archivetest.Build(spec{Name: "b.epub", Body: body})})
	ctx, release := f.o.WithSession(context.Background())
	if ctx == nil || release == nil {
		t.Fatal("WithSession returned nil")
	}
	release()
	release()
	r, rel, err := f.o.Materialize(context.Background(), "a.zip", "b.epub", wantOf(body))
	if err != nil || r == nil {
		t.Fatalf("plain ctx Materialize = %v, %v", r, err)
	}
	rel()
}
