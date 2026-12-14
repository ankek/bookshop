package opds

import (
	"bytes"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const (
	nsAtom       = "http://www.w3.org/2005/Atom"
	nsDC         = "http://purl.org/dc/terms/"
	nsOPDS       = "http://opds-spec.org/2010/catalog"
	nsOpenSearch = "http://a9.com/-/spec/opensearch/1.1/"

	navType = "application/atom+xml;profile=opds-catalog;kind=navigation"
	acqType = "application/atom+xml;profile=opds-catalog;kind=acquisition"
)

type atomLink struct {
	Rel    string `xml:"rel,attr"`
	Href   string `xml:"href,attr"`
	Type   string `xml:"type,attr"`
	Title  string `xml:"title,attr"`
	Length string `xml:"length,attr"`
}

type atomText struct {
	Type  string `xml:"type,attr"`
	Value string `xml:",chardata"`
}

type atomCategory struct {
	Term string `xml:"term,attr"`
}

type atomEntry struct {
	ID         string         `xml:"id"`
	Title      string         `xml:"title"`
	Updated    string         `xml:"updated"`
	Authors    []string       `xml:"author>name"`
	Language   []string       `xml:"http://purl.org/dc/terms/ language"`
	Publisher  []string       `xml:"http://purl.org/dc/terms/ publisher"`
	Issued     []string       `xml:"http://purl.org/dc/terms/ issued"`
	Identifier []string       `xml:"http://purl.org/dc/terms/ identifier"`
	Categories []atomCategory `xml:"category"`
	Summary    []atomText     `xml:"summary"`
	Content    []atomText     `xml:"content"`
	Links      []atomLink     `xml:"link"`
}

type atomFeed struct {
	XMLName      xml.Name    `xml:"http://www.w3.org/2005/Atom feed"`
	ID           string      `xml:"id"`
	Title        string      `xml:"title"`
	Updated      string      `xml:"updated"`
	Authors      []string    `xml:"author>name"`
	Links        []atomLink  `xml:"link"`
	TotalResults []string    `xml:"http://a9.com/-/spec/opensearch/1.1/ totalResults"`
	ItemsPerPage []string    `xml:"http://a9.com/-/spec/opensearch/1.1/ itemsPerPage"`
	StartIndex   []string    `xml:"http://a9.com/-/spec/opensearch/1.1/ startIndex"`
	Entries      []atomEntry `xml:"entry"`
}

func render(t *testing.T, f Feed) (string, atomFeed) {
	t.Helper()
	out, err := RenderAtom(f)
	if err != nil {
		t.Fatalf("RenderAtom: %v", err)
	}
	return string(out), decodeFeed(t, out)
}

func decodeFeed(t *testing.T, out []byte) atomFeed {
	t.Helper()
	dec := xml.NewDecoder(bytes.NewReader(out))
	var f atomFeed
	if err := dec.Decode(&f); err != nil {
		t.Fatalf("output is not a well-formed Atom feed: %v\n%s", err, out)
	}
	return f
}

var fixedTime = time.Date(2024, 3, 9, 14, 5, 7, 0, time.UTC)

func minimalFeed(k Kind) Feed {
	return Feed{
		ID:      "urn:bookshop:feed:/api/v1/opds",
		Title:   "BookShop",
		Updated: fixedTime,
		Kind:    k,
		Links: []Link{
			{Rel: "self", Href: "/api/v1/opds", Type: navType},
			{Rel: "start", Href: "/api/v1/opds", Type: navType},
		},
	}
}

func TestContentType(t *testing.T) {
	if got := ContentType(Navigation); got != navType {
		t.Errorf("navigation = %q, want %q", got, navType)
	}
	if got := ContentType(Acquisition); got != acqType {
		t.Errorf("acquisition = %q, want %q", got, acqType)
	}
}

func TestRenderAtomDeclaresXMLHeaderAndRoot(t *testing.T) {
	out, f := render(t, minimalFeed(Navigation))
	if !strings.HasPrefix(out, `<?xml version="1.0" encoding="UTF-8"?>`) {
		t.Errorf("missing XML declaration: %.80q", out)
	}
	if f.XMLName.Space != nsAtom {
		t.Errorf("root namespace = %q, want %q", f.XMLName.Space, nsAtom)
	}
	if f.ID != "urn:bookshop:feed:/api/v1/opds" || f.Title != "BookShop" {
		t.Errorf("id/title = %q/%q", f.ID, f.Title)
	}
}

func TestRenderAtomNamespacesDeclaredOnceOnFeed(t *testing.T) {
	feeds := map[string]Feed{
		"minimal": minimalFeed(Navigation),
		"populated": func() Feed {
			f := minimalFeed(Acquisition)
			f.Paging = NewPaging(0, 3)
			iss := fixedTime
			f.Entries = []Entry{{
				ID: "urn:bookshop:book:1", Title: "One", Updated: fixedTime,
				Authors: []string{"A", "B"}, Language: "en", Publisher: "P", Issued: &iss,
				Identifier: "urn:isbn:9780000000002", Categories: []string{"c"}, Summary: "s",
			}, {
				ID: "urn:bookshop:book:2", Title: "Two", Updated: fixedTime, Language: "de",
			}}
			return f
		}(),
	}
	for name, feed := range feeds {
		t.Run(name, func(t *testing.T) {
			out, _ := render(t, feed)
			for _, decl := range []string{
				`xmlns="` + nsAtom + `"`,
				`xmlns:dc="` + nsDC + `"`,
				`xmlns:opds="` + nsOPDS + `"`,
				`xmlns:opensearch="` + nsOpenSearch + `"`,
			} {
				if n := strings.Count(out, decl); n != 1 {
					t.Errorf("%s declared %d times, want 1", decl, n)
				}
			}
			if n := strings.Count(out, "xmlns"); n != 4 {
				t.Errorf("found %d namespace declarations, want exactly 4", n)
			}
			root := out[:strings.Index(out, ">\n")+1]
			if !strings.Contains(root, "<feed") || !strings.Contains(root, `xmlns:opensearch=`) {
				t.Errorf("namespaces must be declared on the <feed> start tag, got %q", root)
			}
		})
	}
}

func TestRenderAtomFeedAuthorIsBookShop(t *testing.T) {
	_, f := render(t, minimalFeed(Navigation))
	if len(f.Authors) != 1 || f.Authors[0] != "BookShop" {
		t.Errorf("feed author = %v, want [BookShop]", f.Authors)
	}
}

func TestRenderAtomEveryLinkRelAndAttribute(t *testing.T) {
	feed := minimalFeed(Acquisition)
	feed.Links = []Link{
		{Rel: "self", Href: "/api/v1/opds/books", Type: acqType},
		{Rel: "start", Href: "/api/v1/opds", Type: navType},
		{Rel: "up", Href: "/api/v1/opds", Type: navType},
		{Rel: "search", Href: "/api/v1/opds/search.xml", Type: "application/opensearchdescription+xml", Title: "Search"},
		{Rel: "first", Href: "/api/v1/opds/books?page=0", Type: acqType},
		{Rel: "previous", Href: "/api/v1/opds/books?page=0", Type: acqType},
		{Rel: "next", Href: "/api/v1/opds/books?page=2", Type: acqType},
		{Rel: "last", Href: "/api/v1/opds/books?page=9", Type: acqType},
	}
	feed.Entries = []Entry{{
		ID: "urn:bookshop:book:7", Title: "Seven", Updated: fixedTime,
		Links: []Link{
			{Rel: "http://opds-spec.org/acquisition", Href: "/api/v1/opds/books/7/files/3/download", Type: "application/epub+zip", Title: "EPUB", Length: 123456},
			{Rel: "http://opds-spec.org/image", Href: "/api/v1/opds/books/7/cover?v=1", Type: "image/jpeg"},
			{Rel: "http://opds-spec.org/image/thumbnail", Href: "/api/v1/opds/books/7/thumbnail?v=1", Type: "image/jpeg"},
		},
	}, {
		ID: "urn:bookshop:feed:/api/v1/opds/recent", Title: "Recently added", Updated: fixedTime, Content: "12 books",
		Links: []Link{
			{Rel: "subsection", Href: "/api/v1/opds/recent", Type: acqType},
			{Rel: "http://opds-spec.org/sort/new", Href: "/api/v1/opds/recent", Type: acqType},
		},
	}}
	_, f := render(t, feed)

	if len(f.Links) != len(feed.Links) {
		t.Fatalf("feed has %d links, want %d", len(f.Links), len(feed.Links))
	}
	for i, want := range feed.Links {
		got := f.Links[i]
		if got.Rel != want.Rel || got.Href != want.Href || got.Type != want.Type || got.Title != want.Title {
			t.Errorf("feed link %d = %+v, want %+v", i, got, want)
		}
		if got.Length != "" {
			t.Errorf("feed link %d has length %q, want none", i, got.Length)
		}
	}
	for ei, we := range feed.Entries {
		ge := f.Entries[ei]
		if len(ge.Links) != len(we.Links) {
			t.Fatalf("entry %d has %d links, want %d", ei, len(ge.Links), len(we.Links))
		}
		for i, want := range we.Links {
			got := ge.Links[i]
			if got.Rel != want.Rel || got.Href != want.Href || got.Type != want.Type || got.Title != want.Title {
				t.Errorf("entry %d link %d = %+v, want %+v", ei, i, got, want)
			}
		}
	}
	if got := f.Entries[0].Links[0].Length; got != "123456" {
		t.Errorf("acquisition length = %q, want 123456", got)
	}
	for _, l := range f.Entries[0].Links[1:] {
		if l.Length != "" {
			t.Errorf("link %s has length %q, want none", l.Rel, l.Length)
		}
	}
}

func TestRenderAtomEntryFields(t *testing.T) {
	issued := time.Date(2019, 11, 2, 23, 59, 59, 0, time.UTC)
	feed := minimalFeed(Acquisition)
	feed.Entries = []Entry{{
		ID: "urn:bookshop:book:42", Title: "Dune: Messiah", Updated: time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC),
		Authors: []string{"Frank Herbert", "Brian Herbert"}, Language: "en", Publisher: "Ace",
		Issued: &issued, Identifier: "urn:isbn:9780441172696", Categories: []string{"Science Fiction", "Classics"},
		Summary: "Dune #2. The story continues.",
	}}
	_, f := render(t, feed)
	e := f.Entries[0]
	if e.ID != "urn:bookshop:book:42" || e.Title != "Dune: Messiah" {
		t.Errorf("id/title = %q/%q", e.ID, e.Title)
	}
	if e.Updated != "2024-05-06T07:08:09Z" {
		t.Errorf("updated = %q", e.Updated)
	}
	if strings.Join(e.Authors, "|") != "Frank Herbert|Brian Herbert" {
		t.Errorf("authors = %v", e.Authors)
	}
	if len(e.Authors) != 2 {
		t.Errorf("author elements = %d, want one per author", len(e.Authors))
	}
	checks := map[string][]string{
		"dc:language":   e.Language,
		"dc:publisher":  e.Publisher,
		"dc:issued":     e.Issued,
		"dc:identifier": e.Identifier,
	}
	want := map[string]string{
		"dc:language":   "en",
		"dc:publisher":  "Ace",
		"dc:issued":     "2019-11-02",
		"dc:identifier": "urn:isbn:9780441172696",
	}
	for k, got := range checks {
		if len(got) != 1 || got[0] != want[k] {
			t.Errorf("%s = %v, want [%s]", k, got, want[k])
		}
	}
	if len(e.Categories) != 2 || e.Categories[0].Term != "Science Fiction" || e.Categories[1].Term != "Classics" {
		t.Errorf("categories = %+v", e.Categories)
	}
	if len(e.Summary) != 1 || e.Summary[0].Type != "text" || e.Summary[0].Value != "Dune #2. The story continues." {
		t.Errorf("summary = %+v", e.Summary)
	}
	if len(e.Content) != 0 {
		t.Errorf("acquisition entry without Content emitted content: %+v", e.Content)
	}
}

