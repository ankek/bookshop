package api_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
)

// Shared helpers of the zip-archive audits (T014). Fixtures are synthetic:
// zips are built in memory with archivetest.Build and hold generated EPUBs.

// auditMarker is stored uncompressed inside every synthetic EPUB, so any
// persisted copy of an entry's bytes (a spill, a cache, an extraction) is
// found by a plain byte search of the audited trees.
const auditMarker = "BOOKSHOP-AUDIT-MARKER-0f3a9c71d2"

// archiveEntryFixture is one book inside a zip.
type archiveEntryFixture struct {
	Zip    string // zip path relative to the library root
	Entry  string // entry name inside the zip
	Method uint16 // archivetest.Store or archivetest.Deflate
	Title  string
	Body   []byte // the entry's bytes (a complete EPUB)
}

// syntheticEPUB builds an EPUB with a cover and the audit marker. Every part
// is stored (not deflated) so the marker is visible in the raw bytes.
func syntheticEPUB(t *testing.T, title string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, body []byte) {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	add("mimetype", []byte("application/epub+zip"))
	add("META-INF/container.xml", []byte(`<?xml version="1.0"?>
<container xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="content.opf"/></rootfiles>
</container>`))
	add("content.opf", []byte(`<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>`+title+`</dc:title>
    <dc:creator>Audit Author</dc:creator>
    <dc:language>en</dc:language>
  </metadata>
  <manifest><item id="cover-image" href="cover.png" media-type="image/png" properties="cover-image"/></manifest>
</package>`))
	add("cover.png", pngBytes(t))
	add("marker.txt", []byte(auditMarker+" "+title+strings.Repeat(" padding", 40)))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// auditFixtures is the zip layout of both audits: stored and deflated zips,
// one nested directory, six books.
func auditFixtures(t *testing.T) (map[string][]archivetest.Spec, []archiveEntryFixture) {
	t.Helper()
	layout := []struct {
		zip    string
		entry  string
		method uint16
		title  string
	}{
		{"stored.zip", "alpha.epub", archivetest.Store, "Audit Alpha"},
		{"stored.zip", "beta.epub", archivetest.Store, "Audit Beta"},
		{"deflated.zip", "gamma.epub", archivetest.Deflate, "Audit Gamma"},
		{"deflated.zip", "delta.epub", archivetest.Deflate, "Audit Delta"},
		{"shelf/mixed.zip", "epsilon.epub", archivetest.Store, "Audit Epsilon"},
		{"shelf/mixed.zip", "zeta.epub", archivetest.Deflate, "Audit Zeta"},
	}
	specs := map[string][]archivetest.Spec{}
	var fx []archiveEntryFixture
	for _, l := range layout {
		body := syntheticEPUB(t, l.title)
		specs[l.zip] = append(specs[l.zip], archivetest.Spec{Name: l.entry, Body: body, Method: l.method})
		fx = append(fx, archiveEntryFixture{Zip: l.zip, Entry: l.entry, Method: l.method, Title: l.title, Body: body})
	}
	return specs, fx
}

// writeArchiveZips writes each zip of specs under root and returns its bytes.
func writeArchiveZips(t *testing.T, root string, specs map[string][]archivetest.Spec) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for rel, entries := range specs {
		data := archivetest.Build(entries...)
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
		out[rel] = data
	}
	return out
}

// createArchiveLibrary creates a library over the whole root with
// scanArchives on.
func (s *server) createArchiveLibrary(name string) int64 {
	s.t.Helper()
	rec := s.expect(s.do(http.MethodPost, "/api/v1/libraries", map[string]any{
		"name": name, "paths": []string{"."},
		"organizationMode": "AUTO_DETECT",
		"allowedFormats":   []string{"EPUB", "PDF", "CBX"},
		"formatPriority":   []string{"EPUB", "PDF"},
		"watch":            false, "fileNamingPattern": nil,
		"scanArchives": true,
	}), http.StatusCreated)
	var lib struct {
		ID int64 `json:"id"`
	}
	s.decode(rec, &lib)
	return lib.ID
}

