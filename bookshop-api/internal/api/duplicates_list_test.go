package api_test

// T009 (red until T010): GET /api/v1/libraries/{id}/duplicates (FR-016, FR-017,
// FR-019, FR-032, FR-033; SC-001). Every test starts its own server (one live
// test server per top-level test: a second fixture in one Test* has its River
// scan job stolen by the first). Fixtures are synthetic and inserted through
// the store, never read from example-docker/library.

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

type dupSeed struct {
	t   *testing.T
	s   *server
	lib int64
	n   int
}

func newDupSeed(t *testing.T) *dupSeed {
	t.Helper()
	s := newServer(t).asAdmin()
	return &dupSeed{t: t, s: s, lib: s.createLibrary("Dup")} // formatPriority EPUB, PDF
}

type dupBook struct {
	title   string
	authors []string
	md      func(*domain.BookMetadata)
	files   []postgres.NewFile
}

func (d *dupSeed) loose(ft domain.FileType, size int64) postgres.NewFile {
	d.n++
	name := fmt.Sprintf("loose-%03d.%s", d.n, ft)
	return postgres.NewFile{SubPath: name, FileName: name, FileType: ft, SizeBytes: size,
		ModifiedAt: time.Unix(1_700_000_000, 0).UTC()}
}

func (d *dupSeed) entry(zip string, ft domain.FileType, size int64) postgres.NewFile {
	d.n++
	entry := fmt.Sprintf("entry-%03d.%s", d.n, ft)
	return postgres.NewFile{SubPath: zip, FileName: entry, FileType: ft, SizeBytes: size,
		ModifiedAt: time.Unix(1_700_000_000, 0).UTC(), ArchiveEntry: &entry, FileHash: "crc32:00000001"}
}

func (d *dupSeed) addIn(lib int64, b dupBook) int64 {
	d.t.Helper()
	md := domain.BookMetadata{Title: b.title}
	if b.md != nil {
		b.md(&md)
	}
	files := b.files
	if files == nil {
		files = []postgres.NewFile{d.loose(domain.FileTypeEPUB, 100)}
	}
	id, err := postgres.NewBookStore(d.s.pool).InsertBook(context.Background(),
		postgres.NewBook{LibraryID: lib, Metadata: md, Authors: b.authors, Files: files})
	if err != nil {
		d.t.Fatal(err)
	}
	return id
}

func (d *dupSeed) add(b dupBook) int64 { return d.addIn(d.lib, b) }

func (d *dupSeed) exec(sql string, args ...any) {
	d.t.Helper()
	if _, err := d.s.pool.Exec(context.Background(), sql, args...); err != nil {
		d.t.Fatal(err)
	}
}

func (d *dupSeed) hide(keeper int64, copies ...int64) {
	d.t.Helper()
	d.exec(`UPDATE books SET duplicate_of = $2, duplicate_hidden_at = now() WHERE id = ANY($1)`, copies, keeper)
}

func (d *dupSeed) dismiss(a, b int64) {
	d.t.Helper()
	if a > b {
		a, b = b, a
	}
	d.exec(`INSERT INTO book_duplicate_dismissals (book_a, book_b, library_id) VALUES ($1,$2,$3)`, a, b, d.lib)
}

func (d *dupSeed) list(query string) map[string]any {
	d.t.Helper()
	path := fmt.Sprintf("/api/v1/libraries/%d/duplicates%s", d.lib, query)
	return d.s.raw(d.s.expect(d.s.do(http.MethodGet, path, nil), http.StatusOK))
}

func dupItems(t *testing.T, page map[string]any) []map[string]any {
	t.Helper()
	raw, ok := page["items"].([]any)
	if !ok {
		t.Fatalf("response has no items array: %v", page)
	}
	out := make([]map[string]any, len(raw))
	for i, g := range raw {
		out[i] = g.(map[string]any)
	}
	return out
}

func dupMembers(g map[string]any) []map[string]any {
	var out []map[string]any
	for _, m := range g["members"].([]any) {
		out = append(out, m.(map[string]any))
	}
	return out
}

func dupMemberIDs(g map[string]any) []int64 {
	var ids []int64
	for _, m := range dupMembers(g) {
		ids = append(ids, int64(m["bookId"].(float64)))
	}
	slices.Sort(ids)
	return ids
}

