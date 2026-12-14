package googlebooks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
	"github.com/bookshop-app/bookshop/internal/metadata/provider/providertest"
)

// testKey is a fake API key. Assertions report "key leaked" without printing
// the text that contained it.
const testKey = "AIzaFAKE-test-key_0123456789secret"

const (
	isbnQ = "isbn:9780547928227"
	textQ = `intitle:"Dune" inauthor:"Frank Herbert"`
)

func fixture(name string) string { return filepath.Join("testdata", name) }

func route(path string, q map[string]string, status int, file string) providertest.Route {
	return providertest.Route{Path: path, Query: q, Status: status, File: fixture(file)}
}

// newClient builds an adapter whose API base is srv and whose transport only
// dials loopback.
func newClient(t *testing.T, srv *providertest.Server, key string, o Options) *Client {
	t.Helper()
	if o.BaseURL == "" {
		o.BaseURL = srv.URL
	}
	hc := provider.NewHTTPClient(provider.HTTPOptions{Base: srv.Transport(t)})
	c, err := New(hc, key, o)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func noLeak(t *testing.T, what, s string) {
	t.Helper()
	if strings.Contains(s, testKey) {
		t.Errorf("%s: key leaked", what)
	}
}

func str(c provider.Candidate, g metadata.Group) string { return c.Values[g].Str }

func list(c provider.Candidate, g metadata.Group) []string { return c.Values[g].List }

func TestSearchISBNMapsVolume(t *testing.T) {
	srv := providertest.NewServer(t, route("/books/v1/volumes", map[string]string{"q": isbnQ}, 200, "volumes-isbn-hit.json"))
	c := newClient(t, srv, testKey, Options{})

	got, err := c.Search(context.Background(), provider.Query{ISBN: "0-547-92822-X", Title: "ignored"}, 5)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("candidates = %d, want 1", len(got))
	}
	h := got[0]
	if h.Provider != provider.GoogleBooks || h.ExternalID != "hbT1kQAAQBAJ" {
		t.Fatalf("id = %s/%s", h.Provider, h.ExternalID)
	}
	want := map[metadata.Group]string{
		metadata.GroupTitle:         "The Hobbit",
		metadata.GroupSubtitle:      "Or, There and Back Again",
		metadata.GroupPublisher:     "Houghton Mifflin Harcourt",
		metadata.GroupPublishedDate: "2012-09-18",
		metadata.GroupISBN:          "9780547928227",
		metadata.GroupPageCount:     "300",
		metadata.GroupLanguage:      "en",
		metadata.GroupDescription:   "A reluctant hobbit is swept into a quest for treasure.\nFixture excerpt & test text.\nSecond line.",
	}
	for g, w := range want {
		if s := str(h, g); s != w {
			t.Errorf("%s = %q, want %q", g, s, w)
		}
	}
	if a := list(h, metadata.GroupAuthors); !reflect.DeepEqual(a, []string{"J. R. R. Tolkien"}) {
		t.Errorf("authors = %q", a)
	}
	if cats := list(h, metadata.GroupCategories); !reflect.DeepEqual(cats, []string{"Juvenile Fiction / Fantasy & Magic"}) {
		t.Errorf("categories = %q", cats)
	}
	if h.Has(metadata.GroupSeries) || h.Has(metadata.GroupTags) || h.Has(metadata.GroupCover) {
		t.Errorf("unexpected groups: %v", h.Values)
	}
	wantCover := "https://books.google.com/books/content?id=hbT1kQAAQBAJ&img=1&printsec=frontcover&source=gbs_api&zoom=1"
	if h.CoverURL != wantCover {
		t.Errorf("cover = %q, want %q", h.CoverURL, wantCover)
	}
	for g, v := range h.Values {
		if v.IsEmpty() {
			t.Errorf("group %s present but empty (absence must be used)", g)
		}
		if _, err := mustLookup(t, g).Validate(v); err != nil {
			t.Errorf("group %s fails engine validation: %v", g, err)
		}
	}

	reqs := srv.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d", len(reqs))
	}
	q := reqs[0].URL.Query()
	if q.Get("maxResults") != "5" || q.Get("printType") != "books" || q.Has("langRestrict") {
		t.Errorf("query params wrong: maxResults=%s printType=%s", q.Get("maxResults"), q.Get("printType"))
	}
	if q.Get(provider.GoogleBooksKeyParam) != testKey {
		t.Errorf("server did not receive the key")
	}
	if reqs[0].UserAgent != provider.DefaultUserAgent {
		t.Errorf("User-Agent = %q", reqs[0].UserAgent)
	}
}

