package scanner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
)

type recEvents struct {
	mu      sync.Mutex
	added   [][]int64
	updated [][]int64
	removed [][]int64
}

func (r *recEvents) BooksAdded(_ context.Context, _ int64, ids ...int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.added = append(r.added, ids)
}
func (r *recEvents) BooksUpdated(_ context.Context, _ int64, ids ...int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updated = append(r.updated, ids)
}
func (r *recEvents) BooksRemoved(_ context.Context, _ int64, ids ...int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removed = append(r.removed, ids)
}
func (r *recEvents) CoverUpdated(context.Context, int64, int64, time.Time) {}

func flat(ids [][]int64) []int64 {
	var out []int64
	for _, g := range ids {
		out = append(out, g...)
	}
	slices.Sort(out)
	return out
}

func TestScanEmitsAddUpdateRemoveRestore(t *testing.T) {
	s, lib, root, books := newFixture(t)
	ev := &recEvents{}
	s.Events = ev
	ctx := context.Background()

	writeEPUB(t, root, "fiction/Dune.epub", "Dune")
	writeEPUB(t, root, "fiction/Messiah.epub", "Dune Messiah")
	if _, err := s.Scan(ctx, lib, nil); err != nil {
		t.Fatal(err)
	}
	existing, _ := books.ExistingFiles(ctx, lib.ID)
	dune := existing[domain.FileKey{SubPath: "fiction/Dune.epub"}].BookID
	messiah := existing[domain.FileKey{SubPath: "fiction/Messiah.epub"}].BookID
	if got := flat(ev.added); !slices.Equal(got, flat([][]int64{{dune, messiah}})) {
		t.Fatalf("added = %v, want dune+messiah", got)
	}

	// An idempotent rescan announces nothing.
	if _, err := s.Scan(ctx, lib, nil); err != nil {
		t.Fatal(err)
	}
	if len(ev.added) != 2 || len(ev.updated) != 0 || len(ev.removed) != 0 {
		t.Fatalf("rescan emitted events: %+v", ev)
	}

	// New file next to an existing book: update.
	writeFile(t, root, "fiction/Dune.pdf", "%PDF-1.4 fake")
	if _, err := s.Scan(ctx, lib, nil); err != nil {
		t.Fatal(err)
	}
	if got := flat(ev.updated); !slices.Equal(got, []int64{dune}) {
		t.Fatalf("updated = %v, want [%d]", got, dune)
	}

	// Remove all of Messiah: books-remove; bringing it back: book-add.
	if err := os.Remove(filepath.Join(root, "fiction/Messiah.epub")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Scan(ctx, lib, nil); err != nil {
		t.Fatal(err)
	}
	if got := flat(ev.removed); !slices.Equal(got, []int64{messiah}) {
		t.Fatalf("removed = %v, want [%d]", got, messiah)
	}
	before := len(ev.added)
	writeEPUB(t, root, "fiction/Messiah.epub", "Dune Messiah")
	if _, err := s.Scan(ctx, lib, nil); err != nil {
		t.Fatal(err)
	}
	if len(ev.added) != before+1 || !slices.Equal(ev.added[before], []int64{messiah}) {
		t.Fatalf("restore should emit one book-add for %d, got %v", messiah, ev.added[before:])
	}
	if len(ev.updated) != 1 {
		t.Fatalf("restore must not also emit an update: %v", ev.updated)
	}
}
