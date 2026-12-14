package openlibrary

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/config"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
	"github.com/bookshop-app/bookshop/internal/metadata/provider/providertest"
)

// ---- helpers --------------------------------------------------------------------

func fixture(path, file string) providertest.Route {
	return providertest.Route{Path: path, File: "testdata/" + file}
}

func status(path string, code int) providertest.Route {
	return providertest.Route{Path: path, Status: code, Body: []byte(`{"error":"x"}`)}
}

// newAdapter builds an adapter whose API base is api and whose covers base is
// coversBase ("" means api.URL + "/covers"). The client dials loopback only
// (the no-live-dial guard) and trusts tlsFrom when given.
func newAdapter(t *testing.T, api *providertest.Server, coversBase string, tlsFrom *providertest.Server) *Adapter {
	t.Helper()
	tr := api.Transport(t)
	if tlsFrom != nil {
		tr = tlsFrom.Transport(t)
	}
	hc := provider.NewHTTPClient(provider.HTTPOptions{Base: tr})
	if coversBase == "" {
		coversBase = api.URL + "/covers"
	}
	a, err := New(Options{BaseURL: api.URL, CoversBaseURL: coversBase}, hc)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return a
}

func str(s string) metadata.Value { return metadata.StrValue(s) }

func list(items ...string) metadata.Value { return metadata.ListValue(items...) }

func series(name string, n float64) metadata.Value {
	return metadata.Series{Name: name, Number: &n}.Value()
}

func assertValues(t *testing.T, got, want metadata.Values) {
	t.Helper()
	for g, w := range want {
		if gv, ok := got[g]; !ok || !reflect.DeepEqual(gv, w) {
			t.Errorf("%s = %#v (present %v), want %#v", g, gv, ok, w)
		}
	}
	for g, v := range got {
		if _, ok := want[g]; !ok {
			t.Errorf("unexpected group %s = %#v", g, v)
		}
		if v.Null || v.IsEmpty() {
			t.Errorf("group %s carries an empty or null value", g)
		}
	}
}

func paths(reqs []providertest.Request) []string {
	out := make([]string, len(reqs))
	for i, r := range reqs {
		out[i] = r.URL.Path
	}
	return out
}

var foxCategories = list("Animals", "Hunger", "Open Library Staff Picks", "Juvenile fiction",
	"Children's stories, English", "Foxes", "Fiction", "Zorros", "Ficción juvenil", "Tunnels")

const foxDescription = "The main character of Fantastic Mr. Fox is an extremely clever anthropomorphized fox named Mr. Fox. He lives with his wife and four little foxes.\n\n" +
	"Finally tired of being constantly outwitted by Mr. Fox, the farmers attempt to capture and kill him."

func foxRoutes() []providertest.Route {
	return []providertest.Route{
		{Path: "/isbn/9780140328721.json", Status: http.StatusFound, Header: map[string]string{"Location": "/books/OL7353617M.json"}},
		fixture("/books/OL7353617M.json", "edition_OL7353617M.json"),
		fixture("/works/OL45804W.json", "work_OL45804W.json"),
		fixture("/authors/OL34184A.json", "author_OL34184A.json"),
	}
}

// ---- Search ---------------------------------------------------------------------

func TestSearchByISBN(t *testing.T) {
	srv := providertest.NewServer(t, foxRoutes()...)
	a := newAdapter(t, srv, "", nil)

	got, err := a.Search(context.Background(), provider.Query{ISBN: "0-14-032872-6", Title: "ignored when the ISBN hits"}, 5)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d candidates, want 1", len(got))
	}
	c := got[0]
	if c.Provider != provider.OpenLibrary || c.ExternalID != "OL7353617M" {
		t.Fatalf("candidate = %s/%s", c.Provider, c.ExternalID)
	}
	wantCover := srv.URL + "/covers/b/id/15152634-L.jpg"
	if c.CoverURL != wantCover {
		t.Errorf("CoverURL = %q, want %q", c.CoverURL, wantCover)
	}
	assertValues(t, c.Values, metadata.Values{
		metadata.GroupTitle:         str("Fantastic Mr. Fox"),
		metadata.GroupAuthors:       list("Roald Dahl"),
		metadata.GroupDescription:   str(foxDescription),
		metadata.GroupPublisher:     str("Puffin"),
		metadata.GroupPublishedDate: str("1988-10-01"),
		metadata.GroupISBN:          str("9780140328721"),
		metadata.GroupPageCount:     str("96"),
		metadata.GroupLanguage:      str("en"),
		metadata.GroupCategories:    foxCategories,
		metadata.GroupCover:         str(wantCover),
	})
	wantPaths := []string{"/isbn/9780140328721.json", "/books/OL7353617M.json", "/works/OL45804W.json", "/authors/OL34184A.json"}
	if p := paths(srv.Requests()); !reflect.DeepEqual(p, wantPaths) {
		t.Errorf("requests = %v, want %v", p, wantPaths)
	}
	for _, r := range srv.Requests() {
		if !strings.HasPrefix(r.UserAgent, "BookShop/") {
			t.Errorf("User-Agent = %q", r.UserAgent)
		}
	}
	// Every candidate value passes the engine validators.
	for g, v := range c.Values {
		f, _ := metadata.Lookup(g)
		if _, err := f.Validate(v); err != nil {
			t.Errorf("%s does not validate: %v", g, err)
		}
	}
}