func dupMember(t *testing.T, g map[string]any, id int64) map[string]any {
	t.Helper()
	for _, m := range dupMembers(g) {
		if int64(m["bookId"].(float64)) == id {
			return m
		}
	}
	t.Fatalf("group has no member %d: %v", id, g)
	return nil
}

func dupReasons(m map[string]any) []string {
	var out []string
	for _, r := range m["reasons"].([]any) {
		out = append(out, r.(string))
	}
	return out
}

func requireDupKeys(t *testing.T, what string, m map[string]any, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			t.Errorf("%s lacks key %q (keys are always present, no omitempty): %v", what, k, m)
		}
	}
}

func requirePageEnvelope(t *testing.T, page map[string]any, wantPage, wantSize, wantTotal float64) {
	t.Helper()
	requireDupKeys(t, "page", page, "items", "page", "size", "total")
	if page["page"] != wantPage || page["size"] != wantSize || page["total"] != wantTotal {
		t.Errorf("page/size/total = %v/%v/%v, want %v/%v/%v",
			page["page"], page["size"], page["total"], wantPage, wantSize, wantTotal)
	}
}

func dupAuthors(a ...string) []string { return a }

func withMeta(f func(*domain.BookMetadata)) func(*domain.BookMetadata) { return f }

//go:fix inline
func strp(s string) *string { return new(s) }

