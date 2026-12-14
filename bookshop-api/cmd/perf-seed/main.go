// Command perf-seed prepares and drives the NFR-05 performance measurement.
//
//	perf-seed seed    -root DIR [-books 50000 -files 100000 -fixtures sparse]
//	perf-seed measure -base-url URL -token T | -user U -password P [-library-id N]
//	perf-seed measure-metadata -base-url URL -token T | -user U -password P
//	perf-seed seed-archives -database-url URL -root DIR
//	perf-seed measure-archives [-scenario scan|http|all] -base-url URL -token T | -user U -password P [-library-id N]
//
// seed bulk-loads a synthetic library (default 50,000 books / 100,000 files)
// straight into PostgreSQL with COPY and writes matching fixture files under
// the content root, so a later full scan has real files to walk. measure runs
// the internal/perf load driver against a running server. measure-metadata runs
// the SC-011 / NFR-01 metadata scenarios (PUT, bulk edit, match-score list
// queries); it needs a library seeded by seed and a user that can edit metadata.
// seed-archives adds two zips to the seeded library and opts it in to zip
// scanning; measure-archives runs the ZIP scenarios (NFR-008..NFR-011): the
// in-process first-scan and rescan scenarios need no server, the HTTP ones need
// the zips scanned. Run by hand or nightly; never from CI.
//
// Everything is derived from -seed, so two runs with the same flags produce
// the same titles, authors, paths, and sizes.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	mrand "math/rand"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/perf"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

const (
	libraryName = "perf-library"
	// libraryDir is the library path under the content root.
	libraryDir = "perf"
	// booksPerDir spreads files over directories so no single directory holds
	// tens of thousands of entries.
	booksPerDir = 100
	// sparseSize is the apparent size of a sparse fixture (1 MiB, no blocks).
	sparseSize = 1 << 20
)

// fixtureTime is the fixed mtime given to every fixture and recorded in the
// database, so a scan sees every file as unchanged.
var fixtureTime = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

// extensions are cycled per file within a book; each maps to a file type the
// scanner recognizes.
var extensions = []struct{ ext, fileType string }{
	{"epub", "EPUB"}, {"pdf", "PDF"}, {"mobi", "MOBI"},
	{"fb2", "FB2"}, {"cbz", "CBX"}, {"azw3", "AZW3"},
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	code := realMain(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// realMain runs the CLI and returns the process exit code.
func realMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if err := run(ctx, args, stdout); err != nil {
		fmt.Fprintln(stderr, "perf-seed:", err)
		return 1
	}
	return 0
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: perf-seed seed|measure|measure-metadata|seed-archives|measure-archives [flags]")
	}
	switch args[0] {
	case "seed":
		return runSeed(ctx, args[1:], out)
	case "measure":
		return runMeasure(ctx, args[1:], out)
	case "measure-metadata":
		return runMeasureMetadata(ctx, args[1:], out)
	case "seed-archives":
		return runSeedArchives(ctx, args[1:], out)
	case "measure-archives":
		return runMeasureArchives(ctx, args[1:], out)
	default:
		return fmt.Errorf("unknown command %q (want seed, measure, measure-metadata, seed-archives or measure-archives)", args[0])
	}
}

// ---------------------------------------------------------------- seed -----

// SeedOptions controls a seed run.
type SeedOptions struct {
	DatabaseURL string
	Root        string // content root; the library lives in Root/perf
	Books       int
	Files       int
	Fixtures    string // sparse | empty | none
	Seed        uint64
	Workers     int
	Reset       bool
	// DuplicateRate is the known share of books that are exact duplicates
	// (same title and authors) of an earlier book, in [0, 0.5]. Zero, the
	// default, leaves the dataset byte-identical to earlier seeds. Synthetic
	// only: never derived from example-docker/ (A11).
	DuplicateRate float64
}

