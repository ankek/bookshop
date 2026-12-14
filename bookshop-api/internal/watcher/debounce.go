package watcher

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
)

// Debounce defaults (FR-W-06).
const (
	// DefaultStableFor is how long a file's size and mtime must stay unchanged
	// before it is handed on.
	DefaultStableFor = 2 * time.Second
	// DefaultMinCheckGap is the minimum spacing between two stat checks of the
	// same file; two unchanged checks at least this far apart are required.
	DefaultMinCheckGap = time.Second
	// DefaultDeleteGrace is how long a deletion waits in the pending-deletion
	// pool for a matching create (rename/copy/replace) before it is emitted.
	DefaultDeleteGrace = 2 * time.Second
)

// FileStat is the subset of os.FileInfo the debouncer needs.
type FileStat struct {
	Size    int64
	ModTime time.Time
}

// StatFunc stats a library sub-path. A missing file must return an error that
// satisfies errors.Is(err, fs.ErrNotExist).
type StatFunc func(subPath string) (FileStat, error)

// debounceClock supplies time and ticks to Debouncer.Run. Tick-driven callers
// may ignore it and call Tick directly.
type debounceClock interface {
	Now() time.Time
	// NewTicker returns a tick channel and a stop func.
	NewTicker(d time.Duration) (<-chan time.Time, func())
}

type realDebounceClock struct{}

func (realDebounceClock) Now() time.Time { return time.Now() }
func (realDebounceClock) NewTicker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}

// DebouncerConfig configures a Debouncer. Zero values take the defaults.
type DebouncerConfig struct {
	Stat        StatFunc // required
	StableFor   time.Duration
	MinCheckGap time.Duration
	DeleteGrace time.Duration
	clock       debounceClock
}

type pendingFile struct {
	kind        ChangeKind // ChangeCreated, ChangeModified or ChangeRenamed
	from        string     // OldPath for a rename (cancelled deletion or backend rename)
	size        int64
	mtime       time.Time
	lastCheck   time.Time
	stableSince time.Time
}

type pendingDelete struct {
	size  int64 // -1 when unknown
	mtime int64 // unix seconds of the indexed file; 0 when unknown
	at    time.Time
}

// knownStat is what the index (or an earlier settle) says about a path.
type knownStat struct {
	size  int64
	mtime int64 // unix seconds; 0 when unknown
}

// Debouncer turns raw backend changes into settled ones. A created or
// modified file is emitted once its size and mtime are unchanged across two
// checks at least MinCheckGap apart and StableFor has elapsed. A deletion
// waits in a pool for DeleteGrace; a create with the same lower(path) or the
// same (size, basename) cancels it and is emitted as a modification (same
// path) or a rename (different path), never as delete+create. When neither
// rule matches, a settled create still claims a deletion whose indexed
// (size, mtime) equals its own, provided that match is unique among the pending
// deletions and among the pending creations (a rename to a new basename keeps
// size and mtime, FR-W-06 / A100); an ambiguous match stays delete+create. It
// is safe for concurrent use.
type Debouncer struct {
	cfg DebouncerConfig

	mu      sync.Mutex
	files   map[string]*pendingFile
	deletes map[string]*pendingDelete
	known   map[string]knownStat // last settled size/mtime per path, for deletions
}

// NewDebouncer builds a Debouncer. cfg.Stat is required.
func NewDebouncer(cfg DebouncerConfig) *Debouncer {
	if cfg.StableFor <= 0 {
		cfg.StableFor = DefaultStableFor
	}
	if cfg.MinCheckGap <= 0 {
		cfg.MinCheckGap = DefaultMinCheckGap
	}
	if cfg.DeleteGrace <= 0 {
		cfg.DeleteGrace = DefaultDeleteGrace
	}
	if cfg.clock == nil {
		cfg.clock = realDebounceClock{}
	}
	return &Debouncer{
		cfg:     cfg,
		files:   map[string]*pendingFile{},
		deletes: map[string]*pendingDelete{},
		known:   map[string]knownStat{},
	}
}

// Remember records the size of an already-indexed file so that its later
// deletion can be matched by (size, basename).
func (d *Debouncer) Remember(subPath string, size int64) {
	d.RememberFile(subPath, size, time.Time{})
}

// RememberFile is Remember plus the indexed modification time, which lets a
// deletion be paired with a creation of a different basename on a unique
// (size, mtime) match. A zero mtime means unknown (never matched on mtime).
// Matching is at whole-second precision, the precision the index stores.
func (d *Debouncer) RememberFile(subPath string, size int64, mtime time.Time) {
	d.mu.Lock()
	d.known[subPath] = knownStat{size: size, mtime: unixSec(mtime)}
	d.mu.Unlock()
}

