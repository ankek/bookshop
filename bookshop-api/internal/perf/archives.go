package perf

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"maps"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/scanner"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// ZIP archive targets (SC-008; NFR-008..NFR-011; DEC-040). The scenarios are
// run by hand or nightly through `perf-seed measure-archives`; they are never
// invoked from CI.
const (
	// ArchiveEntries is the entry count of the first-scan scenario (NFR-009).
	ArchiveEntries = 1000
	// ArchiveEntryBytes is the uncompressed size of each first-scan entry.
	ArchiveEntryBytes = 32 << 10
	// ArchiveThroughputRatioTarget is the minimum zip/loose first-scan
	// throughput ratio (NFR-009).
	ArchiveThroughputRatioTarget = 0.7
	// ArchiveBigEntryBytes is the deflated entry of the download scenario.
	ArchiveBigEntryBytes = 20 << 20
	// ArchiveTailBytes is the size of the last-bytes Range (NFR-010).
	ArchiveTailBytes = 1 << 20
	// ArchiveTTFBP95Target bounds the first-byte time p95 of a 20 MB deflated
	// entry download (NFR-010).
	ArchiveTTFBP95Target = 300 * time.Millisecond
	// ArchiveRangeTarget bounds a last-1 MB Range request (NFR-010).
	ArchiveRangeTarget = time.Second
	// ArchiveListP95Target bounds GET /books p95 at 50k books with the zip
	// present (NFR-011; the NFR-05 idle target, unchanged).
	ArchiveListP95Target = IdleP95Target

	// ArchiveBigEntryName is the entry (and so the book title) that
	// `perf-seed seed-archives` writes and the HTTP scenario looks up.
	ArchiveBigEntryName = "perf-archive-big.fb2"
	// ArchiveBigSearch finds the big entry's book with GET /books?search=.
	ArchiveBigSearch = "perf-archive-big"
)

var archiveVocab = []string{
	"harbor", "lantern", "winter", "garden", "ledger", "orbit", "cipher", "meadow",
	"atlas", "ember", "compass", "tide", "summit", "echo", "river", "stone", "paper",
	"window", "copper", "silver", "forest", "market", "island", "bridge", "candle",
	"anchor", "ribbon", "thunder", "velvet", "marble", "saddle", "feather", "mirror",
	"quiet", "bright", "narrow", "hollow", "gentle", "distant", "ancient", "restless",
	"carried", "whispered", "gathered", "followed", "remained", "watched", "turned",
	"the", "and", "of", "to", "in", "was", "with", "under", "over", "between",
}

// ArchiveBody returns n bytes of pseudo-random words from a small vocabulary.
// It deflates to roughly a quarter of its size, so it stays far below the
// archive MaxRatio of 100:1 that a repetitive body would trip (ErrRatio).
func ArchiveBody(rng *rand.Rand, n int) []byte {
	b := make([]byte, 0, n+16)
	for len(b) < n {
		b = append(b, archiveVocab[rng.Intn(len(archiveVocab))]...)
		if rng.Intn(12) == 0 {
			b = append(b, '.', '\n')
		} else {
			b = append(b, ' ')
		}
	}
	return b[:n]
}

// ArchiveFixtureTime is the fixed mtime of every fixture.
var ArchiveFixtureTime = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

// ArchiveEntryName is the name of the i-th first-scan entry.
func ArchiveEntryName(i int) string { return fmt.Sprintf("perf-entry-%05d.fb2", i) }

// WriteZip writes a zip of deflated entries (name -> body, in order) to path.
func WriteZip(path string, names []string, bodies [][]byte) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(f)
	for i, name := range names {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: ArchiveFixtureTime})
		if err != nil {
			f.Close()
			return err
		}
		if _, err := w.Write(bodies[i]); err != nil {
			f.Close()
			return err
		}
	}
	if err := zw.Close(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Chtimes(path, ArchiveFixtureTime, ArchiveFixtureTime)
}

