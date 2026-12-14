package push_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/push"
	"github.com/bookshop-app/bookshop/internal/watcher"
)

// -update rewrites the golden files instead of asserting against them; same
// flag as internal/api/golden_test.go. Run it deliberately and read the diff.
//
//	go test ./internal/push/ -run TestGolden -update
var updateGolden = flag.Bool("update", false, "rewrite the golden files under testdata/golden")

// stubBooks and stubRender stand in for the store and the REST book renderer:
// a book frame carries whatever the renderer produced, so the golden pins the
// envelope shape ({"books":[...]}), not the book resource (the REST goldens
// own that). The metadata block is a real dto.BookMetadata so the frame
// golden also pins the M2 keys (locks, allLocked, fieldSources,
// metadataMatchScore, externalIds) a book-add/book-update carries (FR-005).
type stubBooks struct{}

func (stubBooks) ByID(_ context.Context, _ *domain.User, id int64) (*domain.Book, error) {
	return &domain.Book{ID: id, LibraryID: 1}, nil
}

type stubRender struct{}

func (stubRender) RenderBooks(_ context.Context, _ *domain.User, books []*domain.Book) ([]json.RawMessage, error) {
	out := make([]json.RawMessage, len(books))
	for i, b := range books {
		raw, err := json.Marshal(map[string]any{
			"id": b.ID, "libraryId": b.LibraryID, "title": "Dune", "readStatus": "UNREAD",
			"metadata": stubMetadata(),
		})
		if err != nil {
			return nil, err
		}
		out[i] = raw
	}
	return out, nil
}

// stubMetadata is a book's metadata after a manual title edit and a provider
// apply: title MANUAL and locked, description from a provider, authors
// embedded, everything else empty.
func stubMetadata() dto.BookMetadata {
	manual, provider, embedded := "MANUAL", "PROVIDER:openlibrary", "EMBEDDED"
	desc := "Desert planet."
	score := 87
	return dto.BookMetadata{
		Title:       "Dune",
		Authors:     []string{"Frank Herbert"},
		Description: &desc,
		Categories:  []string{},
		Tags:        []string{},
		TitleLocked: true,
		FieldSources: dto.FieldSources{
			Title: &manual, Authors: &embedded, Description: &provider,
		},
		MetadataMatchScore: &score,
		ExternalIDs:        map[string]string{"openlibrary": "OL893415W"},
	}
}

