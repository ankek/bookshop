package domain

import (
	"encoding/json"
	"time"
)

// Proposal is a pending provider change awaiting review (metadata_proposals).
// At most one exists per book; apply, reject and supersede delete it, and an
// expired proposal is treated as absent.
type Proposal struct {
	ID     int64
	BookID int64
	// TaskID is the refresh run that produced it, nil once that task is gone.
	TaskID     *string
	Provider   string
	ExternalID string
	MatchScore int16
	Fields     []ProposalField
	// CoverURL is the provider's cover candidate, if it offered one.
	CoverURL  *string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// ProposalField is one proposed lock-group change. Current and Proposed are
// the group's values as JSON (a string, number, list or null), so the domain
// stays independent of the per-group value types.
type ProposalField struct {
	// Field is the lock group's wire key (title, authors, cover, ...).
	Field    string
	Current  json.RawMessage
	Proposed json.RawMessage
	// CurrentSource is the group's provenance when the proposal was made.
	CurrentSource string
	// BaseHash hashes the current value, lock and provenance at proposal
	// time; apply re-checks it per field so a stale field is skipped.
	BaseHash string
}

// RefreshOutcome is the result recorded for one book of a refresh run.
type RefreshOutcome string

const (
	RefreshPending             RefreshOutcome = "PENDING"
	RefreshApplied             RefreshOutcome = "APPLIED"
	RefreshProposed            RefreshOutcome = "PROPOSED"
	RefreshUnchanged           RefreshOutcome = "UNCHANGED"
	RefreshSkippedLocked       RefreshOutcome = "SKIPPED_LOCKED"
	RefreshNoMatch             RefreshOutcome = "NO_MATCH"
	RefreshProviderUnavailable RefreshOutcome = "PROVIDER_UNAVAILABLE"
	RefreshFailed              RefreshOutcome = "FAILED"
)

// Terminal reports whether the outcome is final. Only PENDING items are
// processed when a run resumes.
func (o RefreshOutcome) Terminal() bool {
	return o != RefreshPending
}

// RefreshItem is one row of a refresh run's resume ledger
// (metadata_refresh_items). It moves from PENDING to exactly one terminal
// outcome in the same transaction as the book's apply.
type RefreshItem struct {
	TaskID     string
	BookID     int64
	Outcome    RefreshOutcome
	FinishedAt *time.Time
}