// ----------------------------------------------- first scan and rescan -----

// ArchiveScanConfig configures the in-process scan scenarios. They run the
// real scanner and archive opener over fixtures in a temporary directory with
// an in-memory store, so they need neither Postgres nor a server.
type ArchiveScanConfig struct {
	// Entries is the entry (and loose file) count; 0 means ArchiveEntries.
	Entries int
	// EntryBytes is the uncompressed size of each entry; 0 means
	// ArchiveEntryBytes.
	EntryBytes int
	// Seed seeds the fixture bodies.
	Seed int64
	// Dir is the parent of the scratch directory; empty uses the OS default.
	Dir string
	// StoreLatency is a per-book delay modelling the database insert the
	// in-memory store lacks. With 0 the ratio measures only the scanner's own
	// cost (walk, index, inflate) against a free store and is pessimistic for
	// the zip: a real scan spends its time in Postgres. Set it to the insert
	// latency of the target deployment (about 1ms) for a comparable number.
	StoreLatency time.Duration
}

func (c ArchiveScanConfig) withDefaults() ArchiveScanConfig {
	if c.Entries <= 0 {
		c.Entries = ArchiveEntries
	}
	if c.EntryBytes <= 0 {
		c.EntryBytes = ArchiveEntryBytes
	}
	return c
}

// ArchiveScanResult is the outcome of the first-scan and rescan scenarios.
type ArchiveScanResult struct {
	Entries int
	// LooseDuration and ZipDuration are the first-scan wall times of the same
	// files as loose files and as entries of one deflated zip.
	LooseDuration time.Duration
	ZipDuration   time.Duration
	// Ratio is zip throughput divided by loose throughput.
	Ratio float64
	// ZipBooks is the books the zip scan created (must equal Entries).
	ZipBooks int64
	// FirstIndexReads and FirstOpened are the zip's counters after the first
	// scan: proof the counters move at all.
	FirstIndexReads int64
	FirstOpened     int64
	// RescanIndexReads and RescanOpened are the counter deltas of an
	// unchanged rescan (NFR-008): both must be 0.
	RescanIndexReads int64
	RescanOpened     int64
	// RescanFound is the files the rescan still saw.
	RescanFound int64
}

// ThroughputOK reports whether the zip scan reached the NFR-009 ratio and
// created every book.
func (r ArchiveScanResult) ThroughputOK() bool {
	return r.ZipBooks == int64(r.Entries) && r.Ratio >= ArchiveThroughputRatioTarget
}

// RescanOK reports whether an unchanged rescan opened 0 zips (NFR-008).
func (r ArchiveScanResult) RescanOK() bool {
	return r.RescanIndexReads == 0 && r.RescanOpened == 0 && r.RescanFound == int64(r.Entries)
}

// Passed reports whether both scan scenarios met their targets.
func (r ArchiveScanResult) Passed() bool { return r.ThroughputOK() && r.RescanOK() }