func TestRenderAtomOmitsEmptyOptionalEntryFields(t *testing.T) {
	feed := minimalFeed(Acquisition)
	feed.Entries = []Entry{{ID: "urn:bookshop:book:1", Title: "Bare", Updated: fixedTime}}
	out, f := render(t, feed)
	e := f.Entries[0]
	if len(e.Authors) != 0 {
		t.Errorf("authorless entry emitted %d author elements", len(e.Authors))
	}
	// Name-based decoding cannot see an empty <author/>; only the feed-level author may exist.
	entryXML := out[strings.Index(out, "<entry>"):]
	if strings.Contains(entryXML, "<author") {
		t.Errorf("authorless entry emitted an author element: %s", entryXML)
	}
	if len(e.Language)+len(e.Publisher)+len(e.Issued)+len(e.Identifier)+len(e.Categories)+len(e.Summary)+len(e.Content) != 0 {
		t.Errorf("empty optional fields were emitted: %+v", e)
	}
}

func TestRenderAtomNavigationEntryContent(t *testing.T) {
	feed := minimalFeed(Navigation)
	feed.Entries = []Entry{{
		ID: "urn:bookshop:author:3", Title: "Le Guin", Updated: fixedTime, Content: "12 books",
		Links: []Link{{Rel: "subsection", Href: "/api/v1/opds/authors/3", Type: acqType}},
	}}
	_, f := render(t, feed)
	c := f.Entries[0].Content
	if len(c) != 1 || c[0].Type != "text" || c[0].Value != "12 books" {
		t.Errorf("content = %+v, want one text element \"12 books\"", c)
	}
}

