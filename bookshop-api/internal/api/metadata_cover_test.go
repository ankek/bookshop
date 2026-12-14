package api_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
	"github.com/bookshop-app/bookshop/internal/safehttp"
)

// T020: the cover routes (contracts/covers.md). No test dials a real socket:
// fetch-by-URL runs through a safehttp client whose resolver and dialer are
// in-memory stubs, and the provider is an in-process fake.

// ---- helpers ---------------------------------------------------------------

func coverTestPNG(t testing.TB, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 10, G: 200, B: 90, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// coverNet is an in-memory network: names resolve through a table, dialled
// connections are served in-process by per-host handlers. It records every
// address the guard actually dialled.
type coverNet struct {
	mu       sync.Mutex
	ips      map[string][]netip.Addr
	handlers map[string]http.HandlerFunc // by Host header, no port
	dialed   []string
}

func (n *coverNet) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if ips, ok := n.ips[host]; ok {
		return ips, nil
	}
	return nil, fmt.Errorf("no such host")
}

func (n *coverNet) dial(_ context.Context, _, addr string) (net.Conn, error) {
	n.mu.Lock()
	n.dialed = append(n.dialed, addr)
	n.mu.Unlock()
	cli, srv := net.Pipe()
	go func() {
		defer srv.Close()
		req, err := http.ReadRequest(bufio.NewReader(srv))
		if err != nil {
			return
		}
		host := req.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		h := n.handlers[host]
		if h == nil {
			h = http.NotFound
		}
		rec := httptest.NewRecorder()
		h(rec, req)
		res := rec.Result()
		res.Header.Set("Connection", "close")
		_ = res.Write(srv)
	}()
	return cli, nil
}

func (n *coverNet) client() *safehttp.Client {
	return safehttp.NewClient(safehttp.Options{Resolver: n, Dial: n.dial, Timeout: 5 * time.Second})
}

func (n *coverNet) dialedAddrs() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.dialed...)
}

// newCoverNet serves each host (resolving to a public documentation-free
// address, 93.184.216.34) with the body.
func newCoverNet(hosts map[string][]byte) *coverNet {
	n := &coverNet{ips: map[string][]netip.Addr{}, handlers: map[string]http.HandlerFunc{}}
	for host, body := range hosts {
		n.ips[host] = []netip.Addr{netip.MustParseAddr("93.184.216.34")}
		n.handlers[host] = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain") // sniffing, not the header, decides
			_, _ = w.Write(body)
		}
	}
	return n
}

// coverFetcherStub is the injectable fetcher for tests that only need hosts
// that serve fixed bodies.
func coverFetcherStub(t testing.TB, hosts map[string][]byte) *safehttp.Client {
	t.Helper()
	return newCoverNet(hosts).client()
}

// doRaw sends body with the given content type.
func (s *server) doRaw(method, path, contentType string, body io.Reader) *httptest.ResponseRecorder {
	s.t.Helper()
	req := httptest.NewRequest(method, path, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	return rec
}

// upload sends a multipart body with one part named field.
func (s *server) upload(id int64, field, filename string, data []byte) *httptest.ResponseRecorder {
	s.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	hdr := textproto.MIMEHeader{}
	hdr.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, field, filename))
	hdr.Set("Content-Type", "image/png") // a lie for non-images; ignored
	pw, err := mw.CreatePart(hdr)
	if err != nil {
		s.t.Fatal(err)
	}
	_, _ = pw.Write(data)
	_ = mw.Close()
	return s.doRaw(http.MethodPost, coverPath(id, ""), mw.FormDataContentType(), &buf)
}

func coverPath(id int64, suffix string) string {
	return fmt.Sprintf("/api/v1/books/%d/cover%s", id, suffix)
}

// storedCover returns the bytes under DATA_DIR/covers for the book.
func (s *server) storedCover(id int64) []byte {
	s.t.Helper()
	b, err := os.ReadFile(filepath.Join(s.data, "covers", fmt.Sprintf("%d.img", id)))
	if err != nil {
		s.t.Fatalf("stored cover: %v", err)
	}
	return b
}

