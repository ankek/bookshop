package scanner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
)

// stubExtractor stands in for EPUB so misbehaviour can be injected.
type stubExtractor struct {
	extract func(ctx context.Context) (format.Metadata, error)
}

func (stubExtractor) FileType() domain.FileType { return domain.FileTypeEPUB }
func (e stubExtractor) Extract(ctx context.Context, _ io.ReaderAt, _ int64) (format.Metadata, error) {
	return e.extract(ctx)
}
func (e stubExtractor) Cover(ctx context.Context, _ io.ReaderAt, _ int64) (format.Cover, error) {
	_, err := e.extract(ctx)
	return format.Cover{}, err
}

func captureWarn(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func TestGuardedRecoversFromPanic(t *testing.T) {
	_, err := guarded(context.Background(), time.Second, func(context.Context) (int, error) {
		panic("boom")
	})
	if !errors.Is(err, ErrExtractPanic) {
		t.Fatalf("err = %v, want ErrExtractPanic", err)
	}
}

func TestGuardedTimesOutEvenWhenContextIsIgnored(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	start := time.Now()
	_, err := guarded(context.Background(), 50*time.Millisecond, func(context.Context) (int, error) {
		<-release // ignores ctx
		return 0, nil
	})
	if !errors.Is(err, ErrExtractTimeout) {
		t.Fatalf("err = %v, want ErrExtractTimeout", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("guarded waited %v for an extractor that ignores its context", time.Since(start))
	}
}

func TestGuardedPropagatesParentCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := guarded(ctx, time.Minute, func(c context.Context) (int, error) {
		<-c.Done()
		return 0, c.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// Every failure mode must leave the book in the library with a filename-derived
// title, log a WARN naming the path and reason, and never abort the scan.
func TestScanFallsBackToFilenameOnExtractorFailure(t *testing.T) {
	hold := make(chan struct{})
	defer close(hold)

	tests := []struct {
		name     string
		maxSize  int64
		extract  func(ctx context.Context) (format.Metadata, error)
		wantWarn string
	}{
		{"error", 0, func(context.Context) (format.Metadata, error) { return format.Metadata{}, errors.New("corrupt zip") }, "corrupt zip"},
		{"panic", 0, func(context.Context) (format.Metadata, error) { panic("nil map") }, "panicked"},
		{"timeout", 0, func(context.Context) (format.Metadata, error) { <-hold; return format.Metadata{}, nil }, "timed out"},
		{"over cap", 10, func(context.Context) (format.Metadata, error) {
			return format.Metadata{Title: "Should Not Be Used"}, nil
		}, "size cap"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, lib, root, _ := newFixture(t)
			s.Extractors = format.NewRegistry(stubExtractor{extract: tc.extract})
			s.ExtractTimeout = 50 * time.Millisecond
			s.MaxExtractSize = tc.maxSize
			logs := captureWarn(t)

			writeEPUB(t, root, "fiction/My Fallback Book.epub", "Embedded Title")
			res, err := s.Scan(context.Background(), lib, nil)
			if err != nil {
				t.Fatalf("scan aborted: %v", err)
			}
			if res.BooksCreated != 1 {
				t.Fatalf("booksCreated = %d, want 1", res.BooksCreated)
			}
			page := titles(t)
			if len(page) != 1 || page[0] != "My Fallback Book" {
				t.Fatalf("titles = %v, want filename-derived [My Fallback Book]", page)
			}
			out := logs.String()
			if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "My Fallback Book.epub") || !strings.Contains(out, tc.wantWarn) {
				t.Errorf("WARN log missing path/reason %q:\n%s", tc.wantWarn, out)
			}
		})
	}
}

func titles(t *testing.T) []string {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	rows, err := pool.Query(context.Background(), `SELECT title FROM book_metadata ORDER BY book_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var title string
		if err := rows.Scan(&title); err != nil {
			t.Fatal(err)
		}
		out = append(out, title)
	}
	return out
}