// archiveEntryRow is one indexed book file that lives inside a zip.
type archiveEntryRow struct {
	BookID, FileID int64
	Zip, Entry     string
}

// archiveEntryRows lists every book_files row with an archive_entry, by
// (zip, entry).
func (s *server) archiveEntryRows() []archiveEntryRow {
	s.t.Helper()
	rows, err := s.pool.Query(context.Background(),
		`SELECT book_id, id, file_sub_path, archive_entry FROM book_files
		  WHERE archive_entry IS NOT NULL ORDER BY file_sub_path, archive_entry`)
	if err != nil {
		s.t.Fatal(err)
	}
	defer rows.Close()
	var out []archiveEntryRow
	for rows.Next() {
		var r archiveEntryRow
		if err := rows.Scan(&r.BookID, &r.FileID, &r.Zip, &r.Entry); err != nil {
			s.t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		s.t.Fatal(err)
	}
	return out
}

// requireEntryRows fails when the scan did not index every fixture entry, and
// returns the rows keyed "zip!entry".
func (s *server) requireEntryRows(fx []archiveEntryFixture) map[string]archiveEntryRow {
	s.t.Helper()
	got := map[string]archiveEntryRow{}
	for _, r := range s.archiveEntryRows() {
		got[r.Zip+"!"+r.Entry] = r
	}
	for _, f := range fx {
		if _, ok := got[f.Zip+"!"+f.Entry]; !ok {
			s.t.Fatalf("the scan did not index %s inside %s (%d archive entry rows in total): "+
				"a library with scanArchives=true must list the books inside zips", f.Entry, f.Zip, len(got))
		}
	}
	return got
}

// treeEntry is path metadata plus a content hash, for tree comparisons.
type treeEntry struct {
	Mode  fs.FileMode
	Size  int64
	MTime int64
	Bytes string // raw content of regular files up to treeBytesCap, else ""
}

const treeBytesCap = 1 << 20

// snapshotTree records every path under root (relative, directories included).
// A missing root is an empty tree.
func snapshotTree(t *testing.T, root string) map[string]treeEntry {
	t.Helper()
	out := map[string]treeEntry{}
	if _, err := os.Lstat(root); os.IsNotExist(err) {
		return out
	}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if rel == "." {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		e := treeEntry{Mode: info.Mode(), Size: info.Size(), MTime: info.ModTime().UnixNano()}
		if info.Mode().IsRegular() && info.Size() <= treeBytesCap {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			e.Bytes = string(b)
		}
		out[rel] = e
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// treeDiff names every added, removed or changed path between two snapshots.
func treeDiff(before, after map[string]treeEntry) (added, removed, changed []string) {
	for p, a := range after {
		b, ok := before[p]
		switch {
		case !ok:
			added = append(added, p)
		case a != b:
			changed = append(changed, p)
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			removed = append(removed, p)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	sort.Strings(changed)
	return
}

// requireTreeUnchanged fails with the exact paths that moved.
func requireTreeUnchanged(t *testing.T, what string, before, after map[string]treeEntry) {
	t.Helper()
	added, removed, changed := treeDiff(before, after)
	if len(added)+len(removed)+len(changed) > 0 {
		t.Errorf("%s changed: added=%v removed=%v changed=%v", what, added, removed, changed)
	}
}

// requireNoNewerThan fails for any path under root modified after marker.
func requireNoNewerThan(t *testing.T, root string, marker time.Time) {
	t.Helper()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.ModTime().After(marker) {
			rel, _ := filepath.Rel(root, p)
			t.Errorf("%s was modified at %s, after the start marker %s", rel, info.ModTime(), marker)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// requireNoMarker fails for any file under root that contains auditMarker.
func requireNoMarker(t *testing.T, what, root string) {
	t.Helper()
	if _, err := os.Lstat(root); os.IsNotExist(err) {
		return
	}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err == nil && bytes.Contains(b, []byte(auditMarker)) {
			rel, _ := filepath.Rel(root, p)
			t.Errorf("%s: %s holds extracted entry bytes", what, rel)
		}
		return nil
	})
}

// requireEmptyDir fails when dir exists and has entries (a missing dir is
// empty).
func requireEmptyDir(t *testing.T, dir string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) > 0 {
		names := make([]string, 0, len(ents))
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Errorf("%s is not empty: %v", dir, names)
	}
}

// downloadKind selects how an archive entry is fetched.
type downloadKind int

const (
	dlRESTFull downloadKind = iota
	dlRESTRange
	dlOPDSFull
	dlOPDSRange
	dlKinds
)

// auditRange is the byte range every Range download asks for.
const (
	auditRangeFirst = 3
	auditRangeLast  = 40
)

// fetchEntry downloads one entry the way kind says and checks the response
// against the fixture bytes. authz is the OPDS Basic header.
func (s *opdsServer) fetchEntry(kind downloadKind, row archiveEntryRow, want []byte, authz string) error {
	s.t.Helper()
	var rec *httptest.ResponseRecorder
	ranged := kind == dlRESTRange || kind == dlOPDSRange
	rangeHdr := fmt.Sprintf("bytes=%d-%d", auditRangeFirst, auditRangeLast)
	switch kind {
	case dlRESTFull, dlRESTRange:
		req := httptest.NewRequest(http.MethodGet,
			fmt.Sprintf("/api/v1/books/%d/files/%d/download", row.BookID, row.FileID), nil)
		req.Header.Set("Authorization", "Bearer "+s.token)
		if ranged {
			req.Header.Set("Range", rangeHdr)
		}
		rec = httptest.NewRecorder()
		s.handler.ServeHTTP(rec, req)
	default:
		req := httptest.NewRequest(http.MethodGet,
			fmt.Sprintf("%s/books/%d/files/%d/download", opdsPath, row.BookID, row.FileID), nil)
		req.RemoteAddr = "192.0.2.77:4000"
		req.Header.Set("Authorization", authz)
		if ranged {
			req.Header.Set("Range", rangeHdr)
		}
		rec = httptest.NewRecorder()
		s.handler.ServeHTTP(rec, req)
	}
	wantStatus, wantBody := http.StatusOK, want
	if ranged {
		wantStatus, wantBody = http.StatusPartialContent, want[auditRangeFirst:auditRangeLast+1]
	}
	if rec.Code != wantStatus {
		return fmt.Errorf("kind %d: %s!%s = %d, want %d: %.120s", kind, row.Zip, row.Entry, rec.Code, wantStatus, rec.Body)
	}
	if !bytes.Equal(rec.Body.Bytes(), wantBody) {
		return fmt.Errorf("kind %d: %s!%s body differs from the entry bytes (%d bytes, want %d)",
			kind, row.Zip, row.Entry, rec.Body.Len(), len(wantBody))
	}
	return nil
}

// ---------------------------------------------------------------------------
// Download helpers (T018). Additive: nothing above this line changed.
// ---------------------------------------------------------------------------

// dlVocab feeds dlWords. Random picks from a small vocabulary deflate about
// 3:1, well inside the archive MaxRatio of 100:1 (a maximally repetitive body
// is rejected with ErrRatio), yet stay compressible and cheap to build.
var dlVocab = strings.Fields("the of and to in is you that it he was for on are as with his they at be this " +
	"from have or by one had not but what all were when we there can an your which their said if do will each " +
	"about how up out them then she many some so these would other into has more her two like him see time " +
	"could no make than first been its who now people my made over did down only way find use may water long " +
	"little very after words called just where most know")

// dlWords returns about n bytes of seeded random words.
func dlWords(seed int64, n int) []byte {
	rng := rand.New(rand.NewSource(seed))
	var b bytes.Buffer
	b.Grow(n + 16)
	for b.Len() < n {
		b.WriteString(dlVocab[rng.Intn(len(dlVocab))])
		b.WriteByte(' ')
	}
	return b.Bytes()[:n]
}

// dlEPUB is a valid EPUB (cover and OPF title) with a stored words payload of
// about payload bytes, so a 20 MB entry still scans like a book.
func dlEPUB(t *testing.T, title string, seed int64, payload int) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, body []byte) {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	add("mimetype", []byte("application/epub+zip"))
	add("META-INF/container.xml", []byte(`<?xml version="1.0"?>
<container xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="content.opf"/></rootfiles>
</container>`))
	add("content.opf", []byte(`<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>`+title+`</dc:title>
    <dc:creator>Download Author</dc:creator>
    <dc:language>en</dc:language>
  </metadata>
  <manifest><item id="cover-image" href="cover.png" media-type="image/png" properties="cover-image"/></manifest>
</package>`))
	add("cover.png", pngBytes(t))
	add("payload.txt", dlWords(seed, payload))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// dlSum is the hex SHA-256 of b.
func dlSum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// dlLayout accumulates the zips and fixtures of one download test.
type dlLayout struct {
	specs map[string][]archivetest.Spec
	fx    []archiveEntryFixture
}

func newDlLayout() *dlLayout { return &dlLayout{specs: map[string][]archivetest.Spec{}} }

// add puts one entry into a zip.
func (l *dlLayout) add(zipRel, entry string, method uint16, body []byte) *dlLayout {
	l.specs[zipRel] = append(l.specs[zipRel], archivetest.Spec{Name: entry, Body: body, Method: method, Flags: archivetest.FlagUTF8})
	l.fx = append(l.fx, archiveEntryFixture{Zip: zipRel, Entry: entry, Method: method, Body: body})
	return l
}

// dlEnv is an admin server with a scanned archive library and the admin's
// OPDS Basic login: everything a download test needs.
type dlEnv struct {
	*opdsServer
	authz string
	lib   int64
	rows  map[string]archiveEntryRow
	zips  map[string][]byte
	fx    []archiveEntryFixture
	next  int
}

// newDlEnv writes the layout (and any loose files) under the library root,
// creates a scanArchives library, scans it and requires every entry indexed.
func newDlEnv(t *testing.T, l *dlLayout, loose map[string]string) *dlEnv {
	t.Helper()
	start := time.Now()
	s := newServer(t).asAdmin()
	t.Logf("newDlEnv: server up after %s", time.Since(start))
	zips := writeArchiveZips(t, s.root, l.specs)
	t.Logf("newDlEnv: zips written after %s", time.Since(start))
	for name, body := range loose {
		writeRaw(t, s.root, name, body)
	}
	lib := s.createArchiveLibrary("Download Zips")
	o := &opdsServer{server: s, gate: s.opdsGate()}
	e := &dlEnv{opdsServer: o, lib: lib, zips: zips, fx: l.fx,
		authz: login("admin")}
	if task := s.scan(lib); task["status"] != "COMPLETED" {
		t.Fatalf("scan ended %v, want COMPLETED: %v", task["status"], task)
	}
	t.Logf("newDlEnv: scan done after %s", time.Since(start))
	e.rows = s.requireEntryRows(l.fx)
	return e
}

func (e *dlEnv) row(zipRel, entry string) archiveEntryRow {
	e.t.Helper()
	r, ok := e.rows[zipRel+"!"+entry]
	if !ok {
		e.t.Fatalf("no indexed row for %s!%s", zipRel, entry)
	}
	return r
}

// looseRow returns the (book, file) ids of a loose file by name.
func (s *server) looseRow(name string) archiveEntryRow {
	s.t.Helper()
	var r archiveEntryRow
	if err := s.pool.QueryRow(context.Background(),
		`SELECT book_id, id FROM book_files WHERE archive_entry IS NULL AND file_name = $1`, name).
		Scan(&r.BookID, &r.FileID); err != nil {
		s.t.Fatalf("loose file %s was not indexed: %v", name, err)
	}
	return r
}

// The three download routes of one file.
func dlPrimaryPath(r archiveEntryRow) string {
	return fmt.Sprintf("/api/v1/books/%d/download", r.BookID)
}
func dlFilePath(r archiveEntryRow) string {
	return fmt.Sprintf("/api/v1/books/%d/files/%d/download", r.BookID, r.FileID)
}
func dlOPDSPath(r archiveEntryRow) string {
	return fmt.Sprintf("%s/books/%d/files/%d/download", opdsPath, r.BookID, r.FileID)
}

// dlRoute is a named way to fetch one file.
type dlRoute struct {
	name string
	path func(archiveEntryRow) string
	opds bool
}

var dlRoutes = []dlRoute{
	{"rest-primary", dlPrimaryPath, false},
	{"rest-file", dlFilePath, false},
	{"opds", dlOPDSPath, true},
}

// req performs one request in process: REST with the admin bearer token, OPDS
// with the admin's Basic login.
func (e *dlEnv) req(method, path string, opds bool, hdr map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if opds {
		e.next++
		req.RemoteAddr = fmt.Sprintf("192.0.2.%d:4000", 1+e.next%250)
		req.Header.Set("Authorization", e.authz)
	} else {
		req.Header.Set("Authorization", "Bearer "+e.token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

// addMember creates a non-admin account (password name+"-account-pw") with the
// given permissions and library grants.
func (s *server) addMember(name string, perms map[string]bool, libs ...int64) int64 {
	s.t.Helper()
	if libs == nil {
		libs = []int64{}
	}
	s.expect(s.do(http.MethodPost, "/api/v1/users", map[string]any{
		"username": name, "password": name + "-account-pw", "email": nil,
		"admin": false, "permissions": perms, "libraryIds": libs,
	}), http.StatusNoContent)
	var id int64
	if err := s.pool.QueryRow(context.Background(),
		`SELECT id FROM users WHERE username = $1`, name).Scan(&id); err != nil {
		s.t.Fatal(err)
	}
	return id
}

// tokenFor logs name in without touching the server's own token.
func (s *server) tokenFor(name string) string {
	s.t.Helper()
	rec := s.do(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": name, "password": name + "-account-pw",
	})
	if rec.Code != http.StatusOK {
		s.t.Fatalf("login as %s = %d: %s", name, rec.Code, rec.Body)
	}
	var tok struct {
		AccessToken string `json:"accessToken"`
	}
	s.decode(rec, &tok)
	return tok.AccessToken
}

// requireErrorGolden compares a REST error body to testdata/golden/<name>.json
// on everything but the request path and timestamp (the golden was written for
// a fixed example path; the path is checked against the request instead).
func requireErrorGolden(t *testing.T, name, wantPath string, body []byte) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "golden", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var want, got map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Errorf("body is not the %s error JSON: %v: %.200s", name, err, body)
		return
	}
	if got["path"] != wantPath {
		t.Errorf("error path = %v, want %s", got["path"], wantPath)
	}
	for _, k := range []string{"path", "timestamp"} {
		delete(want, k)
		delete(got, k)
	}
	wb, _ := json.Marshal(want)
	gb, _ := json.Marshal(got)
	if string(wb) != string(gb) {
		t.Errorf("error body differs from golden %s:\nwant %s\ngot  %s", name, wb, gb)
	}
}

// dlLive serves the app over a real loopback listener, for tests that need a
// transfer in flight (a held stream, a reset connection). It returns the
// server and a client whose connections keep a tiny receive buffer when
// smallRcvBuf is set (it makes a full transfer slow), so an unread body stays blocked in the server's write instead of vanishing into
// kernel buffers. The client has its own Transport: the package-wide
// no-live-dial guard on http.DefaultTransport is not involved.
func (e *dlEnv) dlLive(smallRcvBuf bool) (*httptest.Server, *http.Client) {
	e.t.Helper()
	srv := httptest.NewServer(e.handler)
	tr := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if tc, ok := c.(*net.TCPConn); ok && smallRcvBuf {
				_ = tc.SetReadBuffer(4096)
			}
			return c, err
		},
	}
	e.t.Cleanup(func() {
		tr.CloseIdleConnections()
		srv.CloseClientConnections()
		srv.Close()
	})
	return srv, &http.Client{Transport: tr}
}

// dlLiveGet issues a GET against srv for a download route, authenticated as
// the REST admin or as the OPDS credential.
func (e *dlEnv) dlLiveGet(ctx context.Context, c *http.Client, srv *httptest.Server, method, path string, opds bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, srv.URL+path, nil)
	if err != nil {
		return nil, err
	}
	if opds {
		req.Header.Set("Authorization", e.authz)
	} else {
		req.Header.Set("Authorization", "Bearer "+e.token)
	}
	return c.Do(req)
}
