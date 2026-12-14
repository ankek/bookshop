package api_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The isolation matrix of chain 1 (SC-002, NFR-01, constitution IV): two
// libraries, three readers and an administrator, and every OPDS route asked
// what each of them may see. A route that is not implemented answers 404, so
// every subtest first asserts the positive case (the caller sees their own
// content) before it asserts the absence of anyone else's. A 404 therefore
// never passes for isolation.
//
// Subtest names are the routes. The task gates select them by name
// (TestOPDSIsolation/(root|recent|books|random), ...), so a name must only
// contain the route word it belongs to; the media routes are grouped under
// media/ for that reason.

const (
	isoLibOne = "Library One"
	isoLibTwo = "Library Two"

	isoDune    = "Dune"
	isoMessiah = "Dune Messiah"
	isoAlpha   = "Shared Tale Alpha"

	isoKindred = "Kindred Zephyr"
	isoLilith  = "Lilith Brood"
	isoBeta    = "Shared Tale Beta"

	isoHerbert = "Frank Herbert"
	isoShared  = "Pat Shared"
	isoButler  = "Octavia Butler"

	isoSeriesOne = "Dune Chronicles"
	isoSeriesTwo = "Xenogenesis"
)

var (
	isoL1Titles = []string{isoDune, isoMessiah, isoAlpha}
	isoL2Titles = []string{isoKindred, isoLilith, isoBeta}

	// isoL2Words are fragments that occur only in library two's content. None
	// may appear in anything U1 receives.
	isoL2Words = []string{"kindred", "lilith", "shared tale beta", "xenogenesis", "octavia", "library two", "cbx"}

	isoRef = regexp.MustCompile(`(/books/|urn:bookshop:book:|/files/|/libraries/|/authors/)(\d+)`)
)

// ---------------------------------------------------------------------------
// Wire model: just enough Atom to read what the feeds carry.
// ---------------------------------------------------------------------------

type isoLink struct {
	Rel  string `xml:"rel,attr"`
	Href string `xml:"href,attr"`
	Type string `xml:"type,attr"`
}

type isoEntry struct {
	ID      string    `xml:"id"`
	Title   string    `xml:"title"`
	Authors []string  `xml:"author>name"`
	Summary string    `xml:"summary"`
	Content string    `xml:"content"`
	Links   []isoLink `xml:"link"`
}

type isoFeed struct {
	Title   string     `xml:"title"`
	Links   []isoLink  `xml:"link"`
	Entries []isoEntry `xml:"entry"`
	Total   int        `xml:"totalResults"`
	raw     string
}

func (e isoEntry) text() string { return e.Title + " " + e.Content + " " + e.Summary }

// acquisitions are the entry's download links.
func (e isoEntry) acquisitions() []isoLink { return e.linksWithRel("http://opds-spec.org/acquisition") }

func (e isoEntry) images() []isoLink { return e.linksWithRel("http://opds-spec.org/image") }

func (e isoEntry) linksWithRel(prefix string) []isoLink {
	var out []isoLink
	for _, l := range e.Links {
		if strings.HasPrefix(l.Rel, prefix) {
			out = append(out, l)
		}
	}
	return out
}

// target is the catalog path a navigation entry leads to.
func (e isoEntry) target() string {
	for _, l := range e.Links {
		if strings.HasPrefix(l.Href, opdsPath+"/") {
			return l.Href
		}
	}
	return ""
}

func (fd isoFeed) titles() []string {
	out := make([]string, 0, len(fd.Entries))
	for _, e := range fd.Entries {
		out = append(out, e.Title)
	}
	return out
}

func (fd isoFeed) entry(title string) (isoEntry, bool) {
	for _, e := range fd.Entries {
		if e.Title == title {
			return e, true
		}
	}
	return isoEntry{}, false
}

// ---------------------------------------------------------------------------
// Fixture (architecture 14.1): U1 sees library one only, U2 library two only,
// admin both. Each library has its own authors, series, format, covers and
// files, and one author name occurs in both.
// ---------------------------------------------------------------------------

type isoFixture struct {
	*opdsServer
	lib1, lib2 int64
	users      map[string]int64
	secrets    map[string]string
	books      map[string]int64 // title -> book id
	files      map[string]int64 // title -> file id
	authors    map[string]int64 // name -> author id
}

