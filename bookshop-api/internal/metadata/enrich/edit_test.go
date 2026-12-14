package enrich_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

type fakeEvents struct {
	mu    sync.Mutex
	calls [][]int64 // libraryID, ids...
}

func (f *fakeEvents) BooksUpdated(_ context.Context, libraryID int64, ids ...int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]int64{libraryID}, ids...))
}

func (f *fakeEvents) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type fixture struct {
	pool   *pgxpool.Pool
	svc    *enrich.Service
	store  *postgres.BookStore
	events *fakeEvents
	libID  int64
	bookID int64
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	pool := postgres.TestPool(t)
	ctx := context.Background()
	libID, err := postgres.NewLibraryStore(pool).Create(ctx, postgres.CreateLibraryParams{
		Name: "lib", Paths: []string{"/books"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	store := postgres.NewBookStore(pool)
	sub := "Sub"
	pub := "Pub"
	id, err := store.InsertBook(ctx, postgres.NewBook{
		LibraryID:  libID,
		Metadata:   domain.BookMetadata{Title: "Title", Subtitle: &sub, Publisher: &pub},
		Authors:    []string{"Ann"},
		Categories: []string{"Cat"},
		Files: []postgres.NewFile{{SubPath: "a/b.epub", FileName: "b.epub", FileType: domain.FileTypeEPUB,
			SizeBytes: 1, ModifiedAt: time.Unix(1_700_000_000, 0).UTC()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := &fakeEvents{}
	return &fixture{
		pool: pool, store: store, events: ev, libID: libID, bookID: id,
		svc: &enrich.Service{DB: postgres.NewDB(pool), Store: store, Events: ev},
	}
}

func (f *fixture) state(t *testing.T) metadata.State {
	t.Helper()
	var st metadata.State
	err := postgres.NewDB(f.pool).WithTx(context.Background(), func(tx postgres.Tx) error {
		var err error
		st, err = f.store.ReadMetadataState(context.Background(), tx.Tx, f.bookID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (f *fixture) edit(in enrich.EditInput) (enrich.EditResult, error) {
	in.BookID, in.LibraryID = f.bookID, f.libID
	return f.svc.Edit(context.Background(), in)
}

func some[T any](v T) enrich.Opt[T] { return enrich.Opt[T]{Set: true, Value: v} }
func null[T any]() enrich.Opt[T]    { return enrich.Opt[T]{Set: true, Null: true} }

func TestEditManualAutoLocksChangedGroupsOnly(t *testing.T) {
	f := newFixture(t)

	res, err := f.edit(enrich.EditInput{
		Publisher: some("New Pub"),
		Subtitle:  some("Sub"), // equal to the stored value but still EMBEDDED: becomes MANUAL (A19)
		Language:  null[string](),
	})
	if err != nil {
		t.Fatal(err)
	}
	st := f.state(t)
	if got := st.Current[metadata.GroupPublisher].Str; got != "New Pub" {
		t.Errorf("publisher = %q", got)
	}
	if !st.Locked[metadata.GroupPublisher] || st.Sources[metadata.GroupPublisher] != metadata.Manual {
		t.Errorf("publisher lock/source = %v/%v", st.Locked[metadata.GroupPublisher], st.Sources[metadata.GroupPublisher])
	}
	if st.Locked[metadata.GroupTitle] || st.Locked[metadata.GroupAuthors] {
		t.Errorf("an untouched group was locked: %v", st.Locked)
	}
	if st.Locked[metadata.GroupLanguage] {
		t.Errorf("clearing an already-empty group locked it")
	}
	if len(res.Fields) == 0 || res.Fields[0] == "" {
		t.Errorf("fields = %v", res.Fields)
	}
}

func TestEditPushIsAfterCommitAndOnlyWhenChanged(t *testing.T) {
	f := newFixture(t)

	// A rejected request announces nothing and writes nothing.
	_, err := f.edit(enrich.EditInput{Publisher: some("Nope"), PageCount: some(int32(-1))})
	var ve *enrich.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("err = %v, want ValidationError", err)
	}
	if f.events.count() != 0 {
		t.Errorf("a rejected edit announced")
	}
	if got := f.state(t).Current[metadata.GroupPublisher].Str; got != "Pub" {
		t.Errorf("publisher = %q after a rejected edit", got)
	}

	// No-op request: no announcement.
	if res, err := f.edit(enrich.EditInput{}); err != nil || res.Changed() {
		t.Fatalf("empty edit: %+v %v", res, err)
	}
	if f.events.count() != 0 {
		t.Errorf("an empty edit announced")
	}

	// A change announces once, with the book's library, after the commit: the
	// hook sees the committed row from another connection.
	var seen string
	f.svc.Events = hookEvents(func(ctx context.Context, lib int64, ids ...int64) {
		_ = f.pool.QueryRow(ctx, `SELECT publisher FROM book_metadata WHERE book_id = $1`, ids[0]).Scan(&seen)
		f.events.BooksUpdated(ctx, lib, ids...)
	})
	if _, err := f.edit(enrich.EditInput{Publisher: some("Committed")}); err != nil {
		t.Fatal(err)
	}
	if f.events.count() != 1 || f.events.calls[0][0] != f.libID || f.events.calls[0][1] != f.bookID {
		t.Errorf("announcements = %v", f.events.calls)
	}
	if seen != "Committed" {
		t.Errorf("announcement ran before the commit was visible: publisher = %q", seen)
	}

	// A lock-only change is a change.
	if _, err := f.edit(enrich.EditInput{Locks: map[metadata.Group]bool{metadata.GroupCover: true}}); err != nil {
		t.Fatal(err)
	}
	if f.events.count() != 2 {
		t.Errorf("a lock-only change did not announce: %v", f.events.calls)
	}
}

type hookEvents func(ctx context.Context, libraryID int64, ids ...int64)

func (h hookEvents) BooksUpdated(ctx context.Context, libraryID int64, ids ...int64) {
	h(ctx, libraryID, ids...)
}

func TestEditRollsBackWhenTheStoreFails(t *testing.T) {
	f := newFixture(t)
	boom := errors.New("boom")
	f.svc.Store = failingStore{Store: f.store, locksErr: boom}

	// A value change plus a lock-only change: the lock write fails after the
	// patch was applied, so the whole transaction must roll back.
	_, err := f.edit(enrich.EditInput{
		Publisher: some("Half Done"),
		Locks:     map[metadata.Group]bool{metadata.GroupTags: true},
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	st := f.state(t)
	if st.Current[metadata.GroupPublisher].Str != "Pub" || st.Locked[metadata.GroupPublisher] || st.Locked[metadata.GroupTags] {
		t.Errorf("partial write survived a rollback: %v %v", st.Current[metadata.GroupPublisher], st.Locked)
	}
	if f.events.count() != 0 {
		t.Errorf("a rolled-back edit announced")
	}
}

type failingStore struct {
	enrich.Store
	locksErr error
}

func (s failingStore) SetMetadataLocks(context.Context, pgx.Tx, int64, map[metadata.Group]bool) error {
	return s.locksErr
}

func TestEditLocksExplicitWinsAndLockOnly(t *testing.T) {
	f := newFixture(t)

	// Explicit false beats the auto-lock.
	if _, err := f.edit(enrich.EditInput{
		Publisher: some("Unlocked Edit"),
		Locks:     map[metadata.Group]bool{metadata.GroupPublisher: false},
	}); err != nil {
		t.Fatal(err)
	}
	st := f.state(t)
	if st.Locked[metadata.GroupPublisher] || st.Sources[metadata.GroupPublisher] != metadata.Manual {
		t.Errorf("explicit unlock: locked=%v source=%v", st.Locked[metadata.GroupPublisher], st.Sources[metadata.GroupPublisher])
	}

	// Lock-only: values and provenance untouched, only the flags move.
	res, err := f.edit(enrich.EditInput{Locks: map[metadata.Group]bool{
		metadata.GroupTitle: true, metadata.GroupCover: true, metadata.GroupPublisher: false,
	}})
	if err != nil {
		t.Fatal(err)
	}
	after := f.state(t)
	if !after.Locked[metadata.GroupTitle] || !after.Locked[metadata.GroupCover] {
		t.Errorf("locks = %v", after.Locked)
	}
	if after.Current[metadata.GroupTitle].Str != "Title" || after.Sources[metadata.GroupTitle].Kind != st.Sources[metadata.GroupTitle].Kind {
		t.Errorf("lock-only touched value or provenance")
	}
	if len(res.Fields) != 0 || len(res.Locks) != 2 {
		t.Errorf("result = %+v, want 0 fields and 2 lock changes (publisher was already unlocked)", res)
	}
}

func TestEditNotFound(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.Edit(context.Background(), enrich.EditInput{BookID: 987654, Publisher: some("X")})
	if !errors.Is(err, enrich.ErrBookNotFound) {
		t.Errorf("err = %v, want ErrBookNotFound", err)
	}
}

func TestEditValidationTable(t *testing.T) {
	f := newFixture(t)
	tests := []struct {
		name string
		in   enrich.EditInput
		want string
	}{
		{"title null", enrich.EditInput{Title: null[string]()}, "title: must not be null"},
		{"title blank", enrich.EditInput{Title: some("  ")}, "title: title is required"},
		{"isbn10 checksum", enrich.EditInput{ISBN10: some("0306406153")}, "isbn10: "},
		{"isbn mismatch", enrich.EditInput{ISBN10: some("0306406152"), ISBN13: some("9780140449136")}, "isbn13: does not match isbn10"},
		{"series total negative", enrich.EditInput{SeriesName: some("S"), SeriesTotal: some(int32(-1))}, "seriesTotal: must not be negative"},
		{"series number too large", enrich.EditInput{SeriesName: some("S"), SeriesNumber: some(1e9)}, "series: "},
		{"series name cleared, number kept", enrich.EditInput{SeriesName: null[string](), SeriesNumber: some(2.0)}, "seriesName: "},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := f.edit(tc.in)
			var ve *enrich.ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("err = %v, want ValidationError", err)
			}
			ok := false
			for _, d := range ve.Details {
				if len(d) >= len(tc.want) && d[:len(tc.want)] == tc.want {
					ok = true
				}
			}
			if !ok {
				t.Errorf("details %v lack %q", ve.Details, tc.want)
			}
		})
	}
}

func TestEditISBNAndSeriesFolding(t *testing.T) {
	f := newFixture(t)
	if _, err := f.edit(enrich.EditInput{ISBN10: some("0-306-40615-2"), SeriesName: some("Saga"), SeriesNumber: some(1.5)}); err != nil {
		t.Fatal(err)
	}
	st := f.state(t)
	if got := st.Current[metadata.GroupISBN].Str; got != "9780306406157" {
		t.Errorf("isbn = %q", got)
	}
	// A lone total keeps the stored name and number.
	if _, err := f.edit(enrich.EditInput{SeriesTotal: some(int32(7))}); err != nil {
		t.Fatal(err)
	}
	s, err := metadata.ParseSeries(f.state(t).Current[metadata.GroupSeries].Str)
	if err != nil || s.Name != "Saga" || s.Number == nil || *s.Number != 1.5 || s.Total == nil || *s.Total != 7 {
		t.Errorf("series = %+v %v", s, err)
	}
	// Both ISBN keys null clears the group.
	if _, err := f.edit(enrich.EditInput{ISBN10: null[string](), ISBN13: null[string]()}); err != nil {
		t.Fatal(err)
	}
	if v := f.state(t).Current[metadata.GroupISBN]; !v.IsEmpty() {
		t.Errorf("isbn not cleared: %v", v)
	}
}

// Two concurrent edits of different groups both land: the FOR UPDATE read
// serializes them, so neither overwrites the other's lock or value.
func TestEditConcurrentEditsSerialize(t *testing.T) {
	f := newFixture(t)
	var wg sync.WaitGroup
	for i, in := range []enrich.EditInput{
		{Publisher: some("Concurrent Pub")},
		{Subtitle: some("Concurrent Sub")},
		{Tags: some([]string{"c"})},
	} {
		wg.Go(func() {
			if _, err := f.edit(in); err != nil {
				t.Errorf("edit %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	st := f.state(t)
	for _, g := range []metadata.Group{metadata.GroupPublisher, metadata.GroupSubtitle, metadata.GroupTags} {
		if !st.Locked[g] || st.Sources[g] != metadata.Manual {
			t.Errorf("%s lost an update: locked=%v source=%v", g, st.Locked[g], st.Sources[g])
		}
	}
}