func mustLookup(t *testing.T, g metadata.Group) metadata.Field {
	t.Helper()
	f, ok := metadata.Lookup(g)
	if !ok {
		t.Fatalf("unknown group %s", g)
	}
	return f
}

func TestSearchTextCapsAndMapsEdgeCases(t *testing.T) {
	srv := providertest.NewServer(t,
		route("/books/v1/volumes", map[string]string{"q": textQ, "maxResults": "5"}, 200, "volumes-search.json"),
		route("/books/v1/volumes", map[string]string{"q": textQ, "maxResults": "2"}, 200, "volumes-search.json"),
	)
	c := newClient(t, srv, "", Options{})

	got, err := c.Search(context.Background(), provider.Query{Title: ` "Dune": `, Authors: []string{" ", "Frank  Herbert"}, Language: "EN"}, 0)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	ids := make([]string, len(got))
	for i, cand := range got {
		ids[i] = cand.ExternalID
	}
	wantIDs := []string{"dUNEaQAAQBAJ", "dUNE2bBBQBAJ", "dUNE3cCCQBAJ", "dUNE4dDDQBAJ", "dUNE5eEEQBAJ"}
	if !reflect.DeepEqual(ids, wantIDs) {
		t.Fatalf("ids = %q, want %q (cap %d, bad id skipped)", ids, wantIDs, provider.MaxCandidates)
	}

	first := got[0]
	if str(first, metadata.GroupPublishedDate) != "1990-09-01" || str(first, metadata.GroupISBN) != "9780441172719" {
		t.Errorf("first: date=%q isbn=%q", str(first, metadata.GroupPublishedDate), str(first, metadata.GroupISBN))
	}
	if !strings.HasPrefix(first.CoverURL, "https://books.google.com/books/content?") {
		t.Errorf("first cover = %q", first.CoverURL)
	}

	sparse := got[1]
	if str(sparse, metadata.GroupISBN) != "9780441013593" {
		t.Errorf("ISBN-10 not converted: %q", str(sparse, metadata.GroupISBN))
	}
	for _, g := range []metadata.Group{metadata.GroupAuthors, metadata.GroupDescription, metadata.GroupPublisher,
		metadata.GroupPublishedDate, metadata.GroupPageCount, metadata.GroupLanguage, metadata.GroupCategories} {
		if sparse.Has(g) {
			t.Errorf("sparse volume has %s", g)
		}
	}
	if sparse.CoverURL != "" {
		t.Errorf("sparse cover = %q", sparse.CoverURL)
	}

	messiah := got[2]
	if a := list(messiah, metadata.GroupAuthors); !reflect.DeepEqual(a, []string{"Frank Herbert"}) {
		t.Errorf("authors not de-duplicated: %q", a)
	}
	if str(messiah, metadata.GroupPublishedDate) != "1969-10-15" {
		t.Errorf("RFC 3339 date = %q", str(messiah, metadata.GroupPublishedDate))
	}
	if messiah.CoverURL != "" || messiah.Has(metadata.GroupPageCount) || messiah.Has(metadata.GroupLanguage) {
		t.Errorf("non-Google cover, zero pages or empty language kept: %q %v", messiah.CoverURL, messiah.Values)
	}

	graphic := got[3]
	cats := list(graphic, metadata.GroupCategories)
	if len(cats) != MaxCategories || cats[0] != "Comics & Graphic Novels / Science Fiction" || cats[2] != "Fiction / Science Fiction / Space Opera" {
		t.Errorf("categories (cap %d, case-insensitive de-dup) = %q", MaxCategories, cats)
	}
	if graphic.Has(metadata.GroupISBN) || graphic.Has(metadata.GroupPublishedDate) {
		t.Errorf("invalid ISBN or date kept: %v", graphic.Values)
	}
	if str(graphic, metadata.GroupLanguage) != "en-GB" {
		t.Errorf("language = %q", str(graphic, metadata.GroupLanguage))
	}

	q := srv.Requests()[0].URL.Query()
	if q.Get("langRestrict") != "en" || q.Has(provider.GoogleBooksKeyParam) {
		t.Errorf("langRestrict=%q key present=%v", q.Get("langRestrict"), q.Has(provider.GoogleBooksKeyParam))
	}

	two, err := c.Search(context.Background(), provider.Query{Title: "Dune", Authors: []string{"Frank Herbert"}}, 2)
	if err != nil || len(two) != 2 {
		t.Fatalf("limit 2: %d, %v", len(two), err)
	}
}

