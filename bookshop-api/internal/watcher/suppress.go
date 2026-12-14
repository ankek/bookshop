package watcher

import (
	"path"
	"strings"
	"sync"
	"time"
)

// SuppressDrain is how long a path stays suppressed after the app's own file
// operation finishes, so late filesystem events for it are dropped (research
// R-watcher: 300 ms drain).
const SuppressDrain = 300 * time.Millisecond

// SuppressTimer is the cancellable handle returned by SuppressClock.AfterFunc.
type SuppressTimer interface{ Stop() bool }

// SuppressClock is the injectable timer source for the drain delay.
type SuppressClock interface {
	AfterFunc(d time.Duration, f func()) SuppressTimer
}

type realSuppressClock struct{}

func (realSuppressClock) AfterFunc(d time.Duration, f func()) SuppressTimer {
	return time.AfterFunc(d, f)
}

// Suppressor drops watcher events caused by the app's own file writes, moves
// and deletions. Paths are reference counted per library, so nested and
// overlapping Suppress calls compose. Matching is case-insensitive (the same
// lower(path) form the pending-deletion pool uses) and a suppressed path also
// covers everything beneath it, so suppressing a directory covers its files.
type Suppressor struct {
	clock SuppressClock
	drain time.Duration

	mu   sync.Mutex
	refs map[int64]map[string]int
}

// NewSuppressor returns a Suppressor on the real clock with the 300 ms drain.
func NewSuppressor() *Suppressor { return NewSuppressorWithClock(realSuppressClock{}, SuppressDrain) }

// NewSuppressorWithClock is NewSuppressor with an injected clock and drain.
func NewSuppressorWithClock(c SuppressClock, drain time.Duration) *Suppressor {
	return &Suppressor{clock: c, drain: drain, refs: map[int64]map[string]int{}}
}

// suppressKey normalizes a file_sub_path-form path for comparison.
func suppressKey(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = path.Clean("/" + p)
	return strings.ToLower(strings.TrimPrefix(p, "/"))
}

// Suppress pauses delivery for paths of libraryID, runs fn, and keeps the
// paths suppressed for the drain window after fn returns (also if fn panics),
// then resumes. It returns fn's error without waiting for the drain: the
// release happens on the clock's timer.
func (s *Suppressor) Suppress(libraryID int64, paths []string, fn func() error) error {
	keys := make([]string, 0, len(paths))
	for _, p := range paths {
		keys = append(keys, suppressKey(p))
	}
	s.acquire(libraryID, keys)
	defer func() { s.clock.AfterFunc(s.drain, func() { s.release(libraryID, keys) }) }()
	if fn == nil {
		return nil
	}
	return fn()
}

func (s *Suppressor) acquire(lib int64, keys []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.refs[lib]
	if m == nil {
		m = map[string]int{}
		s.refs[lib] = m
	}
	for _, k := range keys {
		m[k]++
	}
}

func (s *Suppressor) release(lib int64, keys []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.refs[lib]
	for _, k := range keys {
		if m[k] <= 1 {
			delete(m, k)
		} else {
			m[k]--
		}
	}
	if len(m) == 0 {
		delete(s.refs, lib)
	}
}

// Suppressed reports whether p (file_sub_path form) of libraryID is currently
// suppressed, directly or through a suppressed ancestor directory.
func (s *Suppressor) Suppressed(libraryID int64, p string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.refs[libraryID]
	if len(m) == 0 {
		return false
	}
	k := suppressKey(p)
	for {
		if k != "" && m[k] > 0 {
			return true
		}
		i := strings.LastIndexByte(k, '/')
		if i < 0 {
			return false
		}
		k = k[:i]
	}
}

// Allow is the Manager's per-Change filter: false means the change comes from
// the app's own operation and must be dropped (either path of a rename counts).
func (s *Suppressor) Allow(libraryID int64, c Change) bool {
	if s.Suppressed(libraryID, c.Path) {
		return false
	}
	return c.OldPath == "" || !s.Suppressed(libraryID, c.OldPath)
}