// MeasureArchiveScan runs NFR-009 (first scan, zip versus loose) and NFR-008
// (unchanged rescan opens 0 zips). NFR-008 is measured with two counters that
// must both stay at 0: Scanner.IndexReads (central-directory reads) and
// Opener.Opened (zips opened for extraction).
func MeasureArchiveScan(ctx context.Context, cfg ArchiveScanConfig) (ArchiveScanResult, error) {
	cfg = cfg.withDefaults()
	res := ArchiveScanResult{Entries: cfg.Entries}

	base, err := os.MkdirTemp(cfg.Dir, "perf-archives-*")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(base)

	rng := rand.New(rand.NewSource(cfg.Seed))
	names := make([]string, cfg.Entries)
	bodies := make([][]byte, cfg.Entries)
	for i := range names {
		names[i] = ArchiveEntryName(i)
		bodies[i] = ArchiveBody(rng, cfg.EntryBytes)
	}

	// Loose twin.
	looseRoot := filepath.Join(base, "loose", "lib")
	if err := os.MkdirAll(looseRoot, 0o755); err != nil {
		return res, err
	}
	for i, n := range names {
		p := filepath.Join(looseRoot, n)
		if err := os.WriteFile(p, bodies[i], 0o644); err != nil {
			return res, err
		}
		if err := os.Chtimes(p, ArchiveFixtureTime, ArchiveFixtureTime); err != nil {
			return res, err
		}
	}
	// Zip.
	zipRoot := filepath.Join(base, "zip", "lib")
	if err := os.MkdirAll(zipRoot, 0o755); err != nil {
		return res, err
	}
	if err := WriteZip(filepath.Join(zipRoot, "perf-many.zip"), names, bodies); err != nil {
		return res, err
	}

	loose, err := newArchiveScanRig(filepath.Join(base, "loose"), looseRoot, cfg.StoreLatency)
	if err != nil {
		return res, err
	}
	start := time.Now()
	lr, err := loose.sc.Scan(ctx, loose.lib, nil)
	res.LooseDuration = time.Since(start)
	if err != nil {
		return res, fmt.Errorf("loose scan: %w", err)
	}
	if lr.BooksCreated != int64(cfg.Entries) {
		return res, fmt.Errorf("loose scan created %d books, want %d", lr.BooksCreated, cfg.Entries)
	}

	zr, err := newArchiveScanRig(filepath.Join(base, "zip"), zipRoot, cfg.StoreLatency)
	if err != nil {
		return res, err
	}
	start = time.Now()
	zres, err := zr.sc.Scan(ctx, zr.lib, nil)
	res.ZipDuration = time.Since(start)
	if err != nil {
		return res, fmt.Errorf("zip scan: %w", err)
	}
	res.ZipBooks = zres.BooksCreated
	if res.ZipDuration > 0 {
		res.Ratio = float64(res.LooseDuration) / float64(res.ZipDuration)
	}
	res.FirstIndexReads, res.FirstOpened = zr.sc.IndexReads(), zr.opener.Opened()

	// Unchanged rescan: nothing may open the zip.
	reads0, opened0 := zr.sc.IndexReads(), zr.opener.Opened()
	rescan, err := zr.sc.Scan(ctx, zr.lib, nil)
	if err != nil {
		return res, fmt.Errorf("zip rescan: %w", err)
	}
	res.RescanIndexReads = zr.sc.IndexReads() - reads0
	res.RescanOpened = zr.opener.Opened() - opened0
	res.RescanFound = rescan.FilesFound
	return res, nil
}

// ReportArchiveScan writes a human-readable summary and the verdicts.
func ReportArchiveScan(w io.Writer, r ArchiveScanResult) {
	verdict := func(ok bool) string {
		if ok {
			return "PASS"
		}
		return "FAIL"
	}
	rate := func(d time.Duration) float64 {
		if d <= 0 {
			return 0
		}
		return float64(r.Entries) / d.Seconds()
	}
	fmt.Fprintf(w, "%-34s n=%d time=%s (%.0f files/s)\n", "first scan, loose files", r.Entries, r.LooseDuration, rate(r.LooseDuration))
	fmt.Fprintf(w, "%-34s n=%d time=%s (%.0f files/s) books=%d\n", "first scan, deflated zip", r.Entries, r.ZipDuration, rate(r.ZipDuration), r.ZipBooks)
	fmt.Fprintf(w, "NFR-009 zip/loose throughput ratio %.2f (target >= %.2f) %s\n",
		r.Ratio, ArchiveThroughputRatioTarget, verdict(r.ThroughputOK()))
	fmt.Fprintf(w, "first scan counters: index reads=%d opened=%d\n", r.FirstIndexReads, r.FirstOpened)
	fmt.Fprintf(w, "NFR-008 unchanged rescan: index reads=%d opened=%d found=%d (target 0 / 0) %s\n",
		r.RescanIndexReads, r.RescanOpened, r.RescanFound, verdict(r.RescanOK()))
}