// TestGoldenEnvelopes drives a real Hub behind a real /ws (httptest) with an
// admin connection that has subscribed to /queue/log, triggers every emitted
// topic and both control topics, records the frame bytes as received on the
// wire and compares each to testdata/golden/<name>.json.
//
// Every frame is the exact text the client reads; nothing is re-marshalled
// before comparison except pretty-printing and normalizeEnvelope.
func TestGoldenEnvelopes(t *testing.T) {
	subscribed := make(chan string, 4)
	hub := push.NewHub(push.Options{
		Verifier:    fakeVerifier{},
		Users:       newUsers(),
		OnSubscribe: func(_ *push.Conn, topic string) { subscribed <- topic },
	})
	mux := http.NewServeMux()
	mux.Handle("/ws", hub.Handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = hub.Shutdown(ctx)
		srv.Close()
	})
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"

	ws := dial(t, url)
	sendJSON(t, ws, map[string]string{"type": "auth", "token": tokenFor(idAdmin, time.Hour)})

	captured := map[string]bool{}
	next := func(name, wantTopic string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, raw, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("%s: reading frame: %v", name, err)
		}
		var env push.Envelope
		if err := json.Unmarshal(raw, &env); err != nil || env.Topic != wantTopic {
			t.Fatalf("%s: frame %s (err %v), want topic %s", name, raw, err, wantTopic)
		}
		captured[wantTopic] = true
		assertGoldenFrame(t, name, raw)
	}

	// Control: /control/authenticated, then /control/error for a bad frame.
	next("control-authenticated", push.TopicControlAuthed)
	sendJSON(t, ws, map[string]string{"type": "bogus"})
	next("control-error", push.TopicControlError)

	// /queue/log is subscribe-only.
	sendJSON(t, ws, map[string]string{"type": "subscribe", "topic": push.TopicLog})
	select {
	case <-subscribed:
	case <-time.After(2 * time.Second):
		t.Fatal("subscribe not processed")
	}
	if err := hub.Emit(push.TopicLog, func(*domain.User) (any, bool) {
		return push.LogPayload{Lines: []push.LogLine{
			{Time: "2026-01-02T03:04:05.678Z", Level: "INFO", Msg: "scan finished",
				Attrs: map[string]any{"libraryId": 1, "books": 2}},
			{Time: "2026-01-02T03:04:06.000Z", Level: "WARN", Msg: "no attrs"},
		}}, true
	}); err != nil {
		t.Fatal(err)
	}
	next("log", push.TopicLog)

	// Task progress (coalesced): a LIBRARY_SCAN task is also sent on the alias.
	task := dto.Task{
		ID: "task-1", Type: "LIBRARY_SCAN", Status: "RUNNING", LibraryID: new(int64(1)),
		Progress:  dto.TaskProgress{Processed: 3, Total: 10, CurrentFile: "Dune.epub"},
		StartedAt: dto.NewTime(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)),
	}
	if err := hub.EmitTaskProgress(task.ID, task); err != nil {
		t.Fatal(err)
	}
	next("task-progress", push.TopicTaskProgress)
	next("library-scan-progress", push.TopicLibraryScanAlias)

	// A METADATA_REFRESH task rides the same topic (T038); no scan alias.
	refresh := dto.Task{
		ID: "task-2", Type: "METADATA_REFRESH", Status: "RUNNING", LibraryID: new(int64(1)),
		Progress:  dto.TaskProgress{Processed: 1, Total: 3},
		StartedAt: dto.NewTime(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)),
	}
	if err := hub.EmitTaskProgress(refresh.ID, refresh); err != nil {
		t.Fatal(err)
	}
	next("task-progress-metadata-refresh", push.TopicTaskProgress)

	// Book events (BookEvents -> coalescer / direct).
	ev := &push.BookEvents{Hub: hub, Books: stubBooks{}, Render: stubRender{}}
	ev.BooksAdded(context.Background(), 1, 7, 8)
	next("book-add", push.TopicBookAdd)
	ev.BooksUpdated(context.Background(), 1, 7)
	next("book-update", push.TopicBookUpdate)
	ev.BooksRemoved(context.Background(), 1, 7, 8)
	next("books-remove", push.TopicBooksRemove)
	ev.CoverUpdated(context.Background(), 1, 7, time.Date(2026, 1, 2, 3, 4, 5, 678_000_000, time.UTC))
	next("book-cover-update", push.TopicBookCoverUpdate)

	// library-health goes through the real emitter (T050): the sink builds the
	// REST health resource, including the watch block, and pushes it on the
	// library-scoped path.
	lhe := &push.LibraryHealthEvents{Hub: hub, Build: func(context.Context, int64) (any, error) {
		reason := watcher.ReasonInotifyLimit
		return dto.LibraryHealth{
			LibraryID: 1, Reachable: true,
			Paths:     []dto.PathHealth{{Path: "fiction", Exists: true, Readable: true, Writable: true}},
			BookCount: 2, FileCount: 2, FilesByFormat: map[string]int64{"EPUB": 2},
			Watch: dto.WatchHealth{Enabled: true, Mode: "AUTO", Mechanism: watcher.MechanismPoll, FallbackReason: &reason},
		}, nil
	}}
	lhe.Sink()(1, watcher.LibraryHealth{})
	next("library-health", push.TopicLibraryHealth)

	// session-revoked comes last: it closes the socket.
	if err := hub.Revoke(idAdmin, push.ReasonPasswordReset); err != nil {
		t.Fatal(err)
	}
	next("session-revoked", push.TopicSessionRevoked)

	// Every non-reserved registry topic plus both control topics is covered.
	var want []string
	for _, name := range push.DefaultRegistry.Names() {
		if !push.DefaultRegistry.IsReserved(name) {
			want = append(want, name)
		}
	}
	want = append(want, push.TopicControlAuthed, push.TopicControlError)
	sort.Strings(want)
	var got []string
	for topic := range captured {
		got = append(got, topic)
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("captured topics = %v, want %v", got, want)
	}
}

// TestGoldenRegistry pins the 13 registered names and the reserved set, and
// proves no reserved topic can be emitted by any hub entry point.
func TestGoldenRegistry(t *testing.T) {
	reg := push.DefaultRegistry
	assertGoldenJSON(t, "registry", map[string]any{
		"names":    reg.Names(),
		"reserved": reg.Reserved(),
	})

	if !reflect.DeepEqual(push.ReservedTopics, reg.Reserved()) {
		t.Fatalf("ReservedTopics = %v, registry Reserved() = %v", push.ReservedTopics, reg.Reserved())
	}
	wantReservedSorted := append([]string(nil), wantReserved...)
	sort.Strings(wantReservedSorted)
	if !reflect.DeepEqual(reg.Reserved(), wantReservedSorted) {
		t.Fatalf("Reserved() = %v, want %v", reg.Reserved(), wantReservedSorted)
	}
	if len(reg.Names()) != 13 {
		t.Fatalf("registry has %d names, want 13", len(reg.Names()))
	}

	e := newHubEnv(t, nil)
	_, sock := e.attach(t, idAdmin)
	for _, topic := range reg.Reserved() {
		if !reg.IsReserved(topic) {
			t.Errorf("IsReserved(%s) = false", topic)
		}
		if err := reg.CheckEmit(topic); !errors.Is(err, push.ErrReservedTopic) {
			t.Errorf("CheckEmit(%s) = %v, want ErrReservedTopic", topic, err)
		}
		if err := e.hub.EmitLibrary(topic, 1, map[string]any{}); !errors.Is(err, push.ErrReservedTopic) {
			t.Errorf("EmitLibrary(%s) = %v", topic, err)
		}
		if err := e.hub.Emit(topic, func(*domain.User) (any, bool) { return map[string]any{}, true }); !errors.Is(err, push.ErrReservedTopic) {
			t.Errorf("Emit(%s) = %v", topic, err)
		}
		if err := e.hub.EmitCoalesced(topic, func(*domain.User, *push.Coalescer) bool { return true }); err == nil {
			t.Errorf("EmitCoalesced(%s) accepted", topic)
		}
	}
	expectNoFrame(t, sock)
}