func TestSearchByTitle(t *testing.T) {
	searchRoute := providertest.Route{
		Path: "/search.json",
		Query: map[string]string{
			"title": "Fantastic Mr Fox", "author": "Roald Dahl Quentin Blake", "limit": "5",
			"fields": searchFields, "lang": "en",
		},
		File: "testdata/search_fantastic_mr_fox.json",
	}
	srv := providertest.NewServer(t, status("/isbn/9780000000002.json", http.StatusNotFound), searchRoute)
	a := newAdapter(t, srv, "", nil)

	got, err := a.Search(context.Background(), provider.Query{
		ISBN: "9780000000002", Title: " Fantastic  Mr Fox ", Authors: []string{"Roald Dahl", " ", "Quentin  Blake"}, Language: "en-GB",
	}, 0)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	var ids []string
	for _, c := range got {
		ids = append(ids, c.ExternalID)
	}
	wantIDs := []string{"OL45804W", "OL20097961W", "OL20922814W", "OL35361160W", "OL7987986W"}
	if !reflect.DeepEqual(ids, wantIDs) {
		t.Fatalf("ids = %v, want %v (malformed key skipped, capped at %d)", ids, wantIDs, provider.MaxCandidates)
	}
	assertValues(t, got[0].Values, metadata.Values{
		metadata.GroupTitle:         str("Fantastic Mr Fox"),
		metadata.GroupAuthors:       list("Roald Dahl"),
		metadata.GroupPublishedDate: str("1970-01-01"),
		metadata.GroupPageCount:     str("96"),
		metadata.GroupCategories:    foxCategories, // capped at 10, "animals" deduplicated
		metadata.GroupCover:         str(srv.URL + "/covers/b/id/6498519-L.jpg"),
	})
	assertValues(t, got[2].Values, metadata.Values{
		metadata.GroupTitle:         str("Fantastic Mr. Fox and Other Animal Stories"),
		metadata.GroupAuthors:       list("Roald Dahl"),
		metadata.GroupPublishedDate: str("2013-01-01"),
		metadata.GroupLanguage:      str("en"),
		metadata.GroupCover:         str(srv.URL + "/covers/b/id/10294562-L.jpg"),
	})
	if got[3].CoverURL != "" || got[3].Has(metadata.GroupCover) {
		t.Errorf("candidate without cover_i has cover %q", got[3].CoverURL)
	}
	if !got[4].Has(metadata.GroupSubtitle) {
		t.Errorf("subtitle missing on %s", got[4].ExternalID)
	}
}

func TestSearchLimitAndEdges(t *testing.T) {
	cases := []struct {
		name      string
		q         provider.Query
		limit     int
		routes    []providertest.Route
		wantN     int
		wantErr   func(error) bool
		wantPaths []string
	}{
		{
			name:  "limit 2 is sent and honoured",
			q:     provider.Query{Title: "Fantastic Mr Fox"},
			limit: 2,
			routes: []providertest.Route{{Path: "/search.json", Query: map[string]string{"limit": "2"},
				File: "testdata/search_fantastic_mr_fox.json"}},
			wantN: 2, wantPaths: []string{"/search.json"},
		},
		{
			name:  "limit above the cap is capped",
			q:     provider.Query{Title: "Fantastic Mr Fox"},
			limit: 50,
			routes: []providertest.Route{{Path: "/search.json", Query: map[string]string{"limit": "5"},
				File: "testdata/search_fantastic_mr_fox.json"}},
			wantN: 5, wantPaths: []string{"/search.json"},
		},
		{
			name:      "no hit is an empty slice",
			q:         provider.Query{Title: "zzqqxx"},
			routes:    []providertest.Route{fixture("/search.json", "search_empty.json")},
			wantPaths: []string{"/search.json"},
		},
		{
			name:      "search 404 is an empty slice",
			q:         provider.Query{Title: "zzqqxx"},
			routes:    []providertest.Route{status("/search.json", http.StatusNotFound)},
			wantPaths: []string{"/search.json"},
		},
		{
			name:      "unknown ISBN and no title makes no search",
			q:         provider.Query{ISBN: "9780000000002"},
			routes:    []providertest.Route{status("/isbn/9780000000002.json", http.StatusNotFound)},
			wantPaths: []string{"/isbn/9780000000002.json"},
		},
		{
			name:      "invalid ISBN is not sent",
			q:         provider.Query{ISBN: "12345", Title: "zzqqxx"},
			routes:    []providertest.Route{fixture("/search.json", "search_empty.json")},
			wantPaths: []string{"/search.json"},
		},
		{
			name:      "empty query makes no request",
			q:         provider.Query{},
			wantPaths: []string{},
		},
		{
			name:    "429",
			q:       provider.Query{Title: "x"},
			routes:  []providertest.Route{status("/search.json", http.StatusTooManyRequests)},
			wantErr: isStatus(http.StatusTooManyRequests),
		},
		{
			name:    "500",
			q:       provider.Query{Title: "x"},
			routes:  []providertest.Route{status("/search.json", http.StatusInternalServerError)},
			wantErr: isStatus(http.StatusInternalServerError),
		},
		{
			name:    "malformed body",
			q:       provider.Query{Title: "x"},
			routes:  []providertest.Route{fixture("/search.json", "malformed.json")},
			wantErr: isMalformed,
		},
		{
			name:    "ISBN lookup 500 is not masked by the title search",
			q:       provider.Query{ISBN: "9780140328721", Title: "x"},
			routes:  []providertest.Route{status("/isbn/9780140328721.json", http.StatusBadGateway)},
			wantErr: isStatus(http.StatusBadGateway),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := providertest.NewServer(t, tc.routes...)
			a := newAdapter(t, srv, "", nil)
			got, err := a.Search(context.Background(), tc.q, tc.limit)
			if tc.wantErr != nil {
				if err == nil || !tc.wantErr(err) {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Search: %v", err)
			}
			if got == nil || len(got) != tc.wantN {
				t.Fatalf("got %v (len %d), want non-nil len %d", got, len(got), tc.wantN)
			}
			if p := paths(srv.Requests()); !reflect.DeepEqual(p, tc.wantPaths) {
				t.Errorf("requests = %v, want %v", p, tc.wantPaths)
			}
		})
	}
}

