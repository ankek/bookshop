package watcher

// T021 (red): poll intake of zips (FR-034). The poll walker admits `.zip`
// (case-insensitive) only when the library has scanArchives on and ignores it
// when off. The backend is built through NewPollFactory from a domain.Library,
// so the flag has to travel library -> factory -> walker (T024).

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// zipPollRun builds a poll backend for a library with the given scanArchives
// setting and returns the changes that became stable on the second poll.
func zipPollRun(t *testing.T, e *pollEnv, scanArchives bool) []Change {
	t.Helper()
	l := domain.Library{ID: 1, ScanArchives: scanArchives}
	be, err := NewPollFactory(e.res, e.opener, func(err error) { t.Errorf("unexpected poll error: %v", err) })(l, 60*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	b, ok := be.(*PollBackend)
	if !ok {
		t.Fatalf("factory returned %T, want *PollBackend", be)
	}
	ctx := context.Background()
	roots := []string{"lib"}
	if got, err := b.pollOnce(ctx, roots); err != nil || len(got) != 0 {
		t.Fatalf("first poll = %v, %v; want primed, no changes (A21)", got, err)
	}
	got, err := b.pollOnce(ctx, roots)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestWatcherPollIntakeZip(t *testing.T) {
	t.Run("scanArchives on admits a created zip, any case", func(t *testing.T) {
		e := newPollEnv(t)
		e.write(t, "lib/box.zip", "PK-synthetic", 1000)
		e.write(t, "lib/UP.ZIP", "PK-synthetic-2", 1000)
		e.write(t, "lib/book.epub", "e", 1000)
		e.write(t, "lib/notes.txt", "ignored", 1000)
		e.write(t, "lib/.hidden.zip", "ignored", 1000) // hidden entries are skipped as before
		want := []Change{
			{Kind: ChangeCreated, Path: "lib/UP.ZIP"},
			{Kind: ChangeCreated, Path: "lib/book.epub"},
			{Kind: ChangeCreated, Path: "lib/box.zip"},
		}
		if got := zipPollRun(t, e, true); !reflect.DeepEqual(got, want) {
			t.Fatalf("scanArchives on: changes = %v, want %v", got, want)
		}
	})

	t.Run("scanArchives off ignores a zip", func(t *testing.T) {
		e := newPollEnv(t)
		e.write(t, "lib/box.zip", "PK-synthetic", 1000)
		e.write(t, "lib/UP.ZIP", "PK-synthetic-2", 1000)
		e.write(t, "lib/book.epub", "e", 1000)
		want := []Change{{Kind: ChangeCreated, Path: "lib/book.epub"}}
		if got := zipPollRun(t, e, false); !reflect.DeepEqual(got, want) {
			t.Fatalf("scanArchives off: changes = %v, want %v", got, want)
		}
	})

	t.Run("scanArchives on reports a known zip whose size or mtime changed", func(t *testing.T) {
		e := newPollEnv(t)
		e.write(t, "lib/grown.zip", "PK-synthetic-grown", 2000)
		e.write(t, "lib/touched.zip", "PK-same-size", 3000)
		e.write(t, "lib/same.zip", "PK-same", 1000)
		e.rows = []pollFakeRow{ // the snapshot carries ONE row per zip (A7, A26)
			{path: "lib/grown.zip", size: 3, modUnix: 2000},
			{path: "lib/same.zip", size: int64(len("PK-same")), modUnix: 1000},
			{path: "lib/touched.zip", size: int64(len("PK-same-size")), modUnix: 1000},
		}
		want := []Change{
			{Kind: ChangeModified, Path: "lib/grown.zip"},
			{Kind: ChangeModified, Path: "lib/touched.zip"},
		}
		if got := zipPollRun(t, e, true); !reflect.DeepEqual(got, want) {
			t.Fatalf("changes = %v, want %v (an unchanged zip reports nothing)", got, want)
		}
	})

	t.Run("scanArchives on reports a known zip that disappeared", func(t *testing.T) {
		e := newPollEnv(t)
		e.write(t, "lib/keep.zip", "PK-keep", 1000)
		e.rows = []pollFakeRow{
			{path: "lib/gone.zip", size: 9, modUnix: 1000},
			{path: "lib/keep.zip", size: int64(len("PK-keep")), modUnix: 1000},
		}
		want := []Change{{Kind: ChangeDeleted, Path: "lib/gone.zip"}}
		if got := zipPollRun(t, e, true); !reflect.DeepEqual(got, want) {
			t.Fatalf("changes = %v, want %v", got, want)
		}
	})

	t.Run("scanArchives on picks a zip up again after it was flagged missing", func(t *testing.T) {
		e := newPollEnv(t)
		e.write(t, "lib/back.zip", "PK-back", 1000)
		e.rows = []pollFakeRow{{path: "lib/back.zip", size: int64(len("PK-back")), modUnix: 1000, missing: true}}
		want := []Change{{Kind: ChangeCreated, Path: "lib/back.zip"}}
		if got := zipPollRun(t, e, true); !reflect.DeepEqual(got, want) {
			t.Fatalf("changes = %v, want %v", got, want)
		}
	})
}
