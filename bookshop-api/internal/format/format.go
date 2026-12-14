// Package format isolates every file-format operation behind an interface.
//
// Gate G6 (input.md §5): the interfaces exist before their implementations,
// because everything downstream depends on the shape.
//
// Two rules from input.md §4 (FILE FORMATS):
//
//   - Nothing outside this package knows what a file format is. The scanner
//     asks for metadata; it never opens a zip.
//
//   - Prefer invoking a well-tested external binary over binding a native
//     library into the process. This is about licence hygiene and about
//     isolating crashes on malformed files, which an in-process library cannot
//     do. The thin MVP needs no subprocess yet; PDF rasterization and
//     audiobook tag writing will.
package format

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// ErrUnsupported is returned when no implementation handles a file type.
var ErrUnsupported = errors.New("unsupported format")

// ErrNoMetadata is returned when a file is readable but carries nothing.
var ErrNoMetadata = errors.New("no embedded metadata")

// Metadata is what an extractor can read from inside a file.
//
// Every field is optional: a file that carries nothing yields an empty
// Metadata, not an error. The scanner falls back to the filename.
type Metadata struct {
	Title        string
	Subtitle     string
	Authors      []string
	Description  string
	Publisher    string
	PublishedAt  *time.Time
	SeriesName   string
	SeriesNumber *float64
	ISBN10       string
	ISBN13       string
	PageCount    *int32
	Language     string
	Categories   []string

	// DRMProtected is true when the file's content is encrypted by a DRM
	// scheme (e.g. EPUB content encryption, Mobipocket encryption). Content
	// is never decrypted; the flag only records that it is unreadable.
	// Font-obfuscation-only EPUBs are not DRM. The zero value (false) means
	// "no DRM detected", including for formats whose extractor does not yet
	// detect DRM.
	DRMProtected bool
}

// Empty reports whether nothing at all was extracted.
func (m Metadata) Empty() bool {
	return m.Title == "" && len(m.Authors) == 0 && m.SeriesName == "" &&
		m.Description == "" && m.ISBN13 == "" && m.PageCount == nil
}

// Cover is a raw cover image as stored inside the file.
type Cover struct {
	Data        []byte
	ContentType string
}

// Extractor reads embedded metadata from one format.
type Extractor interface {
	// FileType is the format this extractor handles.
	FileType() domain.FileType

	// Extract reads metadata. A file with no metadata yields an empty
	// Metadata and a nil error; only an unreadable or malformed file is an
	// error.
	Extract(ctx context.Context, r io.ReaderAt, size int64) (Metadata, error)

	// Cover reads the embedded cover, returning ErrNoMetadata when the file
	// has none.
	Cover(ctx context.Context, r io.ReaderAt, size int64) (Cover, error)
}

// Registry resolves a file type to its extractor.
//
// This is the registry pattern the Java app used (BookFileProcessorRegistry);
// keeping it means a later milestone registers MOBI or AZW3 without touching
// the scanner.
type Registry struct {
	extractors map[domain.FileType]Extractor
}

// NewRegistry builds a registry from the given extractors.
func NewRegistry(extractors ...Extractor) *Registry {
	m := make(map[domain.FileType]Extractor, len(extractors))
	for _, e := range extractors {
		m[e.FileType()] = e
	}
	return &Registry{extractors: m}
}

// Extractor returns the extractor for a type, or false when the thin MVP does
// not yet handle it.
func (r *Registry) Extractor(t domain.FileType) (Extractor, bool) {
	e, ok := r.extractors[t]
	return e, ok
}

// Supported reports whether metadata can be extracted from this type.
func (r *Registry) Supported(t domain.FileType) bool {
	_, ok := r.extractors[t]
	return ok
}

// extensions maps a lower-cased file extension to its format.
//
// Recognition is deliberately broader than extraction: the scanner records a
// MOBI file as a MOBI book with filename-derived metadata, so adding an
// extractor later enriches existing rows rather than requiring a schema change
// or a re-scan to discover the file at all.
var extensions = map[string]domain.FileType{
	".pdf":  domain.FileTypePDF,
	".epub": domain.FileTypeEPUB,
	".cbz":  domain.FileTypeCBX,
	".cbr":  domain.FileTypeCBX,
	".cb7":  domain.FileTypeCBX,
	".fb2":  domain.FileTypeFB2,
	".mobi": domain.FileTypeMOBI,
	".azw":  domain.FileTypeAZW3,
	".azw3": domain.FileTypeAZW3,
	".m4b":  domain.FileTypeAudiobook,
	".m4a":  domain.FileTypeAudiobook,
	".mp3":  domain.FileTypeAudiobook,
	".opus": domain.FileTypeAudiobook,
}

// TypeForPath returns the format for a path, or false if the extension is not
// a book file.
func TypeForPath(path string) (domain.FileType, bool) {
	t, ok := extensions[strings.ToLower(filepath.Ext(path))]
	return t, ok
}

// IsArchiveContainer reports whether path is a zip container that may hold
// books (`.zip`, case-insensitive). `.cbz`, `.epub`, `.cbr` and `.cb7` are
// books in their own right, never containers.
func IsArchiveContainer(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".zip")
}

// IsImage reports whether path has an image extension the CBX extractor can
// page through (research R-13), case-insensitive.
func IsImage(path string) bool {
	return isImageName(path)
}