func newIsoFixture(t *testing.T) *isoFixture {
	t.Helper()
	s := newOPDSServer(t)
	f := &isoFixture{
		opdsServer: s,
		users:      map[string]int64{},
		secrets:    map[string]string{},
		books:      map[string]int64{},
		files:      map[string]int64{},
		authors:    map[string]int64{},
	}

	cover := pngBytes(t)
	writeIsoEPUB(t, s.root, "l1/dune.epub", isoDune, isoHerbert, isoSeriesOne, 1, cover)
	writeIsoEPUB(t, s.root, "l1/messiah.epub", isoMessiah, isoHerbert, isoSeriesOne, 2, cover)
	writeIsoEPUB(t, s.root, "l1/alpha.epub", isoAlpha, isoShared, "", 0, cover)
	writeIsoCBZ(t, s.root, "l2/kindred.cbz", isoKindred, isoButler, isoSeriesTwo, 1, cover)
	writeIsoCBZ(t, s.root, "l2/lilith.cbz", isoLilith, isoButler, isoSeriesTwo, 2, cover)
	writeIsoCBZ(t, s.root, "l2/beta.cbz", isoBeta, isoShared, "", 0, cover)

	f.lib1 = f.createLibraryAt(isoLibOne, "l1", "EPUB")
	f.lib2 = f.createLibraryAt(isoLibTwo, "l2", "CBX")
	s.scan(f.lib1)
	s.scan(f.lib2)

	f.addReader("uone", true, f.lib1)
	f.addReader("utwo", true, f.lib2)
	f.addReader("nodl", false, f.lib1)
	f.users["admin"] = s.userID("admin")
	f.secrets["admin"] = passwordOf("admin")

	for _, title := range append(append([]string{}, isoL1Titles...), isoL2Titles...) {
		var book, file int64
		if err := s.pool.QueryRow(context.Background(),
			`SELECT b.id, f.id FROM books b
			   JOIN book_metadata m ON m.book_id = b.id
			   JOIN book_files f ON f.book_id = b.id
			  WHERE m.title = $1`, title).Scan(&book, &file); err != nil {
			t.Fatalf("fixture: book %q was not scanned: %v", title, err)
		}
		f.books[title], f.files[title] = book, file
	}
	for _, name := range []string{isoHerbert, isoShared, isoButler} {
		var id int64
		if err := s.pool.QueryRow(context.Background(),
			`SELECT id FROM authors WHERE lower(name) = lower($1)`, name).Scan(&id); err != nil {
			t.Fatalf("fixture: author %q was not scanned: %v", name, err)
		}
		f.authors[name] = id
	}
	return f
}

func (f *isoFixture) createLibraryAt(name, dir, format string) int64 {
	f.t.Helper()
	rec := f.expect(f.do(http.MethodPost, "/api/v1/libraries", map[string]any{
		"name": name, "paths": []string{dir},
		"organizationMode": "AUTO_DETECT",
		"allowedFormats":   []string{format},
		"formatPriority":   []string{format},
		"watch":            false, "fileNamingPattern": nil,
	}), http.StatusCreated)
	var lib struct {
		ID int64 `json:"id"`
	}
	f.decode(rec, &lib)
	return lib.ID
}

// addReader creates a member whose OPDS Basic password is the login password.
func (f *isoFixture) addReader(name string, download bool, libs ...int64) {
	f.t.Helper()
	perms := map[string]bool{}
	if download {
		perms["CAN_DOWNLOAD"] = true
	}
	f.expect(f.do(http.MethodPost, "/api/v1/users", map[string]any{
		"username": name, "password": passwordOf(name), "email": nil,
		"admin": false, "permissions": perms, "libraryIds": libs,
	}), http.StatusNoContent)
	f.users[name] = f.userID(name)
	f.secrets[name] = passwordOf(name)
}

// updateUser changes a user's assignment or permissions as the administrator.
func (f *isoFixture) updateUser(name string, body map[string]any) {
	f.t.Helper()
	f.expect(f.do(http.MethodPut, fmt.Sprintf("/api/v1/users/%d", f.users[name]), body), http.StatusOK)
}

// bearer is a client signed in to the REST API as the user.
func (f *isoFixture) bearer(name string) *server {
	c := &server{t: f.t, handler: f.handler, root: f.root}
	c.login(name, passwordOf(name))
	return c
}

func (f *isoFixture) l1IDs() map[int64]bool { return f.idSet(isoL1Titles) }
func (f *isoFixture) l2IDs() map[int64]bool { return f.idSet(isoL2Titles) }

func (f *isoFixture) idSet(titles []string) map[int64]bool {
	out := map[int64]bool{}
	for _, title := range titles {
		out[f.books[title]] = true
	}
	return out
}

// ---------------------------------------------------------------------------
// Requests and assertions
// ---------------------------------------------------------------------------

func (f *isoFixture) get(user, path string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.routerReq(http.MethodGet, path, basic(user, f.secrets[user]))
}

// feed fetches an Atom feed and fails the test unless it is a 200 Atom
// document that parses.
func (f *isoFixture) feed(t *testing.T, user, path string) isoFeed {
	t.Helper()
	rec := f.get(user, path)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s GET %s = %d %q, want 200", user, path, rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/atom+xml") {
		t.Fatalf("%s GET %s Content-Type = %q, want application/atom+xml", user, path, ct)
	}
	var fd isoFeed
	if err := xml.Unmarshal(rec.Body.Bytes(), &fd); err != nil {
		t.Fatalf("%s GET %s is not Atom: %v\n%s", user, path, err, rec.Body)
	}
	fd.raw = rec.Body.String()
	return fd
}