// TestDuplicatesListCandidates is the US1 independent test: an ISBN pair, an
// FB2-in-zip + loose EPUB pair, two series volumes and a translation yield
// exactly two groups with reasons, confidence and suggested keepers.
func TestDuplicatesListCandidates(t *testing.T) {
	d := newDupSeed(t)

	// ISBN pair: same ISBN (one as ISBN-10), same title, different authors, so the
	// only reason is ISBN13. The larger file wins the keeper tie-break.
	isbnSmall := d.add(dupBook{title: "Gamma Title", authors: dupAuthors("Smith Anna"),
		md:    withMeta(func(m *domain.BookMetadata) { m.ISBN13 = new("9780306406157") }),
		files: []postgres.NewFile{d.loose(domain.FileTypeEPUB, 100)}})
	isbnBig := d.add(dupBook{title: "Gamma Title", authors: dupAuthors("Jones Bob"),
		md:    withMeta(func(m *domain.BookMetadata) { m.ISBN10 = new("0306406152") }),
		files: []postgres.NewFile{d.loose(domain.FileTypeEPUB, 200)}})

	// FB2 inside a zip (richer metadata) + loose EPUB: equal title and author set.
	// The library priority is EPUB, PDF, so the EPUB must be the suggested keeper
	// although the FB2 is more complete (A33: the service uses format_priority).
	fb2 := d.add(dupBook{title: "Delta Book", authors: dupAuthors("Frank Herbert"),
		md: withMeta(func(m *domain.BookMetadata) {
			m.Description, m.Publisher, m.Language = new("d"), new("p"), new("en")
		}),
		files: []postgres.NewFile{d.entry("pack.zip", domain.FileTypeFB2, 500)}})
	epub := d.add(dupBook{title: "Delta Book", authors: dupAuthors("Herbert Frank"),
		files: []postgres.NewFile{d.loose(domain.FileTypeEPUB, 100)}})

	// Series volumes sharing a title: blocked by differing series numbers.
	one, two := 1.0, 2.0
	d.add(dupBook{title: "Saga", authors: dupAuthors("Author S"),
		md: withMeta(func(m *domain.BookMetadata) { m.SeriesNumber = &one })})
	d.add(dupBook{title: "Saga", authors: dupAuthors("Author S"),
		md: withMeta(func(m *domain.BookMetadata) { m.SeriesNumber = &two })})
	// Translation: blocked by differing languages.
	d.add(dupBook{title: "Translated Title", authors: dupAuthors("Author T"),
		md: withMeta(func(m *domain.BookMetadata) { m.Language = new("en") })})
	d.add(dupBook{title: "Translated Title", authors: dupAuthors("Author T"),
		md: withMeta(func(m *domain.BookMetadata) { m.Language = new("ru") })})
	// Title alone never matches; a lone book never groups.
	d.add(dupBook{title: "Lone Wolf", authors: dupAuthors("Nobody")})
	d.add(dupBook{title: "Lone Wolf"})

	page := d.list("")
	requirePageEnvelope(t, page, 0, 25, 2)
	items := dupItems(t, page)
	if len(items) != 2 {
		t.Fatalf("got %d groups, want exactly 2: %v", len(items), items)
	}

	// Same size; ordered by suggested keeper title: "Delta Book" before "Gamma Title".
	delta, gamma := items[0], items[1]
	for _, g := range items {
		requireDupKeys(t, "group", g, "id", "confidence", "suggestedKeeperId", "keeperId",
			"keeperDeleted", "members", "hiddenCount")
		if id, _ := g["id"].(string); !regexp.MustCompile(`^[0-9a-f]{12}$`).MatchString(id) {
			t.Errorf("group id = %v, want 12 hex characters", g["id"])
		}
		if g["confidence"] != "HIGH" {
			t.Errorf("confidence = %v, want HIGH", g["confidence"])
		}
		if g["keeperId"] != nil || g["keeperDeleted"] != false || g["hiddenCount"] != float64(0) {
			t.Errorf("fresh group: keeperId %v keeperDeleted %v hiddenCount %v, want null/false/0",
				g["keeperId"], g["keeperDeleted"], g["hiddenCount"])
		}
		for _, m := range dupMembers(g) {
			requireDupKeys(t, "member", m, "bookId", "title", "authors", "seriesNumber", "language", "fileType",
				"sizeBytes", "inArchive", "archiveName", "drm", "isbn13", "reasons", "differentIsbn", "hidden",
				"readStatusCount", "coverUrl")
			if m["hidden"] != false || m["readStatusCount"] != float64(0) {
				t.Errorf("member hidden %v readStatusCount %v, want false/0", m["hidden"], m["readStatusCount"])
			}
		}
	}

	if got := dupMemberIDs(delta); !slices.Equal(got, []int64{fb2, epub}) {
		t.Fatalf("first group members = %v, want the FB2/EPUB pair %v", got, []int64{fb2, epub})
	}
	if delta["suggestedKeeperId"] != float64(epub) {
		t.Errorf("FB2/EPUB suggested keeper = %v, want the EPUB %d (library format_priority)", delta["suggestedKeeperId"], epub)
	}
	for _, id := range []int64{fb2, epub} {
		if r := dupReasons(dupMember(t, delta, id)); !slices.Equal(r, []string{"TITLE_AUTHORS"}) {
			t.Errorf("member %d reasons = %v, want [TITLE_AUTHORS]", id, r)
		}
	}
	if m := dupMember(t, delta, fb2); m["fileType"] != "FB2" || m["inArchive"] != true || m["archiveName"] == nil {
		t.Errorf("FB2 member = %v, want fileType FB2, inArchive true, an archiveName", m)
	}
	if m := dupMember(t, delta, epub); m["fileType"] != "EPUB" || m["inArchive"] != false || m["archiveName"] != nil {
		t.Errorf("EPUB member = %v, want fileType EPUB, inArchive false, archiveName null", m)
	}

	if got := dupMemberIDs(gamma); !slices.Equal(got, []int64{isbnSmall, isbnBig}) {
		t.Fatalf("second group members = %v, want the ISBN pair %v", got, []int64{isbnSmall, isbnBig})
	}
	if gamma["suggestedKeeperId"] != float64(isbnBig) {
		t.Errorf("ISBN pair suggested keeper = %v, want the larger file %d", gamma["suggestedKeeperId"], isbnBig)
	}
	for _, id := range []int64{isbnSmall, isbnBig} {
		m := dupMember(t, gamma, id)
		if r := dupReasons(m); !slices.Equal(r, []string{"ISBN13"}) {
			t.Errorf("member %d reasons = %v, want [ISBN13]", id, r)
		}
		if m["differentIsbn"] != false {
			t.Errorf("member %d differentIsbn = %v, want false (same ISBN)", id, m["differentIsbn"])
		}
	}
}