func unixSec(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// Pending returns the number of files and deletions still being held.
func (d *Debouncer) Pending() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.files) + len(d.deletes)
}

// Add feeds one raw change observed at now.
func (d *Debouncer) Add(c Change, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch c.Kind {
	case ChangeDeleted:
		d.addDelete(c.Path, now)
	case ChangeRenamed:
		d.dropFile(c.OldPath)
		d.addDelete(c.OldPath, now) // hold; the new path will claim it
		d.addFile(c.Path, ChangeRenamed, c.OldPath, now)
	default:
		d.addFile(c.Path, c.Kind, "", now)
	}
}

func (d *Debouncer) addDelete(p string, now time.Time) {
	if pf, ok := d.files[p]; ok {
		// Never settled, so never reported: forget it. If it had claimed a
		// deletion, hand that back to the pool.
		delete(d.files, p)
		if pf.from != "" {
			d.deletes[pf.from] = d.newPendingDelete(pf.from, now)
		}
		return
	}
	d.deletes[p] = d.newPendingDelete(p, now)
}

func (d *Debouncer) newPendingDelete(p string, now time.Time) *pendingDelete {
	if k, ok := d.known[p]; ok {
		return &pendingDelete{size: k.size, mtime: k.mtime, at: now}
	}
	return &pendingDelete{size: -1, at: now}
}

func (d *Debouncer) dropFile(p string) { delete(d.files, p) }

func (d *Debouncer) addFile(p string, kind ChangeKind, from string, now time.Time) {
	if pf, ok := d.files[p]; ok { // already pending: restart stability
		if kind == ChangeCreated && pf.kind == ChangeModified {
			pf.kind = ChangeCreated
		}
		d.observe(p, pf, now)
		return
	}
	pf := &pendingFile{kind: kind, from: from}
	d.files[p] = pf
	if !d.observe(p, pf, now) {
		return
	}
	if pf.from == "" && kind != ChangeModified {
		d.claimDeletion(p, pf, false)
	}
}

// observe stats the file and resets stability if it changed. It returns false
// (and drops the entry) when the file no longer exists.
func (d *Debouncer) observe(p string, pf *pendingFile, now time.Time) bool {
	st, err := d.cfg.Stat(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			delete(d.files, p)
			if pf.from != "" {
				d.deletes[pf.from] = d.newPendingDelete(pf.from, now)
			}
			d.addDelete(p, now)
		}
		// other errors: keep pending, retry next tick
		return false
	}
	first := pf.lastCheck.IsZero()
	if first || st.Size != pf.size || !st.ModTime.Equal(pf.mtime) {
		pf.stableSince = now
	}
	pf.size, pf.mtime, pf.lastCheck = st.Size, st.ModTime, now
	return true
}

// claimDeletion matches pf against the deletion pool: same lower(path) first,
// then same (size, basename), then (once settled) a unique (size, mtime).
func (d *Debouncer) claimDeletion(p string, pf *pendingFile, settled bool) {
	lp := strings.ToLower(p)
	for dp := range d.deletes {
		if dp == p || strings.ToLower(dp) == lp {
			d.takeDeletion(p, pf, dp)
			return
		}
	}
	base := path.Base(p)
	var match string
	for dp, pd := range d.deletes {
		if pd.size == pf.size && pd.size >= 0 && path.Base(dp) == base && (match == "" || dp < match) {
			match = dp
		}
	}
	if match != "" {
		d.takeDeletion(p, pf, match)
		return
	}
	if !settled { // the (size, mtime) rule needs the final size and the full set of creations
		return
	}
	if match = d.uniqueMtimeMatch(p, pf); match != "" {
		d.takeDeletion(p, pf, match)
	}
}

// uniqueMtimeMatch returns the pending deletion whose indexed (size, mtime)
// equals pf's, or "" unless exactly one deletion and exactly one creation (pf)
// carry that (size, mtime). Deletions that a pending creation would claim by
// (size, basename) are left to that rule.
func (d *Debouncer) uniqueMtimeMatch(p string, pf *pendingFile) string {
	mt := unixSec(pf.mtime)
	if mt == 0 || pf.size < 0 {
		return ""
	}
	creations := 0
	for _, qf := range d.files {
		if qf.from == "" && qf.kind != ChangeModified && qf.size == pf.size && unixSec(qf.mtime) == mt {
			creations++
		}
	}
	if creations != 1 {
		return ""
	}
	var match string
	n := 0
	for dp, pd := range d.deletes {
		if pd.size != pf.size || pd.mtime != mt {
			continue
		}
		if d.baseClaimedByOther(p, dp, pd.size) {
			continue
		}
		n++
		match = dp
	}
	if n != 1 {
		return ""
	}
	return match
}