// archiveScanRig is one scanner over one scratch library.
type archiveScanRig struct {
	sc     *scanner.Scanner
	opener *archive.Opener
	lib    *domain.Library
}

func newArchiveScanRig(base, libRoot string, latency time.Duration) (*archiveScanRig, error) {
	imp := filepath.Join(base, "import")
	tmp := filepath.Join(base, "tmp")
	for _, d := range []string{imp, tmp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	resolver, err := pathx.New(libRoot, imp, false)
	if err != nil {
		return nil, err
	}
	repo := newMemRepo()
	repo.latency = latency
	opener := &archive.Opener{Paths: resolver, TempDir: tmp, Limits: archive.DefaultLimits()}
	return &archiveScanRig{
		opener: opener,
		sc: &scanner.Scanner{
			Paths:      resolver,
			Books:      repo,
			Archives:   repo,
			Extractors: format.NewRegistry(readAllExtractor{}),
			Opener:     opener,
			TempDir:    tmp,
		},
		lib: &domain.Library{
			ID:               1,
			Name:             "perf-archives",
			Paths:            []domain.LibraryPath{{LibraryID: 1, Path: "."}},
			OrganizationMode: domain.ModeBookPerFile,
			AllowedFormats:   []domain.FileType{domain.FileTypeFB2},
			FormatPriority:   []domain.FileType{domain.FileTypeFB2},
			ScanArchives:     true,
		},
	}, nil
}

// readAllExtractor stands in for a format extractor: it reads the whole file,
// so a zip entry pays its real inflate and a loose file its real read.
type readAllExtractor struct{}

func (readAllExtractor) FileType() domain.FileType { return domain.FileTypeFB2 }

func (readAllExtractor) Extract(_ context.Context, r io.ReaderAt, size int64) (format.Metadata, error) {
	if _, err := io.Copy(io.Discard, io.NewSectionReader(r, 0, size)); err != nil {
		return format.Metadata{}, err
	}
	return format.Metadata{Title: "Perf"}, nil
}

func (readAllExtractor) Cover(context.Context, io.ReaderAt, int64) (format.Cover, error) {
	return format.Cover{}, format.ErrNoMetadata
}

// memRepo is an in-memory scanner.BookRepo and scanner.ArchiveRepo, just
// enough for the scan scenarios to run without a database.
type memRepo struct {
	mu       sync.Mutex
	nextBook int64
	nextFile int64
	files    map[domain.FileKey]postgres.ExistingFile
	archives map[string]domain.Archive
	// latency is slept once per InsertBook (see ArchiveScanConfig.StoreLatency).
	latency time.Duration
}

func newMemRepo() *memRepo {
	return &memRepo{files: map[domain.FileKey]postgres.ExistingFile{}, archives: map[string]domain.Archive{}}
}

func (m *memRepo) addFile(bookID int64, f postgres.NewFile) {
	m.nextFile++
	entry := ""
	if f.ArchiveEntry != nil {
		entry = *f.ArchiveEntry
	}
	m.files[domain.FileKey{SubPath: f.SubPath, Entry: entry}] = postgres.ExistingFile{
		FileID: m.nextFile, BookID: bookID, SubPath: f.SubPath, Size: f.SizeBytes,
		ModUnix: f.ModifiedAt.Unix(), DRMProtected: f.DRMProtected,
		ArchiveEntry: f.ArchiveEntry, FileHash: f.FileHash,
	}
}

func (m *memRepo) ExistingFiles(context.Context, int64) (map[domain.FileKey]postgres.ExistingFile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[domain.FileKey]postgres.ExistingFile, len(m.files))
	maps.Copy(out, m.files)
	return out, nil
}

func (m *memRepo) InsertBook(_ context.Context, b postgres.NewBook) (int64, error) {
	if m.latency > 0 {
		time.Sleep(m.latency)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextBook++
	for _, f := range b.Files {
		m.addFile(m.nextBook, f)
	}
	return m.nextBook, nil
}

func (m *memRepo) AttachFile(_ context.Context, bookID int64, f postgres.NewFile) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.addFile(bookID, f)
	return nil
}