// TestDuplicatesListHiddenTab: view=hidden is one group per keeper with at least
// one non-deleted hidden copy, including a soft-deleted keeper flagged
// keeperDeleted (A16); such groups are not candidates (A4, FR-016).
func TestDuplicatesListHiddenTab(t *testing.T) {
	d := newDupSeed(t)
	a := dupAuthors("Hidden Author")
	keeper := d.add(dupBook{title: "Kept Book", authors: a})
	h1 := d.add(dupBook{title: "Kept Book", authors: a})
	h2 := d.add(dupBook{title: "Kept Book", authors: a})
	d.hide(keeper, h1, h2)

	b := dupAuthors("Other Author")
	goneKeeper := d.add(dupBook{title: "Gone Keeper", authors: b})
	orphan := d.add(dupBook{title: "Gone Keeper", authors: b})
	d.hide(goneKeeper, orphan)
	d.exec(`UPDATE books SET deleted = true, deleted_at = now() WHERE id = $1`, goneKeeper)

	// A soft-deleted copy does not make a group appear on its own.
	c := dupAuthors("Third Author")
	k3 := d.add(dupBook{title: "Third Book", authors: c})
	dead := d.add(dupBook{title: "Third Book", authors: c})
	d.hide(k3, dead)
	d.exec(`UPDATE books SET deleted = true, deleted_at = now() WHERE id = $1`, dead)

	page := d.list("?view=hidden")
	requirePageEnvelope(t, page, 0, 25, 2)
	items := dupItems(t, page)
	if len(items) != 2 {
		t.Fatalf("hidden view has %d groups, want 2 (a keeper with only a deleted copy is not listed): %v", len(items), items)
	}

	g := items[0] // three members first
	if got := dupMemberIDs(g); !slices.Equal(got, []int64{keeper, h1, h2}) {
		t.Fatalf("first hidden group members = %v, want %v", got, []int64{keeper, h1, h2})
	}
	if g["keeperId"] != float64(keeper) || g["suggestedKeeperId"] != float64(keeper) ||
		g["hiddenCount"] != float64(2) || g["keeperDeleted"] != false {
		t.Errorf("hidden group = keeperId %v suggested %v hiddenCount %v keeperDeleted %v, want %d/%d/2/false",
			g["keeperId"], g["suggestedKeeperId"], g["hiddenCount"], g["keeperDeleted"], keeper, keeper)
	}
	if dupMember(t, g, keeper)["hidden"] != false || dupMember(t, g, h1)["hidden"] != true ||
		dupMember(t, g, h2)["hidden"] != true {
		t.Errorf("hidden flags wrong in %v", g)
	}

	gone := items[1]
	if gone["keeperId"] != float64(goneKeeper) || gone["keeperDeleted"] != true || gone["hiddenCount"] != float64(1) {
		t.Errorf("soft-deleted keeper group = keeperId %v keeperDeleted %v hiddenCount %v, want %d/true/1",
			gone["keeperId"], gone["keeperDeleted"], gone["hiddenCount"], goneKeeper)
	}
	if dupMember(t, gone, orphan)["hidden"] != true {
		t.Errorf("copy under a soft-deleted keeper must be listed hidden: %v", gone)
	}

	// Groups whose every non-keeper member is hidden are not candidates (A4).
	requirePageEnvelope(t, d.list("?view=candidates"), 0, 25, 0)
}

// TestDuplicatesListDismissedTab: dismissed pairs leave the candidates and
// appear as one group per connected component in view=dismissed.
func TestDuplicatesListDismissedTab(t *testing.T) {
	d := newDupSeed(t)
	a := dupAuthors("Dismissed Author")
	x := d.add(dupBook{title: "Dismissed Book", authors: a})
	y := d.add(dupBook{title: "Dismissed Book", authors: a})
	z := d.add(dupBook{title: "Dismissed Book", authors: a})
	d.dismiss(x, y)
	d.dismiss(y, z)
	d.dismiss(x, z) // the dismiss endpoint stores every pair among the ids (FR-027); x-z would otherwise still match
	// An undismissed pair stays a candidate and is not in the dismissed view.
	b := dupAuthors("Live Author")
	d.add(dupBook{title: "Live Book", authors: b})
	d.add(dupBook{title: "Live Book", authors: b})

	page := d.list("?view=dismissed")
	requirePageEnvelope(t, page, 0, 25, 1)
	items := dupItems(t, page)
	if len(items) != 1 {
		t.Fatalf("dismissed view has %d groups, want 1 component: %v", len(items), items)
	}
	if got := dupMemberIDs(items[0]); !slices.Equal(got, []int64{x, y, z}) {
		t.Errorf("dismissed component members = %v, want %v", got, []int64{x, y, z})
	}

	cand := d.list("")
	requirePageEnvelope(t, cand, 0, 25, 1)
	for _, id := range dupMemberIDs(dupItems(t, cand)[0]) {
		if id == x || id == y || id == z {
			t.Errorf("dismissed book %d still listed as a candidate", id)
		}
	}
}