func TestSearchFallsBackFromISBNToText(t *testing.T) {
	srv := providertest.NewServer(t,
		route("/books/v1/volumes", map[string]string{"q": "isbn:9780441172719"}, 200, "volumes-empty.json"),
		route("/books/v1/volumes", map[string]string{"q": textQ}, 200, "volumes-search.json"),
	)
	c := newClient(t, srv, "", Options{})
	got, err := c.Search(context.Background(), provider.Query{ISBN: "9780441172719", Title: "Dune", Authors: []string{"Frank Herbert"}}, 1)
	if err != nil || len(got) != 1 || got[0].ExternalID != "dUNEaQAAQBAJ" {
		t.Fatalf("got %v, %v", got, err)
	}
	if n := len(srv.Requests()); n != 2 {
		t.Errorf("requests = %d, want 2", n)
	}
}

func TestSearchNoHit(t *testing.T) {
	srv := providertest.NewServer(t,
		route("/books/v1/volumes", map[string]string{"q": isbnQ}, 200, "volumes-empty.json"),
		route("/books/v1/volumes", map[string]string{"q": `intitle:"Nothing"`}, 404, "error-404.json"),
	)
	c := newClient(t, srv, "", Options{})
	for name, q := range map[string]provider.Query{
		"empty list":     {ISBN: "9780547928227"},
		"404 is no hit":  {Title: "Nothing"},
		"nothing to ask": {ISBN: "not an isbn", Title: ` " : `},
	} {
		got, err := c.Search(context.Background(), q, 5)
		if err != nil || got == nil || len(got) != 0 {
			t.Errorf("%s: got %v (nil=%v), %v", name, got, got == nil, err)
		}
	}
	if n := len(srv.Requests()); n != 2 {
		t.Errorf("requests = %d, want 2 (an empty query sends nothing)", n)
	}
}

func TestFetch(t *testing.T) {
	srv := providertest.NewServer(t,
		route("/books/v1/volumes/hbT1kQAAQBAJ", nil, 200, "volume-hbT1kQAAQBAJ.json"),
		route("/books/v1/volumes/mISSINGAAQBA", nil, 404, "error-404.json"),
		route("/books/v1/volumes/nOIDxxAAQBAJ", nil, 200, "volume-no-id.json"),
	)
	c := newClient(t, srv, testKey, Options{})

	got, err := c.Fetch(context.Background(), "hbT1kQAAQBAJ")
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if str(got, metadata.GroupTitle) != "The Hobbit" || str(got, metadata.GroupDescription) != "A reluctant hobbit is swept into a quest for treasure.\nFixture excerpt." {
		t.Errorf("title=%q description=%q", str(got, metadata.GroupTitle), str(got, metadata.GroupDescription))
	}
	if cats := list(got, metadata.GroupCategories); len(cats) != 2 {
		t.Errorf("categories = %q", cats)
	}
	// Largest image wins; edge=curl is dropped; http is upgraded.
	wantCover := "https://books.google.com/books/publisher/content?id=hbT1kQAAQBAJ&img=1&imgtk=AFLRE7&printsec=frontcover&source=gbs_api&zoom=4"
	if got.CoverURL != wantCover {
		t.Errorf("cover = %q, want %q", got.CoverURL, wantCover)
	}

	if _, err := c.Fetch(context.Background(), "mISSINGAAQBA"); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("404: %v", err)
	}
	if _, err := c.Fetch(context.Background(), "nOIDxxAAQBAJ"); err == nil || errors.Is(err, provider.ErrNotFound) {
		t.Errorf("volume without id: %v", err)
	}
	before := len(srv.Requests())
	for _, id := range []string{"", "short", "hbT1kQAAQBA/", "../../../etc", "hbT1kQAAQBAJ?", "hbT1kQAAQBAJx", "hbT1kQAAQB%4A", "hbT1kQAAQB A"} {
		_, err := c.Fetch(context.Background(), id)
		if !errors.Is(err, ErrInvalidID) || !errors.Is(err, provider.ErrNotFound) {
			t.Errorf("Fetch(%q) = %v, want ErrInvalidID", id, err)
		}
	}
	if after := len(srv.Requests()); after != before {
		t.Errorf("an invalid id reached the server (%d requests)", after-before)
	}
}

