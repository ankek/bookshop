package watcher

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/pathx"
)

// MinPollInterval is the smallest permitted poll interval (A23).
const MinPollInterval = 60 * time.Second

// PollSnapshot streams the index's view of a library ordered by sub-path in
// byte order. *postgres.WatchSnapshotCursor satisfies it.
type PollSnapshot interface {
	Next() bool
	SubPath() string
	Size() int64
	ModUnix() int64
	// Missing reports a row flagged missing: the index already knows the file
	// is gone, so a file on disk is a creation and its absence is no change.
	Missing() bool
	Err() error
	Close() error
}

// PollSnapshotOpener opens the index snapshot for one library.
type PollSnapshotOpener func(ctx context.Context, libraryID int64) (PollSnapshot, error)

// PollClock abstracts time so tests can drive polls with a fake clock.
type PollClock interface {
	NewTicker(d time.Duration) PollTicker
}

// PollTicker is the subset of time.Ticker the poller uses.
type PollTicker interface {
	C() <-chan time.Time
	Stop()
}

type pollRealClock struct{}

func (pollRealClock) NewTicker(d time.Duration) PollTicker { return pollRealTicker{time.NewTicker(d)} }

type pollRealTicker struct{ *time.Ticker }

func (t pollRealTicker) C() <-chan time.Time { return t.Ticker.C }

// PollConfig configures a PollBackend for one library.
type PollConfig struct {
	LibraryID int64
	// Resolver confines every filesystem access to the library root.
	Resolver *pathx.Resolver
	// Snapshots opens the streaming index snapshot.
	Snapshots PollSnapshotOpener
	// Interval between polls; at least MinPollInterval.
	Interval time.Duration
	// Clock defaults to the real clock.
	Clock PollClock
	// OnError receives a failed poll's error (the poll then reports nothing,
	// so an unreadable folder can never look like mass deletion). Defaults to
	// a slog warning.
	OnError func(error)
	// ScanArchives admits `.zip` files to the walk (the library's flag).
	ScanArchives bool
}

// PollBackend implements Backend by periodically merge-diffing a sorted
// filesystem walk against the index's streaming snapshot of
// (file_sub_path, size, mtime). It never materializes the index.
//
// A change is reported only when it is stable (A21): the same observation
// (kind, size, mtime) in two consecutive polls. The first poll therefore only
// primes. Renames surface as a Deleted plus a Created. Roots passed to Start
// are library folders (absolute under the content root, or root-relative).
type PollBackend struct {
	cfg PollConfig

	mu      sync.Mutex
	started bool
	cancel  context.CancelFunc
	done    chan struct{}

	// Owned by the poll loop (and tests calling pollOnce directly).
	pending map[string]pollFingerprint
	emitted map[string]pollFingerprint
}

type pollFingerprint struct {
	kind    ChangeKind
	size    int64
	modUnix int64
}

// NewPollBackend validates cfg and builds a PollBackend.
func NewPollBackend(cfg PollConfig) (*PollBackend, error) {
	switch {
	case cfg.Resolver == nil:
		return nil, errors.New("watcher: poll: resolver is required")
	case cfg.Snapshots == nil:
		return nil, errors.New("watcher: poll: snapshot opener is required")
	case cfg.Interval < MinPollInterval:
		return nil, fmt.Errorf("watcher: poll: interval %s is below the %s minimum", cfg.Interval, MinPollInterval)
	}
	if cfg.Clock == nil {
		cfg.Clock = pollRealClock{}
	}
	if cfg.OnError == nil {
		id := cfg.LibraryID
		cfg.OnError = func(err error) { slog.Warn("watcher: poll failed", "library", id, "error", err) }
	}
	return &PollBackend{
		cfg:     cfg,
		pending: map[string]pollFingerprint{},
		emitted: map[string]pollFingerprint{},
	}, nil
}

// Mechanism implements Backend.
func (*PollBackend) Mechanism() string { return MechanismPoll }