// treeState lists every file under root with its size and mtime.
func treeState(t *testing.T, root string) string {
	t.Helper()
	var sb strings.Builder
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(&sb, "%s %d %d %v\n", p, info.Size(), info.ModTime().UnixNano(), d.IsDir())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return sb.String()
}

func (s *server) coverMeta(id int64) (source string, locked bool) {
	s.t.Helper()
	m := s.meta(id)
	src, _ := sources(m)["cover"].(string)
	l, _ := m["coverLocked"].(bool)
	return src, l
}

type coverEvents struct {
	mu    sync.Mutex
	cover []int64
}

func (e *coverEvents) BooksUpdated(context.Context, int64, ...int64) {}
func (e *coverEvents) CoverUpdated(_ context.Context, _, bookID int64, _ time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cover = append(e.cover, bookID)
}
func (e *coverEvents) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.cover)
}

// fakeCoverProvider serves one record whose cover is body.
type fakeCoverProvider struct {
	id   string
	body []byte
}

func (f *fakeCoverProvider) ID() string { return f.id }
func (f *fakeCoverProvider) Search(context.Context, provider.Query, int) ([]provider.Candidate, error) {
	return nil, nil
}
func (f *fakeCoverProvider) Fetch(_ context.Context, ext string) (provider.Candidate, error) {
	if ext != "X1" {
		return provider.Candidate{}, provider.ErrNotFound
	}
	c := provider.NewCandidate(f.id, ext)
	c.CoverURL = "https://img.fake.test/x1.png"
	return c, nil
}
func (f *fakeCoverProvider) FetchCover(context.Context, provider.Candidate) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(f.body)), nil
}

func newFakeProviders(body []byte) *provider.Manager {
	return provider.NewManager(provider.ManagerOptions{
		Settings: provider.SettingsFunc(func(context.Context) (provider.Settings, error) {
			return provider.Settings{Providers: []provider.ProviderSettings{{ID: "fake", Enabled: true, RateLimitPerSec: 10}}}, nil
		}),
		Factories: map[string]provider.Factory{
			"fake": func(provider.ProviderSettings, *http.Client) (provider.Provider, error) {
				return &fakeCoverProvider{id: "fake", body: body}, nil
			},
		},
	})
}

// ---- tests -----------------------------------------------------------------