func (m *memRepo) SoftDeleteBooks(_ context.Context, ids []int64) (int64, []postgres.Promotion, error) {
	return int64(len(ids)), nil, nil
}
func (m *memRepo) UpsertCover(context.Context, int64, string, int32, int32) error { return nil }
func (m *memRepo) RestoreBooks(_ context.Context, ids []int64) (int64, error) {
	return int64(len(ids)), nil
}
func (m *memRepo) MarkFilesMissing(context.Context, []int64) error           { return nil }
func (m *memRepo) MarkFilesPresent(context.Context, []int64) error           { return nil }
func (m *memRepo) MoveFile(context.Context, int64, postgres.NewFile) error   { return nil }
func (m *memRepo) BooksWithoutFiles(context.Context, int64) ([]int64, error) { return nil, nil }
func (m *memRepo) RefreshCover(context.Context, int64, func() (postgres.CoverImage, bool)) (bool, error) {
	return false, nil
}
func (m *memRepo) RefreshFile(context.Context, int64, int64, time.Time, bool, string) (bool, error) {
	return false, nil
}
func (m *memRepo) RefreshBookMetadata(context.Context, int64, domain.BookMetadata, []string, []string) (bool, error) {
	return false, nil
}

func (m *memRepo) ArchivesFor(context.Context, int64) (map[string]domain.Archive, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]domain.Archive, len(m.archives))
	maps.Copy(out, m.archives)
	return out, nil
}

func (m *memRepo) UpsertArchive(_ context.Context, a domain.Archive) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.archives[a.SubPath] = a
	return nil
}

func (m *memRepo) DeleteArchives(_ context.Context, _ int64, subs []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range subs {
		delete(m.archives, s)
	}
	return nil
}

func (m *memRepo) MoveArchive(_ context.Context, _ int64, oldSub, newSub string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a, ok := m.archives[oldSub]; ok {
		delete(m.archives, oldSub)
		a.SubPath = newSub
		m.archives[newSub] = a
	}
	return nil
}

// ---------------------------------------------- download and list (HTTP) --

// ArchiveHTTPConfig configures the server-side archive scenarios: the 20 MB
// deflated entry download (NFR-010) and GET /books at 50k books with the zip
// present (NFR-011). The server must already have scanned a library seeded by
// `perf-seed seed` and `perf-seed seed-archives`.
type ArchiveHTTPConfig struct {
	// Config supplies BaseURL, Token, Requests (list calls), Concurrency,
	// PageSize and Client.
	Config
	// DownloadRequests is the number of TTFB samples (default 20). Downloads
	// run one at a time: a deflated stream is expensive and the server caps
	// concurrent ones (503).
	DownloadRequests int
	// RangeRequests is the number of last-1 MB Range samples (default 5).
	RangeRequests int
	// Search finds the big entry's book; empty uses ArchiveBigSearch.
	Search string
	// BookID and FileID name the entry directly; zero discovers them.
	BookID, FileID int64
	// TailBytes is the size of the Range; 0 means ArchiveTailBytes.
	TailBytes int64
}

func (c *ArchiveHTTPConfig) withDefaults() ArchiveHTTPConfig {
	out := *c
	out.Config = c.Config.withDefaults()
	if out.DownloadRequests <= 0 {
		out.DownloadRequests = 20
	}
	if out.RangeRequests <= 0 {
		out.RangeRequests = 5
	}
	if out.Search == "" {
		out.Search = ArchiveBigSearch
	}
	if out.TailBytes <= 0 {
		out.TailBytes = ArchiveTailBytes
	}
	return out
}

// ArchiveHTTPResult is the outcome of the HTTP archive scenarios.
type ArchiveHTTPResult struct {
	// TTFB is the time to the first body byte of a full download.
	TTFB Stats
	// Range is the time to read the last TailBytes of the entry.
	Range     Stats
	TailBytes int64
	// EntrySize is the size of the entry measured.
	EntrySize int64
	// List is GET /books with the zip present.
	List Stats
}