func TestRenderAtomPagingPresence(t *testing.T) {
	t.Run("nil paging emits no opensearch counters", func(t *testing.T) {
		out, f := render(t, minimalFeed(Navigation))
		if len(f.TotalResults)+len(f.ItemsPerPage)+len(f.StartIndex) != 0 {
			t.Errorf("counters emitted without paging: %+v", f)
		}
		for _, rel := range []string{`rel="first"`, `rel="previous"`, `rel="next"`, `rel="last"`} {
			if strings.Contains(out, rel) {
				t.Errorf("unpaged feed carries %s", rel)
			}
		}
	})
	t.Run("paging emits the three counters", func(t *testing.T) {
		feed := minimalFeed(Acquisition)
		feed.Paging = &Paging{TotalResults: 120, ItemsPerPage: 50, StartIndex: 51}
		_, f := render(t, feed)
		if len(f.TotalResults) != 1 || f.TotalResults[0] != "120" {
			t.Errorf("totalResults = %v", f.TotalResults)
		}
		if len(f.ItemsPerPage) != 1 || f.ItemsPerPage[0] != "50" {
			t.Errorf("itemsPerPage = %v", f.ItemsPerPage)
		}
		if len(f.StartIndex) != 1 || f.StartIndex[0] != "51" {
			t.Errorf("startIndex = %v", f.StartIndex)
		}
	})
	t.Run("empty page past the end keeps correct totals", func(t *testing.T) {
		feed := minimalFeed(Acquisition)
		feed.Paging = NewPaging(9, 120)
		_, f := render(t, feed)
		if len(f.Entries) != 0 {
			t.Errorf("entries = %d, want 0", len(f.Entries))
		}
		if len(f.TotalResults) != 1 || f.TotalResults[0] != "120" {
			t.Errorf("totalResults = %v, want [120]", f.TotalResults)
		}
	})
}