func isStatus(code int) func(error) bool {
	return func(err error) bool {
		var se *provider.StatusError
		return errors.As(err, &se) && se.Status == code
	}
}

func isMalformed(err error) bool {
	var se *provider.StatusError
	return !errors.As(err, &se) && !errors.Is(err, provider.ErrNotFound)
}

// ---- Fetch ----------------------------------------------------------------------

func TestFetch(t *testing.T) {
	cases := []struct {
		name      string
		id        string
		routes    []providertest.Route
		wantID    string
		wantCover string // path below the covers base
		want      metadata.Values
		wantErr   func(error) bool
		wantPaths []string
	}{
		{
			name: "edition with series, authors from the work",
			id:   "OL26211572M",
			routes: []providertest.Route{
				fixture("/books/OL26211572M.json", "edition_OL26211572M.json"),
				fixture("/works/OL453657W.json", "work_OL453657W.json"),
				fixture("/authors/OL25712A.json", "author_OL25712A.json"),
			},
			wantID:    "OL26211572M",
			wantCover: "/b/id/7892565-L.jpg",
			want: metadata.Values{
				metadata.GroupTitle:         str("The Colour of Magic"),
				metadata.GroupAuthors:       list("Terry Pratchett"),
				metadata.GroupDescription:   str("The Color of Magic is Terry Pratchett's maiden voyage through the now-legendary land of Discworld."),
				metadata.GroupPublisher:     str("Corgi"),
				metadata.GroupPublishedDate: str("1990-01-01"),
				metadata.GroupSeries:        series("Discworld", 1),
				metadata.GroupISBN:          str("9780552124751"),
				metadata.GroupPageCount:     str("288"),
				metadata.GroupLanguage:      str("en"),
				metadata.GroupCategories:    list("Discworld (Imaginary place)", "Fiction", "Fantasy", "Rincewind", "Wizards", "Satire"),
			},
			wantPaths: []string{"/books/OL26211572M.json", "/works/OL453657W.json", "/authors/OL25712A.json"},
		},
		{
			name: "work id",
			id:   "OL45804W",
			routes: []providertest.Route{
				fixture("/works/OL45804W.json", "work_OL45804W.json"),
				fixture("/authors/OL34184A.json", "author_OL34184A.json"),
			},
			wantID:    "OL45804W",
			wantCover: "/b/id/6498519-L.jpg",
			want: metadata.Values{
				metadata.GroupTitle:         str("Fantastic Mr Fox"),
				metadata.GroupAuthors:       list("Roald Dahl"),
				metadata.GroupDescription:   str(foxDescription),
				metadata.GroupPublishedDate: str("1970-01-01"),
				metadata.GroupCategories:    foxCategories,
			},
		},
		{
			name: "HTML description, lenient fields, author cap",
			id:   "OL1000001M",
			routes: []providertest.Route{
				fixture("/books/OL1000001M.json", "edition_html_OL1000001M.json"),
				fixture("/authors/OL1000001A.json", "author_OL1000001A.json"),
				fixture("/authors/OL1000002A.json", "author_OL1000002A.json"),
				status("/authors/OL1000003A.json", http.StatusNotFound),
			},
			wantID:    "OL1000001M",
			wantCover: "/b/id/42-L.jpg",
			want: metadata.Values{
				metadata.GroupTitle:         str("Der Fuchs"),
				metadata.GroupSubtitle:      str("Eine Erzählung"),
				metadata.GroupAuthors:       list("Hans Autor", "Grete Zweite"),
				metadata.GroupDescription:   str("Ein schlauer Fuchs & drei Bauern.\n\nZweiter Absatz <b>literal</b>"),
				metadata.GroupPublisher:     str("Rowohlt"),
				metadata.GroupPublishedDate: str("1975-01-01"),
				metadata.GroupSeries:        series("Rororo Rotfuchs", 12),
				metadata.GroupISBN:          str("9783499201127"),
				metadata.GroupPageCount:     str("320"),
				metadata.GroupLanguage:      str("de"),
				metadata.GroupCategories:    list("Foxes", "Fiction"),
			},
			// The fourth author is never requested (maxAuthorLookups).
			wantPaths: []string{"/books/OL1000001M.json", "/authors/OL1000001A.json", "/authors/OL1000002A.json", "/authors/OL1000003A.json"},
		},
		{
			name:      "missing fields stay absent",
			id:        "OL3M",
			routes:    []providertest.Route{fixture("/books/OL3M.json", "edition_minimal_OL3M.json")},
			wantID:    "OL3M",
			want:      metadata.Values{metadata.GroupTitle: str("Untitled draft")},
			wantPaths: []string{"/books/OL3M.json"},
		},
		{
			name: "redirect record is followed once",
			id:   "OL2M",
			routes: []providertest.Route{
				fixture("/books/OL2M.json", "redirect_OL2M.json"),
				fixture("/books/OL3M.json", "edition_minimal_OL3M.json"),
			},
			wantID:    "OL3M",
			want:      metadata.Values{metadata.GroupTitle: str("Untitled draft")},
			wantPaths: []string{"/books/OL2M.json", "/books/OL3M.json"},
		},
		{
			name: "redirect chain is not found",
			id:   "OL4M",
			routes: []providertest.Route{
				fixture("/books/OL4M.json", "redirect_loop_OL4M.json"),
				fixture("/books/OL2M.json", "redirect_OL2M.json"),
			},
			wantErr: isNotFound,
		},
		{
			name:    "deleted record",
			id:      "OL5M",
			routes:  []providertest.Route{fixture("/books/OL5M.json", "deleted_OL5M.json")},
			wantErr: isNotFound,
		},
		{
			name:    "404",
			id:      "OL9M",
			routes:  []providertest.Route{status("/books/OL9M.json", http.StatusNotFound)},
			wantErr: isNotFound,
		},
		{
			name:    "410",
			id:      "OL9M",
			routes:  []providertest.Route{status("/books/OL9M.json", http.StatusGone)},
			wantErr: isNotFound,
		},
		{
			name:    "429",
			id:      "OL9M",
			routes:  []providertest.Route{status("/books/OL9M.json", http.StatusTooManyRequests)},
			wantErr: isStatus(http.StatusTooManyRequests),
		},
		{
			name:    "malformed body",
			id:      "OL6M",
			routes:  []providertest.Route{fixture("/books/OL6M.json", "malformed.json")},
			wantErr: isMalformed,
		},
		{
			name:    "record key of another type",
			id:      "OL7M",
			routes:  []providertest.Route{{Path: "/books/OL7M.json", Body: []byte(`{"key":"/authors/OL7A","title":"x"}`)}},
			wantErr: isMalformed,
		},
		{
			name: "work 500 fails the fetch",
			id:   "OL7353617M",
			routes: []providertest.Route{
				fixture("/books/OL7353617M.json", "edition_OL7353617M.json"),
				status("/works/OL45804W.json", http.StatusInternalServerError),
			},
			wantErr: isStatus(http.StatusInternalServerError),
		},
		{
			name: "author 503 fails the fetch",
			id:   "OL7353617M",
			routes: []providertest.Route{
				fixture("/books/OL7353617M.json", "edition_OL7353617M.json"),
				fixture("/works/OL45804W.json", "work_OL45804W.json"),
				status("/authors/OL34184A.json", http.StatusServiceUnavailable),
			},
			wantErr: isStatus(http.StatusServiceUnavailable),
		},
		{
			name: "missing work is tolerated",
			id:   "OL7353617M",
			routes: []providertest.Route{
				fixture("/books/OL7353617M.json", "edition_OL7353617M.json"),
				status("/works/OL45804W.json", http.StatusNotFound),
				fixture("/authors/OL34184A.json", "author_OL34184A.json"),
			},
			wantID:    "OL7353617M",
			wantCover: "/b/id/15152634-L.jpg",
			want: metadata.Values{
				metadata.GroupTitle:         str("Fantastic Mr. Fox"),
				metadata.GroupAuthors:       list("Roald Dahl"),
				metadata.GroupPublisher:     str("Puffin"),
				metadata.GroupPublishedDate: str("1988-10-01"),
				metadata.GroupISBN:          str("9780140328721"),
				metadata.GroupPageCount:     str("96"),
				metadata.GroupLanguage:      str("en"),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := providertest.NewServer(t, tc.routes...)
			a := newAdapter(t, srv, "", nil)
			c, err := a.Fetch(context.Background(), tc.id)
			if tc.wantErr != nil {
				if err == nil || !tc.wantErr(err) {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			if c.ExternalID != tc.wantID || c.Provider != provider.OpenLibrary {
				t.Errorf("id = %s/%s, want %s", c.Provider, c.ExternalID, tc.wantID)
			}
			want := metadata.Values{}
			maps.Copy(want, tc.want)
			wantCover := ""
			if tc.wantCover != "" {
				wantCover = srv.URL + "/covers" + tc.wantCover
				want[metadata.GroupCover] = str(wantCover)
			}
			if c.CoverURL != wantCover {
				t.Errorf("CoverURL = %q, want %q", c.CoverURL, wantCover)
			}
			assertValues(t, c.Values, want)
			if tc.wantPaths != nil {
				if p := paths(srv.Requests()); !reflect.DeepEqual(p, tc.wantPaths) {
					t.Errorf("requests = %v, want %v", p, tc.wantPaths)
				}
			}
		})
	}
}

func isNotFound(err error) bool { return errors.Is(err, provider.ErrNotFound) }

func TestFetchRejectsInvalidIDs(t *testing.T) {
	srv := providertest.NewServer(t)
	a := newAdapter(t, srv, "", nil)
	for _, id := range []string{
		"", "OL", "OL0M", "OL01M", "OL123A", "OL12X", "ol12m", "OL12m", " OL12M", "OL12M ",
		"../OL1M", "OL1M/../../x", "OL1M?x=1", "OL1M%2F", "OL1M#f", "OL1234567890123M", "/books/OL1M",
	} {
		_, err := a.Fetch(context.Background(), id)
		if !errors.Is(err, ErrInvalidID) || !errors.Is(err, provider.ErrNotFound) {
			t.Errorf("Fetch(%q) err = %v, want ErrInvalidID", id, err)
		}
	}
	if n := len(srv.Requests()); n != 0 {
		t.Errorf("%d requests made for invalid ids", n)
	}
	for _, id := range []string{"OL1M", "OL45804W", "OL123456789012M"} {
		if !ValidID(id) {
			t.Errorf("ValidID(%q) = false", id)
		}
	}
}

func TestAPIRedirectLeavingHostIsRefused(t *testing.T) {
	srv := providertest.NewServer(t,
		providertest.Route{Path: "/isbn/9780140328721.json", Status: http.StatusFound,
			Header: map[string]string{"Location": "https://openlibrary.example/books/OL1M.json"}},
		providertest.Route{Path: "/books/OL8M.json", Status: http.StatusMovedPermanently,
			Header: map[string]string{"Location": "/books/OL8M.json"}},
	)
	a := newAdapter(t, srv, "", nil)
	_, err := a.Search(context.Background(), provider.Query{ISBN: "9780140328721"}, 5)
	if !errors.Is(err, errBadRedirect) {
		t.Errorf("cross-host redirect err = %v", err)
	}
	_, err = a.Fetch(context.Background(), "OL8M")
	if !errors.Is(err, errBadRedirect) {
		t.Errorf("redirect loop err = %v", err)
	}
}

func TestOversizedJSONIsRejected(t *testing.T) {
	body := append([]byte(`{"docs":[],"pad":"`), bytes.Repeat([]byte("a"), maxJSONBytes)...)
	body = append(body, `"}`...)
	srv := providertest.NewServer(t, providertest.Route{Path: "/search.json", Body: body})
	a := newAdapter(t, srv, "", nil)
	if _, err := a.Search(context.Background(), provider.Query{Title: "x"}, 5); err == nil || !isMalformed(err) {
		t.Errorf("err = %v", err)
	}
}

// ---- FetchCover -------------------------------------------------------------------

var jpeg = []byte("\xff\xd8\xff\xe0fake-jpeg-bytes")

func coverRoutes() []providertest.Route {
	big := bytes.Repeat([]byte{0xAB}, MaxCoverBytes+1)
	exact := bytes.Repeat([]byte{0xCD}, MaxCoverBytes)
	return []providertest.Route{
		{Path: "/b/id/42-L.jpg", Body: jpeg, Header: map[string]string{"Content-Type": "image/jpeg"}},
		{Path: "/b/id/43-L.jpg", Status: http.StatusFound, Header: map[string]string{"Location": "/b/id/42-L.jpg"}},
		{Path: "/b/id/44-L.jpg", Status: http.StatusFound, Header: map[string]string{"Location": "https://evil.example/x.jpg"}},
		{Path: "/b/id/45-L.jpg", Status: http.StatusFound, Header: map[string]string{"Location": "http://localhost/x.jpg"}},
		{Path: "/b/id/46-L.jpg", Body: big, Header: map[string]string{"Content-Type": "image/jpeg", "Content-Length": fmt.Sprint(len(big))}},
		{Path: "/b/id/47-L.jpg", Body: big, Header: map[string]string{"Content-Type": "image/jpeg"}},
		{Path: "/b/id/48-L.jpg", Body: exact, Header: map[string]string{"Content-Type": "image/jpeg"}},
		status("/b/id/49-L.jpg", http.StatusNotFound),
		status("/b/id/50-L.jpg", http.StatusInternalServerError),
		{Path: "/b/id/51-L.jpg", Status: http.StatusFound, Header: map[string]string{"Location": "/b/id/51-L.jpg"}},
	}
}

func TestFetchCover(t *testing.T) {
	api := providertest.NewServer(t)
	covers := providertest.NewTLSServer(t, coverRoutes()...)
	other := providertest.NewTLSServer(t, providertest.Route{Path: "/b/id/42-L.jpg", Body: jpeg})
	a := newAdapter(t, api, covers.URL, covers)
	host := strings.TrimPrefix(covers.URL, "https://")

	cases := []struct {
		name     string
		c        provider.Candidate
		wantBody []byte
		wantLen  int
		wantErr  error
		check    func(error) bool
	}{
		{name: "ok", c: cand(covers.URL + "/b/id/42-L.jpg"), wantBody: jpeg},
		{name: "redirect inside allowlist", c: cand(covers.URL + "/b/id/43-L.jpg"), wantBody: jpeg},
		{name: "exactly 10 MB", c: cand(covers.URL + "/b/id/48-L.jpg"), wantLen: MaxCoverBytes},
		{name: "redirect to foreign host", c: cand(covers.URL + "/b/id/44-L.jpg"), wantErr: ErrCoverRefused},
		{name: "redirect to plain http", c: cand(covers.URL + "/b/id/45-L.jpg"), wantErr: ErrCoverRefused},
		{name: "redirect loop", c: cand(covers.URL + "/b/id/51-L.jpg"), wantErr: ErrCoverRefused},
		{name: "declared length over 10 MB", c: cand(covers.URL + "/b/id/46-L.jpg"), wantErr: ErrCoverTooLarge},
		{name: "streamed body over 10 MB", c: cand(covers.URL + "/b/id/47-L.jpg"), wantErr: ErrCoverTooLarge},
		{name: "404", c: cand(covers.URL + "/b/id/49-L.jpg"), check: isNotFound},
		{name: "500", c: cand(covers.URL + "/b/id/50-L.jpg"), check: isStatus(http.StatusInternalServerError)},
		{name: "foreign host", c: cand("https://evil.example/b/id/42-L.jpg"), wantErr: ErrCoverRefused},
		{name: "same IP other port", c: cand(other.URL + "/b/id/42-L.jpg"), wantErr: ErrCoverRefused},
		{name: "plain http", c: cand("http://" + host + "/b/id/42-L.jpg"), wantErr: ErrCoverRefused},
		{name: "other scheme", c: cand("ftp://" + host + "/b/id/42-L.jpg"), wantErr: ErrCoverRefused},
		{name: "userinfo", c: cand("https://user:pw@" + host + "/b/id/42-L.jpg"), wantErr: ErrCoverRefused},
		{name: "empty url", c: cand(""), wantErr: ErrCoverRefused},
		{name: "unparseable url", c: cand("https://%zz/"), wantErr: ErrCoverRefused},
		{name: "other provider", c: provider.Candidate{Provider: provider.GoogleBooks, CoverURL: covers.URL + "/b/id/42-L.jpg"}, wantErr: ErrCoverRefused},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc, err := a.FetchCover(context.Background(), tc.c)
			var body []byte
			if err == nil {
				body, err = io.ReadAll(rc)
				rc.Close()
			}
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
			case tc.check != nil:
				if err == nil || !tc.check(err) {
					t.Fatalf("err = %v", err)
				}
			case err != nil:
				t.Fatalf("FetchCover: %v", err)
			case tc.wantBody != nil && !bytes.Equal(body, tc.wantBody):
				t.Fatalf("body = %q", body)
			case tc.wantLen != 0 && len(body) != tc.wantLen:
				t.Fatalf("body length = %d", len(body))
			}
		})
	}
	for _, r := range other.Requests() {
		t.Errorf("non-allowlisted server was called: %s", r.URL.Path)
	}
}

