package enrich_test

// T068 (remediation from T042): SC-001 and the US4 scale scenario.
//
// A 200-book fixture (fixture-backed providers, no network) is refreshed to
// completion twice with the production ProcessItem: a FILL_GAPS run and an
// OVERWRITE run with review on. Real PostgreSQL (TestPool skips without
// TEST_DATABASE_URL).
//
// Fixture (book index ranges):
//
//	A   0..99   unlocked, empty description/publisher/cover; the provider matches
//	            90 of them (every 10th title is unknown to it)
//	B 100..139  description and cover locked and empty; publisher empty
//	C 140..169  MANUAL description and publisher (unlocked), empty cover
//	D 170..199  all 13 groups locked, empty description
//
// Covers are filled with the matched candidate's provider cover (PROVIDER:<id>)
// by the auto-applying FILL_GAPS run itself; GenerateMissingCovers is off.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

const (
	scaleA = 100
	scaleB = 40
	scaleC = 30
	scaleD = 30
)

func scaleTitle(i int) string  { return fmt.Sprintf("Scale Book %03d", i) }
func scaleAuthor(i int) string { return fmt.Sprintf("Scale Author %03d", i) }

// scaleUnmatched: the fixture provider knows no record for every 10th A book.
func scaleUnmatched(i int) bool { return i < scaleA && i%10 == 9 }

// scaleGroup names the fixture group of book index i.
func scaleGroup(i int) string {
	switch {
	case i < scaleA:
		return "A"
	case i < scaleA+scaleB:
		return "B"
	case i < scaleA+scaleB+scaleC:
		return "C"
	}
	return "D"
}

// scaleCandidate is the fixture provider record for book index i; pass 1 is the
// fill-gaps run, pass 2 the overwrite run (the values differ so an overwrite has
// something to propose).
func scaleCandidate(i int, pass int32) provider.Candidate {
	c := rfCand(provider.OpenLibrary, "ext-"+strconv.Itoa(i),
		"title", scaleTitle(i), "authors", scaleAuthor(i),
		"description", fmt.Sprintf("Pass %d description of book %03d", pass, i),
		"publisher", fmt.Sprintf("Pass %d Press", pass))
	c.CoverURL = "https://covers.openlibrary.org/b/id/" + strconv.Itoa(i) + "-L.jpg"
	return c
}

// scaleIndex recovers the book index from a "Scale Book NNN" title.
func scaleIndex(title string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimPrefix(title, "Scale Book "))
	return n, err == nil && strings.HasPrefix(title, "Scale Book ")
}

type scaleBook struct {
	id    int64
	index int
}

// groupSnap is the strict snapshot of one metadata group.
type groupSnap struct {
	Value  metadata.Value
	Source metadata.Provenance
	Locked bool
}

