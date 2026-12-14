package push

import "sort"

// Emitted destinations.
const (
	TopicTaskProgress     = "/queue/task-progress"
	TopicBookAdd          = "/queue/book-add"
	TopicBookUpdate       = "/queue/book-update"
	TopicBooksRemove      = "/queue/books-remove"
	TopicBookCoverUpdate  = "/queue/book-cover-update"
	TopicLibraryHealth    = "/queue/library-health"
	TopicLog              = "/queue/log"
	TopicSessionRevoked   = "/queue/session-revoked"
	TopicLibraryScanAlias = "/queue/library-scan-progress"
)

// Control destinations (not part of the 13-name registry).
const (
	TopicControlAuthed = "/control/authenticated"
	TopicControlError  = "/control/error"
)

// Reserved destinations: present in the registry, never emitted (FR-P-06).
const (
	TopicBookMetadataUpdate        = "/queue/book-metadata-update"
	TopicBookMetadataBatchUpdate   = "/queue/book-metadata-batch-update"
	TopicBookMetadataBatchProgress = "/queue/book-metadata-batch-progress"
	TopicBookImportFile            = "/queue/bookimport-file"
)

// Policy is a topic's emit policy.
type Policy int

const (
	// PolicyEmitted topics are produced by the server.
	PolicyEmitted Policy = iota + 1
	// PolicyAlias topics duplicate another topic's frames (LIBRARY_SCAN task
	// progress is also sent on /queue/library-scan-progress).
	PolicyAlias
	// PolicyReserved topics exist in the registry and are never emitted.
	PolicyReserved
)

// Scope is who may receive a topic's frames.
type Scope int

const (
	// ScopeNone: nobody (reserved topics).
	ScopeNone Scope = iota
	// ScopeLibrary: users assigned the library, plus admins.
	ScopeLibrary
	// ScopeTask: same visibility as GET /tasks.
	ScopeTask
	// ScopeSubscribedAdmin: admins that sent a subscribe frame.
	ScopeSubscribedAdmin
	// ScopeUser: the affected user only.
	ScopeUser
)

// Entry describes one registered destination.
type Entry struct {
	Topic  string
	Policy Policy
	Scope  Scope
	// Subscribable topics are delivered only after an explicit subscribe.
	Subscribable bool
}

// Registry is the immutable set of the 13 push destinations.
type Registry struct {
	entries map[string]Entry
	order   []string
}

var entries = []Entry{
	{TopicTaskProgress, PolicyEmitted, ScopeTask, false},
	{TopicLibraryScanAlias, PolicyAlias, ScopeTask, false},
	{TopicBookAdd, PolicyEmitted, ScopeLibrary, false},
	{TopicBookUpdate, PolicyEmitted, ScopeLibrary, false},
	{TopicBooksRemove, PolicyEmitted, ScopeLibrary, false},
	{TopicBookCoverUpdate, PolicyEmitted, ScopeLibrary, false},
	{TopicLibraryHealth, PolicyEmitted, ScopeLibrary, false},
	{TopicLog, PolicyEmitted, ScopeSubscribedAdmin, true},
	{TopicSessionRevoked, PolicyEmitted, ScopeUser, false},
	{TopicBookMetadataUpdate, PolicyReserved, ScopeNone, false},
	{TopicBookMetadataBatchUpdate, PolicyReserved, ScopeNone, false},
	{TopicBookMetadataBatchProgress, PolicyReserved, ScopeNone, false},
	{TopicBookImportFile, PolicyReserved, ScopeNone, false},
}

// DefaultRegistry is the process-wide registry.
var DefaultRegistry = NewRegistry()

// ReservedTopics lists the reserved destinations.
var ReservedTopics = DefaultRegistry.Reserved()

// NewRegistry builds the registry of all 13 destinations.
func NewRegistry() *Registry {
	r := &Registry{entries: make(map[string]Entry, len(entries))}
	for _, e := range entries {
		r.entries[e.Topic] = e
		r.order = append(r.order, e.Topic)
	}
	return r
}

// Lookup returns the entry for topic.
func (r *Registry) Lookup(topic string) (Entry, bool) {
	e, ok := r.entries[topic]
	return e, ok
}

// Names returns all 13 destination names in declaration order.
func (r *Registry) Names() []string { return append([]string(nil), r.order...) }

// IsReserved reports whether topic is a reserved destination.
func (r *Registry) IsReserved(topic string) bool {
	e, ok := r.entries[topic]
	return ok && e.Policy == PolicyReserved
}

// Reserved returns the reserved destinations, sorted.
func (r *Registry) Reserved() []string {
	var out []string
	for _, t := range r.order {
		if r.entries[t].Policy == PolicyReserved {
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}

// CheckEmit returns nil when topic may be emitted: ErrReservedTopic for
// reserved names, ErrUnknownTopic for names outside the registry.
func (r *Registry) CheckEmit(topic string) error {
	e, ok := r.entries[topic]
	switch {
	case !ok:
		return ErrUnknownTopic
	case e.Policy == PolicyReserved:
		return ErrReservedTopic
	}
	return nil
}