// TestDuplicatesListPaging: default size 25, maximum 100, zero-based pages (A38),
// groups ordered by size descending then keeper title (FR-032).
func TestDuplicatesListPaging(t *testing.T) {
	d := newDupSeed(t)
	// 27 pairs, titles sorted by their number, plus one triple whose title sorts last.
	var pairTitles []string
	for i := 1; i <= 27; i++ {
		title := fmt.Sprintf("Pair %02d", i)
		pairTitles = append(pairTitles, title)
		au := dupAuthors(fmt.Sprintf("Author %02d", i))
		d.add(dupBook{title: title, authors: au})
		d.add(dupBook{title: title, authors: au})
	}
	tri := dupAuthors("Triple Author")
	for range 3 {
		d.add(dupBook{title: "Zulu Triple", authors: tri})
	}

	titleOf := func(g map[string]any) string {
		keeper := int64(g["suggestedKeeperId"].(float64))
		return dupMember(t, g, keeper)["title"].(string)
	}

	p1 := d.list("")
	requirePageEnvelope(t, p1, 0, 25, 28)
	items := dupItems(t, p1)
	if len(items) != 25 {
		t.Fatalf("default page has %d groups, want 25", len(items))
	}
	if titleOf(items[0]) != "Zulu Triple" || len(dupMembers(items[0])) != 3 {
		t.Errorf("first group = %q with %d members, want the triple first (size beats title)",
			titleOf(items[0]), len(dupMembers(items[0])))
	}
	for i := 1; i < 25; i++ {
		if got := titleOf(items[i]); got != pairTitles[i-1] {
			t.Errorf("group %d title = %q, want %q (size desc, then title)", i, got, pairTitles[i-1])
		}
	}

	p2 := d.list("?page=1")
	requirePageEnvelope(t, p2, 1, 25, 28)
	items2 := dupItems(t, p2)
	if len(items2) != 3 {
		t.Fatalf("page 2 has %d groups, want 3", len(items2))
	}
	if got := titleOf(items2[0]); got != pairTitles[24] {
		t.Errorf("page 2 starts with %q, want %q", got, pairTitles[24])
	}

	requirePageEnvelope(t, d.list("?size=10&page=2"), 2, 10, 28)
	if n := len(dupItems(t, d.list("?size=10&page=2"))); n != 8 {
		t.Errorf("size=10 page=2 has %d groups, want 8", n)
	}
	all := d.list("?size=100")
	requirePageEnvelope(t, all, 0, 100, 28)
	if n := len(dupItems(t, all)); n != 28 {
		t.Errorf("size=100 returns %d groups, want 28", n)
	}
	// The maximum is 100: a larger request is clamped like every other list.
	big := d.list("?size=500")
	if big["size"] != float64(100) {
		t.Errorf("size=500 reports size %v, want the clamped maximum 100", big["size"])
	}
}

// TestDuplicatesListConfidenceFilter: confidence=high|low|all.
func TestDuplicatesListConfidenceFilter(t *testing.T) {
	d := newDupSeed(t)
	// HIGH: equal title and authors.
	hi := dupAuthors("High Author")
	d.add(dupBook{title: "High Book", authors: hi})
	d.add(dupBook{title: "High Book", authors: hi})
	// LOW: joined only through ISBN while the titles differ.
	isbn := withMeta(func(m *domain.BookMetadata) { m.ISBN13 = new("9780306406157") })
	d.add(dupBook{title: "Completely Different One", authors: dupAuthors("Low A"), md: isbn})
	d.add(dupBook{title: "Another Name Entirely", authors: dupAuthors("Low B"), md: isbn})
	// LOW: a numeric title.
	num := dupAuthors("Number Author")
	d.add(dupBook{title: "1984", authors: num})
	d.add(dupBook{title: "1984", authors: num})

	for _, tc := range []struct {
		query string
		total float64
		conf  string
	}{
		{"", 3, ""},
		{"?confidence=all", 3, ""},
		{"?confidence=high", 1, "HIGH"},
		{"?confidence=low", 2, "LOW"},
	} {
		page := d.list(tc.query)
		requirePageEnvelope(t, page, 0, 25, tc.total)
		items := dupItems(t, page)
		if float64(len(items)) != tc.total {
			t.Errorf("%q lists %d groups, want %v", tc.query, len(items), tc.total)
		}
		for _, g := range items {
			if tc.conf != "" && g["confidence"] != tc.conf {
				t.Errorf("%q lists a %v group, want only %s", tc.query, g["confidence"], tc.conf)
			}
		}
	}
}