// wantPlain asserts a text/plain refusal with the given status.
func (f *isoFixture) wantPlain(t *testing.T, user, path string, status int) {
	t.Helper()
	rec := f.get(user, path)
	if rec.Code != status {
		t.Errorf("%s GET %s = %d %q, want %d", user, path, rec.Code, rec.Body, status)
		return
	}
	wantPlainText(t, rec, fmt.Sprintf("%s GET %s", user, path))
}

// noLibraryTwo fails when the text mentions anything that belongs to library
// two: a word, a book, a file, the library or its exclusive author.
func (f *isoFixture) noLibraryTwo(t *testing.T, what, body string) {
	t.Helper()
	lower := strings.ToLower(body)
	for _, word := range isoL2Words {
		if strings.Contains(lower, word) {
			t.Errorf("%s leaks library two (%q):\n%s", what, word, body)
		}
	}
	forbidden := map[string]map[int64]bool{
		"/books/":            f.l2IDs(),
		"urn:bookshop:book:": f.l2IDs(),
		"/files/":            {f.files[isoKindred]: true, f.files[isoLilith]: true, f.files[isoBeta]: true},
		"/libraries/":        {f.lib2: true},
		"/authors/":          {f.authors[isoButler]: true},
	}
	for _, m := range isoRef.FindAllStringSubmatch(body, -1) {
		id, _ := strconv.ParseInt(m[2], 10, 64)
		if forbidden[m[1]][id] {
			t.Errorf("%s leaks library two through %s%d", what, m[1], id)
		}
	}
}

func wantTitles(t *testing.T, what string, fd isoFeed, want ...string) {
	t.Helper()
	got := append([]string{}, fd.titles()...)
	w := append([]string{}, want...)
	sort.Strings(got)
	sort.Strings(w)
	if strings.Join(got, "|") != strings.Join(w, "|") {
		t.Errorf("%s titles = %q, want %q", what, got, w)
	}
}

// wantNav asserts the navigation entries, in order. An entry is named by its
// title, which may carry the count after the name.
func wantNav(t *testing.T, what string, fd isoFeed, want ...string) {
	t.Helper()
	got := fd.titles()
	ok := len(got) == len(want)
	for i := 0; ok && i < len(want); i++ {
		ok = strings.HasPrefix(got[i], want[i])
	}
	if !ok {
		t.Errorf("%s entries = %q, want, in this order, %q", what, got, want)
	}
}

// navEntry finds the navigation entry named name.
func (fd isoFeed) navEntry(name string) isoEntry {
	for _, e := range fd.Entries {
		if strings.HasPrefix(e.Title, name) {
			return e
		}
	}
	return isoEntry{}
}

func wantOrder(t *testing.T, what string, fd isoFeed, want ...string) {
	t.Helper()
	if got := fd.titles(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("%s titles = %q, want, in this order, %q", what, got, want)
	}
}

// wantTotal asserts the OpenSearch total of a paged feed.
func wantTotal(t *testing.T, what string, fd isoFeed, want int) {
	t.Helper()
	if fd.Total != want {
		t.Errorf("%s opensearch:totalResults = %d, want %d", what, fd.Total, want)
	}
}

// wantCount asserts that a navigation entry shows the caller-scoped count and
// not the unscoped one. The wire puts the number in the entry text; where
// exactly is the handler's choice.
func wantCount(t *testing.T, what string, e isoEntry, want, unscoped int) {
	t.Helper()
	seen := map[int]bool{}
	for _, m := range regexp.MustCompile(`\d+`).FindAllString(e.text(), -1) {
		n, _ := strconv.Atoi(m)
		seen[n] = true
	}
	if !seen[want] {
		t.Errorf("%s shows no count %d in %q", what, want, e.text())
	}
	if unscoped != want && seen[unscoped] {
		t.Errorf("%s shows the unscoped count %d in %q, want %d", what, unscoped, e.text(), want)
	}
}

// ---------------------------------------------------------------------------
// Fixture files
// ---------------------------------------------------------------------------

