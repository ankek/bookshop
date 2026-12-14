package jobs

// Args is implemented by every job args struct. Every struct carries a V
// field; Version reports it. Kind() (River JobArgs) must stay stable for the
// lifetime of persisted jobs.
//
// Versioning: bump V (and keep decoding older versions) when the JSON shape
// changes incompatibly. A worker receiving an unknown V fails the task
// (FAILED) rather than guessing (data-model.md).
type Args interface {
	Version() int
}

// ScanArgsVersion is the current ScanArgs schema version.
const ScanArgsVersion = 1

// KindLibraryScan is the stable River kind for library scans.
const KindLibraryScan = "library_scan"

// ScanArgs are the arguments of a library scan job.
type ScanArgs struct {
	V         int    `json:"v"`
	TaskID    string `json:"task_id"`
	LibraryID int64  `json:"library_id"`
}

// Version returns the args schema version.
func (a ScanArgs) Version() int { return a.V }

// Kind returns the River job kind.
func (ScanArgs) Kind() string { return KindLibraryScan }

// WithTaskID returns a copy of the args carrying the service-generated task id
// (A59: the caller of Projection.Submit — the Service — generates the id).
func (a ScanArgs) WithTaskID(id string) Args {
	a.TaskID = id
	return a
}

// CleanupArgsVersion is the current CleanupArgs schema version.
const CleanupArgsVersion = 1

// KindDeletedBooksCleanup is the stable River kind for the soft-deleted books
// purge.
const KindDeletedBooksCleanup = "deleted_books_cleanup"

// CleanupArgs are the arguments of a deleted-books cleanup job. It is a
// periodic job, so it has no task row (and no TaskID).
type CleanupArgs struct {
	V int `json:"v"`
	// RetentionDays overrides the jobs.deletedBooksCleanup.retentionDays
	// setting when > 0. Zero means "read the setting at run time".
	RetentionDays int `json:"retention_days,omitempty"`
}

// Version returns the args schema version.
func (a CleanupArgs) Version() int { return a.V }

// Kind returns the River job kind.
func (CleanupArgs) Kind() string { return KindDeletedBooksCleanup }
