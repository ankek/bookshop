package enrich_test

// T043: bulk edit (FR-030..FR-032, SC-004, SC-009; A29, A31, A33): validate
// first, resolve every id through the caller's visible books, one transaction,
// MANUAL provenance plus auto-lock, set-based add/remove, batched push.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

var bulkAdmin = &domain.User{ID: 1, Admin: true}

// addBooks inserts n books into the fixture's library (or lib) and returns
// their ids. Each has title "Bulk NNN", publisher "Pub", author "Ann".
func (f *fixture) addBooks(t *testing.T, lib int64, n int) []int64 {
	t.Helper()
	ctx := context.Background()
	pub := "Pub"
	ids := make([]int64, 0, n)
	for i := range n {
		id, err := f.store.InsertBook(ctx, postgres.NewBook{
			LibraryID: lib,
			Metadata:  domain.BookMetadata{Title: fmt.Sprintf("Bulk %03d", i), Publisher: &pub},
			Authors:   []string{"Ann"},
			Files: []postgres.NewFile{{SubPath: fmt.Sprintf("bulk/%d-%d.epub", lib, i), FileName: "b.epub",
				FileType: domain.FileTypeEPUB, SizeBytes: 1, ModifiedAt: time.Unix(1_700_000_000, 0).UTC()}},
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func (f *fixture) stateOf(t *testing.T, id int64) metadata.State {
	t.Helper()
	var st metadata.State
	err := postgres.NewDB(f.pool).WithTx(context.Background(), func(tx postgres.Tx) error {
		var err error
		st, err = f.store.ReadMetadataState(context.Background(), tx.Tx, id)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (f *fixture) bulk(in enrich.BulkEditInput) (enrich.BulkEditResult, error) {
	if in.User == nil {
		in.User = bulkAdmin
	}
	return f.svc.BulkEdit(context.Background(), in)
}

func lists(g metadata.Group, items ...string) map[metadata.Group][]string {
	return map[metadata.Group][]string{g: items}
}

func TestBulkEditSetIsManualAndAutoLocks(t *testing.T) {
	f := newFixture(t)
	ids := append([]int64{f.bookID}, f.addBooks(t, f.libID, 2)...)

	res, err := f.bulk(enrich.BulkEditInput{BookIDs: ids, Set: enrich.EditInput{Publisher: some("Bulk House")}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != 3 || res.Requested != 3 || !slices.Equal(res.Fields, []metadata.Group{metadata.GroupPublisher}) {
		t.Errorf("result = %+v", res)
	}
	for _, id := range ids {
		st := f.stateOf(t, id)
		if st.Current[metadata.GroupPublisher].Str != "Bulk House" ||
			st.Sources[metadata.GroupPublisher] != metadata.Manual || !st.Locked[metadata.GroupPublisher] {
			t.Errorf("book %d: publisher %v src %v locked %v", id, st.Current[metadata.GroupPublisher],
				st.Sources[metadata.GroupPublisher], st.Locked[metadata.GroupPublisher])
		}
		if st.Locked[metadata.GroupTitle] {
			t.Errorf("book %d: an untouched group was locked", id)
		}
	}
}

func TestBulkEditAddRemoveAreSetBasedAndCaseInsensitive(t *testing.T) { // A33
	f := newFixture(t)
	ids := []int64{f.bookID} // authors [Ann], categories [Cat]

	// add of a present value (different case, padded) is a no-op; a new one lands once.
	res, err := f.bulk(enrich.BulkEditInput{BookIDs: ids, Add: lists(metadata.GroupAuthors, "  ann ", "Bob", "BOB")})
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != 1 {
		t.Errorf("updated = %d, want 1", res.Updated)
	}
	st := f.stateOf(t, f.bookID)
	if !slices.Equal(st.Current[metadata.GroupAuthors].List, []string{"Ann", "Bob"}) ||
		st.Sources[metadata.GroupAuthors] != metadata.Manual || !st.Locked[metadata.GroupAuthors] {
		t.Errorf("authors = %v src %v locked %v", st.Current[metadata.GroupAuthors].List, st.Sources[metadata.GroupAuthors], st.Locked[metadata.GroupAuthors])
	}

	// remove of an absent value is a no-op; a present one (any case) goes.
	res, err = f.bulk(enrich.BulkEditInput{BookIDs: ids, Remove: lists(metadata.GroupCategories, "nope")})
	if err != nil || res.Updated != 0 {
		t.Fatalf("remove of an absent value: %+v %v, want a no-op", res, err)
	}
	if _, err = f.bulk(enrich.BulkEditInput{BookIDs: ids, Remove: lists(metadata.GroupAuthors, " BOB")}); err != nil {
		t.Fatal(err)
	}
	if got := f.stateOf(t, f.bookID).Current[metadata.GroupAuthors].List; !slices.Equal(got, []string{"Ann"}) {
		t.Errorf("authors after remove = %v", got)
	}

	// tags are new values on a book that has none.
	if _, err = f.bulk(enrich.BulkEditInput{BookIDs: ids, Add: lists(metadata.GroupTags, "Keep", "keep")}); err != nil {
		t.Fatal(err)
	}
	if got := f.stateOf(t, f.bookID).Current[metadata.GroupTags].List; !slices.Equal(got, []string{"Keep"}) {
		t.Errorf("tags = %v, want one Keep", got)
	}

	// removing the last value clears the group.
	if _, err = f.bulk(enrich.BulkEditInput{BookIDs: ids, Remove: lists(metadata.GroupTags, "KEEP")}); err != nil {
		t.Fatal(err)
	}
	if st := f.stateOf(t, f.bookID); len(st.Current[metadata.GroupTags].List) != 0 {
		t.Errorf("tags after removing the last = %v", st.Current[metadata.GroupTags].List)
	}
}

func TestBulkEditIsIdempotentAndQuietWhenNothingChanges(t *testing.T) {
	f := newFixture(t)
	ids := append([]int64{f.bookID}, f.addBooks(t, f.libID, 2)...)
	in := enrich.BulkEditInput{
		BookIDs: ids,
		Set:     enrich.EditInput{Publisher: some("Same House")},
		Add:     lists(metadata.GroupTags, "x"),
		Locks:   map[metadata.Group]bool{metadata.GroupTitle: true},
	}
	if _, err := f.bulk(in); err != nil {
		t.Fatal(err)
	}
	pushed := f.events.count()
	if pushed != 1 {
		t.Fatalf("first run announced %d times, want 1 batched call", pushed)
	}
	var before []string
	for _, id := range ids {
		before = append(before, fmt.Sprint(f.stateOf(t, id)))
	}

	res, err := f.bulk(in)
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != 0 || len(res.Fields) != 0 || len(res.Locks) != 0 {
		t.Errorf("repeat result = %+v, want no change", res)
	}
	if f.events.count() != pushed {
		t.Errorf("a no-op repeat announced")
	}
	for i, id := range ids {
		if got := fmt.Sprint(f.stateOf(t, id)); got != before[i] {
			t.Errorf("book %d changed on repeat:\n%s\n%s", id, before[i], got)
		}
	}
}

func TestBulkEditLocksStandAloneAndExplicitWins(t *testing.T) {
	f := newFixture(t)
	ids := append([]int64{f.bookID}, f.addBooks(t, f.libID, 1)...)

	// Lock-only: no value, no provenance change, still announced and counted.
	res, err := f.bulk(enrich.BulkEditInput{BookIDs: ids, Locks: map[metadata.Group]bool{metadata.GroupTags: true, metadata.GroupCover: true}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != 2 || len(res.Fields) != 0 || !slices.Equal(res.Locks, []metadata.Group{metadata.GroupTags, metadata.GroupCover}) {
		t.Errorf("lock-only result = %+v", res)
	}
	st := f.stateOf(t, f.bookID)
	if !st.Locked[metadata.GroupTags] || !st.Locked[metadata.GroupCover] || st.Locked[metadata.GroupPublisher] {
		t.Errorf("locks = %v", st.Locked)
	}
	if f.events.count() != 1 {
		t.Errorf("a lock-only change did not announce once: %v", f.events.calls)
	}

	// Explicit unlock wins over the auto-lock of the same request.
	if _, err = f.bulk(enrich.BulkEditInput{BookIDs: ids, Set: enrich.EditInput{Publisher: some("P2")},
		Locks: map[metadata.Group]bool{metadata.GroupPublisher: false}}); err != nil {
		t.Fatal(err)
	}
	st = f.stateOf(t, f.bookID)
	if st.Current[metadata.GroupPublisher].Str != "P2" || st.Locked[metadata.GroupPublisher] || st.Sources[metadata.GroupPublisher] != metadata.Manual {
		t.Errorf("explicit unlock: %v locked %v src %v", st.Current[metadata.GroupPublisher], st.Locked[metadata.GroupPublisher], st.Sources[metadata.GroupPublisher])
	}

	// A locked field may still be bulk-edited and stays locked (A31).
	if _, err = f.bulk(enrich.BulkEditInput{BookIDs: ids, Locks: map[metadata.Group]bool{metadata.GroupPublisher: true}}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.bulk(enrich.BulkEditInput{BookIDs: ids, Set: enrich.EditInput{Publisher: some("P3")}}); err != nil {
		t.Fatal(err)
	}
	st = f.stateOf(t, f.bookID)
	if st.Current[metadata.GroupPublisher].Str != "P3" || !st.Locked[metadata.GroupPublisher] {
		t.Errorf("locked field after bulk edit: %v locked %v", st.Current[metadata.GroupPublisher], st.Locked[metadata.GroupPublisher])
	}
}

func TestBulkEditAllOrNothingOnInvisibleOrUnknownID(t *testing.T) { // A29
	f := newFixture(t)
	own := append([]int64{f.bookID}, f.addBooks(t, f.libID, 2)...)
	lib2, err := postgres.NewLibraryStore(f.pool).Create(context.Background(), postgres.CreateLibraryParams{
		Name: "other", Paths: []string{"/other"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	other := f.addBooks(t, lib2, 1)[0]
	user := &domain.User{ID: 2, LibraryIDs: []int64{f.libID}}

	snapshot := func() string {
		var s strings.Builder
		for _, id := range append(slices.Clone(own), other) {
			s.WriteString(fmt.Sprint(f.stateOf(t, id)))
		}
		return s.String()
	}
	before := snapshot()

	for name, ids := range map[string][]int64{
		"invisible": append(slices.Clone(own), other),
		"unknown":   append(slices.Clone(own), 999_999_999),
	} {
		_, err := f.bulk(enrich.BulkEditInput{User: user, BookIDs: ids,
			Set: enrich.EditInput{Publisher: some("Nope")}, Locks: map[metadata.Group]bool{metadata.GroupTags: true}})
		if !errors.Is(err, enrich.ErrBookNotFound) {
			t.Errorf("%s: err = %v, want ErrBookNotFound", name, err)
		}
		if snapshot() != before {
			t.Errorf("%s: a rejected bulk edit changed data", name)
		}
	}
	if f.events.count() != 0 {
		t.Errorf("a rejected bulk edit announced")
	}

	// A soft-deleted book is invisible to everyone, admin included.
	if _, err := f.pool.Exec(context.Background(), `UPDATE books SET deleted = true WHERE id = $1`, own[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.bulk(enrich.BulkEditInput{BookIDs: own, Set: enrich.EditInput{Publisher: some("Nope")}}); !errors.Is(err, enrich.ErrBookNotFound) {
		t.Errorf("deleted book: err = %v, want ErrBookNotFound", err)
	}
	if _, err := f.pool.Exec(context.Background(), `UPDATE books SET deleted = false WHERE id = $1`, own[1]); err != nil {
		t.Fatal(err)
	}

	// The same request over visible ids only applies; the push is one call.
	res, err := f.bulk(enrich.BulkEditInput{User: user, BookIDs: own, Set: enrich.EditInput{Publisher: some("Yes")}})
	if err != nil || res.Updated != 3 {
		t.Fatalf("visible ids: %+v %v", res, err)
	}
	if st := f.stateOf(t, other); st.Current[metadata.GroupPublisher].Str == "Yes" {
		t.Errorf("bulk edit reached a book of another library")
	}
}

func TestBulkEditRollsBackWhenALaterBookFails(t *testing.T) {
	f := newFixture(t)
	ids := append([]int64{f.bookID}, f.addBooks(t, f.libID, 2)...)
	boom := errors.New("boom")
	f.svc.Store = &failingNth{BookStore: f.store, failAt: 3, err: boom}

	_, err := f.bulk(enrich.BulkEditInput{BookIDs: ids, Set: enrich.EditInput{Publisher: some("Half")},
		Locks: map[metadata.Group]bool{metadata.GroupTags: true}})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	for _, id := range ids {
		st := f.stateOf(t, id)
		if st.Current[metadata.GroupPublisher].Str != "Pub" || st.Locked[metadata.GroupPublisher] || st.Locked[metadata.GroupTags] {
			t.Errorf("book %d kept a partial write after rollback", id)
		}
	}
	if f.events.count() != 0 {
		t.Errorf("a rolled-back bulk edit announced")
	}
}

// failingNth fails its n-th ApplyMetadataPatch.
type failingNth struct {
	*postgres.BookStore
	failAt, calls int
	err           error
}

func (s *failingNth) ApplyMetadataPatch(ctx context.Context, tx pgx.Tx, id int64, p metadata.Patch, o postgres.PatchOptions) error {
	s.calls++
	if s.calls == s.failAt {
		return s.err
	}
	return s.BookStore.ApplyMetadataPatch(ctx, tx, id, p, o)
}

func TestBulkEditValidatesTheWholeRequestFirst(t *testing.T) {
	f := newFixture(t)
	ids := []int64{f.bookID}
	cases := map[string]enrich.BulkEditInput{
		"no ids":              {Set: enrich.EditInput{Publisher: some("x")}},
		"non-positive id":     {BookIDs: []int64{0}, Set: enrich.EditInput{Publisher: some("x")}},
		"empty request":       {BookIDs: ids},
		"bad set value":       {BookIDs: ids, Set: enrich.EditInput{PageCount: some(int32(-4))}},
		"null title":          {BookIDs: ids, Set: enrich.EditInput{Title: null[string]()}},
		"empty add entry":     {BookIDs: ids, Add: lists(metadata.GroupTags, "ok", "  ")},
		"set and add":         {BookIDs: ids, Set: enrich.EditInput{Tags: some([]string{"a"})}, Add: lists(metadata.GroupTags, "b")},
		"add and remove same": {BookIDs: ids, Add: lists(metadata.GroupTags, "A"), Remove: lists(metadata.GroupTags, " a ")},
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := f.bulk(in)
			var ve *enrich.ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("err = %v, want *ValidationError", err)
			}
			if st := f.stateOf(t, f.bookID); st.Current[metadata.GroupPublisher].Str != "Pub" {
				t.Errorf("a rejected request wrote data")
			}
		})
	}

	// A validation error beats a visibility error: nothing about ids is read.
	_, err := f.bulk(enrich.BulkEditInput{BookIDs: []int64{999_999_999}, Set: enrich.EditInput{PageCount: some(int32(-4))}})
	var ve *enrich.ValidationError
	if !errors.As(err, &ve) {
		t.Errorf("invalid value over an unknown id: err = %v, want *ValidationError", err)
	}
}

func TestBulkEditLimit(t *testing.T) { // FR-030
	f := newFixture(t)
	ids := make([]int64, enrich.MaxBulkEditBooks+1)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	_, err := f.bulk(enrich.BulkEditInput{BookIDs: ids, Set: enrich.EditInput{Publisher: some("x")}})
	if !errors.Is(err, enrich.ErrBulkLimitExceeded) {
		t.Errorf("err = %v, want ErrBulkLimitExceeded", err)
	}
}

func TestBulkEditSeriesResolvesPerBook(t *testing.T) {
	f := newFixture(t)
	ids := append([]int64{f.bookID}, f.addBooks(t, f.libID, 1)...)
	if _, err := f.bulk(enrich.BulkEditInput{BookIDs: ids, Set: enrich.EditInput{SeriesName: some("Saga")}}); err != nil {
		t.Fatal(err)
	}
	n := 7.0
	if _, err := f.bulk(enrich.BulkEditInput{BookIDs: ids[:1], Set: enrich.EditInput{SeriesNumber: some(n)}}); err != nil {
		t.Fatal(err)
	}
	a, b := f.stateOf(t, ids[0]).Current[metadata.GroupSeries], f.stateOf(t, ids[1]).Current[metadata.GroupSeries]
	if sa, _ := metadata.ParseSeries(a.Str); sa.Name != "Saga" || sa.Number == nil || *sa.Number != 7 {
		t.Errorf("book 0 series = %q", a.Str)
	}
	if sb, _ := metadata.ParseSeries(b.Str); sb.Name != "Saga" || sb.Number != nil {
		t.Errorf("book 1 series = %q", b.Str)
	}
}

func TestBulkEditPushIsBatchedPerLibraryAfterCommit(t *testing.T) {
	f := newFixture(t)
	lib2, err := postgres.NewLibraryStore(f.pool).Create(context.Background(), postgres.CreateLibraryParams{
		Name: "second", Paths: []string{"/second"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	ids := append([]int64{f.bookID}, f.addBooks(t, f.libID, 2)...)
	ids = append(ids, f.addBooks(t, lib2, 2)...)

	var seen string
	f.svc.Events = hookEvents(func(ctx context.Context, lib int64, ids ...int64) {
		if seen == "" {
			_ = f.pool.QueryRow(ctx, `SELECT publisher FROM book_metadata WHERE book_id = $1`, ids[0]).Scan(&seen)
		}
		f.events.BooksUpdated(ctx, lib, ids...)
	})
	if _, err := f.bulk(enrich.BulkEditInput{BookIDs: ids, Set: enrich.EditInput{Publisher: some("Batch")}}); err != nil {
		t.Fatal(err)
	}
	if f.events.count() != 2 {
		t.Fatalf("announcements = %v, want one call per library", f.events.calls)
	}
	for _, c := range f.events.calls {
		want := 3
		if c[0] == lib2 {
			want = 2
		}
		if len(c)-1 != want {
			t.Errorf("announcement %v: %d ids, want %d", c, len(c)-1, want)
		}
	}
	if seen != "Batch" {
		t.Errorf("announced before the commit was visible: publisher = %q", seen)
	}
}

// Coarse bound (NFR-01, SC-009): 500 books in under 5 s, under 50 ms a book,
// on the shared test database. Generous on purpose so -race stays green.
func TestBulkEditTimingBound(t *testing.T) {
	if testing.Short() {
		t.Skip("timing bound runs on the full suite only")
	}
	f := newFixture(t)
	ids := f.addBooks(t, f.libID, enrich.MaxBulkEditBooks)

	start := time.Now()
	res, err := f.bulk(enrich.BulkEditInput{
		BookIDs: ids,
		Set:     enrich.EditInput{Publisher: some("Timed House"), Language: some("en")},
		Add:     lists(metadata.GroupTags, "timed", "bulk"),
		Locks:   map[metadata.Group]bool{metadata.GroupCover: true},
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != len(ids) {
		t.Fatalf("updated = %d, want %d", res.Updated, len(ids))
	}
	if elapsed > 5*time.Second {
		t.Errorf("bulk edit of %d books took %v, want < 5s", len(ids), elapsed)
	}
	if per := elapsed / time.Duration(len(ids)); per > 50*time.Millisecond {
		t.Errorf("per-book overhead %v, want < 50ms", per)
	}
	t.Logf("bulk edit of %d books: %v (%v per book)", len(ids), elapsed, elapsed/time.Duration(len(ids)))
}