// Upload, URL fetch, provider fetch and generate: success shape, files under
// DATA_DIR only, provenance and lock per action, push after commit, one audit
// row per success, nothing on failure.
func TestMetadataCoverActions(t *testing.T) {
	s, id := newPutFixture(t)
	ev := &coverEvents{}
	s.mdSvc.Events = ev
	img := coverTestPNG(t, 30, 45)
	s.mdSvc.Fetcher = coverFetcherStub(t, map[string][]byte{"covers.example.test": img})
	s.mdSvc.Providers = newFakeProviders(coverTestPNG(t, 20, 30))

	libBefore := treeState(t, s.root)

	// Provider apply first: PROVIDER:<id>, not locked (A28).
	rec := s.expect(s.do(http.MethodPost, coverPath(id, "/fetch"),
		map[string]any{"provider": "fake", "externalId": "X1"}), http.StatusOK)
	var out struct {
		BookID         int64  `json:"bookId"`
		CoverUpdatedAt string `json:"coverUpdatedAt"`
	}
	s.decode(rec, &out)
	if out.BookID != id || out.CoverUpdatedAt == "" {
		t.Errorf("response = %s", rec.Body)
	}
	if src, locked := s.coverMeta(id); src != "PROVIDER:fake" || locked {
		t.Errorf("after provider fetch: source=%q locked=%v, want PROVIDER:fake unlocked", src, locked)
	}
	if ev.count() != 1 {
		t.Errorf("book-cover-update announcements = %d, want 1", ev.count())
	}

	// Upload: MANUAL + locked; the client filename never reaches the disk.
	up := coverTestPNG(t, 40, 60)
	s.expect(s.upload(id, "file", "../../../etc/evil.png", up), http.StatusOK)
	if got := s.storedCover(id); !bytes.Equal(got, up) {
		t.Errorf("stored cover differs from the upload (%d vs %d bytes)", len(got), len(up))
	}
	if src, locked := s.coverMeta(id); src != "MANUAL" || !locked {
		t.Errorf("after upload: source=%q locked=%v, want MANUAL locked", src, locked)
	}

	// A provider apply on a locked cover replaces it as PROVIDER but does not
	// change the lock.
	s.expect(s.do(http.MethodPost, coverPath(id, "/fetch"),
		map[string]any{"provider": "fake", "externalId": "X1"}), http.StatusOK)
	if src, locked := s.coverMeta(id); src != "PROVIDER:fake" || !locked {
		t.Errorf("provider over locked: source=%q locked=%v, want PROVIDER:fake locked", src, locked)
	}

	// URL fetch: MANUAL + locked.
	s.expect(s.do(http.MethodPost, coverPath(id, "/fetch"),
		map[string]any{"url": "http://covers.example.test/a/b.png?k=v"}), http.StatusOK)
	if got := s.storedCover(id); !bytes.Equal(got, img) {
		t.Errorf("stored cover differs from the fetched image")
	}
	if src, locked := s.coverMeta(id); src != "MANUAL" || !locked {
		t.Errorf("after url fetch: source=%q locked=%v", src, locked)
	}

	// Generate: deterministic, MANUAL + locked.
	s.expect(s.do(http.MethodPost, coverPath(id, "/generate"), nil), http.StatusOK)
	first := s.storedCover(id)
	s.expect(s.do(http.MethodPost, coverPath(id, "/generate"), map[string]any{}), http.StatusOK)
	if !bytes.Equal(first, s.storedCover(id)) {
		t.Error("generate is not deterministic")
	}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(first)); err != nil || cfg.Width != 600 || cfg.Height != 900 {
		t.Errorf("generated cover = %+v, %v; want 600x900", cfg, err)
	}
	if src, locked := s.coverMeta(id); src != "MANUAL" || !locked {
		t.Errorf("after generate: source=%q locked=%v", src, locked)
	}

	// coverUpdatedAt on the book resource moved with the cover.
	if s.meta(id)["coverUpdatedAt"] == nil {
		t.Error("book coverUpdatedAt is null after cover updates")
	}

	// 6 successes: 6 announcements, 6 audit rows.
	if ev.count() != 6 {
		t.Errorf("announcements = %d, want 6", ev.count())
	}
	if rows := s.auditRows(auditlog.ActionCoverUpdate); len(rows) != 6 {
		t.Errorf("COVER_UPDATE rows = %d, want 6", len(rows))
	}

	// Failures write and announce nothing.
	before := len(s.auditRows(auditlog.ActionCoverUpdate))
	bytesBefore := s.storedCover(id)
	s.expect(s.upload(id, "file", "x.png", []byte("not an image at all")), http.StatusUnprocessableEntity)
	if ev.count() != 6 || len(s.auditRows(auditlog.ActionCoverUpdate)) != before || !bytes.Equal(bytesBefore, s.storedCover(id)) {
		t.Error("a rejected cover changed state")
	}

	// Nothing under the library root was written by any of it.
	if after := treeState(t, s.root); after != libBefore {
		t.Errorf("library root changed:\n%s\n%s", libBefore, after)
	}
}