func cand(u string) provider.Candidate {
	return provider.Candidate{Provider: provider.OpenLibrary, ExternalID: "OL1M", CoverURL: u}
}

func TestFetchCoverHTTPTestOverrideAndBasePath(t *testing.T) {
	srv := providertest.NewServer(t,
		providertest.Route{Path: "/covers/b/id/42-L.jpg", Body: jpeg},
		providertest.Route{Path: "/elsewhere/42-L.jpg", Body: jpeg},
	)
	a := newAdapter(t, srv, srv.URL+"/covers/", nil) // trailing slash is trimmed

	rc, err := a.FetchCover(context.Background(), cand(srv.URL+"/covers/b/id/42-L.jpg"))
	if err != nil {
		t.Fatalf("http override: %v", err)
	}
	rc.Close()
	if _, err := a.FetchCover(context.Background(), cand(srv.URL+"/elsewhere/42-L.jpg")); !errors.Is(err, ErrCoverRefused) {
		t.Errorf("path outside covers base: err = %v", err)
	}
	if _, err := a.FetchCover(context.Background(), cand(srv.URL+"/covers")); !errors.Is(err, ErrCoverRefused) {
		t.Errorf("covers base itself: err = %v", err)
	}
	// A candidate built by the adapter points under the covers base.
	c := provider.NewCandidate(provider.OpenLibrary, "OL1M")
	a.setCover(&c, 42)
	if c.CoverURL != srv.URL+"/covers/b/id/42-L.jpg" {
		t.Errorf("CoverURL = %q", c.CoverURL)
	}
}