func TestRenderAtomTimesAreUTCRFC3339(t *testing.T) {
	zone := time.FixedZone("CEST", 2*3600)
	feed := minimalFeed(Navigation)
	feed.Updated = time.Date(2024, 7, 1, 10, 30, 0, 0, zone)
	_, f := render(t, feed)
	if f.Updated != "2024-07-01T08:30:00Z" {
		t.Errorf("updated = %q, want 2024-07-01T08:30:00Z", f.Updated)
	}
}

func TestRenderAtomIsDeterministic(t *testing.T) {
	feed := minimalFeed(Acquisition)
	feed.Paging = NewPaging(0, 2)
	feed.Entries = []Entry{
		{ID: "urn:bookshop:book:1", Title: "One", Updated: fixedTime, Authors: []string{"A"}, Categories: []string{"x", "y"}},
		{ID: "urn:bookshop:book:2", Title: "Two", Updated: fixedTime},
	}
	first, err := RenderAtom(feed)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		again, err := RenderAtom(feed)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(first, again) {
			t.Fatalf("render %d differs from the first", i)
		}
	}
	zero := minimalFeed(Navigation)
	zero.Updated = time.Time{}
	a, _ := RenderAtom(zero)
	b, _ := RenderAtom(zero)
	if len(a) == 0 || !bytes.Equal(a, b) {
		t.Error("zero-time feed must render identically twice")
	}
}