// TestErrorMappingThroughGuarded checks the codes Guarded derives from the
// adapter's errors: 429 and over-quota 403 are rate_limited.
func TestErrorMappingThroughGuarded(t *testing.T) {
	cases := []struct {
		file       string
		status     int
		wantCode   string
		wantStatus int
	}{
		{"error-429.json", 429, provider.CodeRateLimited, 429},
		{"error-403-daily.json", 403, provider.CodeRateLimited, 429},
		{"error-403-ratelimit-details.json", 403, provider.CodeRateLimited, 429},
		{"error-403-forbidden.json", 403, provider.CodeHTTPStatus, 403},
		{"error-500.json", 500, provider.CodeHTTPStatus, 500},
		{"malformed.json", 200, provider.CodeBadResponse, 0},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			srv := providertest.NewServer(t,
				route("/books/v1/volumes", map[string]string{"q": isbnQ}, tc.status, tc.file),
				route("/books/v1/volumes/hbT1kQAAQBAJ", nil, tc.status, tc.file),
			)
			c := newClient(t, srv, testKey, Options{})

			// The adapter itself returns a plain StatusError for statuses.
			_, rawErr := c.Fetch(context.Background(), "hbT1kQAAQBAJ")
			var se *provider.StatusError
			if tc.wantStatus != 0 && (!errors.As(rawErr, &se) || se.Status != tc.wantStatus) {
				t.Errorf("raw error = %v, want status %d", rawErr, tc.wantStatus)
			}

			var logs bytes.Buffer
			g := provider.Guard(c, provider.GuardOptions{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
			_, err := g.Search(context.Background(), provider.Query{ISBN: "9780547928227"}, 5)
			var pe *provider.Error
			if !errors.As(err, &pe) || pe.Code != tc.wantCode || pe.Status != tc.wantStatus || !errors.Is(err, provider.ErrUnavailable) {
				t.Fatalf("guarded error = %v, want code %s status %d", err, tc.wantCode, tc.wantStatus)
			}
			noLeak(t, "raw error", fmt.Sprintf("%+v", rawErr))
			noLeak(t, "guarded error", fmt.Sprintf("%+v", err))
			noLeak(t, "log", logs.String())
			if !strings.Contains(logs.String(), tc.wantCode) {
				t.Errorf("log does not name the code %s", tc.wantCode)
			}
			for _, r := range srv.Requests() {
				if r.URL.Query().Get(provider.GoogleBooksKeyParam) != testKey {
					t.Errorf("server did not receive the key")
				}
			}
		})
	}
}