func TestCoverAllowlistDefaultHost(t *testing.T) {
	a, err := New(Options{}, &http.Client{Transport: providertest.Transport(t)})
	if err != nil {
		t.Fatal(err)
	}
	for raw, want := range map[string]bool{
		"https://covers.openlibrary.org/b/id/1-L.jpg":                       true,
		"https://COVERS.openlibrary.org/b/id/1-L.jpg":                       true,
		"https://archive.org/download/l_covers_0008/x.zip/0008739161-L.jpg": true,
		"https://ia802809.us.archive.org/view_archive.php?archive=x":        true,
		"http://covers.openlibrary.org/b/id/1-L.jpg":                        false,
		"http://archive.org/download/x":                                     false,
		"https://archive.org:8443/x":                                        false,
		"https://ia1.us.archive.org:444/x":                                  false,
		"https://us.archive.org/x":                                          false,
		"https://evil.us.archive.org.example/x":                             false,
		"https://openlibrary.org/b/id/1-L.jpg":                              false,
		"https://xcovers.openlibrary.org/b/id/1-L.jpg":                      false,
	} {
		u, _ := url.Parse(raw)
		if got := a.coverAllowed(u); got != want {
			t.Errorf("coverAllowed(%s) = %v, want %v", raw, got, want)
		}
	}
	if a.coverAllowed(nil) {
		t.Error("nil url allowed")
	}
	// Redirect checks use the same allowlist plus a hop limit.
	req := func(raw string) *http.Request { r, _ := http.NewRequest(http.MethodGet, raw, nil); return r }
	if err := a.checkCoverRedirect(req("https://ia902809.us.archive.org/x"), make([]*http.Request, 2)); err != nil {
		t.Errorf("archive storage redirect refused: %v", err)
	}
	if err := a.checkCoverRedirect(req("https://ia902809.us.archive.org/x"), make([]*http.Request, maxRedirects)); !errors.Is(err, ErrCoverRefused) {
		t.Errorf("hop limit: err = %v", err)
	}
	// A configured non-default covers host does not inherit archive.org.
	b, err := New(Options{CoversBaseURL: "https://covers.example"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse("https://archive.org/x")
	if b.coverAllowed(u) {
		t.Error("archive.org allowed for a custom covers host")
	}
}

// ---- construction, factory, guard ------------------------------------------------

func TestNewAndFactory(t *testing.T) {
	if DefaultBaseURL != config.DefaultOpenLibraryBaseURL || DefaultCoversBaseURL != config.DefaultOpenLibraryCoversBaseURL {
		t.Fatalf("defaults drifted from config: %q %q", DefaultBaseURL, DefaultCoversBaseURL)
	}
	for _, bad := range []Options{
		{BaseURL: "ftp://openlibrary.org"},
		{BaseURL: "openlibrary.org"},
		{BaseURL: "https://u:p@openlibrary.org"},
		{BaseURL: "https://openlibrary.org/?x=1"},
		{BaseURL: "https://openlibrary.org/#f"},
		{BaseURL: "https://%zz"},
		{CoversBaseURL: "file:///etc"},
	} {
		if _, err := New(bad, nil); err == nil {
			t.Errorf("New(%+v) accepted", bad)
		}
	}

	srv := providertest.NewServer(t, foxRoutes()...)
	hc := provider.NewHTTPClient(provider.HTTPOptions{Base: srv.Transport(t)})
	var f provider.Factory = NewFactory(Options{BaseURL: srv.URL, CoversBaseURL: srv.URL + "/covers"})
	p, err := f(provider.ProviderSettings{ID: provider.OpenLibrary, Enabled: true, RateLimitPerSec: 1}, hc)
	if err != nil {
		t.Fatalf("factory: %v", err)
	}
	if p.ID() != provider.OpenLibrary {
		t.Errorf("ID = %q", p.ID())
	}
	if _, err := NewFactory(Options{BaseURL: "bad"})(provider.ProviderSettings{}, hc); err == nil {
		t.Error("factory accepted a bad base url")
	}

	// Through the guard: a hit passes unchanged.
	g := provider.Guard(p, provider.GuardOptions{Limits: provider.NewLimits(provider.MaxRatePerSec)})
	got, err := g.Search(context.Background(), provider.Query{ISBN: "9780140328721"}, 5)
	if err != nil || len(got) != 1 {
		t.Fatalf("guarded search = %v, %v", got, err)
	}
}

func TestGuardMapsFailures(t *testing.T) {
	srv := providertest.NewServer(t,
		status("/search.json", http.StatusTooManyRequests),
		status("/books/OL9M.json", http.StatusNotFound),
	)
	g := provider.Guard(newAdapter(t, srv, "", nil), provider.GuardOptions{Limits: provider.NewLimits(provider.MaxRatePerSec)})
	if _, err := g.Fetch(context.Background(), "OL9M"); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("404 err = %v", err)
	}
	if _, err := g.Search(context.Background(), provider.Query{Title: "x"}, 5); !errors.Is(err, provider.ErrUnavailable) {
		t.Errorf("429 err = %v", err)
	}
}

// recTB records dial-guard failures instead of failing the test.
type recTB struct {
	mu   sync.Mutex
	errs []string
	t    *testing.T
}

func (r *recTB) Helper()          {}
func (r *recTB) Cleanup(f func()) { r.t.Cleanup(f) }
func (r *recTB) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

// TestNoLiveDialGuard proves the guard every test uses refuses the real
// Open Library hosts: the adapter's own defaults never reach the network.
func TestNoLiveDialGuard(t *testing.T) {
	rec := &recTB{t: t}
	hc := provider.NewHTTPClient(provider.HTTPOptions{DialContext: providertest.NoLiveDial(rec), Timeout: 5 * time.Second})
	p, err := NewFactory(Options{})(provider.ProviderSettings{ID: provider.OpenLibrary}, hc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Fetch(context.Background(), "OL7353617M"); !errors.Is(err, providertest.ErrLiveDial) {
		t.Errorf("fetch err = %v, want ErrLiveDial", err)
	}
	if _, err := p.FetchCover(context.Background(), cand(DefaultCoversBaseURL+"/b/id/1-L.jpg")); !errors.Is(err, providertest.ErrLiveDial) {
		t.Errorf("cover err = %v, want ErrLiveDial", err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.errs) != 2 {
		t.Errorf("guard recorded %d refusals, want 2: %v", len(rec.errs), rec.errs)
	}
}

// ---- pure mapping helpers ----------------------------------------------------------

func TestParseDate(t *testing.T) {
	for in, want := range map[string]string{
		"October 1, 1988": "1988-10-01",
		"Oct 1, 1988":     "1988-10-01",
		"Oct. 1, 1988":    "1988-10-01",
		"1 October 1988":  "1988-10-01",
		"October 1988":    "1988-10-01",
		"Oct 1988":        "1988-10-01",
		"October, 1988":   "1988-10-01",
		"1988-10-21":      "1988-10-21",
		"1988-10":         "1988-10-01",
		"1988/10/21":      "1988-10-21",
		"1988":            "1988-01-01",
		"c1988":           "1988-01-01",
		"[1988?]":         "1988-01-01",
		"©1988":           "1988-01-01",
		"1988-89":         "1988-01-01",
		"Spring 2001":     "2001-01-01",
		"n.d.":            "",
		"":                "",
		"19xx":            "",
		"12345":           "",
		"0999":            "",
	} {
		if got := ParseDate(in); got != want {
			t.Errorf("ParseDate(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseSeries(t *testing.T) {
	cases := []struct {
		in   []string
		want metadata.Value
		ok   bool
	}{
		{[]string{"Discworld #1"}, series("Discworld", 1), true},
		{[]string{"Discworld ; 3"}, series("Discworld", 3), true},
		{[]string{"Discworld -- 4"}, series("Discworld", 4), true},
		{[]string{"Discworld, no. 2"}, series("Discworld", 2), true},
		{[]string{"Discworld vol. 5.5"}, series("Discworld", 5.5), true},
		{[]string{"Harry Potter (Book 5)"}, series("Harry Potter", 5), true},
		{[]string{"Puffin books"}, metadata.Series{Name: "Puffin books"}.Value(), true},
		{[]string{"#3"}, metadata.Series{Name: "#3"}.Value(), true},
		{[]string{"", "  "}, metadata.Value{}, false},
		{[]string{strings.Repeat("x", metadata.MaxShortText+1), "Second ; 2"}, series("Second", 2), true},
		{nil, metadata.Value{}, false},
	}
	for _, tc := range cases {
		got, ok := parseSeries(tc.in)
		if ok != tc.ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("parseSeries(%q) = %#v %v, want %#v %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestMarcLanguage(t *testing.T) {
	for in, want := range map[string]string{
		"eng": "en", "ger": "de", "deu": "de", "fre": "fr", "chi": "zh", "spa": "es", "jpn": "ja",
		"lat": "la", " ENG ": "en", "mul": "", "und": "", "zxx": "", "": "", "xyz": "", "!!": "",
	} {
		if got := marcLanguage(in); got != want {
			t.Errorf("marcLanguage(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"en-GB": "en", "de": "de", "": "", "gsw": "", "not a tag": ""} {
		if got := queryLanguage(in); got != want {
			t.Errorf("queryLanguage(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanDescription(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                               "plain",
		"<p>a</p><p>b</p>":                    "a\nb",
		"a<br>b<BR />c":                       "a\nb\nc",
		"x<style>p{}</style>y":                "xy",
		"<SCRIPT type=x>bad()</script >ok":    "ok",
		"1 < 2 and 3 > 2":                     "1 < 2 and 3 > 2",
		"&lt;i&gt;kept&lt;/i&gt; &amp; &#39;": "<i>kept</i> & '",
		"a\r\n\r\n\r\n\r\nb":                  "a\n\nb",
		"<a href='x>y'>link</a>":              "y'>link",
		"unterminated <b":                     "unterminated",
		"unterminated <!-- comment":           "unterminated",
		"   ":                                 "",
	} {
		if got := cleanDescription(in); got != want {
			t.Errorf("cleanDescription(%q) = %q, want %q", in, got, want)
		}
	}
	long := strings.Repeat("ä", metadata.MaxDescription+50)
	if got := cleanDescription(long); len([]rune(got)) != metadata.MaxDescription {
		t.Errorf("long description has %d runes", len([]rune(got)))
	}
}

func TestLenientDecoding(t *testing.T) {
	var r record
	in := `{"key":"/books/OL1M","description":42,"publishers":"Solo","covers":"x","number_of_pages":"abc","subjects":{"a":1}}`
	if err := json.Unmarshal([]byte(in), &r); err != nil {
		t.Fatal(err)
	}
	if r.Description != "" || !reflect.DeepEqual([]string(r.Publishers), []string{"Solo"}) || r.Covers != nil || r.NumberOfPages != 0 || r.Subjects != nil {
		t.Errorf("lenient decode = %+v", r)
	}
	var d searchDoc
	if err := json.Unmarshal([]byte(`{"key":"/works/OL1W","first_publish_year":"1999","cover_i":null}`), &d); err != nil {
		t.Fatal(err)
	}
	if d.FirstPublishYear != 1999 || d.CoverI != 0 {
		t.Errorf("search doc = %+v", d)
	}
}

func TestSetListAndTextBounds(t *testing.T) {
	c := provider.NewCandidate(provider.OpenLibrary, "OL1M")
	setText(&c, metadata.GroupTitle, strings.Repeat("t", metadata.MaxTitle+1), metadata.MaxTitle)
	setList(&c, metadata.GroupAuthors, []string{strings.Repeat("a", metadata.MaxListEntry+1), " ", "B", "b"}, 0)
	if c.Has(metadata.GroupTitle) {
		t.Error("over-long title kept")
	}
	if !reflect.DeepEqual(c.Values[metadata.GroupAuthors], list("B")) {
		t.Errorf("authors = %#v", c.Values[metadata.GroupAuthors])
	}
	if firstISBN([]string{"bad"}, nil) != "" {
		t.Error("invalid ISBN accepted")
	}
}