// TTFBOK reports whether TTFB p95 met NFR-010 with no failed request.
func (r ArchiveHTTPResult) TTFBOK() bool { return statsOK(r.TTFB, ArchiveTTFBP95Target) }

// RangeOK reports whether every Range finished under ArchiveRangeTarget. It
// checks the slowest run: there are few samples.
func (r ArchiveHTTPResult) RangeOK() bool {
	return r.Range.Count > 0 && r.Range.Errors == 0 && r.Range.Max < ArchiveRangeTarget
}

// ListOK reports whether GET /books p95 met NFR-011.
func (r ArchiveHTTPResult) ListOK() bool { return statsOK(r.List, ArchiveListP95Target) }

// Passed reports whether every HTTP archive scenario met its target.
func (r ArchiveHTTPResult) Passed() bool { return r.TTFBOK() && r.RangeOK() && r.ListOK() }

// FindArchiveEntry returns the book and file ids of the entry whose title
// matches search, via GET /books?search=; the file must be an archive entry.
func FindArchiveEntry(ctx context.Context, cfg Config, search string) (bookID, fileID, size int64, err error) {
	cfg = cfg.withDefaults()
	var out struct {
		Content []struct {
			ID    int64 `json:"id"`
			Files []struct {
				ID               int64   `json:"id"`
				FileName         string  `json:"fileName"`
				SizeBytes        int64   `json:"sizeBytes"`
				ArchiveEntryPath *string `json:"archiveEntryPath"`
			} `json:"files"`
		} `json:"content"`
	}
	u := cfg.BaseURL + "/api/v1/books?size=20&search=" + url.QueryEscape(search)
	if _, err := cfg.timedDo(ctx, http.MethodGet, u, nil, &out); err != nil {
		return 0, 0, 0, fmt.Errorf("find archive entry: %w", err)
	}
	for _, b := range out.Content {
		for _, f := range b.Files {
			if f.ArchiveEntryPath != nil {
				return b.ID, f.ID, f.SizeBytes, nil
			}
		}
	}
	return 0, 0, 0, fmt.Errorf("no archive entry matches %q: seed with seed-archives and scan the library first", search)
}

func (c *Config) downloadURL(bookID, fileID int64) string {
	return fmt.Sprintf("%s/api/v1/books/%d/files/%d/download", c.BaseURL, bookID, fileID)
}

// timedTTFB issues a full download and returns the time until the first body
// byte, then abandons the body: only the first byte is the measurement.
func (c *Config) timedTTFB(ctx context.Context, u string) (time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	start := time.Now()
	resp, err := c.Client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("GET %s: status %d", req.URL.Path, resp.StatusCode)
	}
	var b [1]byte
	if _, err := io.ReadFull(resp.Body, b[:]); err != nil {
		return 0, fmt.Errorf("read first byte: %w", err)
	}
	return time.Since(start), nil
}

