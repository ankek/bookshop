package domain

import "slices"

import "time"

// OrganizationMode decides how scanned files collapse into books
// (reverse-engineering.md §5, BookGroupingService).
//
// Modelled as text with a check constraint in Postgres, never a database enum:
// this schema gains enumeration values constantly and altering a database enum
// is needlessly painful (input.md §4, PERSISTENCE).
type OrganizationMode string

const (
	// ModeBookPerFile treats one file as one book.
	ModeBookPerFile OrganizationMode = "BOOK_PER_FILE"
	// ModeBookPerFolder treats one folder as one book; audiobook-friendly.
	ModeBookPerFolder OrganizationMode = "BOOK_PER_FOLDER"
	// ModeAutoDetect groups by base name, so Title.epub + Title.pdf is one
	// book with two files. This is the default.
	ModeAutoDetect OrganizationMode = "AUTO_DETECT"
)

// ValidOrganizationMode reports whether m is a known mode.
func ValidOrganizationMode(m OrganizationMode) bool {
	switch m {
	case ModeBookPerFile, ModeBookPerFolder, ModeAutoDetect:
		return true
	}
	return false
}

// WatchMode selects how a watched library detects filesystem changes.
// Text with a check constraint in Postgres, like OrganizationMode.
type WatchMode string

const (
	// WatchModeAuto uses native filesystem events where available. Default.
	WatchModeAuto WatchMode = "AUTO"
	// WatchModePoll rescans on a fixed interval (network mounts).
	WatchModePoll WatchMode = "POLL"
)

// Defaults and minimum for library watching (data-model.md, A23).
const (
	DefaultWatchMode           = WatchModeAuto
	DefaultPollIntervalSeconds = int32(300)
	MinPollIntervalSeconds     = int32(60)
)

// ValidWatchMode reports whether m is a known watch mode.
func ValidWatchMode(m WatchMode) bool {
	return m == WatchModeAuto || m == WatchModePoll
}

// FileType is a supported book file format (reverse-engineering.md §5,
// BookFileType). CBX covers cbz/cbr/cb7; AZW3 covers azw3/azw.
type FileType string

const (
	FileTypePDF       FileType = "PDF"
	FileTypeEPUB      FileType = "EPUB"
	FileTypeCBX       FileType = "CBX"
	FileTypeFB2       FileType = "FB2"
	FileTypeMOBI      FileType = "MOBI"
	FileTypeAZW3      FileType = "AZW3"
	FileTypeAudiobook FileType = "AUDIOBOOK"
)

// AllFileTypes is the full set the domain model knows about. The thin MVP
// extracts metadata from EPUB, PDF, and CBX only; the rest are recognized by
// extension so a later milestone adds an extractor, not a schema change.
var AllFileTypes = []FileType{
	FileTypePDF, FileTypeEPUB, FileTypeCBX, FileTypeFB2,
	FileTypeMOBI, FileTypeAZW3, FileTypeAudiobook,
}

// ValidFileType reports whether t is a known format.
func ValidFileType(t FileType) bool {
	return slices.Contains(AllFileTypes, t)
}

// Library is a named set of paths under the content root.
type Library struct {
	ID                  int64
	Name                string
	Paths               []LibraryPath
	OrganizationMode    OrganizationMode
	AllowedFormats      []FileType
	FormatPriority      []FileType
	Watch               bool
	WatchMode           WatchMode
	PollIntervalSeconds int32
	FileNamingPattern   *string
	// ScanArchives opts the library in to indexing book files inside zips.
	ScanArchives bool
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// LibraryPath is one folder belonging to a library. Path is stored relative to
// the content root so changing the mount point does not require rewriting
// every row (reverse-engineering.md §12.4).
type LibraryPath struct {
	ID        int64
	LibraryID int64
	Path      string
}

// PathHealth reports whether one library path is currently usable.
type PathHealth struct {
	Path     string
	Exists   bool
	Readable bool
	Writable bool
}

// LibraryHealth is the response of the health endpoint.
type LibraryHealth struct {
	LibraryID     int64
	Reachable     bool
	Paths         []PathHealth
	BookCount     int64
	FileCount     int64
	FilesByFormat map[FileType]int64
}