func writeZip(t *testing.T, root, relPath string, entries [][2]string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		w, err := zw.Create(e[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(root, relPath)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeIsoEPUB writes an EPUB with a cover and, when series is not empty, a
// Calibre series entry.
func writeIsoEPUB(t *testing.T, root, relPath, title, author, series string, index int, cover []byte) {
	t.Helper()
	meta := ""
	if series != "" {
		meta = fmt.Sprintf(`<meta name="calibre:series" content="%s"/><meta name="calibre:series_index" content="%d"/>`,
			series, index)
	}
	writeZip(t, root, relPath, [][2]string{
		{"mimetype", "application/epub+zip"},
		{"META-INF/container.xml", `<?xml version="1.0"?>
<container xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="content.opf"/></rootfiles>
</container>`},
		{"content.opf", `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>` + title + `</dc:title>
    <dc:creator>` + author + `</dc:creator>
    <dc:language>en</dc:language>
    ` + meta + `
  </metadata>
  <manifest><item id="cover-image" href="cover.png" media-type="image/png" properties="cover-image"/></manifest>
</package>`},
		{"cover.png", string(cover)},
	})
}

// writeIsoCBZ writes a comic archive whose first page is the cover.
func writeIsoCBZ(t *testing.T, root, relPath, title, author, series string, index int, cover []byte) {
	t.Helper()
	info := fmt.Sprintf(`<?xml version="1.0"?><ComicInfo><Title>%s</Title><Writer>%s</Writer>`, title, author)
	if series != "" {
		info += fmt.Sprintf(`<Series>%s</Series><Number>%d</Number>`, series, index)
	}
	info += `</ComicInfo>`
	writeZip(t, root, relPath, [][2]string{
		{"ComicInfo.xml", info},
		{"001.png", string(cover)},
	})
}

// ---------------------------------------------------------------------------
// The matrix
// ---------------------------------------------------------------------------

func TestOPDSIsolation(t *testing.T) {
	f := newIsoFixture(t)

	// feedOf is the routine every listing subtest uses: U1 sees exactly
	// library one, with no trace of library two, and the administrator sees
	// both libraries.
	listing := func(t *testing.T, path string) {
		t.Helper()
		u1 := f.feed(t, "uone", path)
		wantTitles(t, "u1 "+path, u1, isoL1Titles...)
		wantTotal(t, "u1 "+path, u1, len(isoL1Titles))
		f.noLibraryTwo(t, "u1 "+path, u1.raw)

		admin := f.feed(t, "admin", path)
		wantTitles(t, "admin "+path, admin, append(append([]string{}, isoL1Titles...), isoL2Titles...)...)
		wantTotal(t, "admin "+path, admin, len(isoL1Titles)+len(isoL2Titles))

		u2 := f.feed(t, "utwo", path)
		wantTitles(t, "u2 "+path, u2, isoL2Titles...)
	}

	t.Run("root", func(t *testing.T) {
		for _, user := range []string{"uone", "utwo", "admin"} {
			root := f.feed(t, user, opdsPath)
			if len(root.Entries) != 8 {
				t.Errorf("%s root has %d entries, want 8 (%q)", user, len(root.Entries), root.titles())
			}
		}
		f.noLibraryTwo(t, "u1 root", f.feed(t, "uone", opdsPath).raw)
	})

	t.Run("recent", func(t *testing.T) { listing(t, opdsPath+"/recent") })

	t.Run("books", func(t *testing.T) {
		listing(t, opdsPath+"/books")
		wantOrder(t, "u1 books", f.feed(t, "uone", opdsPath+"/books"), isoDune, isoMessiah, isoAlpha)
	})

	t.Run("random", func(t *testing.T) {
		l1 := f.l1IDs()
		for i := range 100 {
			fd := f.feed(t, "uone", opdsPath+"/random")
			if len(fd.Entries) == 0 {
				t.Fatalf("draw %d returned no entries; u1 has %d books", i, len(isoL1Titles))
			}
			for _, e := range fd.Entries {
				if !contains(isoL1Titles, e.Title) {
					t.Fatalf("draw %d returned %q, which is not in library one", i, e.Title)
				}
			}
			f.noLibraryTwo(t, fmt.Sprintf("u1 random draw %d", i), fd.raw)
			for _, m := range isoRef.FindAllStringSubmatch(fd.raw, -1) {
				if id, _ := strconv.ParseInt(m[2], 10, 64); m[1] == "/books/" && !l1[id] {
					t.Fatalf("draw %d links book %d outside library one", i, id)
				}
			}
		}

		seen := map[string]bool{}
		for range 20 {
			for _, title := range f.feed(t, "admin", opdsPath+"/random").titles() {
				seen[title] = true
			}
		}
		for _, title := range append(append([]string{}, isoL1Titles...), isoL2Titles...) {
			if !seen[title] {
				t.Errorf("admin never drew %q in 20 draws of a six-book catalog", title)
			}
		}
	})

	t.Run("authors", func(t *testing.T) {
		u1 := f.feed(t, "uone", opdsPath+"/authors")
		wantNav(t, "u1 authors", u1, isoHerbert, isoShared)
		f.noLibraryTwo(t, "u1 authors", u1.raw)
		herbert := u1.navEntry(isoHerbert)
		shared := u1.navEntry(isoShared)
		wantCount(t, "u1 "+isoHerbert, herbert, 2, 2)
		wantCount(t, "u1 "+isoShared, shared, 1, 2)

		admin := f.feed(t, "admin", opdsPath+"/authors")
		wantNav(t, "admin authors", admin, isoHerbert, isoButler, isoShared)
		adminShared := admin.navEntry(isoShared)
		wantCount(t, "admin "+isoShared, adminShared, 2, 1)

		u2 := f.feed(t, "utwo", opdsPath+"/authors")
		wantNav(t, "u2 authors", u2, isoButler, isoShared)
		u2Shared := u2.navEntry(isoShared)
		wantCount(t, "u2 "+isoShared, u2Shared, 1, 2)
	})

	t.Run("authors/{id}", func(t *testing.T) {
		path := func(name string) string { return fmt.Sprintf("%s/authors/%d", opdsPath, f.authors[name]) }

		herbert := f.feed(t, "uone", path(isoHerbert))
		wantOrder(t, "u1 Herbert", herbert, isoDune, isoMessiah)
		f.noLibraryTwo(t, "u1 Herbert", herbert.raw)

		shared := f.feed(t, "uone", path(isoShared))
		wantTitles(t, "u1 shared author", shared, isoAlpha)
		wantTotal(t, "u1 shared author", shared, 1)
		f.noLibraryTwo(t, "u1 shared author", shared.raw)

		f.wantPlain(t, "uone", path(isoButler), http.StatusNotFound)
		f.wantPlain(t, "uone", opdsPath+"/authors/999999", http.StatusNotFound)

		wantTitles(t, "admin shared author", f.feed(t, "admin", path(isoShared)), isoAlpha, isoBeta)
		wantOrder(t, "admin Butler", f.feed(t, "admin", path(isoButler)), isoKindred, isoLilith)
		f.wantPlain(t, "utwo", path(isoHerbert), http.StatusNotFound)
	})

	t.Run("series", func(t *testing.T) {
		u1 := f.feed(t, "uone", opdsPath+"/series")
		wantNav(t, "u1 series", u1, isoSeriesOne)
		f.noLibraryTwo(t, "u1 series", u1.raw)
		one := u1.navEntry(isoSeriesOne)
		wantCount(t, "u1 "+isoSeriesOne, one, 2, 2)

		wantNav(t, "admin series", f.feed(t, "admin", opdsPath+"/series"), isoSeriesOne, isoSeriesTwo)
		wantNav(t, "u2 series", f.feed(t, "utwo", opdsPath+"/series"), isoSeriesTwo)
	})

	t.Run("series/{name}", func(t *testing.T) {
		path := func(name string) string { return opdsPath + "/series/" + url.PathEscape(name) }

		one := f.feed(t, "uone", path(isoSeriesOne))
		wantOrder(t, "u1 "+isoSeriesOne, one, isoDune, isoMessiah)
		f.noLibraryTwo(t, "u1 "+isoSeriesOne, one.raw)

		f.wantPlain(t, "uone", path(isoSeriesTwo), http.StatusNotFound)
		f.wantPlain(t, "uone", path("No Such Series"), http.StatusNotFound)

		wantOrder(t, "admin "+isoSeriesTwo, f.feed(t, "admin", path(isoSeriesTwo)), isoKindred, isoLilith)
		f.wantPlain(t, "utwo", path(isoSeriesOne), http.StatusNotFound)
	})

	t.Run("libraries", func(t *testing.T) {
		u1 := f.feed(t, "uone", opdsPath+"/libraries")
		wantNav(t, "u1 libraries", u1, isoLibOne)
		f.noLibraryTwo(t, "u1 libraries", u1.raw)
		one := u1.navEntry(isoLibOne)
		wantCount(t, "u1 "+isoLibOne, one, 3, 3)

		wantNav(t, "admin libraries", f.feed(t, "admin", opdsPath+"/libraries"), isoLibOne, isoLibTwo)
		wantNav(t, "u2 libraries", f.feed(t, "utwo", opdsPath+"/libraries"), isoLibTwo)
	})

	t.Run("libraries/{id}", func(t *testing.T) {
		path := func(id int64) string { return fmt.Sprintf("%s/libraries/%d", opdsPath, id) }

		one := f.feed(t, "uone", path(f.lib1))
		wantTitles(t, "u1 library one", one, isoL1Titles...)
		wantTotal(t, "u1 library one", one, 3)
		f.noLibraryTwo(t, "u1 library one", one.raw)

		f.wantPlain(t, "uone", path(f.lib2), http.StatusNotFound)
		f.wantPlain(t, "uone", path(999999), http.StatusNotFound)

		wantTitles(t, "admin library two", f.feed(t, "admin", path(f.lib2)), isoL2Titles...)
		wantTitles(t, "u2 library two", f.feed(t, "utwo", path(f.lib2)), isoL2Titles...)
		f.wantPlain(t, "utwo", path(f.lib1), http.StatusNotFound)
	})

	t.Run("formats", func(t *testing.T) {
		u1 := f.feed(t, "uone", opdsPath+"/formats")
		if len(u1.Entries) != 1 || !strings.HasPrefix(strings.ToUpper(u1.Entries[0].Title), "EPUB") {
			t.Errorf("u1 formats = %q, want only EPUB", u1.titles())
		}
		f.noLibraryTwo(t, "u1 formats", u1.raw)
		if len(u1.Entries) == 1 {
			wantCount(t, "u1 EPUB", u1.Entries[0], 3, 3)
		}

		admin := f.feed(t, "admin", opdsPath+"/formats")
		if len(admin.Entries) != 2 {
			t.Errorf("admin formats = %q, want EPUB and CBX", admin.titles())
		}
	})

	t.Run("formats/{type}", func(t *testing.T) {
		epub := f.feed(t, "uone", opdsPath+"/formats/EPUB")
		wantTitles(t, "u1 EPUB", epub, isoL1Titles...)
		wantTotal(t, "u1 EPUB", epub, 3)
		f.noLibraryTwo(t, "u1 EPUB", epub.raw)
		wantTitles(t, "u1 epub, any case", f.feed(t, "uone", opdsPath+"/formats/epub"), isoL1Titles...)

		for _, kind := range []string{"CBX", "cbx"} {
			f.wantPlain(t, "uone", opdsPath+"/formats/"+kind, http.StatusNotFound)
		}
		f.wantPlain(t, "uone", opdsPath+"/formats/NOPE", http.StatusNotFound)

		wantTitles(t, "admin CBX", f.feed(t, "admin", opdsPath+"/formats/CBX"), isoL2Titles...)
		f.wantPlain(t, "utwo", opdsPath+"/formats/EPUB", http.StatusNotFound)
	})

	t.Run("status", func(t *testing.T) {
		for _, user := range []string{"uone", "utwo", "admin"} {
			nav := f.feed(t, user, opdsPath+"/status")
			if len(nav.Entries) != 3 {
				t.Errorf("%s status has %d entries, want 3 (%q)", user, len(nav.Entries), nav.titles())
			}
		}
		f.noLibraryTwo(t, "u1 status", f.feed(t, "uone", opdsPath+"/status").raw)
	})

	t.Run("status/{status}", func(t *testing.T) {
		mark := func(user, title, status string) {
			c := f.bearer(user)
			c.expect(c.do(http.MethodPut, fmt.Sprintf("/api/v1/books/%d/read-status", f.books[title]),
				map[string]any{"status": status}), http.StatusOK)
		}
		mark("uone", isoDune, "READ")
		mark("utwo", isoKindred, "READ")

		status := func(user, value string) isoFeed {
			return f.feed(t, user, opdsPath+"/status/"+value)
		}

		// Each reader sees only their own mark.
		u1Read := status("uone", "READ")
		wantTitles(t, "u1 READ", u1Read, isoDune)
		f.noLibraryTwo(t, "u1 READ", u1Read.raw)
		wantTitles(t, "u2 READ", status("utwo", "READ"), isoKindred)

		// U1's mark is not the administrator's: the same book is UNREAD for
		// the administrator, who has marked nothing.
		wantTitles(t, "admin READ", status("admin", "READ"))
		admin := status("admin", "UNREAD")
		if _, ok := admin.entry(isoDune); !ok {
			t.Errorf("admin UNREAD = %q, want %q to be unread for the administrator", admin.titles(), isoDune)
		}
		wantTotal(t, "admin UNREAD", admin, 6)

		u1Unread := status("uone", "UNREAD")
		wantTitles(t, "u1 UNREAD", u1Unread, isoMessiah, isoAlpha)
		f.noLibraryTwo(t, "u1 UNREAD", u1Unread.raw)
		wantTitles(t, "u2 UNREAD", status("utwo", "UNREAD"), isoLilith, isoBeta)

		wantTitles(t, "u1 READING", status("uone", "READING"))
		f.noLibraryTwo(t, "u1 READING", status("uone", "READING").raw)

		f.wantPlain(t, "uone", opdsPath+"/status/BOGUS", http.StatusNotFound)
	})

	t.Run("search.xml", func(t *testing.T) {
		for _, user := range []string{"uone", "admin"} {
			rec := f.get(user, opdsPath+"/search.xml")
			if rec.Code != http.StatusOK {
				t.Fatalf("%s GET search.xml = %d %q, want 200", user, rec.Code, rec.Body)
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/opensearchdescription+xml") {
				t.Errorf("%s search.xml Content-Type = %q", user, ct)
			}
			if !strings.Contains(rec.Body.String(), opdsPath+"/search?q={searchTerms}") {
				t.Errorf("%s search.xml has no search template:\n%s", user, rec.Body)
			}
		}
		f.noLibraryTwo(t, "u1 search.xml", f.get("uone", opdsPath+"/search.xml").Body.String())
	})

	t.Run("search", func(t *testing.T) {
		search := func(user, q string) isoFeed {
			return f.feed(t, user, opdsPath+"/search?q="+url.QueryEscape(q))
		}

		wantTitles(t, "u1 q=Dune", search("uone", "Dune"), isoDune, isoMessiah)
		wantTitles(t, "u1 q=Shared", search("uone", "Shared"), isoAlpha)

		// Library two's title, author and series find nothing: an empty feed,
		// not an error and not a hint.
		for _, q := range []string{"Kindred", "Lilith", "Beta", "Octavia", "Xenogenesis"} {
			got := search("uone", q)
			if len(got.Entries) != 0 {
				t.Errorf("u1 q=%s returned %q, want an empty feed", q, got.titles())
			}
			wantTotal(t, "u1 q="+q, got, 0)
			// The self link echoes the caller's own term; that reflects
			// nothing from library two, so only the rest of the feed is
			// scanned.
			echo := "q=" + url.QueryEscape(q)
			if !strings.Contains(got.raw, echo) {
				t.Errorf("u1 q=%s: self link does not echo the query:\n%s", q, got.raw)
			}
			f.noLibraryTwo(t, "u1 q="+q, strings.ReplaceAll(got.raw, echo, "q=<query>"))
		}

		wantTitles(t, "admin q=Kindred", search("admin", "Kindred"), isoKindred)
		wantTitles(t, "admin q=Shared", search("admin", "Shared"), isoAlpha, isoBeta)
		wantTitles(t, "u2 q=Dune", search("utwo", "Dune"))
	})

	t.Run("media/cover", func(t *testing.T) { mediaImage(t, f, "cover") })

	t.Run("media/thumbnail", func(t *testing.T) { mediaImage(t, f, "thumbnail") })

	t.Run("media/download", func(t *testing.T) {
		path := func(book, file int64) string {
			return fmt.Sprintf("%s/books/%d/files/%d/download", opdsPath, book, file)
		}

		own := f.get("uone", path(f.books[isoDune], f.files[isoDune]))
		if own.Code != http.StatusOK {
			t.Fatalf("u1 downloads own file = %d %q, want 200", own.Code, own.Body)
		}
		want, err := os.ReadFile(filepath.Join(f.root, "l1", "dune.epub"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(own.Body.Bytes(), want) {
			t.Errorf("u1 download is %d bytes, want the file's %d", own.Body.Len(), len(want))
		}
		if ct := own.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/epub+zip") {
			t.Errorf("u1 download Content-Type = %q, want application/epub+zip", ct)
		}

		f.wantPlain(t, "uone", path(f.books[isoKindred], f.files[isoKindred]), http.StatusNotFound)
		// A file of library two requested under a library-one book id.
		f.wantPlain(t, "uone", path(f.books[isoDune], f.files[isoKindred]), http.StatusNotFound)
		f.wantPlain(t, "uone", path(f.books[isoDune], 999999), http.StatusNotFound)
		f.wantPlain(t, "utwo", path(f.books[isoDune], f.files[isoDune]), http.StatusNotFound)

		if rec := f.get("admin", path(f.books[isoKindred], f.files[isoKindred])); rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Errorf("admin downloads library two's file = %d (%d bytes), want 200 with the file", rec.Code, rec.Body.Len())
		}
	})

	// A user without CAN_DOWNLOAD browses the same catalog but is offered no
	// file (FR-017), and asking for one is a 403 (FR-018).
	t.Run("no-download", func(t *testing.T) {
		withLinks := f.feed(t, "uone", opdsPath+"/recent")
		for _, e := range withLinks.Entries {
			if len(e.acquisitions()) == 0 {
				t.Errorf("u1 entry %q has no acquisition link; the control user can download", e.Title)
			}
		}

		fd := f.feed(t, "nodl", opdsPath+"/recent")
		wantTitles(t, "nodl recent", fd, isoL1Titles...)
		f.noLibraryTwo(t, "nodl recent", fd.raw)
		for _, e := range fd.Entries {
			if links := e.acquisitions(); len(links) != 0 {
				t.Errorf("nodl entry %q carries acquisition links %v, want none", e.Title, links)
			}
		}
		if strings.Contains(fd.raw, "/download") {
			t.Errorf("nodl feed mentions a download URL:\n%s", fd.raw)
		}

		f.wantPlain(t, "nodl", fmt.Sprintf("%s/books/%d/files/%d/download", opdsPath,
			f.books[isoDune], f.files[isoDune]), http.StatusForbidden)
	})

}

// The next tests change who may see what and check that the very next request
// reflects it: no cached decision survives. Each is a top-level test with a
// fixture of its own, so the matrix above stays independent of them and no
// other fixture's job worker is alive to claim its scan (each server's River
// client works the shared queue with its own cover store).

func TestOPDSIsolationAssignmentRemoved(t *testing.T) {
	g := newIsoFixture(t)
	book, file := g.books[isoDune], g.files[isoDune]
	mediaPaths := []string{
		fmt.Sprintf("%s/books/%d/cover", opdsPath, book),
		fmt.Sprintf("%s/books/%d/thumbnail", opdsPath, book),
		fmt.Sprintf("%s/books/%d/files/%d/download", opdsPath, book, file),
	}

	wantTitles(t, "before: u1 recent", g.feed(t, "uone", opdsPath+"/recent"), isoL1Titles...)
	g.feed(t, "uone", fmt.Sprintf("%s/libraries/%d", opdsPath, g.lib1))
	for _, p := range mediaPaths {
		if rec := g.get("uone", p); rec.Code != http.StatusOK {
			t.Fatalf("before: u1 GET %s = %d, want 200", p, rec.Code)
		}
	}

	g.updateUser("uone", map[string]any{"libraryIds": []int64{}})

	after := g.feed(t, "uone", opdsPath+"/recent")
	if len(after.Entries) != 0 {
		t.Errorf("after removal u1 recent = %q, want an empty feed", after.titles())
	}
	for _, p := range append(mediaPaths,
		fmt.Sprintf("%s/libraries/%d", opdsPath, g.lib1),
		fmt.Sprintf("%s/authors/%d", opdsPath, g.authors[isoHerbert]),
		opdsPath+"/series/"+url.PathEscape(isoSeriesOne),
		opdsPath+"/formats/EPUB") {
		g.wantPlain(t, "uone", p, http.StatusNotFound)
	}
	if got := g.feed(t, "uone", opdsPath+"/search?q=Dune").titles(); len(got) != 0 {
		t.Errorf("after removal u1 search finds %q, want nothing", got)
	}
	if got := g.feed(t, "uone", opdsPath+"/libraries").titles(); len(got) != 0 {
		t.Errorf("after removal u1 libraries = %q, want none", got)
	}

	// The same user, now assigned to library two only, sees exactly that.
	g.updateUser("uone", map[string]any{"libraryIds": []int64{g.lib2}})
	got := g.feed(t, "uone", opdsPath+"/recent")
	wantTitles(t, "after grant: u1 recent", got, isoL2Titles...)
	for _, p := range mediaPaths {
		g.wantPlain(t, "uone", p, http.StatusNotFound)
	}
}

func TestOPDSIsolationDownloadRevoked(t *testing.T) {
	g := newIsoFixture(t)
	path := fmt.Sprintf("%s/books/%d/files/%d/download", opdsPath, g.books[isoDune], g.files[isoDune])

	if rec := g.get("uone", path); rec.Code != http.StatusOK {
		t.Fatalf("before: u1 download = %d, want 200", rec.Code)
	}
	for _, e := range g.feed(t, "uone", opdsPath+"/recent").Entries {
		if len(e.acquisitions()) == 0 {
			t.Fatalf("before: u1 entry %q has no acquisition link", e.Title)
		}
	}

	g.updateUser("uone", map[string]any{"permissions": map[string]bool{}})

	after := g.feed(t, "uone", opdsPath+"/recent")
	wantTitles(t, "after revoke: u1 recent", after, isoL1Titles...)
	for _, e := range after.Entries {
		if links := e.acquisitions(); len(links) != 0 {
			t.Errorf("after revoke entry %q still carries %v", e.Title, links)
		}
	}
	g.wantPlain(t, "uone", path, http.StatusForbidden)
}

// mediaImage covers /cover and /thumbnail, which share their rules: the same
// bytes for a visible book, a plain 404 for every other one.
func mediaImage(t *testing.T, f *isoFixture, kind string) {
	t.Helper()
	path := func(book int64) string { return fmt.Sprintf("%s/books/%d/%s", opdsPath, book, kind) }

	rec := f.get("uone", path(f.books[isoDune]))
	if rec.Code != http.StatusOK {
		t.Fatalf("u1 %s of own book = %d %q, want 200", kind, rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "image/") || rec.Body.Len() == 0 {
		t.Errorf("u1 %s Content-Type = %q with %d bytes, want an image", kind, ct, rec.Body.Len())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "private, max-age=86400" {
		t.Errorf("u1 %s Cache-Control = %q, want %q", kind, cc, "private, max-age=86400")
	}

	f.wantPlain(t, "uone", path(f.books[isoKindred]), http.StatusNotFound)
	f.wantPlain(t, "uone", path(999999), http.StatusNotFound)
	f.wantPlain(t, "utwo", path(f.books[isoDune]), http.StatusNotFound)

	if other := f.get("admin", path(f.books[isoKindred])); other.Code != http.StatusOK || other.Body.Len() == 0 {
		t.Errorf("admin %s of library two = %d (%d bytes), want 200 with an image", kind, other.Code, other.Body.Len())
	}
}

func contains(list []string, want string) bool {
	return slices.Contains(list, want)
}
