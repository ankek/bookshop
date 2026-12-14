// Package watcher keeps a library's index in step with its folder: fsnotify
// and poll backends feed a debouncer, and every debounced window passes the
// mass-disappearance Guard before anything is applied (FR-W-08, DEC-024).
//
// This file holds the public types the Guard, backends, debouncer, suppressor
// and manager share.
package watcher

import "time"

// Guard thresholds (FR-W-08): a window is a mass disappearance when at least
// MassFraction of the library's known files AND at least MassMinFiles of them
// vanish within it, or when the vanished files are every known file.
const (
	MassFraction = 0.25
	MassMinFiles = 50
)

// Fallback reasons surfaced in library health (data-model.md).
const (
	ReasonNone                = ""
	ReasonInotifyLimit        = "INOTIFY_LIMIT"
	ReasonUnsupportedFS       = "UNSUPPORTED_FS"
	ReasonWatcherError        = "WATCHER_ERROR"
	ReasonMassDisappearance   = "MASS_DISAPPEARANCE"
	MechanismInotify          = "INOTIFY"
	MechanismPoll             = "POLL"
	MechanismOff              = "OFF"
	TopicLibraryHealthPushKey = "/queue/library-health"
)

// ChangeKind classifies one filesystem change.
type ChangeKind int

const (
	ChangeCreated ChangeKind = iota + 1
	ChangeModified
	ChangeDeleted
	ChangeRenamed
)

// Change is one debounced filesystem change. Path (and OldPath for renames)
// is the sub-path stored in book_files.file_sub_path.
type Change struct {
	Kind    ChangeKind
	Path    string
	OldPath string
	// Unindexed marks a Deleted change whose path the index does not hold (a
	// temp or probe file that came and went). The Manager sets it before the
	// Guard, which does not count such a deletion: nothing indexed vanished.
	Unindexed bool
	// Weight is how many indexed files this change stands for (0 means 1): a
	// deleted zip weighs its present entries (A43). expandDeletes sets it from
	// the multiplicity of the index rows and the Guard sums it.
	Weight int
}

// Window is one debounce window of changes for one library, as handed to the
// Guard.
type Window struct {
	LibraryID int64
	// Roots are the library's absolute folders; the Guard checks them on disk.
	Roots []string
	// KnownFiles is the number of files the index currently holds as present
	// for the library (the denominator of the 25% rule).
	KnownFiles int
	Changes    []Change
	Start, End time.Time
}

// Health is the watcher's contribution to library health.
type Health struct {
	// Reachable is false while the Guard is latched.
	Reachable bool
	// FallbackReason is ReasonMassDisappearance while latched, else the
	// backend's reason or ReasonNone.
	FallbackReason string
}

// Decision is the Guard's verdict on one Window.
type Decision struct {
	// Apply is true only when the window's changes may be reconciled.
	Apply bool
	// Dropped is the number of changes discarded when Apply is false.
	Dropped int
	// Reason is ReasonMassDisappearance when the Guard refused the window.
	Reason string
	Health Health
}

// HealthSink receives health transitions (T039 wires it to /queue/library-health).
type HealthSink func(libraryID int64, h Health)

// Backend produces raw changes for a set of library roots. InotifyBackend
// (T046) and PollBackend (T045) implement it.
type Backend interface {
	// Mechanism is MechanismInotify or MechanismPoll.
	Mechanism() string
	// Start begins watching roots; changes arrive on the returned channel
	// until ctx is cancelled or Close is called. A non-nil FallbackError means
	// the backend cannot run and the caller should fall back to polling.
	Start(roots []string) (<-chan Change, error)
	Close() error
}

// FallbackError tells the manager to fall back to polling for Reason.
type FallbackError struct{ Reason string }

func (e *FallbackError) Error() string { return "watcher: fall back to poll: " + e.Reason }