func TestKeyNeverInTransportErrors(t *testing.T) {
	srv := providertest.NewServer(t)
	c := newClient(t, srv, testKey, Options{})
	srv.Close() // connection refused on loopback

	_, err := c.Search(context.Background(), provider.Query{ISBN: "9780547928227"}, 5)
	if err == nil {
		t.Fatal("want an error from a closed server")
	}
	noLeak(t, "search error", fmt.Sprintf("%+v %#v", err, err))
	var ue *url.Error
	if errors.As(err, &ue) {
		noLeak(t, "url.Error URL", ue.URL)
	}

	var logs bytes.Buffer
	g := provider.Guard(c, provider.GuardOptions{Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
	_, gerr := g.Fetch(context.Background(), "hbT1kQAAQBAJ")
	var pe *provider.Error
	if !errors.As(gerr, &pe) || pe.Code != provider.CodeNetwork {
		t.Errorf("guarded = %v, want %s", gerr, provider.CodeNetwork)
	}
	noLeak(t, "guarded error", gerr.Error())
	noLeak(t, "log", logs.String())
}

func TestAPIRedirectOffHostRefused(t *testing.T) {
	srv := providertest.NewServer(t,
		providertest.Route{Path: "/books/v1/volumes/hbT1kQAAQBAJ", Status: http.StatusFound,
			Header: map[string]string{"Location": "https://evil.example/steal"}},
		providertest.Route{Path: "/books/v1/volumes/lOOPxxAAQBAJ", Status: http.StatusFound,
			Header: map[string]string{"Location": "/books/v1/volumes/lOOPxxAAQBAJ"}},
	)
	c := newClient(t, srv, testKey, Options{})
	_, err := c.Fetch(context.Background(), "hbT1kQAAQBAJ")
	if !errors.Is(err, ErrRedirectRefused) {
		t.Errorf("off-host redirect: %v", err)
	}
	noLeak(t, "redirect error", fmt.Sprintf("%+v", err))
	_, err = c.Fetch(context.Background(), "lOOPxxAAQBAJ")
	if !errors.Is(err, ErrRedirectRefused) {
		t.Errorf("redirect loop: %v", err)
	}
	if n := len(srv.Requests()); n != 1+maxRedirects {
		t.Errorf("requests = %d, want %d", n, 1+maxRedirects)
	}
}

func TestFactory(t *testing.T) {
	srv := providertest.NewServer(t, route("/books/v1/volumes", map[string]string{"q": isbnQ}, 200, "volumes-isbn-hit.json"))
	hc := provider.NewHTTPClient(provider.HTTPOptions{Base: srv.Transport(t)})

	var f provider.Factory = NewFactory(Options{BaseURL: srv.URL + "/"})
	p, err := f(provider.ProviderSettings{ID: provider.GoogleBooks, Enabled: true, APIKey: testKey}, hc)
	if err != nil || p.ID() != provider.GoogleBooks {
		t.Fatalf("factory: %v", err)
	}
	if _, err := p.Search(context.Background(), provider.Query{ISBN: "9780547928227"}, 5); err != nil {
		t.Fatalf("Search: %v", err)
	}
	if srv.Requests()[0].URL.Query().Get(provider.GoogleBooksKeyParam) != testKey {
		t.Errorf("factory did not apply the key")
	}
	if _, ok := hc.Transport.(*provider.KeyTransport); ok {
		t.Errorf("factory mutated the shared client")
	}

	f = Factory
	d, err := f(provider.ProviderSettings{ID: provider.GoogleBooks}, hc)
	if err != nil {
		t.Fatalf("default factory: %v", err)
	}
	if dc := d.(*Client); dc.base.String() != DefaultBaseURL || !reflect.DeepEqual(dc.coverHosts, DefaultCoverHosts) {
		t.Errorf("default base %q hosts %q", dc.base, dc.coverHosts)
	}

	if _, err := New(nil, "", Options{}); err == nil {
		t.Error("nil client accepted")
	}
	for _, bad := range []string{"ftp://x", "https://", "https://u:p@h", "https://h/?a=b", "://bad"} {
		if _, err := New(hc, testKey, Options{BaseURL: bad}); err == nil {
			t.Errorf("base %q accepted", bad)
		} else {
			noLeak(t, "New error", err.Error())
		}
	}
}

// ---- covers ----------------------------------------------------------------

var jpeg = []byte("\xff\xd8\xff\xe0fake-jpeg-bytes")

func coverRoutes(extra ...providertest.Route) []providertest.Route {
	big := bytes.Repeat([]byte{'x'}, MaxCoverBytes+1)
	exact := bytes.Repeat([]byte{'y'}, MaxCoverBytes)
	return append([]providertest.Route{
		{Path: "/books/content", Query: map[string]string{"id": "hbT1kQAAQBAJ"}, Body: jpeg, Header: map[string]string{"Content-Type": "image/jpeg"}},
		{Path: "/books/content", Query: map[string]string{"id": "cOVR1aAAQBAJ"}, Body: jpeg, Header: map[string]string{"Content-Type": "image/jpeg"}},
		{Path: "/big-chunked", Body: big},
		{Path: "/big-declared", Body: big, Header: map[string]string{"Content-Length": strconv.Itoa(len(big))}},
		{Path: "/exact", Body: exact},
		{Path: "/missing", Status: http.StatusNotFound},
		{Path: "/hop", Status: http.StatusFound, Header: map[string]string{"Location": "/books/content?id=hbT1kQAAQBAJ"}},
		{Path: "/escape", Status: http.StatusFound, Header: map[string]string{"Location": "https://evil.example/x.jpg"}},
		{Path: "/downgrade", Status: http.StatusFound, Header: map[string]string{"Location": "http://books.google.com/x.jpg"}},
		{Path: "/loop", Status: http.StatusFound, Header: map[string]string{"Location": "/loop"}},
	}, extra...)
}

func readAll(rc io.ReadCloser, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func TestFetchCover(t *testing.T) {
	srv := providertest.NewTLSServer(t, coverRoutes()...)
	// The TLS server is the API base, so its host joins the allowlist.
	c := newClient(t, srv, testKey, Options{})
	ctx := context.Background()
	cand := func(u string) provider.Candidate {
		return provider.Candidate{Provider: provider.GoogleBooks, ExternalID: "hbT1kQAAQBAJ", CoverURL: u}
	}

	b, err := readAll(c.FetchCover(ctx, cand(srv.URL+"/books/content?id=hbT1kQAAQBAJ&zoom=1")))
	if err != nil || !bytes.Equal(b, jpeg) {
		t.Fatalf("cover = %q, %v", b, err)
	}
	b, err = readAll(c.FetchCover(ctx, cand(srv.URL+"/hop")))
	if err != nil || !bytes.Equal(b, jpeg) {
		t.Errorf("same-host redirect: %q, %v", b, err)
	}
	b, err = readAll(c.FetchCover(ctx, cand(srv.URL+"/exact")))
	if err != nil || len(b) != MaxCoverBytes {
		t.Errorf("exactly %d bytes: got %d, %v", MaxCoverBytes, len(b), err)
	}
	for _, r := range srv.Requests() {
		if r.URL.Query().Has(provider.GoogleBooksKeyParam) {
			t.Errorf("cover request %s carried the key", r.URL.Path)
		}
	}

	host := strings.TrimPrefix(srv.URL, "https://")
	refused := map[string]string{
		"plain http":          "http://" + host + "/books/content?id=hbT1kQAAQBAJ",
		"host off allowlist":  "https://evil.example/cover.jpg",
		"allowlisted no port": "https://127.0.0.1/cover.jpg",
		"userinfo":            "https://user:pw@" + host + "/books/content?id=hbT1kQAAQBAJ",
		"scheme":              "ftp://" + host + "/x",
		"unparsable":          "https://[::1/x",
		"redirect escapes":    srv.URL + "/escape",
		"redirect downgrades": srv.URL + "/downgrade",
		"redirect loop":       srv.URL + "/loop",
	}
	for name, u := range refused {
		if _, err := readAll(c.FetchCover(ctx, cand(u))); !errors.Is(err, ErrCoverRefused) {
			t.Errorf("%s: %v, want ErrCoverRefused", name, err)
		}
	}

	if _, err := readAll(c.FetchCover(ctx, cand(srv.URL+"/big-declared"))); !errors.Is(err, ErrCoverTooLarge) {
		t.Errorf("declared oversize: %v", err)
	}
	if _, err := readAll(c.FetchCover(ctx, cand(srv.URL+"/big-chunked"))); !errors.Is(err, ErrCoverTooLarge) {
		t.Errorf("streamed oversize: %v", err)
	}
	if _, err := readAll(c.FetchCover(ctx, cand(srv.URL+"/missing"))); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("404: %v", err)
	}
	if _, err := c.FetchCover(ctx, provider.Candidate{}); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("no cover, no id: %v", err)
	}
	if _, err := c.FetchCover(ctx, provider.Candidate{ExternalID: "bad"}); !errors.Is(err, ErrInvalidID) {
		t.Errorf("bad id: %v", err)
	}
}

// TestFetchCoverByExternalID resolves the cover through Fetch: the API call
// carries the key, the image request does not.
func TestFetchCoverByExternalID(t *testing.T) {
	coverSrv := providertest.NewTLSServer(t, coverRoutes()...)
	tmpl, err := os.ReadFile(fixture("volume-cover-template.json"))
	if err != nil {
		t.Fatal(err)
	}
	apiSrv := providertest.NewServer(t,
		providertest.Route{Path: "/books/v1/volumes/cOVR1aAAQBAJ", Body: bytes.ReplaceAll(tmpl, []byte("{{COVER_BASE}}"), []byte(coverSrv.URL))},
		route("/books/v1/volumes/nOCV1aAAQBAJ", nil, 200, "volume-no-cover.json"),
		route("/books/v1/volumes/eRRxxxAAQBAJ", nil, 429, "error-429.json"),
	)
	// coverSrv's transport trusts its certificate and also reaches the plain
	// API server on loopback.
	hc := provider.NewHTTPClient(provider.HTTPOptions{Base: coverSrv.Transport(t)})
	c, err := New(hc, testKey, Options{BaseURL: apiSrv.URL, CoverHosts: []string{strings.TrimPrefix(coverSrv.URL, "https://")}})
	if err != nil {
		t.Fatal(err)
	}
	g := provider.Guard(c, provider.GuardOptions{})
	b, err := readAll(g.FetchCover(context.Background(), provider.Candidate{ExternalID: "cOVR1aAAQBAJ"}))
	if err != nil || !bytes.Equal(b, jpeg) {
		t.Fatalf("cover = %q, %v", b, err)
	}
	if q := apiSrv.Requests()[0].URL.Query(); q.Get(provider.GoogleBooksKeyParam) != testKey {
		t.Errorf("API request lacked the key")
	}
	creqs := coverSrv.Requests()
	if len(creqs) != 1 || creqs[0].URL.Query().Has(provider.GoogleBooksKeyParam) || creqs[0].URL.Query().Has("edge") {
		t.Errorf("cover requests = %d (key or edge sent)", len(creqs))
	}
	if creqs[0].Header.Get("Accept") != "image/*" {
		t.Errorf("Accept = %q", creqs[0].Header.Get("Accept"))
	}

	if _, err := c.FetchCover(context.Background(), provider.Candidate{ExternalID: "nOCV1aAAQBAJ"}); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("volume without cover: %v", err)
	}
	var se *provider.StatusError
	if _, err := c.FetchCover(context.Background(), provider.Candidate{ExternalID: "eRRxxxAAQBAJ"}); !errors.As(err, &se) || se.Status != 429 {
		t.Errorf("fetch failure: %v", err)
	}
}

