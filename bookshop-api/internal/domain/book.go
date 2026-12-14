package domain

import "time"

// Book is a logical work, not a file.
//
// This is the key modelling decision carried over from the Java app
// (reverse-engineering.md §5): the same title present as EPUB and PDF is one
// Book with two BookFiles, and which file is served is decided by the
// library's format priority.
type Book struct {
	ID        int64
	LibraryID int64
	Metadata  BookMetadata
	Files     []BookFile
	// Deleted is a soft delete. A book whose files vanished is hidden and
	// retained so that restoring the file restores the book with its history
	// (reverse-engineering.md §6.1). Hard purge is a separate, explicit
	// cleanup.
	Deleted   bool
	DeletedAt *time.Time
	AddedAt   time.Time
	UpdatedAt time.Time
	// DuplicateOf is the keeper's ID when this book is a hidden duplicate copy,
	// nil otherwise.
	DuplicateOf *int64
	// HiddenCopyCount is how many hidden copies point at this book (keeper side).
	HiddenCopyCount int
}

// PrimaryFile resolves which file to serve, using the library's format
// priority and falling back to the first file.
func (b *Book) PrimaryFile(priority []FileType) *BookFile {
	if len(b.Files) == 0 {
		return nil
	}
	for _, want := range priority {
		for i := range b.Files {
			if b.Files[i].FileType == want {
				return &b.Files[i]
			}
		}
	}
	return &b.Files[0]
}

// HasArchiveEntry reports whether any of the book's files is an entry inside a
// zip archive. A loose file (including a COMIC zip's CBX row) is not.
func (b Book) HasArchiveEntry() bool {
	for i := range b.Files {
		if b.Files[i].ArchiveEntry != nil {
			return true
		}
	}
	return false
}

// BookFile is one physical file belonging to a book.
type BookFile struct {
	ID     int64
	BookID int64
	// FileSubPath is relative to the content root, never absolute.
	FileSubPath string
	FileName    string
	FileType    FileType
	SizeBytes   int64
	// FileHash identifies the file for reconciliation across moves.
	FileHash   string
	ModifiedAt time.Time
	AddedAt    time.Time
	// DRMProtected is true when the scanner detected DRM encryption.
	DRMProtected bool
	// ArchiveEntry is the '/'-separated path inside the zip at FileSubPath, or
	// nil for a loose file (and for an image-only COMIC zip).
	ArchiveEntry *string
}

// BookMetadata carries the descriptive fields.
//
// The Java model has ~40 value fields plus a parallel *Locked boolean for
// nearly every one. The thin MVP populates only what an embedded extractor can
// read; the lock columns exist in the schema from the start because they are
// the core user-protection mechanism and retrofitting them across 40 fields
// later is far worse than carrying them unused now.
type BookMetadata struct {
	BookID        int64
	Title         string
	Subtitle      *string
	Authors       []string
	Description   *string
	Publisher     *string
	PublishedDate *time.Time
	SeriesName    *string
	SeriesNumber  *float64
	SeriesTotal   *int32
	ISBN10        *string
	ISBN13        *string
	PageCount     *int32
	Language      *string
	Categories    []string
	Tags          []string
	// CoverUpdatedAt is nil when the book has no cover.
	CoverUpdatedAt *time.Time

	// One lock per lock group (architecture.md §3). A locked group is never
	// written by a provider apply or a re-extract; a manual edit may still
	// write it and keeps it locked.
	TitleLocked         bool
	SubtitleLocked      bool
	AuthorsLocked       bool
	DescriptionLocked   bool
	PublisherLocked     bool
	PublishedDateLocked bool
	SeriesLocked        bool
	ISBNLocked          bool
	PageCountLocked     bool
	LanguageLocked      bool
	CategoriesLocked    bool
	TagsLocked          bool
	CoverLocked         bool

	// FieldSources maps a lock group's wire key (title, ..., cover) to its
	// provenance: "EMBEDDED", "MANUAL", "PROVIDER:<id>" or, for cover only,
	// "GENERATED". A missing key means embedded-or-empty. The strings are
	// parsed and validated by internal/metadata, not here.
	FieldSources map[string]string
	// MatchScore is the 0..100 score of the last provider apply, nil when no
	// provider data was ever applied.
	MatchScore *int16
	// ExternalIDs maps a provider id to the book's id at that provider.
	ExternalIDs map[string]string
}

// AllLocked reports whether every lock group is locked, in which case refresh
// runs skip the book and re-extract leaves its metadata untouched.
func (m *BookMetadata) AllLocked() bool {
	return m.TitleLocked && m.SubtitleLocked && m.AuthorsLocked && m.DescriptionLocked &&
		m.PublisherLocked && m.PublishedDateLocked && m.SeriesLocked && m.ISBNLocked &&
		m.PageCountLocked && m.LanguageLocked && m.CategoriesLocked && m.TagsLocked &&
		m.CoverLocked
}
