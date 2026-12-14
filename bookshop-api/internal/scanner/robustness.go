package scanner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive"
	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/pathx"
)

const (
	// DefaultExtractTimeout bounds one extractor call on one file.
	DefaultExtractTimeout = 30 * time.Second
	// DefaultMaxExtractSize is the largest file an extractor is run on.
	// Header parsers do not need more, and a larger file is not worth the
	// risk of a pathological parse; the book still enters the library with a
	// filename-derived title.
	DefaultMaxExtractSize int64 = 512 << 20
)

// Sentinel reasons extraction was skipped or abandoned. They are logged, not
// surfaced: a book whose metadata cannot be read is still a book.
var (
	ErrExtractTooLarge = errors.New("file exceeds extraction size cap")
	ErrExtractTimeout  = errors.New("extraction timed out")
	ErrExtractPanic    = errors.New("extractor panicked")
)

func (s *Scanner) extractTimeout() time.Duration {
	if s.ExtractTimeout > 0 {
		return s.ExtractTimeout
	}
	return DefaultExtractTimeout
}

func (s *Scanner) maxExtractSize() int64 {
	if s.MaxExtractSize > 0 {
		return s.MaxExtractSize
	}
	return DefaultMaxExtractSize
}

// guarded runs fn under recover() and a deadline. A panic or a timeout is
// returned as an error and never propagates. fn runs in its own goroutine so a
// parser that ignores its context cannot hold the scan; such a goroutine is
// abandoned (it owns and closes its file handle) rather than waited for.
func guarded[T any](ctx context.Context, timeout time.Duration, fn func(ctx context.Context) (T, error)) (T, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	type outcome struct {
		v   T
		err error
	}
	ch := make(chan outcome, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				var zero T
				slog.DebugContext(ctx, "extractor panic stack", "stack", string(debug.Stack()))
				ch <- outcome{zero, fmt.Errorf("%w: %v", ErrExtractPanic, r)}
			}
		}()
		v, err := fn(cctx)
		ch <- outcome{v, err}
	}()

	select {
	case o := <-ch:
		return o.v, o.err
	case <-cctx.Done():
		var zero T
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		return zero, ErrExtractTimeout
	}
}

// runExtractor opens f and calls fn with the extractor's reader under the
// robustness wrapper: size cap, deadline, recover. ok is false when the format
// has no registered extractor (not an error).
func runExtractor[T any](ctx context.Context, s *Scanner, f FoundFile, fn func(ctx context.Context, e format.Extractor, r readerAtCloser) (T, error)) (v T, ok bool, err error) {
	e, found := s.Extractors.Extractor(f.FileType)
	if !found {
		return v, false, nil
	}
	if f.Size > s.maxExtractSize() {
		return v, true, fmt.Errorf("%w (%d > %d bytes)", ErrExtractTooLarge, f.Size, s.maxExtractSize())
	}
	v, err = guarded(ctx, s.extractTimeout(), func(cctx context.Context) (T, error) {
		if f.Entry != "" {
			// An archive entry: Materialize verifies (size, CRC32), inflates
			// inside the deadline and hands back random access (stored
			// section, memory, or an unlinked spill). The release func runs
			// even when fn panics, so no spill descriptor outlives the call.
			r, release, err := s.materialize(cctx, f)
			if err != nil {
				var zero T
				return zero, err
			}
			defer release()
			return fn(cctx, e, r)
		}
		r, err := s.Paths.Open(pathx.RootLibrary, f.SubPath)
		if err != nil {
			var zero T
			return zero, err
		}
		defer r.Close()
		return fn(cctx, e, r)
	})
	return v, true, err
}

// materialize opens one archive entry through the Opener (the scan's session,
// when ctx carries one, supplies the parsed central directory).
func (s *Scanner) materialize(ctx context.Context, f FoundFile) (io.ReaderAt, func() error, error) {
	if s.Opener == nil {
		return nil, nil, errors.New("archive entry found but the scanner has no archive opener")
	}
	crc, err := entryCRC(f.Hash)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", f.Display(), err)
	}
	return s.Opener.Materialize(ctx, f.SubPath, f.Entry, archive.Want{Size: f.Size, CRC: crc})
}

// entryCRC parses the "crc32:%08x" hash an entry FoundFile carries.
func entryCRC(hash string) (uint32, error) {
	h, ok := strings.CutPrefix(hash, "crc32:")
	if !ok {
		return 0, fmt.Errorf("entry hash %q is not crc32:<hex>", hash)
	}
	v, err := strconv.ParseUint(h, 16, 32)
	if err != nil {
		return 0, fmt.Errorf("entry hash %q: %w", hash, err)
	}
	return uint32(v), nil
}

// withSession opens the Opener's scan-scoped session (R-3) when the scanner
// has an Opener; the returned release func is always safe to call.
func (s *Scanner) withSession(ctx context.Context) (context.Context, func()) {
	if s.Opener == nil {
		return ctx, func() {}
	}
	return s.Opener.WithSession(ctx)
}

// readerAtCloser is what pathx.Resolver.Open returns, as far as extraction
// cares.
type readerAtCloser interface {
	ReadAt(p []byte, off int64) (int, error)
}

// safeExtract extracts metadata for one file. ok is false when no extractor
// exists. Any failure is logged at WARN (path and reason) and returned as an
// error so the caller applies its filename fallback; ErrNoMetadata is the
// normal "nothing embedded" case and is logged at DEBUG only.
func (s *Scanner) safeExtract(ctx context.Context, f FoundFile) (format.Metadata, bool, error) {
	m, ok, err := runExtractor(ctx, s, f, func(cctx context.Context, e format.Extractor, r readerAtCloser) (format.Metadata, error) {
		return e.Extract(cctx, r, f.Size)
	})
	s.logExtractFailure(ctx, "metadata", f, err)
	return m, ok, err
}

// safeCover extracts the embedded cover of one file under the same guards.
func (s *Scanner) safeCover(ctx context.Context, f FoundFile) (format.Cover, bool, error) {
	c, ok, err := runExtractor(ctx, s, f, func(cctx context.Context, e format.Extractor, r readerAtCloser) (format.Cover, error) {
		return e.Cover(cctx, r, f.Size)
	})
	s.logExtractFailure(ctx, "cover", f, err)
	return c, ok, err
}

func (s *Scanner) logExtractFailure(ctx context.Context, what string, f FoundFile, err error) {
	switch {
	case err == nil:
	case errors.Is(err, format.ErrNoMetadata):
		slog.DebugContext(ctx, "nothing embedded", "what", what, "path", f.Display())
	default:
		slog.WarnContext(ctx, "extraction failed; using fallback",
			"what", what, "path", f.Display(), "type", f.FileType, "reason", err.Error())
	}
}