// Start implements Backend. It polls once immediately (priming), then on every
// tick. The channel is closed after Close.
func (p *PollBackend) Start(roots []string) (<-chan Change, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started {
		return nil, errors.New("watcher: poll: already started")
	}
	if _, err := p.rootSubPaths(roots); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan Change, 64)
	p.started, p.cancel, p.done = true, cancel, make(chan struct{})

	ticker := p.cfg.Clock.NewTicker(p.cfg.Interval)
	go func() {
		defer close(p.done)
		defer close(out)
		defer ticker.Stop()
		for {
			p.runPoll(ctx, roots, out)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C():
			}
		}
	}()
	return out, nil
}

// Close implements Backend and waits for the poll loop to stop.
func (p *PollBackend) Close() error {
	p.mu.Lock()
	cancel, done := p.cancel, p.done
	p.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	<-done
	return nil
}

func (p *PollBackend) runPoll(ctx context.Context, roots []string, out chan<- Change) {
	changes, err := p.pollOnce(ctx, roots)
	if err != nil {
		if ctx.Err() == nil {
			p.cfg.OnError(err)
		}
		return
	}
	for _, c := range changes {
		select {
		case out <- c:
		case <-ctx.Done():
			return
		}
	}
}

// pollOnce runs one poll and returns the changes that became stable. On error
// no state is updated and nothing is reported.
func (p *PollBackend) pollOnce(ctx context.Context, roots []string) ([]Change, error) {
	subs, err := p.rootSubPaths(roots)
	if err != nil {
		return nil, err
	}
	cands, err := p.diff(ctx, subs)
	if err != nil {
		return nil, err
	}

	var out []Change
	pending := make(map[string]pollFingerprint, len(cands))
	emitted := make(map[string]pollFingerprint, len(p.emitted))
	for path, fp := range cands {
		pending[path] = fp
		if p.pending[path] != fp {
			continue // new or still changing: not stable yet
		}
		emitted[path] = fp
		if p.emitted[path] != fp {
			out = append(out, Change{Kind: fp.kind, Path: path})
		}
	}
	p.pending, p.emitted = pending, emitted
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// rootSubPaths resolves roots to disjoint sub-paths of the content root,
// ordered so that the concatenated walks yield globally byte-ordered paths.
// "" stands for the whole content root.
func (p *PollBackend) rootSubPaths(roots []string) ([]string, error) {
	if len(roots) == 0 {
		return nil, errors.New("watcher: poll: no roots")
	}
	var subs []string
	for _, r := range roots {
		abs, err := p.cfg.Resolver.ResolveExisting(pathx.RootLibrary, r)
		if err != nil {
			return nil, fmt.Errorf("watcher: poll: root %q: %w", r, err)
		}
		info, err := os.Stat(abs)
		if err != nil || !info.IsDir() {
			return nil, fmt.Errorf("watcher: poll: root %q is not a readable directory", r)
		}
		sub, err := p.cfg.Resolver.Rel(pathx.RootLibrary, abs)
		if err != nil {
			return nil, fmt.Errorf("watcher: poll: root %q: %w", r, err)
		}
		if sub == "." {
			sub = ""
		}
		subs = append(subs, sub)
	}
	// Order by the slash-terminated key: files under "a" all sort after
	// everything under "a-b", although "a" < "a-b" as bare strings.
	sort.Slice(subs, func(i, j int) bool { return pollRootKey(subs[i]) < pollRootKey(subs[j]) })
	var disjoint []string
	for _, s := range subs {
		if n := len(disjoint); n > 0 && strings.HasPrefix(pollRootKey(s), pollRootKey(disjoint[n-1])) {
			continue // duplicate or nested inside the previous root
		}
		disjoint = append(disjoint, s)
	}
	return disjoint, nil
}

func pollRootKey(sub string) string {
	if sub == "" {
		return ""
	}
	return sub + "/"
}

func pollUnderRoots(subs []string, path string) bool {
	for _, s := range subs {
		if strings.HasPrefix(path, pollRootKey(s)) {
			return true
		}
	}
	return false
}

// diff merge-joins the sorted filesystem walk with the streaming index
// snapshot and returns the candidate changes keyed by sub-path.
func (p *PollBackend) diff(ctx context.Context, subs []string) (map[string]pollFingerprint, error) {
	snap, err := p.cfg.Snapshots(ctx, p.cfg.LibraryID)
	if err != nil {
		return nil, fmt.Errorf("watcher: poll: open snapshot: %w", err)
	}
	defer snap.Close()

	cands := map[string]pollFingerprint{}

	// Index side: a pull iterator over rows that fall under the roots.
	var cur struct {
		ok            bool
		path          string
		size, modUnix int64
		missing       bool
	}
	advance := func() {
		for snap.Next() {
			if pollUnderRoots(subs, snap.SubPath()) {
				cur.ok, cur.path, cur.size, cur.modUnix, cur.missing =
					true, snap.SubPath(), snap.Size(), snap.ModUnix(), snap.Missing()
				return
			}
		}
		cur.ok = false
	}
	// flushBefore reports index-only rows that sort before path as deleted.
	flushBefore := func(path string, all bool) {
		for cur.ok && (all || cur.path < path) {
			if !cur.missing {
				cands[cur.path] = pollFingerprint{kind: ChangeDeleted}
			}
			advance()
		}
	}
	advance()

	visit := func(path string, size, modUnix int64) {
		flushBefore(path, false)
		fp := pollFingerprint{size: size, modUnix: modUnix}
		switch {
		case cur.ok && cur.path == path:
			if cur.missing {
				fp.kind = ChangeCreated
				cands[path] = fp
			} else if cur.size != size || cur.modUnix != modUnix {
				fp.kind = ChangeModified
				cands[path] = fp
			}
			advance()
		default:
			fp.kind = ChangeCreated
			cands[path] = fp
		}
	}

	for _, sub := range subs {
		abs := p.cfg.Resolver.RootPath(pathx.RootLibrary)
		if sub != "" {
			abs = filepath.Join(abs, sub)
		}
		if err := pollWalk(ctx, abs, sub, p.cfg.ScanArchives, visit); err != nil {
			return nil, err
		}
	}
	flushBefore("", true)

	if err := snap.Err(); err != nil {
		return nil, fmt.Errorf("watcher: poll: read snapshot: %w", err)
	}
	return cands, ctx.Err()
}

// pollWalk visits book files under abs in byte order of their full sub-path.
// Directories sort as name+"/" so a/b.epub comes after a.txt, matching the
// index's COLLATE "C" ordering. Hidden entries and non-book files are skipped
// exactly as the scanner does. Any unreadable directory fails the walk: a
// partial listing would read as mass deletion.
func pollWalk(ctx context.Context, abs, sub string, scanArchives bool, visit func(path string, size, modUnix int64)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return fmt.Errorf("watcher: poll: read %s: %w", abs, err)
	}
	type keyed struct {
		e   fs.DirEntry
		key string
	}
	ks := make([]keyed, 0, len(entries))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		k := e.Name()
		if e.IsDir() {
			k += "/"
		}
		ks = append(ks, keyed{e, k})
	}
	sort.Slice(ks, func(i, j int) bool { return ks[i].key < ks[j].key })

	for _, k := range ks {
		name := k.e.Name()
		childSub := name
		if sub != "" {
			childSub = sub + "/" + name
		}
		if k.e.IsDir() {
			if err := pollWalk(ctx, filepath.Join(abs, name), childSub, scanArchives, visit); err != nil {
				return err
			}
			continue
		}
		if _, ok := format.TypeForPath(name); !ok && !(scanArchives && format.IsArchiveContainer(name)) {
			continue
		}
		info, err := k.e.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue // vanished between listing and stat
			}
			return fmt.Errorf("watcher: poll: stat %s: %w", childSub, err)
		}
		visit(childSub, info.Size(), info.ModTime().Unix())
	}
	return nil
}