func TestFetchCoverHTTPOverride(t *testing.T) {
	srv := providertest.NewServer(t, coverRoutes()...)
	c := newClient(t, srv, "", Options{AllowHTTPCovers: true})
	b, err := readAll(c.FetchCover(context.Background(), provider.Candidate{CoverURL: srv.URL + "/books/content?id=hbT1kQAAQBAJ"}))
	if err != nil || !bytes.Equal(b, jpeg) {
		t.Fatalf("http override: %q, %v", b, err)
	}
	// With the override, imageLinks keep http and only allowlisted hosts pass.
	links := map[string]string{"thumbnail": srv.URL + "/c?id=1&edge=curl", "large": "http://evil.example/c"}
	if got := c.coverURL(links); got != srv.URL+"/c?id=1" {
		t.Errorf("coverURL = %q", got)
	}
	if got := c.coverURL(map[string]string{"small": "http://[bad", "thumbnail": " "}); got != "" {
		t.Errorf("coverURL(bad) = %q", got)
	}
}

// ---- unit helpers ----------------------------------------------------------

func TestCappedReader(t *testing.T) {
	r := &capped{rc: io.NopCloser(strings.NewReader("0123456789AB")), left: 10}
	b, err := io.ReadAll(r)
	if !errors.Is(err, ErrCoverTooLarge) || len(b) > 10 {
		t.Errorf("over limit: %q, %v", b, err)
	}
	if _, err := r.Read(make([]byte, 4)); !errors.Is(err, ErrCoverTooLarge) {
		t.Errorf("read after overflow: %v", err)
	}
	ok := &capped{rc: io.NopCloser(strings.NewReader("0123456789")), left: 10}
	if b, err := io.ReadAll(ok); err != nil || string(b) != "0123456789" {
		t.Errorf("at limit: %q, %v", b, err)
	}
	if err := ok.Close(); err != nil {
		t.Error(err)
	}
}