func TestPackageUsesNoClockAndNoThirdPartyImports(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(src, []byte("time.Now(")) || bytes.Contains(src, []byte("time.Since(")) {
			t.Errorf("%s reads the clock; output must be deterministic", name)
		}
		for line := range strings.SplitSeq(string(src), "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, `"`) || !strings.HasSuffix(line, `"`) {
				continue
			}
			first := strings.SplitN(strings.Trim(line, `"`), "/", 2)[0]
			if strings.Contains(first, ".") {
				t.Errorf("%s imports non-stdlib package %s (NFR-03)", name, line)
			}
		}
	}
}

func TestRenderAtomStripsInvalidXMLCharactersEverywhere(t *testing.T) {
	bad := "\x00\x01\x08\x0b\x0c\x0e\x1f￾￿\xff\xc3"
	feed := minimalFeed(Acquisition)
	feed.Title = "Feed" + bad + "Title"
	feed.Entries = []Entry{{
		ID: "urn:bookshop:book:1", Title: "T" + bad + "itle", Updated: fixedTime,
		Authors: []string{"Au" + bad + "thor"}, Publisher: "Pu" + bad + "b", Language: "e" + bad + "n",
		Categories: []string{"Ca" + bad + "t"}, Summary: "Su" + bad + "mm",
		Links: []Link{{Rel: "http://opds-spec.org/image", Href: "/a" + bad + "b", Type: "image/jpeg", Title: "Ti" + bad + "tle"}},
	}}
	out, f := render(t, feed)
	if !utf8.ValidString(out) {
		t.Error("output is not valid UTF-8")
	}
	e := f.Entries[0]
	if f.Title != "FeedTitle" || e.Title != "Title" || e.Authors[0] != "Author" || e.Publisher[0] != "Pub" ||
		e.Language[0] != "en" || e.Categories[0].Term != "Cat" || e.Summary[0].Value != "Summ" ||
		e.Links[0].Href != "/ab" || e.Links[0].Title != "Title" {
		t.Errorf("fields were not cleaned: feed title %q, entry %+v", f.Title, e)
	}
}

func TestRenderAtomEscapesMarkupInMetadata(t *testing.T) {
	feed := minimalFeed(Acquisition)
	feed.Entries = []Entry{{
		ID: "urn:bookshop:book:1", Title: `A & B <script>alert("x")</script>`, Updated: fixedTime,
		Summary: "]]> & <b>",
	}}
	out, f := render(t, feed)
	if strings.Contains(out, "<script>") {
		t.Error("title markup was not escaped")
	}
	if f.Entries[0].Title != `A & B <script>alert("x")</script>` || f.Entries[0].Summary[0].Value != "]]> & <b>" {
		t.Errorf("round trip failed: %+v", f.Entries[0])
	}
}

func TestRenderOpenSearchTemplate(t *testing.T) {
	out, err := RenderOpenSearch("/api/v1/opds")
	if err != nil {
		t.Fatalf("RenderOpenSearch: %v", err)
	}
	if !bytes.HasPrefix(out, []byte(`<?xml version="1.0" encoding="UTF-8"?>`)) {
		t.Errorf("missing XML declaration: %.80q", out)
	}
	var d struct {
		XMLName   xml.Name `xml:"http://a9.com/-/spec/opensearch/1.1/ OpenSearchDescription"`
		ShortName string   `xml:"ShortName"`
		URLs      []struct {
			Type     string `xml:"type,attr"`
			Template string `xml:"template,attr"`
		} `xml:"Url"`
	}
	if err := xml.Unmarshal(out, &d); err != nil {
		t.Fatalf("not a well-formed OpenSearch description: %v\n%s", err, out)
	}
	if d.ShortName == "" {
		t.Error("ShortName is empty")
	}
	if len(d.URLs) != 1 {
		t.Fatalf("Url elements = %d, want 1", len(d.URLs))
	}
	if d.URLs[0].Type != acqType {
		t.Errorf("Url type = %q, want %q", d.URLs[0].Type, acqType)
	}
	const want = "/api/v1/opds/search?q={searchTerms}&page={startPage?}"
	if d.URLs[0].Template != want {
		t.Errorf("template = %q, want %q", d.URLs[0].Template, want)
	}
	if !strings.Contains(string(out), "&amp;page=") {
		t.Error("the ampersand in the template must be escaped in the XML source")
	}
}