// TestDuplicatesListForbidden: listing needs admin or CAN_MANAGE_LIBRARY plus
// assignment to the library (FR-033).
func TestDuplicatesListForbidden(t *testing.T) {
	d := newDupSeed(t)
	a := dupAuthors("Guarded Author")
	d.add(dupBook{title: "Guarded", authors: a})
	d.add(dupBook{title: "Guarded", authors: a})

	other, err := postgres.NewLibraryStore(d.s.pool).Create(context.Background(), postgres.CreateLibraryParams{
		Name: "Elsewhere", Paths: []string{"/elsewhere"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.s.addMember("reader", map[string]bool{"CAN_DOWNLOAD": true}, d.lib)
	d.s.addMember("elsewhere-mgr", map[string]bool{"CAN_MANAGE_LIBRARY": true}, other)
	d.s.addMember("mgr", map[string]bool{"CAN_MANAGE_LIBRARY": true}, d.lib)

	path := fmt.Sprintf("/api/v1/libraries/%d/duplicates", d.lib)
	adminToken := d.s.token
	defer func() { d.s.token = adminToken }()

	for _, name := range []string{"reader", "elsewhere-mgr"} {
		d.s.token = d.s.tokenFor(name)
		rec := d.s.expect(d.s.do(http.MethodGet, path, nil), http.StatusForbidden)
		if code := d.s.raw(rec)["code"]; code != "FORBIDDEN" {
			t.Errorf("%s: error code = %v, want FORBIDDEN", name, code)
		}
	}

	d.s.token = d.s.tokenFor("mgr")
	requirePageEnvelope(t, d.s.raw(d.s.expect(d.s.do(http.MethodGet, path, nil), http.StatusOK)), 0, 25, 1)
}

// TestDuplicatesNewBookRelistsGroup (FR-019): a newly added book matching a
// hidden group stays visible and the group reappears among the candidates with
// the existing keeper pre-selected, although the new book is a better copy.
func TestDuplicatesNewBookRelistsGroup(t *testing.T) {
	d := newDupSeed(t)
	a := dupAuthors("Relist Author")
	keeper := d.add(dupBook{title: "Relist Book", authors: a})
	hidden := d.add(dupBook{title: "Relist Book", authors: a})
	d.hide(keeper, hidden)

	requirePageEnvelope(t, d.list("?view=candidates"), 0, 25, 0) // fully hidden: not a candidate (A4)
	requirePageEnvelope(t, d.list("?view=hidden"), 0, 25, 1)

	// The scan adds a third copy: more complete and larger, so it would win FR-015
	// if the existing keeper did not take precedence (FR-016).
	fresh := d.add(dupBook{title: "Relist Book", authors: a,
		md: withMeta(func(m *domain.BookMetadata) {
			m.Description, m.Publisher, m.Language = new("d"), new("p"), new("en")
		}),
		files: []postgres.NewFile{d.loose(domain.FileTypeEPUB, 5000)}})

	page := d.list("?view=candidates")
	requirePageEnvelope(t, page, 0, 25, 1)
	g := dupItems(t, page)[0]
	if got := dupMemberIDs(g); !slices.Equal(got, []int64{keeper, hidden, fresh}) {
		t.Fatalf("relisted group members = %v, want %v", got, []int64{keeper, hidden, fresh})
	}
	if g["keeperId"] != float64(keeper) || g["suggestedKeeperId"] != float64(keeper) || g["hiddenCount"] != float64(1) {
		t.Errorf("relisted group = keeperId %v suggested %v hiddenCount %v, want %d/%d/1 (existing keeper pre-selected)",
			g["keeperId"], g["suggestedKeeperId"], g["hiddenCount"], keeper, keeper)
	}
	if dupMember(t, g, hidden)["hidden"] != true || dupMember(t, g, fresh)["hidden"] != false {
		t.Errorf("hidden flags wrong: copy must be hidden, new book visible: %v", g)
	}

	// The new book is still visible in the ordinary list; the hidden copy is not.
	body := d.s.raw(d.s.expect(d.s.do(http.MethodGet, "/api/v1/books", nil), http.StatusOK))
	var visible []int64
	for _, b := range body["content"].([]any) {
		visible = append(visible, int64(b.(map[string]any)["id"].(float64)))
	}
	if !slices.Contains(visible, fresh) || !slices.Contains(visible, keeper) || slices.Contains(visible, hidden) {
		t.Errorf("visible books = %v, want %d and %d but not %d", visible, keeper, fresh, hidden)
	}
}