func runSeed(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	var o SeedOptions
	fs.StringVar(&o.DatabaseURL, "database-url", os.Getenv("DATABASE_URL"), "PostgreSQL URL (default $DATABASE_URL)")
	fs.StringVar(&o.Root, "root", os.Getenv("LIBRARY_ROOT"), "content root directory (default $LIBRARY_ROOT)")
	fs.IntVar(&o.Books, "books", 50000, "number of books")
	fs.IntVar(&o.Files, "files", 100000, "number of files (>= books)")
	fs.StringVar(&o.Fixtures, "fixtures", "sparse", "fixture files: sparse (1 MiB apparent, no blocks), empty (0 bytes), none (database only)")
	fs.Uint64Var(&o.Seed, "seed", 1, "PRNG seed")
	fs.IntVar(&o.Workers, "workers", 8, "parallel fixture writers")
	fs.Float64Var(&o.DuplicateRate, "duplicate-rate", 0, "share of books that duplicate an earlier book (title and authors), 0..0.5; the duplicate-hiding detection scenarios")
	fs.BoolVar(&o.Reset, "reset", false, "delete a previous perf library (and its fixtures) first")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if o.DatabaseURL == "" {
		return errors.New("-database-url or DATABASE_URL is required")
	}

	pool, err := postgres.Connect(ctx, postgres.Options{
		URL: o.DatabaseURL, MaxConns: 4, MinConns: 1, StatementTimeout: 10 * time.Minute,
	})
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := postgres.Migrate(ctx, pool); err != nil {
		return err
	}

	start := time.Now()
	libID, err := Seed(ctx, pool, o)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "seeded library id=%d books=%d files=%d fixtures=%s in %s\n",
		libID, o.Books, o.Files, o.Fixtures, time.Since(start).Round(time.Millisecond))
	fmt.Fprintf(out, "next: perf-seed measure -base-url http://HOST:PORT -user U -password P -library-id %d\n", libID)
	return nil
}

// filePlan is one planned file.
type filePlan struct {
	book     int // 0-based index into the book list
	subPath  string
	fileName string
	fileType string
	size     int64
}

// bookPlan is one planned book.
type bookPlan struct {
	title     string
	series    *string
	seriesNo  *float64
	publisher string
	language  string
	pages     int32
	authors   []int // 0-based author indexes
	// matchScore is book_metadata.match_score; nil is a never-enriched book.
	matchScore *int16
}

var (
	titleWords = []string{"Silent", "Garden", "Winter", "Orbit", "Ledger", "Harbor", "Cipher",
		"Meadow", "Lantern", "Atlas", "Ember", "Compass", "Tide", "Archive", "Summit", "Echo"}
	languages  = []string{"en", "en", "en", "de", "fr", "es", "ru"}
	publishers = []string{"Northwind Press", "Harbor House", "Atlas Books", "Lantern & Co", "Ember Editions"}
)

// plan derives the whole dataset from the options. It is pure, so the
// determinism guarantee is testable without a database.
func plan(o SeedOptions) ([]bookPlan, []filePlan, int, error) {
	if o.Books <= 0 {
		return nil, nil, 0, errors.New("-books must be positive")
	}
	if o.Files < o.Books {
		return nil, nil, 0, fmt.Errorf("-files (%d) must be >= -books (%d)", o.Files, o.Books)
	}
	if o.Files/o.Books+1 > len(extensions) {
		return nil, nil, 0, fmt.Errorf("at most %d files per book are supported", len(extensions))
	}

	if o.DuplicateRate < 0 || o.DuplicateRate > 0.5 {
		return nil, nil, 0, fmt.Errorf("-duplicate-rate %v must be within [0, 0.5]", o.DuplicateRate)
	}

	rng := rand.New(rand.NewPCG(o.Seed, o.Seed^0x9e3779b97f4a7c15))
	nAuthors := o.Books/10 + 1
	nSeries := o.Books/25 + 1

	// Scores come from their own stream so adding them leaves every other
	// planned field byte-identical to earlier seeds.
	scoreRng := rand.New(rand.NewPCG(o.Seed^0x5851f42d4c957f2d, o.Seed+0x14057b7ef767814f))

	books := make([]bookPlan, o.Books)
	for i := range books {
		b := &books[i]
		b.title = fmt.Sprintf("%s %s %06d",
			titleWords[rng.IntN(len(titleWords))], titleWords[rng.IntN(len(titleWords))], i)
		b.publisher = publishers[rng.IntN(len(publishers))]
		b.language = languages[rng.IntN(len(languages))]
		b.pages = int32(80 + rng.IntN(900))
		if rng.IntN(4) == 0 {
			s := fmt.Sprintf("Perf Series %05d", rng.IntN(nSeries))
			n := float64(1 + rng.IntN(12))
			b.series, b.seriesNo = &s, &n
		}
		b.matchScore = planMatchScore(scoreRng)
		b.authors = []int{rng.IntN(nAuthors)}
		if rng.IntN(5) == 0 {
			if a := rng.IntN(nAuthors); a != b.authors[0] {
				b.authors = append(b.authors, a)
			}
		}
	}

	// The last round(Books*rate) books copy the identity of book 0, 1, 2, ...
	// so detection finds exactly that many groups of two. Only the identity
	// fields (title, language, authors) are copied.
	for j, k := 0, int(float64(o.Books)*o.DuplicateRate+0.5); j < k; j++ {
		c, base := &books[o.Books-k+j], books[j]
		c.title, c.language = base.title, base.language
		c.authors = slices.Clone(base.authors)
	}

	size := int64(0)
	switch o.Fixtures {
	case "sparse":
		size = sparseSize
	case "empty", "none":
	default:
		return nil, nil, 0, fmt.Errorf("unknown -fixtures %q (want sparse, empty or none)", o.Fixtures)
	}

	files := make([]filePlan, 0, o.Files)
	perBook, extra := o.Files/o.Books, o.Files%o.Books
	for i := 0; i < o.Books; i++ {
		n := perBook
		if i < extra {
			n++
		}
		dir := fmt.Sprintf("%s/d%04d", libraryDir, i/booksPerDir)
		for j := 0; j < n; j++ {
			e := extensions[j]
			name := fmt.Sprintf("book-%06d.%s", i, e.ext)
			files = append(files, filePlan{
				book: i, subPath: dir + "/" + name, fileName: name, fileType: e.fileType, size: size,
			})
		}
	}
	return books, files, nAuthors, nil
}