func TestMetadataCoverUploadRejections(t *testing.T) {
	s, id := newPutFixture(t)

	// Wrong bytes under an image content type and filename: 422.
	body := s.expect(s.upload(id, "file", "cover.png", []byte("GIF89a....")), http.StatusUnprocessableEntity)
	if !strings.Contains(body.Body.String(), "COVER_INVALID_IMAGE") {
		t.Errorf("body = %s", body.Body)
	}
	// GIF is not accepted even with real GIF bytes.
	s.expect(s.upload(id, "file", "cover.gif", []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")), http.StatusUnprocessableEntity)
	// Truncated PNG.
	png := coverTestPNG(t, 10, 10)
	s.expect(s.upload(id, "file", "cover.png", png[:len(png)/2]), http.StatusUnprocessableEntity)
	// More than 10 MB: 422, never a 5xx.
	big := append(append([]byte{}, png[:8]...), bytes.Repeat([]byte{0}, 10<<20+1)...)
	s.expect(s.upload(id, "file", "big.png", big), http.StatusUnprocessableEntity)
	// Body over the 10 MB + 64 KB cap.
	huge := bytes.Repeat([]byte{0}, 10<<20+80<<10)
	s.expect(s.upload(id, "file", "huge.png", huge), http.StatusUnprocessableEntity)

	// Wrong field name, no multipart, empty body: 400.
	s.expect(s.upload(id, "image", "cover.png", png), http.StatusBadRequest)
	s.expect(s.doRaw(http.MethodPost, coverPath(id, ""), "application/json", strings.NewReader(`{}`)), http.StatusBadRequest)
	s.expect(s.do(http.MethodPost, coverPath(id, ""), nil), http.StatusBadRequest)

	// None of those wrote anything.
	if _, err := os.Stat(filepath.Join(s.data, "covers", fmt.Sprintf("%d.img", id))); err == nil {
		t.Error("a rejected upload left a cover file")
	}
	if entries, _ := os.ReadDir(filepath.Join(s.data, "covers")); len(entries) != 0 {
		t.Errorf("covers dir has %d leftovers", len(entries))
	}
	if rows := s.auditRows(auditlog.ActionCoverUpdate); len(rows) != 0 {
		t.Errorf("COVER_UPDATE rows = %d after rejections", len(rows))
	}
}

func TestMetadataCoverFetchRequestShape(t *testing.T) {
	s, id := newPutFixture(t)
	s.mdSvc.Providers = newFakeProviders(coverTestPNG(t, 20, 30))

	for name, body := range map[string]any{
		"neither":           map[string]any{},
		"both":              map[string]any{"url": "http://a.test/c.png", "provider": "fake", "externalId": "X1"},
		"url and provider":  map[string]any{"url": "http://a.test/c.png", "provider": "fake"},
		"provider alone":    map[string]any{"provider": "fake"},
		"external id alone": map[string]any{"externalId": "X1"},
		"blank url":         map[string]any{"url": "  "},
		"unknown key":       map[string]any{"url": "http://a.test/c.png", "extra": 1},
		"null url":          map[string]any{"url": nil},
		"overlong url":      map[string]any{"url": "http://a.test/" + strings.Repeat("a", 3000)},
		"blank provider":    map[string]any{"provider": " ", "externalId": "X1"},
		"blank external id": map[string]any{"provider": "fake", "externalId": ""},
		"url null+provider": map[string]any{"url": nil, "provider": "fake", "externalId": "X1"},
	} {
		rec := s.do(http.MethodPost, coverPath(id, "/fetch"), body)
		if name == "url null+provider" {
			// A null url is an absent url: the provider form stands alone.
			if rec.Code != http.StatusOK {
				t.Errorf("%s: status = %d %s", name, rec.Code, rec.Body)
			}
			continue
		}
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "VALIDATION_FAILED") {
			t.Errorf("%s: status = %d %s, want 400 VALIDATION_FAILED", name, rec.Code, rec.Body)
		}
	}

	// Unknown provider: 404 PROVIDER_NOT_FOUND. A known provider with an
	// unknown record or no cover: 502 COVER_FETCH_FAILED.
	rec := s.expect(s.do(http.MethodPost, coverPath(id, "/fetch"),
		map[string]any{"provider": "nope", "externalId": "X1"}), http.StatusNotFound)
	if !strings.Contains(rec.Body.String(), "PROVIDER_NOT_FOUND") {
		t.Errorf("body = %s", rec.Body)
	}
	rec = s.expect(s.do(http.MethodPost, coverPath(id, "/fetch"),
		map[string]any{"provider": "fake", "externalId": "missing"}), http.StatusBadGateway)
	if !strings.Contains(rec.Body.String(), "COVER_FETCH_FAILED") {
		t.Errorf("body = %s", rec.Body)
	}
}

// The hostile-URL matrix end to end: every URL is refused or fails before any
// byte of a protected address is dialled, with the contract's error codes.
func TestMetadataCoverFetchURLMatrix(t *testing.T) {
	s, id := newPutFixture(t)
	img := coverTestPNG(t, 12, 18)

	n := newCoverNet(map[string][]byte{"ok.example.test": img})
	n.ips["rebind.example.test"] = []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.5")}
	n.ips["private.example.test"] = []netip.Addr{netip.MustParseAddr("192.168.1.10")}
	n.ips["meta.example.test"] = []netip.Addr{netip.MustParseAddr("169.254.169.254")}
	n.ips["v6.example.test"] = []netip.Addr{netip.MustParseAddr("::1")}
	n.ips["mapped.example.test"] = []netip.Addr{netip.MustParseAddr("::ffff:127.0.0.1")}
	n.ips["localhost"] = []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	// Spellings a libc resolver turns into 127.0.0.1: they are not IP literals
	// to netip, so they must reach the resolver and be denied by its answer.
	for _, alias := range []string{"2130706433", "0x7f000001", "017700000001", "127.1"} {
		n.ips[alias] = []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	}
	for host, h := range map[string]http.HandlerFunc{
		"redir-meta.example.test": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data", http.StatusFound)
		},
		"redir-scheme.example.test": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "ftp://ok.example.test/c.png", http.StatusFound)
		},
		"redir-userinfo.example.test": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://u:p@ok.example.test/c.png", http.StatusFound)
		},
		"redir-ok.example.test": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://ok.example.test/c.png", http.StatusFound)
		},
		"loop.example.test": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://loop.example.test/again", http.StatusFound)
		},
		"gone.example.test": func(w http.ResponseWriter, r *http.Request) { http.Error(w, "gone", http.StatusNotFound) },
		"boom.example.test": func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", http.StatusInternalServerError) },
		"text.example.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png") // a lie
			_, _ = w.Write([]byte("<html>not an image</html>"))
		},
		"huge.example.test": func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(bytes.Repeat([]byte{0}, 10<<20+10))
		},
	} {
		n.handlers[host] = h
		if _, ok := n.ips[host]; !ok {
			n.ips[host] = []netip.Addr{netip.MustParseAddr("93.184.216.34")}
		}
	}
	s.mdSvc.Fetcher = n.client()

	const (
		forbidden = "COVER_URL_FORBIDDEN"
		failed    = "COVER_FETCH_FAILED"
		invalid   = "COVER_INVALID_IMAGE"
	)
	cases := []struct {
		name, url string
		status    int
		code      string
	}{
		{"loopback literal", "http://127.0.0.1/c.png", 422, forbidden},
		{"loopback with port", "http://127.0.0.1:8080/c.png", 422, forbidden},
		{"metadata literal", "http://169.254.169.254/latest/meta-data", 422, forbidden},
		{"ipv6 loopback", "http://[::1]/c.png", 422, forbidden},
		{"private literal", "http://10.0.0.1/c.png", 422, forbidden},
		{"decimal ipv4", "http://2130706433/c.png", 422, forbidden},
		{"hex ipv4", "http://0x7f000001/c.png", 422, forbidden},
		{"octal ipv4", "http://017700000001/c.png", 422, forbidden},
		{"short ipv4", "http://127.1/c.png", 422, forbidden},
		{"zero address", "http://0.0.0.0/c.png", 422, forbidden},
		{"ipv4-mapped", "http://[::ffff:127.0.0.1]/c.png", 422, forbidden},
		{"localhost name", "http://localhost/c.png", 422, forbidden},
		{"name to private", "http://private.example.test/c.png", 422, forbidden},
		{"name to metadata", "http://meta.example.test/c.png", 422, forbidden},
		{"name to ipv6 loopback", "http://v6.example.test/c.png", 422, forbidden},
		{"name to mapped loopback", "http://mapped.example.test/c.png", 422, forbidden},
		{"mixed answer set", "http://rebind.example.test/c.png", 422, forbidden},
		{"ftp scheme", "ftp://ok.example.test/c.png", 422, forbidden},
		{"file scheme", "file:///etc/passwd", 422, forbidden},
		{"userinfo", "http://user:pw@ok.example.test/c.png", 422, forbidden},
		{"no host", "http:///c.png", 422, forbidden},
		{"redirect to metadata", "http://redir-meta.example.test/x", 422, forbidden},
		{"redirect to ftp", "http://redir-scheme.example.test/x", 422, forbidden},
		{"redirect with userinfo", "http://redir-userinfo.example.test/x", 422, forbidden},
		{"redirect loop", "http://loop.example.test/x", 502, failed},
		{"unknown host", "http://nxdomain.example.test/c.png", 502, failed},
		{"upstream 404", "http://gone.example.test/c.png", 502, failed},
		{"upstream 500", "http://boom.example.test/c.png", 502, failed},
		{"oversize stream", "http://huge.example.test/c.png", 502, failed},
		{"html as image", "http://text.example.test/c.png", 422, invalid},
		{"ok", "http://ok.example.test/c.png", 200, ""},
		{"ok via redirect", "http://redir-ok.example.test/c.png", 200, ""},
	}
	for _, tc := range cases {
		rec := s.do(http.MethodPost, coverPath(id, "/fetch"), map[string]any{"url": tc.url})
		if rec.Code != tc.status || (tc.code != "" && !strings.Contains(rec.Body.String(), `"`+tc.code+`"`)) {
			t.Errorf("%s: %s -> %d %s, want %d %s", tc.name, tc.url, rec.Code, rec.Body, tc.status, tc.code)
		}
		if tc.status != 200 && strings.Contains(rec.Body.String(), "example.test") {
			t.Errorf("%s: error body echoes the URL host: %s", tc.name, rec.Body)
		}
	}

	// No protected address was ever dialled.
	for _, a := range n.dialedAddrs() {
		host, _, _ := net.SplitHostPort(a)
		ip := netip.MustParseAddr(host)
		if safehttp.IsDeniedAddr(ip) {
			t.Errorf("dialled a denied address: %s", a)
		}
	}
	// Only the two successes recorded a COVER_UPDATE row.
	if rows := s.auditRows(auditlog.ActionCoverUpdate); len(rows) != 2 {
		t.Errorf("COVER_UPDATE rows = %d, want 2", len(rows))
	}
}

