package domain

import "time"

// FileKey identifies one indexed file: SubPath is the real, confined file (the
// zip for an archive entry) and Entry the '/'-separated path inside it.
// Entry == "" for loose files. Comparable, so it is a valid map key.
type FileKey struct{ SubPath, Entry string }

// ArchiveKind says how an archive's contents are indexed. Text with a check
// constraint in Postgres, like the other enumerations.
type ArchiveKind string

const (
	// ArchiveKindContainer holds individual book files (one row per entry).
	ArchiveKindContainer ArchiveKind = "CONTAINER"
	// ArchiveKindComic is an image-only zip, indexed as one loose CBX file.
	ArchiveKindComic ArchiveKind = "COMIC"
)

// ArchiveStatus is the outcome of the last index attempt.
type ArchiveStatus string

const (
	ArchiveStatusOK         ArchiveStatus = "OK"
	ArchiveStatusUnreadable ArchiveStatus = "UNREADABLE"
)

// ArchiveErrorCode explains an UNREADABLE archive; nil exactly when status is OK.
type ArchiveErrorCode string

const (
	ArchiveErrCorrupt        ArchiveErrorCode = "CORRUPT"
	ArchiveErrTooManyEntries ArchiveErrorCode = "TOO_MANY_ENTRIES"
	ArchiveErrTimeout        ArchiveErrorCode = "TIMEOUT"
	ArchiveErrIO             ArchiveErrorCode = "IO_ERROR"
)

// Archive is one row of library_archives: change-detection and health state
// for a zip. There is no foreign key between it and book_files.
type Archive struct {
	LibraryID      int64
	SubPath        string
	SizeBytes      int64
	ModifiedAt     time.Time
	IndexSignature string
	Kind           ArchiveKind
	Status         ArchiveStatus
	ErrorCode      *ArchiveErrorCode

	EntryCount, SkippedCount, EncryptedCount int
	LastScannedAt                            time.Time
}