// awaitedByCreation reports whether a still-unsettled creation has the
// deletion's indexed (size, mtime): the deletion then waits for that creation
// to settle (it is claimed or, if ambiguous, emitted on the next tick) instead
// of expiring just before it, so a slightly late create cannot lose the pairing.
func (d *Debouncer) awaitedByCreation(pd *pendingDelete) bool {
	if pd.mtime == 0 || pd.size < 0 {
		return false
	}
	for _, qf := range d.files {
		if qf.from == "" && qf.kind != ChangeModified && qf.size == pd.size && unixSec(qf.mtime) == pd.mtime {
			return true
		}
	}
	return false
}

// baseClaimedByOther reports whether a pending creation other than p has the
// same size and basename as the deleted path dp.
func (d *Debouncer) baseClaimedByOther(p, dp string, size int64) bool {
	base := path.Base(dp)
	for q, qf := range d.files {
		if q != p && qf.from == "" && qf.kind != ChangeModified && qf.size == size && path.Base(q) == base {
			return true
		}
	}
	return false
}

func (d *Debouncer) takeDeletion(p string, pf *pendingFile, dp string) {
	delete(d.deletes, dp)
	delete(d.known, dp)
	pf.from = dp
	if dp == p {
		pf.kind = ChangeModified
	} else {
		pf.kind = ChangeRenamed
	}
}

// Tick advances the debouncer to now and returns the settled changes, sorted
// by path. Call it about once per MinCheckGap.
func (d *Debouncer) Tick(now time.Time) []Change {
	d.mu.Lock()
	defer d.mu.Unlock()

	paths := make([]string, 0, len(d.files))
	for p := range d.files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	// Pass 1: observe every pending file and collect those that have settled.
	// Claims happen only after the whole set is known, so the unique-(size,
	// mtime) rule sees every creation in the window, not just the ones settled
	// before it in path order.
	var ready []string
	for _, p := range paths {
		pf, ok := d.files[p]
		if !ok || now.Sub(pf.lastCheck) < d.cfg.MinCheckGap {
			continue
		}
		if !d.observe(p, pf, now) {
			continue
		}
		if now.Sub(pf.stableSince) < d.cfg.StableFor {
			continue
		}
		ready = append(ready, p)
	}
	// Pass 2: claim deletions (size is final now).
	for _, p := range ready {
		if pf := d.files[p]; pf.from == "" && pf.kind != ChangeModified {
			d.claimDeletion(p, pf, true)
		}
	}
	// Pass 3: emit.
	var out []Change
	for _, p := range ready {
		pf := d.files[p]
		delete(d.files, p)
		d.known[p] = knownStat{size: pf.size, mtime: unixSec(pf.mtime)}
		c := Change{Kind: pf.kind, Path: p}
		if pf.kind == ChangeRenamed {
			c.OldPath = pf.from
			delete(d.known, pf.from)
		}
		out = append(out, c)
	}

	var dels []string
	for p, pd := range d.deletes {
		if now.Sub(pd.at) >= d.cfg.DeleteGrace && !d.awaitedByCreation(pd) {
			dels = append(dels, p)
		}
	}
	sort.Strings(dels)
	for _, p := range dels {
		delete(d.deletes, p)
		delete(d.known, p)
		out = append(out, Change{Kind: ChangeDeleted, Path: p})
	}
	return out
}

// Run consumes raw changes from in and sends each non-empty settled batch to
// out, ticking every MinCheckGap, until ctx is done or in is closed.
func (d *Debouncer) Run(ctx context.Context, in <-chan Change, out chan<- []Change) {
	ticks, stop := d.cfg.clock.NewTicker(d.cfg.MinCheckGap)
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case c, ok := <-in:
			if !ok {
				return
			}
			d.Add(c, d.cfg.clock.Now())
		case <-ticks:
			if batch := d.Tick(d.cfg.clock.Now()); len(batch) > 0 {
				select {
				case out <- batch:
				case <-ctx.Done():
					return
				}
			}
		}
	}
}