// timedTail reads the last tail bytes of an entry with one Range request and
// returns the whole-request latency.
func (c *Config) timedTail(ctx context.Context, u string, size, tail int64) (time.Duration, error) {
	if tail > size {
		tail = size
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", size-tail, size-1))
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	start := time.Now()
	resp, err := c.Client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	n, copyErr := io.Copy(io.Discard, resp.Body)
	d := time.Since(start)
	if resp.StatusCode != http.StatusPartialContent {
		return d, fmt.Errorf("GET %s range: status %d", req.URL.Path, resp.StatusCode)
	}
	if copyErr != nil {
		return d, copyErr
	}
	if n != tail {
		return d, fmt.Errorf("range returned %d bytes, want %d", n, tail)
	}
	return d, nil
}

// MeasureArchiveHTTP runs the NFR-010 download scenarios and the NFR-011 list
// scenario one after the other.
func MeasureArchiveHTTP(ctx context.Context, cfg ArchiveHTTPConfig) (ArchiveHTTPResult, error) {
	cfg = cfg.withDefaults()
	res := ArchiveHTTPResult{TailBytes: cfg.TailBytes}

	bookID, fileID, size := cfg.BookID, cfg.FileID, int64(0)
	if bookID == 0 || fileID == 0 {
		var err error
		if bookID, fileID, size, err = FindArchiveEntry(ctx, cfg.Config, cfg.Search); err != nil {
			return res, err
		}
	} else {
		// Size comes from the first Range response's absence; ask the server.
		var err error
		if size, err = probeSize(ctx, cfg.Config, cfg.downloadURL(bookID, fileID)); err != nil {
			return res, err
		}
	}
	res.EntrySize = size
	u := cfg.downloadURL(bookID, fileID)

	var err error
	res.TTFB, err = runConcurrent(ctx, 1, cfg.DownloadRequests, func(int) (time.Duration, error) {
		return cfg.timedTTFB(ctx, u)
	})
	if err != nil {
		return res, fmt.Errorf("ttfb phase: %w", err)
	}
	res.Range, err = runConcurrent(ctx, 1, cfg.RangeRequests, func(int) (time.Duration, error) {
		return cfg.timedTail(ctx, u, size, cfg.TailBytes)
	})
	if err != nil {
		return res, fmt.Errorf("range phase: %w", err)
	}
	res.List, err = RunIdle(ctx, cfg.Config)
	if err != nil {
		return res, fmt.Errorf("list phase: %w", err)
	}
	return res, nil
}

// probeSize reads the Content-Length of a download without reading its body.
func probeSize(ctx context.Context, cfg Config, u string) (int64, error) {
	resp, err := cfg.get(ctx, u)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength < 0 {
		return 0, fmt.Errorf("probe size: status %d, length %d", resp.StatusCode, resp.ContentLength)
	}
	return resp.ContentLength, nil
}

// ReportArchiveHTTP writes a human-readable summary and the NFR-010/011
// verdicts.
func ReportArchiveHTTP(w io.Writer, r ArchiveHTTPResult) {
	verdict := func(ok bool) string {
		if ok {
			return "PASS"
		}
		return "FAIL"
	}
	line := func(name string, s Stats, target string, ok bool) {
		fmt.Fprintf(w, "%-34s n=%d err=%d min=%s mean=%s p50=%s p95=%s p99=%s max=%s (target %s) %s\n",
			name, s.Count, s.Errors, s.Min, s.Mean, s.P50, s.P95, s.P99, s.Max, target, verdict(ok))
	}
	fmt.Fprintf(w, "entry size: %d bytes\n", r.EntrySize)
	line("deflated entry TTFB", r.TTFB, "p95 < "+ArchiveTTFBP95Target.String(), r.TTFBOK())
	line(fmt.Sprintf("last %d bytes Range", r.TailBytes), r.Range, "max < "+ArchiveRangeTarget.String(), r.RangeOK())
	line("GET /books (zip present)", r.List, "p95 < "+ArchiveListP95Target.String(), r.ListOK())
	if r.Passed() {
		fmt.Fprintln(w, "NFR-010/NFR-011: PASS")
	} else {
		fmt.Fprintln(w, "NFR-010/NFR-011: FAIL")
	}
}

// ScanLibrary starts a scan of the library and waits for its task to end. A
// task that ends in any state but COMPLETED is an error.
func ScanLibrary(ctx context.Context, cfg Config, libraryID int64) error {
	cfg = cfg.withDefaults()
	runCtx, cancel := context.WithTimeout(ctx, cfg.ScanTimeout)
	defer cancel()
	status, err := cfg.scanAndWait(runCtx, libraryID)
	if err != nil {
		return err
	}
	if status != "COMPLETED" {
		return fmt.Errorf("scan ended with status %s", status)
	}
	return nil
}
