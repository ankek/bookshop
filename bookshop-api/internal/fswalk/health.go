package fswalk

import "sync"

// HealthStore keeps the Stats of the last successful full scan per library
// (A34). The zero value is ready to use and safe for concurrent use.
type HealthStore struct {
	mu sync.RWMutex
	m  map[int64]Stats
}

func cloneStats(s Stats) Stats {
	if s.Items != nil {
		s.Items = append([]Item(nil), s.Items...)
	}
	return s
}

// Set stores stats for a library (Items are copied).
func (h *HealthStore) Set(libraryID int64, s Stats) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.m == nil {
		h.m = make(map[int64]Stats)
	}
	h.m[libraryID] = cloneStats(s)
}

// Get returns a copy of the stored stats, or the zero Stats when none (A37).
func (h *HealthStore) Get(libraryID int64) Stats {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return cloneStats(h.m[libraryID])
}

// Delete forgets a library.
func (h *HealthStore) Delete(libraryID int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.m, libraryID)
}