func TestSC001FillGapsAndOverwriteReviewOver200Books(t *testing.T) {
	e := newRFEnv(t)
	ctx := context.Background()

	// A fast provider manager (newRFEnv's 10 req/s limiter would make 200 books
	// take ~40 s) over a fixture-backed provider; breaker and normalisation are
	// the production ones.
	var pass atomic.Int32
	pass.Store(1)
	fixture := &rfProvider{id: provider.OpenLibrary}
	fixture.search = func(_ context.Context, q provider.Query) ([]provider.Candidate, error) {
		i, ok := scaleIndex(q.Title)
		if !ok || scaleUnmatched(i) {
			return nil, nil
		}
		return []provider.Candidate{scaleCandidate(i, pass.Load())}, nil
	}
	fixture.fetch = func(_ context.Context, id string) (provider.Candidate, error) {
		i, err := strconv.Atoi(strings.TrimPrefix(id, "ext-"))
		if err != nil || scaleUnmatched(i) {
			return provider.Candidate{}, provider.ErrNotFound
		}
		return scaleCandidate(i, pass.Load()), nil
	}
	pngBytes := testPNG(t, 20, 30)
	fixture.cover = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(pngBytes)), nil }
	mgr := provider.NewManager(provider.ManagerOptions{
		Settings: provider.SettingsFunc(func(context.Context) (provider.Settings, error) {
			return provider.Settings{Providers: []provider.ProviderSettings{
				{ID: provider.OpenLibrary, Enabled: true, RateLimitPerSec: 1000},
			}}, nil
		}),
		Factories: map[string]provider.Factory{
			provider.OpenLibrary: func(provider.ProviderSettings, *http.Client) (provider.Provider, error) { return fixture, nil },
		},
	})
	reg, err := mgr.Registry(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e.reg, e.svc.Providers = reg, mgr

	covers, err := cover.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e.svc.Covers = covers

	// ---- seed the fixture
	manual := metadata.Manual
	var books []scaleBook
	for i := range scaleA + scaleB + scaleC + scaleD {
		id := e.book(t, rfBook{title: scaleTitle(i), authors: []string{scaleAuthor(i)}})
		books = append(books, scaleBook{id: id, index: i})
		switch scaleGroup(i) {
		case "B":
			if _, err := e.pool.Exec(ctx, `UPDATE book_metadata SET description_locked = true, cover_locked = true WHERE book_id = $1`, id); err != nil {
				t.Fatal(err)
			}
		case "C":
			patch := metadata.Patch{
				metadata.GroupDescription: {Value: metadata.StrValue(fmt.Sprintf("Hand-written blurb %03d", i)), Source: manual},
				metadata.GroupPublisher:   {Value: metadata.StrValue("Hand Press"), Source: manual},
			}
			err := postgres.NewDB(e.pool).WithTx(ctx, func(tx postgres.Tx) error {
				return e.store.ApplyMetadataPatch(ctx, tx.Tx, id, patch, postgres.PatchOptions{})
			})
			if err != nil {
				t.Fatal(err)
			}
		case "D":
			if _, err := e.pool.Exec(ctx, `UPDATE book_metadata SET
				title_locked = true, subtitle_locked = true, authors_locked = true, description_locked = true,
				publisher_locked = true, published_date_locked = true, series_locked = true, isbn_locked = true,
				page_count_locked = true, language_locked = true, categories_locked = true, tags_locked = true,
				cover_locked = true WHERE book_id = $1`, id); err != nil {
				t.Fatal(err)
			}
		}
	}

	// protected snapshots every locked group or MANUAL-sourced group of a book.
	protected := func(st metadata.State) map[metadata.Group]groupSnap {
		out := map[metadata.Group]groupSnap{}
		for _, g := range metadata.Groups() {
			if st.Locked[g] || st.Sources[g].Kind == metadata.KindManual {
				out[g] = groupSnap{Value: st.Current[g], Source: st.Sources[g], Locked: st.Locked[g]}
			}
		}
		return out
	}
	before := map[int64]map[metadata.Group]groupSnap{}
	var emptyDesc, emptyCover []scaleBook // fillable: empty and not locked
	for _, b := range books {
		st := e.state(t, b.id)
		before[b.id] = protected(st)
		if st.Current[metadata.GroupDescription].IsEmpty() && !st.Locked[metadata.GroupDescription] {
			emptyDesc = append(emptyDesc, b)
		}
		if st.Current[metadata.GroupCover].IsEmpty() && !st.Locked[metadata.GroupCover] {
			emptyCover = append(emptyCover, b)
		}
	}
	// A and (empty-description) books outside B/D; C has a MANUAL description.
	if len(emptyDesc) != scaleA || len(emptyCover) != scaleA+scaleC {
		t.Fatalf("fixture: fillable empty descriptions/covers = %d/%d, want %d/%d", len(emptyDesc), len(emptyCover), scaleA, scaleA+scaleC)
	}

	// ---- run 1: FILL_GAPS to completion
	fill := rfRun(metadata.ModeFillGaps, false, 60)
	fill.GenerateMissingCovers = false
	fillOutcomes := map[domain.RefreshOutcome]int{}
	for _, b := range books {
		fillOutcomes[e.process(t, b.id, fill).Outcome]++
	}
	assertAllTerminal(t, e, len(books))

	descFilled, coverFilled := 0, 0
	for _, b := range emptyDesc {
		if !e.state(t, b.id).Current[metadata.GroupDescription].IsEmpty() {
			descFilled++
		}
	}
	for _, b := range emptyCover {
		st := e.state(t, b.id)
		if !st.Current[metadata.GroupCover].IsEmpty() && st.Sources[metadata.GroupCover] == metadata.Provider(provider.OpenLibrary) {
			coverFilled++
		}
	}
	t.Logf("SC-001 fill-gaps outcomes: %v", fillOutcomes)
	t.Logf("SC-001 MEASURED descriptions filled %d/%d, covers filled with PROVIDER provenance %d/%d", descFilled, len(emptyDesc), coverFilled, len(emptyCover))
	if float64(descFilled) < 0.8*float64(len(emptyDesc)) {
		t.Errorf("descriptions filled = %d/%d, want >= 80%%", descFilled, len(emptyDesc))
	}
	if float64(coverFilled) < 0.8*float64(len(emptyCover)) {
		t.Errorf("covers filled = %d/%d, want >= 80%%", coverFilled, len(emptyCover))
	}

	// Locked and MANUAL fields: value, provenance and lock flag unchanged.
	changed := 0
	for _, b := range books {
		after := protected(e.state(t, b.id))
		if !reflect.DeepEqual(before[b.id], after) {
			changed++
			t.Errorf("book %d (group %s): locked/MANUAL snapshot changed\n before=%+v\n after =%+v", b.id, scaleGroup(b.index), before[b.id], after)
		}
	}
	t.Logf("SC-001 MEASURED locked/MANUAL books changed: %d", changed)
	// The locked cover of the B books was not generated into either.
	for _, b := range books {
		if g := scaleGroup(b.index); (g == "B" || g == "D") && !e.state(t, b.id).Current[metadata.GroupCover].IsEmpty() {
			t.Errorf("book %d (group %s): locked cover was filled", b.id, g)
		}
	}
	// A matched book: provider provenance, unlocked.
	for _, b := range books {
		if scaleGroup(b.index) == "A" && !scaleUnmatched(b.index) {
			st := e.state(t, b.id)
			if st.Sources[metadata.GroupDescription] != metadata.Provider(provider.OpenLibrary) || st.Locked[metadata.GroupDescription] {
				t.Errorf("book %d: description source/lock = %v/%v", b.id, st.Sources[metadata.GroupDescription], st.Locked[metadata.GroupDescription])
			}
		}
	}
	if fillOutcomes[domain.RefreshSkippedLocked] != scaleD || fillOutcomes[domain.RefreshProposed] != 0 {
		t.Errorf("fill-gaps outcomes = %v, want %d SKIPPED_LOCKED and no PROPOSED", fillOutcomes, scaleD)
	}

	// ---- run 2: OVERWRITE with review on, to completion
	pass.Store(2)
	e.newTask(t, "rf-run-overwrite")
	for _, b := range books {
		e.pend(t, b.id)
	}
	rows := map[int64]string{} // full book_metadata row, before approval
	for _, b := range books {
		rows[b.id] = metadataRow(t, e, b.id)
	}
	ow := rfRun(metadata.ModeOverwrite, true, 60) // no generated covers: nothing may be written
	owOutcomes := map[domain.RefreshOutcome]int{}
	for _, b := range books {
		res := e.process(t, b.id, ow)
		owOutcomes[res.Outcome]++
		g := scaleGroup(b.index)
		switch {
		case g == "D":
			if res.Outcome != domain.RefreshSkippedLocked {
				t.Errorf("book %d (D): outcome %s, want SKIPPED_LOCKED", b.id, res.Outcome)
			}
		case scaleUnmatched(b.index):
			if res.Outcome != domain.RefreshNoMatch {
				t.Errorf("book %d (unmatched): outcome %s, want NO_MATCH", b.id, res.Outcome)
			}
		case g == "C":
			// Everything the provider offers is MANUAL-protected.
			if res.Outcome != domain.RefreshUnchanged {
				t.Errorf("book %d (C): outcome %s, want UNCHANGED", b.id, res.Outcome)
			}
		default:
			if res.Outcome != domain.RefreshProposed || res.ProposalID == 0 {
				t.Errorf("book %d (%s): result %+v, want PROPOSED", b.id, g, res)
			}
			if g == "B" && containsGroup(res.Proposed, metadata.GroupDescription) {
				t.Errorf("book %d (B): locked description is in the proposal", b.id)
			}
		}
	}
	assertAllTerminal(t, e, len(books))
	t.Logf("SC-001 MEASURED overwrite-review outcomes: %v", owOutcomes)

	wantProposed := scaleA - scaleA/10 + scaleB
	if owOutcomes[domain.RefreshProposed] != wantProposed || owOutcomes[domain.RefreshApplied] != 0 ||
		owOutcomes[domain.RefreshSkippedLocked] != scaleD || owOutcomes[domain.RefreshNoMatch] != scaleA/10 ||
		owOutcomes[domain.RefreshUnchanged] != scaleC {
		t.Errorf("overwrite outcomes = %v, want %d PROPOSED, 0 APPLIED, %d SKIPPED_LOCKED, %d NO_MATCH, %d UNCHANGED",
			owOutcomes, wantProposed, scaleD, scaleA/10, scaleC)
	}
	if n := count(t, e.pool, `SELECT count(*) FROM metadata_proposals`); n != wantProposed {
		t.Errorf("stored proposals = %d, want %d", n, wantProposed)
	}
	// Nothing changed before approval: every book row is byte-identical.
	for _, b := range books {
		if after := metadataRow(t, e, b.id); after != rows[b.id] {
			t.Errorf("book %d (%s): book_metadata changed by a review-mode run\n before=%s\n after =%s", b.id, scaleGroup(b.index), rows[b.id], after)
		}
	}
}

func containsGroup(gs []metadata.Group, g metadata.Group) bool {
	return slices.Contains(gs, g)
}

// assertAllTerminal fails unless every ledger row of the current task is finished.
func assertAllTerminal(t *testing.T, e *rfEnv, want int) {
	t.Helper()
	if n := count(t, e.pool, `SELECT count(*) FROM metadata_refresh_items WHERE task_id = $1`, e.task); n != want {
		t.Errorf("ledger rows = %d, want %d", n, want)
	}
	if n := count(t, e.pool, `SELECT count(*) FROM metadata_refresh_items WHERE task_id = $1 AND (outcome = 'PENDING' OR finished_at IS NULL)`, e.task); n != 0 {
		t.Errorf("%d ledger rows are not terminal", n)
	}
}

// metadataRow is the whole book_metadata row as text.
func metadataRow(t *testing.T, e *rfEnv, bookID int64) string {
	t.Helper()
	var s string
	if err := e.pool.QueryRow(context.Background(), `SELECT to_jsonb(m)::text FROM book_metadata m WHERE book_id = $1`, bookID).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}
