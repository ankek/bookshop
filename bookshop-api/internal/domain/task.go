package domain

import "time"

// TaskType names a kind of background work.
type TaskType string

// TaskTypeLibraryScan is the library scan job type.
const TaskTypeLibraryScan TaskType = "LIBRARY_SCAN"

// TaskTypeAuditRetentionPurge is the periodic audit-log retention purge.
const TaskTypeAuditRetentionPurge TaskType = "AUDIT_RETENTION_PURGE"

// TaskTypeBooksPurge is the periodic deleted-books cleanup.
const TaskTypeBooksPurge TaskType = "BOOKS_PURGE"

// TaskTypeAuditVerify is the admin-triggered audit hash-chain verification.
const TaskTypeAuditVerify TaskType = "AUDIT_VERIFY"

// TaskTypeMetadataRefresh is the user-initiated provider refresh over a set
// of books; its per-book progress is the metadata_refresh_items ledger.
const TaskTypeMetadataRefresh TaskType = "METADATA_REFRESH"

// TaskTypeMetadataAutoEnrich is the admin-enabled gap-fill run for books
// added by a scan.
const TaskTypeMetadataAutoEnrich TaskType = "METADATA_AUTO_ENRICH"

// TaskStatus is a task's lifecycle state.
type TaskStatus string

const (
	TaskQueued    TaskStatus = "QUEUED"
	TaskRunning   TaskStatus = "RUNNING"
	TaskCompleted TaskStatus = "COMPLETED"
	TaskFailed    TaskStatus = "FAILED"
	TaskCancelled TaskStatus = "CANCELLED"
)

// Terminal reports whether the status is final.
func (s TaskStatus) Terminal() bool {
	return s == TaskCompleted || s == TaskFailed || s == TaskCancelled
}

// TaskProgress is the live counter a client polls.
type TaskProgress struct {
	Processed   int64
	Total       int64
	CurrentFile string
}

// Task is one run of a background job.
//
// The thin MVP runs jobs in-process and polls this resource. The shape is
// deliberately identical to the payload the WebSocket transport will carry
// later, so adding push changes the delivery mechanism and not the contract
// (api-structure.md §11.2).
type Task struct {
	ID         string
	Type       TaskType
	Status     TaskStatus
	LibraryID  *int64
	Progress   TaskProgress
	StartedAt  time.Time
	FinishedAt *time.Time
	Error      *string

	// Attempt and JobID are internal retry bookkeeping for the River-backed
	// runner. They never appear on the wire (constitution principle 8): the
	// handler's DTO mapper does not read them and the tags keep them out of
	// any accidental encoding.
	Attempt int    `json:"-"`
	JobID   *int64 `json:"-"`
}