// planMatchScore gives ~80% of books a score in 0..100 skewed towards the high
// end (enriched libraries are mostly good matches) and leaves ~20% NULL
// (never enriched), so sort=metadataMatchScore and matchScoreMax see both.
func planMatchScore(rng *rand.Rand) *int16 {
	if rng.IntN(5) == 0 {
		return nil
	}
	v := int16(rng.IntN(101))
	if rng.IntN(2) == 0 {
		v = int16(50 + rng.IntN(51))
	}
	return &v
}

// Seed loads the dataset and writes fixtures. It returns the library id.
func Seed(ctx context.Context, pool *pgxpool.Pool, o SeedOptions) (int64, error) {
	if o.Workers <= 0 {
		o.Workers = 8
	}
	if o.Fixtures == "" {
		o.Fixtures = "sparse"
	}
	books, files, nAuthors, err := plan(o)
	if err != nil {
		return 0, err
	}
	if o.Fixtures != "none" && o.Root == "" {
		return 0, errors.New("-root (or LIBRARY_ROOT) is required unless -fixtures none")
	}

	var existing int64
	err = pool.QueryRow(ctx, `SELECT id FROM libraries WHERE lower(name) = lower($1)`, libraryName).Scan(&existing)
	switch {
	case err == nil && !o.Reset:
		return 0, fmt.Errorf("library %q already exists (id %d); pass -reset to replace it", libraryName, existing)
	case err == nil:
		if err := resetLibrary(ctx, pool, existing, o.Root); err != nil {
			return 0, err
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return 0, err
	}

	libID, err := loadDatabase(ctx, pool, books, files, nAuthors)
	if err != nil {
		return 0, err
	}
	if o.Fixtures != "none" {
		if err := writeFixtures(ctx, o.Root, files, o.Workers); err != nil {
			return 0, err
		}
	}
	return libID, nil
}

func resetLibrary(ctx context.Context, pool *pgxpool.Pool, id int64, root string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Books cascade from the library; authors are shared rows, so remove only
	// the synthetic ones.
	for _, q := range []string{
		`DELETE FROM libraries WHERE id = ` + fmt.Sprint(id),
		`DELETE FROM authors WHERE name LIKE 'Perf Author %'`,
	} {
		if _, err := tx.Exec(ctx, q); err != nil {
			return fmt.Errorf("reset: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if root != "" {
		if err := os.RemoveAll(filepath.Join(root, libraryDir)); err != nil {
			return fmt.Errorf("reset fixtures: %w", err)
		}
	}
	return nil
}

func loadDatabase(ctx context.Context, pool *pgxpool.Pool, books []bookPlan, files []filePlan, nAuthors int) (int64, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	var libID int64
	if err := tx.QueryRow(ctx,
		`INSERT INTO libraries (name, organization_mode, allowed_formats, format_priority, watch)
		 VALUES ($1, 'AUTO_DETECT',
		         ARRAY['EPUB','PDF','MOBI','FB2','CBX','AZW3'],
		         ARRAY['EPUB','PDF','MOBI','FB2','CBX','AZW3'], false) RETURNING id`,
		libraryName).Scan(&libID); err != nil {
		return 0, fmt.Errorf("insert library: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO library_paths (library_id, path) VALUES ($1, $2)`, libID, libraryDir); err != nil {
		return 0, fmt.Errorf("insert library path: %w", err)
	}
	// Make the books visible to every existing user (the admin the harness
	// logs in as included).
	if _, err := tx.Exec(ctx,
		`INSERT INTO user_libraries (user_id, library_id) SELECT id, $1 FROM users`, libID); err != nil {
		return 0, fmt.Errorf("assign library: %w", err)
	}

	// Book ids come back from one INSERT ... SELECT; sorted, they line up with
	// the plan's 0-based book index.
	rows, err := tx.Query(ctx,
		`INSERT INTO books (library_id) SELECT $1 FROM generate_series(1, $2::int) RETURNING id`,
		libID, len(books))
	if err != nil {
		return 0, fmt.Errorf("insert books: %w", err)
	}
	ids := make([]int64, 0, len(books))
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	slices.Sort(ids)

	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"book_metadata"},
		[]string{"book_id", "title", "publisher", "series_name", "series_number", "page_count", "language", "match_score"},
		pgx.CopyFromSlice(len(books), func(i int) ([]any, error) {
			b := books[i]
			return []any{ids[i], b.title, b.publisher, b.series, b.seriesNo, b.pages, b.language, b.matchScore}, nil
		})); err != nil {
		return 0, fmt.Errorf("copy metadata: %w", err)
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO authors (name)
		 SELECT 'Perf Author ' || lpad(g::text, 6, '0') FROM generate_series(0, $1::int - 1) g`,
		nAuthors); err != nil {
		return 0, fmt.Errorf("insert authors: %w", err)
	}
	arows, err := tx.Query(ctx,
		`SELECT id FROM authors WHERE name LIKE 'Perf Author %' ORDER BY name`)
	if err != nil {
		return 0, err
	}
	authorIDs := make([]int64, 0, nAuthors)
	for arows.Next() {
		var id int64
		if err := arows.Scan(&id); err != nil {
			arows.Close()
			return 0, err
		}
		authorIDs = append(authorIDs, id)
	}
	arows.Close()
	if err := arows.Err(); err != nil {
		return 0, err
	}

	var links [][]any
	for i, b := range books {
		for pos, a := range b.authors {
			links = append(links, []any{ids[i], authorIDs[a], int32(pos)})
		}
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"book_authors"},
		[]string{"book_id", "author_id", "position"}, pgx.CopyFromRows(links)); err != nil {
		return 0, fmt.Errorf("copy book_authors: %w", err)
	}

	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"book_files"},
		[]string{"book_id", "file_sub_path", "file_name", "file_type", "size_bytes", "modified_at"},
		pgx.CopyFromSlice(len(files), func(i int) ([]any, error) {
			f := files[i]
			return []any{ids[f.book], f.subPath, f.fileName, f.fileType, f.size, fixtureTime}, nil
		})); err != nil {
		return 0, fmt.Errorf("copy files: %w", err)
	}

	if _, err := tx.Exec(ctx, `ANALYZE books, book_metadata, book_files, book_authors, authors`); err != nil {
		return 0, fmt.Errorf("analyze: %w", err)
	}
	return libID, tx.Commit(ctx)
}

// writeFixtures creates the planned files under root. Sparse fixtures are
// zero-length files extended with Truncate: they report their full size but
// occupy no disk blocks, so 100k of them cost almost nothing.
func writeFixtures(ctx context.Context, root string, files []filePlan, workers int) error {
	dirs := map[string]struct{}{}
	for _, f := range files {
		dirs[filepath.Dir(f.subPath)] = struct{}{}
	}
	for d := range dirs {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(d)), 0o755); err != nil {
			return fmt.Errorf("create fixture dir: %w", err)
		}
	}

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	work := make(chan filePlan)
	for range workers {
		wg.Go(func() {
			for f := range work {
				if err := writeFixture(root, f); err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
				}
			}
		})
	}
feed:
	for _, f := range files {
		select {
		case work <- f:
		case <-ctx.Done():
			break feed
		}
	}
	close(work)
	wg.Wait()

	if firstErr != nil {
		return firstErr
	}
	return ctx.Err()
}

func writeFixture(root string, f filePlan) error {
	p := filepath.Join(root, filepath.FromSlash(f.subPath))
	fh, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("create fixture: %w", err)
	}
	if f.size > 0 {
		if err := fh.Truncate(f.size); err != nil {
			fh.Close()
			return fmt.Errorf("size fixture %s: %w", f.subPath, err)
		}
	}
	if err := fh.Close(); err != nil {
		return err
	}
	return os.Chtimes(p, fixtureTime, fixtureTime)
}

// ------------------------------------------------------------- measure -----

func runMeasure(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("measure", flag.ContinueOnError)
	var (
		cfg     perf.Config
		user    string
		pass    string
		libID   int64
		timeout time.Duration
	)
	fs.StringVar(&cfg.BaseURL, "base-url", "http://localhost:8080", "server origin")
	fs.StringVar(&cfg.Token, "token", os.Getenv("BOOKSHOP_TOKEN"), "Bearer access token (default $BOOKSHOP_TOKEN)")
	fs.StringVar(&user, "user", "", "log in as this user instead of -token")
	fs.StringVar(&pass, "password", os.Getenv("BOOKSHOP_PASSWORD"), "password for -user (default $BOOKSHOP_PASSWORD)")
	fs.Int64Var(&libID, "library-id", 0, "library to scan for the during-scan phase (0 = idle only)")
	fs.IntVar(&cfg.Requests, "requests", 500, "idle-phase request count")
	fs.IntVar(&cfg.Concurrency, "concurrency", 8, "parallel clients")
	fs.IntVar(&cfg.PageSize, "size", 50, "page size")
	fs.IntVar(&cfg.MaxPage, "max-page", 100, "highest page number requested")
	fs.DurationVar(&cfg.PollInterval, "poll", time.Second, "task poll interval")
	fs.DurationVar(&timeout, "scan-timeout", 30*time.Minute, "during-scan phase limit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg.ScanTimeout = timeout
	cfg.Client = &http.Client{Timeout: 60 * time.Second}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")

	if cfg.Token == "" {
		if user == "" {
			return errors.New("provide -token or -user/-password")
		}
		tok, err := perf.Login(ctx, cfg.Client, cfg.BaseURL, user, pass)
		if err != nil {
			return err
		}
		cfg.Token = tok
	}

	res, err := perf.Measure(ctx, cfg, libID)
	perf.Report(out, res)
	if err != nil {
		return err
	}
	if !res.Passed() {
		return errors.New("NFR-05 targets not met")
	}
	return nil
}

// ----------------------------------------------------- measure-metadata -----

// runMeasureMetadata drives the SC-011 / NFR-01 metadata scenarios. It is run
// by hand against a seeded server and is not invoked from CI (follow-up A10).
// It WRITES: single and bulk edits modify publisher and tags of real books.
func runMeasureMetadata(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("measure-metadata", flag.ContinueOnError)
	var (
		cfg  perf.MetadataConfig
		user string
		pass string
	)
	fs.StringVar(&cfg.BaseURL, "base-url", "http://localhost:8080", "server origin")
	fs.StringVar(&cfg.Token, "token", os.Getenv("BOOKSHOP_TOKEN"), "Bearer access token (default $BOOKSHOP_TOKEN)")
	fs.StringVar(&user, "user", "", "log in as this user instead of -token")
	fs.StringVar(&pass, "password", os.Getenv("BOOKSHOP_PASSWORD"), "password for -user (default $BOOKSHOP_PASSWORD)")
	fs.IntVar(&cfg.PutRequests, "put-requests", 200, "PUT /books/{id}/metadata call count")
	fs.IntVar(&cfg.BulkRuns, "bulk-runs", 3, "number of bulk edits")
	fs.IntVar(&cfg.BulkSize, "bulk-size", perf.BulkEditSize, "books per bulk edit (max 500)")
	fs.IntVar(&cfg.ListRequests, "list-requests", 200, "calls per list scenario")
	fs.IntVar(&cfg.Concurrency, "concurrency", 8, "parallel clients")
	fs.IntVar(&cfg.PageSize, "size", 50, "list page size")
	fs.IntVar(&cfg.MaxPage, "max-page", 100, "highest list page requested")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg.Client = &http.Client{Timeout: 60 * time.Second}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")

	if cfg.Token == "" {
		if user == "" {
			return errors.New("provide -token or -user/-password")
		}
		tok, err := perf.Login(ctx, cfg.Client, cfg.BaseURL, user, pass)
		if err != nil {
			return err
		}
		cfg.Token = tok
	}

	res, err := perf.MeasureMetadata(ctx, cfg)
	perf.ReportMetadata(out, res)
	if err != nil {
		return err
	}
	if !res.Passed() {
		return errors.New("SC-011 targets not met")
	}
	return nil
}

// ------------------------------------------------------- seed-archives -----

// ArchiveSeedOptions controls a seed-archives run.
type ArchiveSeedOptions struct {
	DatabaseURL string
	Root        string // content root; the zips go to Root/perf/archives
	Entries     int
	EntryBytes  int
	BigBytes    int
	Seed        int64
}

// archiveDir is where seed-archives writes, under the perf library path.
const archiveDir = libraryDir + "/archives"

func runSeedArchives(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("seed-archives", flag.ContinueOnError)
	var o ArchiveSeedOptions
	fs.StringVar(&o.DatabaseURL, "database-url", os.Getenv("DATABASE_URL"), "PostgreSQL URL (default $DATABASE_URL)")
	fs.StringVar(&o.Root, "root", os.Getenv("LIBRARY_ROOT"), "content root directory (default $LIBRARY_ROOT)")
	fs.IntVar(&o.Entries, "entries", perf.ArchiveEntries, "entries in perf-many.zip")
	fs.IntVar(&o.EntryBytes, "entry-bytes", perf.ArchiveEntryBytes, "uncompressed bytes per perf-many.zip entry")
	fs.IntVar(&o.BigBytes, "big-bytes", perf.ArchiveBigEntryBytes, "uncompressed bytes of the big deflated entry")
	fs.Int64Var(&o.Seed, "seed", 1, "PRNG seed")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if o.Root == "" {
		return errors.New("-root or LIBRARY_ROOT is required")
	}
	if err := WriteArchiveFixtures(o); err != nil {
		return err
	}
	fmt.Fprintf(out, "wrote %s/perf-many.zip (%d entries) and perf-big.zip (%d bytes)\n",
		filepath.Join(o.Root, archiveDir), o.Entries, o.BigBytes)

	// Opt the seeded library in to zip scanning (off by default). Optional:
	// without a database URL the operator does it from the UI.
	if o.DatabaseURL != "" {
		pool, err := postgres.Connect(ctx, postgres.Options{URL: o.DatabaseURL, MaxConns: 2, MinConns: 1})
		if err != nil {
			return err
		}
		defer pool.Close()
		tag, err := pool.Exec(ctx, `UPDATE libraries SET scan_archives = true WHERE name = $1`, libraryName)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("library %q not found: run seed first", libraryName)
		}
	}
	fmt.Fprintln(out, "next: scan the library, then perf-seed measure-archives -scenario http ...")
	return nil
}

// WriteArchiveFixtures writes perf-many.zip (Entries small deflated entries)
// and perf-big.zip (one big deflated entry) under Root/perf/archives.
func WriteArchiveFixtures(o ArchiveSeedOptions) error {
	if o.Entries <= 0 || o.EntryBytes <= 0 || o.BigBytes <= 0 {
		return errors.New("-entries, -entry-bytes and -big-bytes must be positive")
	}
	dir := filepath.Join(o.Root, archiveDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	rng := mrand.New(mrand.NewSource(o.Seed))
	names := make([]string, o.Entries)
	bodies := make([][]byte, o.Entries)
	for i := range names {
		names[i] = perf.ArchiveEntryName(i)
		bodies[i] = perf.ArchiveBody(rng, o.EntryBytes)
	}
	if err := perf.WriteZip(filepath.Join(dir, "perf-many.zip"), names, bodies); err != nil {
		return err
	}
	return perf.WriteZip(filepath.Join(dir, "perf-big.zip"),
		[]string{perf.ArchiveBigEntryName}, [][]byte{perf.ArchiveBody(rng, o.BigBytes)})
}

// ---------------------------------------------------- measure-archives -----

// runMeasureArchives drives the ZIP scenarios. It is run by hand or nightly
// and is never invoked from CI. The scan scenarios build their own fixtures in
// a temp directory; the http scenarios need a server whose library was seeded
// by seed and seed-archives (pass -library-id to scan it first).
func runMeasureArchives(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("measure-archives", flag.ContinueOnError)
	var (
		cfg      perf.ArchiveHTTPConfig
		scanCfg  perf.ArchiveScanConfig
		scenario string
		user     string
		pass     string
		libID    int64
		timeout  time.Duration
	)
	fs.StringVar(&scenario, "scenario", "all", "scan (NFR-008/009, in process), http (NFR-010/011) or all")
	fs.IntVar(&scanCfg.Entries, "entries", perf.ArchiveEntries, "scan scenarios: entries (and loose files)")
	fs.IntVar(&scanCfg.EntryBytes, "entry-bytes", perf.ArchiveEntryBytes, "scan scenarios: uncompressed bytes per entry")
	fs.DurationVar(&scanCfg.StoreLatency, "store-latency", 0, "scan scenarios: simulated per-book database insert latency (e.g. 1ms); 0 measures the scanner alone")
	fs.StringVar(&scanCfg.Dir, "tmp-dir", "", "scan scenarios: scratch parent directory (default OS temp)")
	fs.StringVar(&cfg.BaseURL, "base-url", "http://localhost:8080", "server origin")
	fs.StringVar(&cfg.Token, "token", os.Getenv("BOOKSHOP_TOKEN"), "Bearer access token (default $BOOKSHOP_TOKEN)")
	fs.StringVar(&user, "user", "", "log in as this user instead of -token")
	fs.StringVar(&pass, "password", os.Getenv("BOOKSHOP_PASSWORD"), "password for -user (default $BOOKSHOP_PASSWORD)")
	fs.Int64Var(&libID, "library-id", 0, "scan this library (zip scanning on) before the http scenarios; 0 = already scanned")
	fs.DurationVar(&timeout, "scan-timeout", 30*time.Minute, "limit for the -library-id scan")
	fs.IntVar(&cfg.DownloadRequests, "download-requests", 20, "TTFB samples")
	fs.IntVar(&cfg.RangeRequests, "range-requests", 5, "last-1 MB Range samples")
	fs.IntVar(&cfg.Requests, "requests", 500, "GET /books calls")
	fs.IntVar(&cfg.Concurrency, "concurrency", 8, "GET /books parallel clients")
	fs.IntVar(&cfg.PageSize, "size", 50, "GET /books page size")
	fs.IntVar(&cfg.MaxPage, "max-page", 100, "highest GET /books page requested")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if scenario != "scan" && scenario != "http" && scenario != "all" {
		return fmt.Errorf("unknown -scenario %q (want scan, http or all)", scenario)
	}

	var failed []string
	if scenario == "scan" || scenario == "all" {
		res, err := perf.MeasureArchiveScan(ctx, scanCfg)
		perf.ReportArchiveScan(out, res)
		if err != nil {
			return err
		}
		if !res.Passed() {
			failed = append(failed, "NFR-008/NFR-009")
		}
	}
	if scenario == "http" || scenario == "all" {
		cfg.Client = &http.Client{Timeout: 60 * time.Second}
		cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
		if cfg.Token == "" {
			if user == "" {
				return errors.New("provide -token or -user/-password")
			}
			tok, err := perf.Login(ctx, cfg.Client, cfg.BaseURL, user, pass)
			if err != nil {
				return err
			}
			cfg.Token = tok
		}
		if libID > 0 {
			cfg.ScanTimeout = timeout
			if err := perf.ScanLibrary(ctx, cfg.Config, libID); err != nil {
				return err
			}
		}
		res, err := perf.MeasureArchiveHTTP(ctx, cfg)
		perf.ReportArchiveHTTP(out, res)
		if err != nil {
			return err
		}
		if !res.Passed() {
			failed = append(failed, "NFR-010/NFR-011")
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("targets not met: %s", strings.Join(failed, ", "))
	}
	return nil
}