func TestMetadataCoverPermissionsAndVisibility(t *testing.T) {
	s, id := newPutFixture(t)
	addPermUser(t, s, "nocaps", "")
	c := s.as("nocaps")
	for _, suffix := range []string{"", "/fetch", "/generate"} {
		rec := c.do(http.MethodPost, coverPath(id, suffix), map[string]any{"url": "http://a.test/c.png"})
		if rec.Code != http.StatusForbidden {
			t.Errorf("no capability %q: status = %d", suffix, rec.Code)
		}
		rec = s.do(http.MethodPost, coverPath(id+1000, suffix), map[string]any{"url": "http://a.test/c.png"})
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "BOOK_NOT_FOUND") {
			t.Errorf("unknown book %q: status = %d %s", suffix, rec.Code, rec.Body)
		}
	}
	if rows := s.auditRows(auditlog.ActionCoverUpdate); len(rows) != 0 {
		t.Errorf("rows = %d", len(rows))
	}
	_ = domain.PermEditMetadata
}

// READ_ONLY_STORAGE does not gate covers: they are written under DATA_DIR only.
func TestMetadataCoverReadOnlyStorage(t *testing.T) {
	s := newServerStorage(t, true, nil, nil, nil, nil).asAdmin()
	writeEPUBWith(t, s.root, "ro/alpha.epub", "Read Only Alpha", "Ann One")
	s.scan(s.createLibrary("RO Library"))
	id := s.firstBookIDNoScan()
	s.mdSvc.Fetcher = coverFetcherStub(t, map[string][]byte{"covers.example.test": coverTestPNG(t, 9, 9)})

	before := treeState(t, s.root)
	s.expect(s.upload(id, "file", "c.png", coverTestPNG(t, 30, 40)), http.StatusOK)
	s.expect(s.do(http.MethodPost, coverPath(id, "/fetch"), map[string]any{"url": "http://covers.example.test/c.png"}), http.StatusOK)
	s.expect(s.do(http.MethodPost, coverPath(id, "/generate"), nil), http.StatusOK)
	if after := treeState(t, s.root); after != before {
		t.Errorf("read-only library root changed:\n%s\n%s", before, after)
	}
	if src, locked := s.coverMeta(id); src != "MANUAL" || !locked {
		t.Errorf("source=%q locked=%v", src, locked)
	}
}