func TestStripHTML(t *testing.T) {
	cases := map[string]string{
		"plain":                          "plain",
		"<p>One</p><p>Two</p>":           "One\nTwo",
		"a<br/>b<BR>c":                   "a\nb\nc",
		"<b>bold</b> &amp; <i>it</i>":    "bold & it",
		"&lt;script&gt;x&lt;/script&gt;": "<script>x</script>",
		"x <!-- hidden --> y":            "x y",
		"x <!-- unterminated":            "x",
		`<a href="a>b">link</a>`:         "link",
		"a < b and c<":                   "a < b and c<",
		"<div>  spaced \t out </div><ul><li>i</li></ul>": "spaced out\ni",
		"open <span": "open",
		"<?xml x?>t": "t",
	}
	for in, want := range cases {
		if got := StripHTML(in); got != want {
			t.Errorf("StripHTML(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHelpers(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "1965": "1965-01-01", "1965-08": "1965-08-01", "1965-08-01": "1965-08-01",
		"1965-08-01T10:00:00Z": "1965-08-01", "1965-08-01T10:00:00": "1965-08-01", "1965-13": "1965-01-01",
		"196?": "", "garbage": "",
	} {
		if got := publishedDate(in); got != want {
			t.Errorf("publishedDate(%q) = %q, want %q", in, got, want)
		}
	}
	if got := truncate("  héllo wörld  ", 5); got != "héllo" {
		t.Errorf("truncate = %q", got)
	}
	if got := phrase(` a "b" \c:d  `); got != "a b c d" {
		t.Errorf("phrase = %q", got)
	}
	if got := textQuery(provider.Query{Authors: []string{"Herbert"}}); got != `inauthor:"Herbert"` {
		t.Errorf("author-only query = %q", got)
	}
	if got := cleanList([]string{"a", " A ", "", "b  c", "d"}, 2); !reflect.DeepEqual(got, []string{"a", "b c"}) {
		t.Errorf("cleanList = %q", got)
	}
	if got := isbnTerm("978-0-547-92822-7"); got != "9780547928227" {
		t.Errorf("isbnTerm = %q", got)
	}
	if !ValidVolumeID("hbT1kQAAQBAJ") || ValidVolumeID("hbT1kQAAQBA") {
		t.Error("ValidVolumeID")
	}
	for body, want := range map[string]bool{
		`{"error":{"status":"RESOURCE_EXHAUSTED"}}`:                 true,
		`{"error":{"errors":[{"reason":"userRateLimitExceeded"}]}}`: true,
		`{"error":{"errors":[{"reason":"keyInvalid"}]}}`:            false,
		`not json`: false,
	} {
		if got := isQuotaError([]byte(body)); got != want {
			t.Errorf("isQuotaError(%s) = %v", body, got)
		}
	}
}
