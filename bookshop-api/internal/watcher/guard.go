package watcher

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
)

// Guard decides whether a Window may be applied. It latches on a mass
// disappearance or unreachable root and stays latched, dropping every window,
// until FullScanSucceeded is called for the library (FR-W-08, DEC-024).
// Safe for concurrent use; the latch is per library.
type Guard struct {
	sink HealthSink

	mu      sync.Mutex
	latched map[int64]bool
}

// NewGuard builds a Guard. sink may be nil.
func NewGuard(sink HealthSink) *Guard {
	return &Guard{sink: sink, latched: map[int64]bool{}}
}

var (
	healthy = Health{Reachable: true, FallbackReason: ReasonNone}
	massDis = Health{Reachable: false, FallbackReason: ReasonMassDisappearance}
)

// Evaluate returns the verdict for w. A window is refused when the guard is
// already latched for the library, when any root is missing or unreadable, or
// when indexed-file deletions reach MassFraction of KnownFiles and at least
// MassMinFiles, or when they alone would leave the library with no present file.
// Refusal latches the guard and notifies the sink once per transition.
func (g *Guard) Evaluate(w Window) (Decision, error) {
	g.mu.Lock()
	wasLatched := g.latched[w.LibraryID]
	g.mu.Unlock()

	trigger := wasLatched || !rootsReadable(w.Roots) || massDelete(w)
	if !trigger {
		return Decision{Apply: true, Health: healthy}, nil
	}

	g.mu.Lock()
	transition := !g.latched[w.LibraryID]
	g.latched[w.LibraryID] = true
	g.mu.Unlock()
	if transition && g.sink != nil {
		g.sink(w.LibraryID, massDis)
	}
	return Decision{
		Apply:   false,
		Dropped: len(w.Changes),
		Reason:  ReasonMassDisappearance,
		Health:  massDis,
	}, nil
}

// FullScanSucceeded clears the latch for a library after a full scan
// completed without error, notifying the sink if it was latched.
func (g *Guard) FullScanSucceeded(libraryID int64) error {
	g.mu.Lock()
	was := g.latched[libraryID]
	delete(g.latched, libraryID)
	g.mu.Unlock()
	if was && g.sink != nil {
		g.sink(libraryID, healthy)
	}
	return nil
}

// Health reports the Guard's view of a library; unknown libraries are
// reachable.
func (g *Guard) Health(libraryID int64) Health {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.latched[libraryID] {
		return massDis
	}
	return healthy
}

// massDelete reports whether the window is a mass disappearance. Only Deleted
// changes count (a rename is not a removal), and only those of indexed files:
// by this point the Manager has expanded directory deletions into the indexed
// files under them (A75) and marked deletions of paths the index never held
// (a probe or temp file) Unindexed (A142), so the count is in the same unit as
// KnownFiles.
//
// Two rules, either latches:
//  1. deletions >= MassMinFiles AND >= MassFraction of KnownFiles;
//  2. KnownFiles > 0 AND deletions >= KnownFiles: applying the window would
//     leave zero present files, which Constitution I forbids doing silently
//     whatever the library size. Creations in the same window are ignored on
//     purpose (conservative): a full scan reconciles a genuine wipe-and-
//     replace, and a refused window never hides a book.
func massDelete(w Window) bool {
	missing := 0
	for _, c := range w.Changes {
		if c.Kind == ChangeDeleted && !c.Unindexed {
			missing += changeWeight(c)
		}
	}
	if w.KnownFiles <= 0 {
		return false
	}
	if missing >= w.KnownFiles {
		return true
	}
	if missing < MassMinFiles {
		return false
	}
	return float64(missing) >= MassFraction*float64(w.KnownFiles)
}

// changeWeight is how many indexed files c stands for: Weight, with 0 (unset)
// meaning one (A43).
func changeWeight(c Change) int {
	if c.Weight <= 0 {
		return 1
	}
	return c.Weight
}

// rootsReadable stats and lists every root; any failure means unreachable.
func rootsReadable(roots []string) bool {
	for _, r := range roots {
		if err := checkRoot(r); err != nil {
			return false
		}
	}
	return true
}

func checkRoot(root string) error {
	fi, err := os.Stat(root)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("watcher: root %s is not a directory", root)
	}
	d, err := os.Open(root)
	if err != nil {
		return err
	}
	defer d.Close()
	if _, err := d.Readdirnames(1); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}
