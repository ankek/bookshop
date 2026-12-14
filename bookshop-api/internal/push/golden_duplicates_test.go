package push_test

// T011 (red until T012): push frames of the duplicates feature (wire.md
// "Push"). No new topic: the existing book-* and library-health frames gain
// Book.hiddenCopyCount and LibraryHealth.duplicates.
//
// FINDING for the analyze report: the production renderer
// (handler.Book.RenderBooks) marshals a real dto.Book, so book-* frames do
// carry Book and will gain hiddenCopyCount. But the EXISTING push golden test
// (golden_test.go, TestGoldenEnvelopes) renders books through stubRender, a
// hand-built map that never changes when dto.Book does: book-add.json and
// book-update.json will NOT gain the key on -update. The assertion that those
// goldens gain hiddenCopyCount therefore cannot hold; this file instead drives
// the frames through a renderer that marshals a real dto.Book and pins NEW
// goldens (book-add-hidden-copy-count, book-update-hidden-copy-count,
// library-health-duplicates). The existing library-health.json is built from a
// real dto.LibraryHealth and does gain `duplicates` (asserted below).
//
// Generate with: go test ./internal/push/ -run TestGoldenDuplicates -update

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/push"
	"github.com/bookshop-app/bookshop/internal/watcher"
)

// dtoRender renders each book as a real dto.Book, exactly the type
// handler.Book.RenderBooks marshals.
type dtoRender struct{}

func (dtoRender) RenderBooks(_ context.Context, _ *domain.User, books []*domain.Book) ([]json.RawMessage, error) {
	out := make([]json.RawMessage, len(books))
	for i, b := range books {
		raw, err := json.Marshal(dto.Book{ID: b.ID, LibraryID: b.LibraryID, Files: []dto.BookFile{}})
		if err != nil {
			return nil, err
		}
		out[i] = raw
	}
	return out, nil
}

func requireFrameGolden(t *testing.T, name string, raw []byte) {
	t.Helper()
	path := filepath.Join("testdata", "golden", name+".json")
	if !*updateGolden {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("golden %q not found (%s); generate with: go test ./internal/push/ -run TestGoldenDuplicates -update", name, path)
			return
		}
	}
	assertGoldenFrame(t, name, raw)
}

func pushGoldenHasKey(t *testing.T, name, key string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "golden", name+".json"))
	if err != nil {
		t.Errorf("golden %q not readable: %v", name, err)
		return
	}
	if !strings.Contains(string(raw), `"`+key+`":`) {
		t.Errorf("golden %s.json lacks key %q (regenerate with -update after T012)", name, key)
	}
}

func TestGoldenDuplicatesFrames(t *testing.T) {
	hub, url := startHub(t, 5*time.Second)
	ws := dial(t, url)
	sendJSON(t, ws, map[string]string{"type": "auth", "token": tokenFor(idAdmin, time.Hour)})
	read := func() []byte {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, raw, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("reading frame: %v", err)
		}
		return raw
	}
	if raw := read(); !strings.Contains(string(raw), push.TopicControlAuthed) {
		t.Fatalf("first frame = %s, want control authenticated", raw)
	}

	ev := &push.BookEvents{Hub: hub, Books: stubBooks{}, Render: dtoRender{}}
	frameBook := func(raw []byte) map[string]any {
		t.Helper()
		var env struct {
			Topic   string `json:"topic"`
			Payload struct {
				Books []map[string]any `json:"books"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(raw, &env); err != nil || len(env.Payload.Books) != 1 {
			t.Fatalf("frame %s (err %v) carries no single book", raw, err)
		}
		return env.Payload.Books[0]
	}

	ev.BooksAdded(context.Background(), 1, 7)
	add := read()
	if b := frameBook(add); b["hiddenCopyCount"] == nil {
		t.Errorf("book-add book lacks hiddenCopyCount: %v", b)
	}
	requireFrameGolden(t, "book-add-hidden-copy-count", add)

	ev.BooksUpdated(context.Background(), 1, 7)
	upd := read()
	if b := frameBook(upd); b["hiddenCopyCount"] == nil {
		t.Errorf("book-update book lacks hiddenCopyCount: %v", b)
	}
	requireFrameGolden(t, "book-update-hidden-copy-count", upd)

	lhe := &push.LibraryHealthEvents{Hub: hub, Build: func(context.Context, int64) (any, error) {
		return dto.LibraryHealth{
			LibraryID: 1, Reachable: true, Paths: []dto.PathHealth{{Path: "fiction", Exists: true, Readable: true, Writable: true}},
			BookCount: 4, FileCount: 4, FilesByFormat: map[string]int64{"EPUB": 4},
			Watch: dto.WatchHealth{Enabled: false, Mode: "AUTO", Mechanism: "OFF"},
		}, nil
	}}
	lhe.Sink()(1, watcher.LibraryHealth{})
	hl := read()
	var env struct {
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(hl, &env); err != nil {
		t.Fatal(err)
	}
	dup, ok := env.Payload["duplicates"].(map[string]any)
	if !ok {
		t.Errorf("library-health frame lacks duplicates block: %s", hl)
	} else {
		for _, k := range []string{"candidateGroups", "candidateBooks", "hiddenBooks"} {
			if _, ok := dup[k]; !ok {
				t.Errorf("duplicates lacks %q: %v", k, dup)
			}
		}
	}
	requireFrameGolden(t, "library-health-duplicates", hl)

	// Existing push goldens built from real DTOs gain the key (ADD-clean).
	pushGoldenHasKey(t, "library-health", "duplicates")
	pushGoldenHasKey(t, "library-health-archives", "duplicates")
}