// TestGoldenPayloadTagGuards applies the same guards as
// internal/api/dto/tags_test.go (explicit camelCase json tag on every exported
// field; no reflexive omitempty) to the push payload types. The dto registry
// (allWireTypes) is unexported to package dto and cannot list push types, so
// the guard is mirrored here against pushWireTypes.
func TestGoldenPayloadTagGuards(t *testing.T) {
	for _, v := range pushWireTypes {
		typ := reflect.TypeOf(v)
		t.Run(typ.Name(), func(t *testing.T) { guardStruct(t, typ, typ.Name()) })
	}
}

// pushWireTypes must list every struct in package push that crosses the wire.
var pushWireTypes = []any{
	push.Envelope{}, push.ClientFrame{},
	push.AuthenticatedPayload{}, push.ControlErrorPayload{},
	push.SessionRevokedPayload{},
	push.BooksPayload{}, push.BooksRemovePayload{}, push.BookCoverUpdatePayload{},
	push.LogLine{}, push.LogPayload{},
}

// omitemptyAllowed lists fields that are deliberately absent when empty.
var omitemptyAllowed = map[string]string{
	"ClientFrame.Token": "only auth frames carry a token",
	"ClientFrame.Topic": "only subscribe/unsubscribe frames carry a topic",
	"LogLine.Attrs":     "a log line without attributes omits the key (contracts/ws-push.md)",
}

func guardStruct(t *testing.T, typ reflect.Type, path string) {
	t.Helper()
	for f := range typ.Fields() {
		if !f.IsExported() {
			continue
		}
		field := path + "." + f.Name
		tag, ok := f.Tag.Lookup("json")
		if !ok {
			t.Errorf("%s has no json tag", field)
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if name == "" {
			t.Errorf("%s has an empty json name in tag %q", field, tag)
		} else if name != "-" && strings.ToUpper(name[:1]) == name[:1] {
			t.Errorf("%s serializes as %q; the wire is camelCase", field, name)
		}
		if strings.Contains(opts, "omitempty") {
			if _, ok := omitemptyAllowed[typ.Name()+"."+f.Name]; !ok {
				t.Errorf("%s uses omitempty without an allowlist entry", field)
			}
		}
		ft := f.Type
		for ft.Kind() == reflect.Pointer || ft.Kind() == reflect.Slice || ft.Kind() == reflect.Array {
			ft = ft.Elem()
		}
		if ft.Kind() == reflect.Struct && ft.PkgPath() == typ.PkgPath() {
			guardStruct(t, ft, field)
		}
	}
}

//go:fix inline
func ptr[T any](v T) *T { return new(v) }

// assertGoldenFrame compares one wire frame against testdata/golden/<name>.json.
func assertGoldenFrame(t *testing.T, name string, raw []byte) {
	t.Helper()
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("%s: frame is not a JSON object: %v\n%s", name, err, raw)
	}
	assertGoldenJSON(t, name, normalizeEnvelope(t, parsed))
}

// normalizeEnvelope replaces the only run-dependent value on the wire.
// /control/authenticated reports the seconds left on the token; it is ceil of
// (ttl - a few ms), so for a one-hour token it must be 3600 (or, on a very
// slow runner, a little less) and is pinned to 3600 after that bound check.
// All other timestamps/ids in these frames are inputs of this test, hence
// already deterministic.
func normalizeEnvelope(t *testing.T, env map[string]any) map[string]any {
	t.Helper()
	if env["topic"] == push.TopicControlAuthed {
		p, _ := env["payload"].(map[string]any)
		secs, ok := p["expiresIn"].(float64)
		if !ok || secs < 3590 || secs > 3600 {
			t.Fatalf("expiresIn = %v, want 3590..3600", p["expiresIn"])
		}
		p["expiresIn"] = float64(3600)
	}
	return env
}

func assertGoldenJSON(t *testing.T, name string, v any) {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	got := buf.Bytes()
	path := filepath.Join("testdata", "golden", name+".json")
	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden file: %v\nRegenerate with: go test ./internal/push/ -run TestGolden -update", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("wire shape changed for %s.\n--- want ---\n%s\n--- got ---\n%s\n"+
			"If intended, regenerate with -update and review the diff.", name, want, got)
	}
}
