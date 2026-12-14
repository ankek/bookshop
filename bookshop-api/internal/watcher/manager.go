package watcher

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/pathx"
)

// FallbackBackend is a Backend that can die at runtime and say why.
// *InotifyBackend implements it.
type FallbackBackend interface {
	Backend
	// Fallback delivers at most one value if the backend stops after a
	// successful Start; the change channel is closed right after.
	Fallback() <-chan *FallbackError
}

// Gate is the per-library event admission filter (*EventGate).
type Gate interface {
	Register(libraryID int64, p PendingResetter)
	Unregister(libraryID int64)
	Admit(libraryID int64) bool
}

// Locker takes the per-library lock (*LibraryLock).
type Locker interface {
	TryLock(ctx context.Context, libraryID int64) (release func(), ok bool, err error)
}

// EventFilter is the Suppressor's per-change filter (*Suppressor).
type EventFilter interface {
	Allow(libraryID int64, c Change) bool
}

// GuardAPI is the Guard surface the Manager needs (*Guard).
type GuardAPI interface {
	Evaluate(Window) (Decision, error)
	FullScanSucceeded(libraryID int64) error
	Health(libraryID int64) Health
}

// ApplyFunc hands a window the Guard accepted to the library sync worker
// (T049). It must not block on the filesystem scan itself.
type ApplyFunc func(ctx context.Context, libraryID int64, changes []Change) error

// LibraryHealth is the watcher half of library health.
type LibraryHealth struct {
	Enabled        bool
	Mode           string // domain.WatchMode: AUTO or POLL
	Mechanism      string // MechanismInotify, MechanismPoll or MechanismOff
	FallbackReason string // Reason* constant or ""
	Reachable      bool
}

// LibraryHealthSink receives LibraryHealth transitions.
type LibraryHealthSink func(libraryID int64, h LibraryHealth)

// ManagerConfig wires a Manager. Everything is injected.
type ManagerConfig struct {
	// Libraries lists all libraries; only Watch=true ones are watched. Needed
	// by Start only.
	Libraries func(ctx context.Context) ([]domain.Library, error)
	// Roots returns the library's absolute folders.
	Roots func(lib domain.Library) ([]string, error)
	// KnownFiles counts files the index holds as present (25% rule denominator).
	KnownFiles func(ctx context.Context, libraryID int64) (int, error)
	// LoadKnown optionally streams indexed (subPath,size,mtime) triples so the
	// debouncer can match deletions to creations. Runs in the background.
	LoadKnown func(ctx context.Context, libraryID int64, remember func(subPath string, size int64, mtime time.Time)) error

	// KnownUnder returns the indexed, present (not missing) file sub-paths
	// strictly under the directory sub-path subPrefix of the library, matching
	// on "/" boundaries. Expected SQL (T050), with $2 the prefix having LIKE
	// metacharacters escaped:
	//
	//	SELECT file_sub_path FROM book_files
	//	 WHERE library_id = $1 AND NOT missing
	//	   AND file_sub_path LIKE $2 || '/%' ESCAPE '\'
	//
	// so "Inbox/Sub" matches "Inbox/Sub/a.epub" but not "Inbox/Subway/a.epub",
	// and never the file "Inbox/Sub" itself. The Manager expands a settled
	// Deleted change into one Deleted per returned file BEFORE the Guard, so a
	// removed or unmounted folder counts as the real number of vanished files.
	// Required (fail closed): without it a removed folder would count as one
	// deletion and bypass the mass-disappearance Guard.
	KnownUnder func(ctx context.Context, libraryID int64, subPrefix string) ([]string, error)
	// KnownAmong returns those of subPaths that are indexed, present files of
	// the library. The Manager asks about every settled Deleted change that did
	// not expand to files, and marks the rest Change.Unindexed so the Guard
	// counts only vanished indexed files. Optional: nil counts every deletion
	// (fail closed).
	KnownAmong func(ctx context.Context, libraryID int64, subPaths []string) ([]string, error)
	// NewInotify builds an inotify backend; never called for forced POLL.
	NewInotify func(lib domain.Library) FallbackBackend
	// NewPoll builds a poll backend with a validated interval.
	NewPoll func(lib domain.Library, interval time.Duration) (Backend, error)
	// NewDebouncer builds the library's debouncer (Stat bound to its roots).
	NewDebouncer func(lib domain.Library) *Debouncer

	Guard      GuardAPI    // optional: defaults to a Guard wired to the sink
	Suppressor EventFilter // optional
	Gate       Gate        // optional
	Locker     Locker      // optional
	Apply      ApplyFunc   // required
	Sink       LibraryHealthSink
	Clock      func() time.Time
	OnError    func(libraryID int64, err error)
}

// Manager runs one LibraryWatch per library with watch=true (FR-W-*). Each
// watch has its own backend, debouncer and goroutines; a failure in one never
// affects another. Watching only reads, so it is allowed under
// READ_ONLY_STORAGE.
type Manager struct {
	cfg   ManagerConfig
	guard GuardAPI

	opMu    sync.Mutex // serialises Sync/Remove/Stop
	stopped bool

	mu      sync.Mutex
	watches map[int64]*libWatch
	state   map[int64]LibraryHealth // last known non-guard state (incl. disabled)

	pubMu sync.Mutex
	last  map[int64]LibraryHealth
}

// NewManager validates cfg and builds a Manager.
func NewManager(cfg ManagerConfig) (*Manager, error) {
	switch {
	case cfg.Roots == nil, cfg.KnownFiles == nil, cfg.NewInotify == nil,
		cfg.NewPoll == nil, cfg.NewDebouncer == nil, cfg.Apply == nil, cfg.KnownUnder == nil:
		return nil, errors.New("watcher: manager: Roots, KnownFiles, KnownUnder, NewInotify, NewPoll, NewDebouncer and Apply are required")
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.OnError == nil {
		cfg.OnError = func(id int64, err error) { slog.Warn("watcher: manager", "library", id, "error", err) }
	}
	m := &Manager{
		cfg:     cfg,
		watches: map[int64]*libWatch{},
		state:   map[int64]LibraryHealth{},
		last:    map[int64]LibraryHealth{},
	}
	m.guard = cfg.Guard
	if m.guard == nil {
		m.guard = NewGuard(func(id int64, _ Health) { m.publish(id) })
	}
	return m, nil
}

// OnGuardHealth must be the HealthSink of an injected Guard so latch
// transitions reach the Manager's sink.
func (m *Manager) OnGuardHealth(id int64, _ Health) { m.publish(id) }

// Start boots a watch for every library with Watch=true. A library that fails
// to start is reported through OnError and does not stop the others.
func (m *Manager) Start(ctx context.Context) error {
	if m.cfg.Libraries == nil {
		return errors.New("watcher: manager: no library lister")
	}
	libs, err := m.cfg.Libraries(ctx)
	if err != nil {
		return fmt.Errorf("watcher: list libraries: %w", err)
	}
	for _, lib := range libs {
		if !lib.Watch {
			continue
		}
		if err := m.Sync(lib); err != nil {
			m.cfg.OnError(lib.ID, err)
		}
	}
	return nil
}

// Sync makes the running state match lib: starts a watch when lib.Watch,
// restarts it when its mode, interval or paths changed, stops it when
// watch=false. Call on library create and update.
func (m *Manager) Sync(lib domain.Library) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if m.stopped {
		return errors.New("watcher: manager stopped")
	}
	if !lib.Watch {
		m.stopWatch(lib.ID)
		m.setState(lib.ID, LibraryHealth{Mode: string(lib.WatchMode), Mechanism: MechanismOff, Reachable: true})
		m.publish(lib.ID)
		return nil
	}
	roots, rerr := m.cfg.Roots(lib)
	sig := signature(lib, roots)
	m.mu.Lock()
	cur := m.watches[lib.ID]
	m.mu.Unlock()
	if cur != nil && cur.sig == sig && rerr == nil {
		return nil
	}
	m.stopWatch(lib.ID)
	if rerr != nil {
		m.setState(lib.ID, LibraryHealth{Enabled: true, Mode: string(lib.WatchMode), Mechanism: MechanismOff,
			FallbackReason: ReasonWatcherError, Reachable: true})
		m.publish(lib.ID)
		return fmt.Errorf("watcher: library %d roots: %w", lib.ID, rerr)
	}
	return m.startWatch(lib, roots, sig)
}

// Remove stops the library's watch (library deleted).
func (m *Manager) Remove(libraryID int64) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.stopWatch(libraryID)
	m.mu.Lock()
	delete(m.state, libraryID)
	m.mu.Unlock()
	m.pubMu.Lock()
	delete(m.last, libraryID)
	m.pubMu.Unlock()
}

// Stop stops every watch and waits for all goroutines. The Manager cannot be
// reused.
func (m *Manager) Stop() {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.stopped = true
	m.mu.Lock()
	ids := make([]int64, 0, len(m.watches))
	for id := range m.watches {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.stopWatch(id)
	}
}

// FullScanSucceeded clears the Guard latch after a clean full scan (T049).
func (m *Manager) FullScanSucceeded(libraryID int64) error {
	err := m.guard.FullScanSucceeded(libraryID)
	m.publish(libraryID)
	return err
}

// Health reports a library's combined watcher health. Unknown libraries are
// disabled and reachable.
func (m *Manager) Health(libraryID int64) LibraryHealth {
	m.mu.Lock()
	h, ok := m.state[libraryID]
	m.mu.Unlock()
	if !ok {
		return LibraryHealth{Mechanism: MechanismOff, Reachable: true}
	}
	if h.Enabled {
		if gh := m.guard.Health(libraryID); !gh.Reachable {
			h.Reachable = false
			h.FallbackReason = gh.FallbackReason
		}
	}
	return h
}

func (m *Manager) setState(id int64, h LibraryHealth) {
	m.mu.Lock()
	m.state[id] = h
	m.mu.Unlock()
}

// publish sends the library's health to the sink if it changed.
func (m *Manager) publish(id int64) {
	if m.cfg.Sink == nil {
		return
	}
	m.pubMu.Lock()
	defer m.pubMu.Unlock()
	m.mu.Lock()
	_, known := m.state[id]
	m.mu.Unlock()
	if !known {
		return
	}
	h := m.Health(id)
	if prev, ok := m.last[id]; ok && prev == h {
		return
	}
	m.last[id] = h
	m.cfg.Sink(id, h)
}

func signature(lib domain.Library, roots []string) string {
	return fmt.Sprintf("%s|%d|%t|%s", lib.WatchMode, pollInterval(lib)/time.Second, lib.ScanArchives, strings.Join(roots, "\x00"))
}

func pollInterval(lib domain.Library) time.Duration {
	s := lib.PollIntervalSeconds
	if s <= 0 {
		s = domain.DefaultPollIntervalSeconds
	}
	d := max(time.Duration(s)*time.Second, MinPollInterval)
	return d
}

// libWatch is the running watch of one library.
type libWatch struct {
	m     *Manager
	lib   domain.Library
	sig   string
	roots []string

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	deb    *Debouncer
	in     chan Change

	backend Backend // guarded by m.mu
}

func (m *Manager) startWatch(lib domain.Library, roots []string, sig string) error {
	ctx, cancel := context.WithCancel(context.Background())
	w := &libWatch{m: m, lib: lib, sig: sig, roots: roots, ctx: ctx, cancel: cancel,
		deb: m.cfg.NewDebouncer(lib), in: make(chan Change)}
	h := LibraryHealth{Enabled: true, Mode: string(lib.WatchMode), Reachable: true}

	var ch <-chan Change
	var ib FallbackBackend
	if lib.WatchMode != domain.WatchModePoll {
		ib = m.cfg.NewInotify(lib)
		c, err := ib.Start(roots)
		if err == nil {
			ch, h.Mechanism = c, MechanismInotify
			w.backend = ib
		} else {
			_ = ib.Close()
			ib = nil
			h.FallbackReason = ReasonWatcherError
			var fe *FallbackError
			if errors.As(err, &fe) {
				h.FallbackReason = fe.Reason
			}
		}
	}
	if ch == nil {
		pb, c, err := w.startPoll()
		if err != nil {
			cancel()
			m.setState(lib.ID, LibraryHealth{Enabled: true, Mode: h.Mode, Mechanism: MechanismOff,
				FallbackReason: ReasonWatcherError, Reachable: true})
			m.publish(lib.ID)
			return fmt.Errorf("watcher: library %d poll: %w", lib.ID, err)
		}
		ch, h.Mechanism, w.backend = c, MechanismPoll, pb
	}

	m.mu.Lock()
	m.watches[lib.ID] = w
	m.state[lib.ID] = h
	m.mu.Unlock()
	if m.cfg.Gate != nil {
		m.cfg.Gate.Register(lib.ID, w.deb)
	}
	out := make(chan []Change)
	w.wg.Add(3)
	go func() { defer w.wg.Done(); w.deb.Run(ctx, w.in, out) }()
	go func() { defer w.wg.Done(); w.flush(out) }()
	go func() { defer w.wg.Done(); w.pump(ch, ib) }()
	if m.cfg.LoadKnown != nil {
		w.wg.Go(func() {
			if err := m.cfg.LoadKnown(ctx, lib.ID, w.deb.RememberFile); err != nil && ctx.Err() == nil {
				m.cfg.OnError(lib.ID, err)
			}
		})
	}
	m.publish(lib.ID)
	return nil
}

func (w *libWatch) startPoll() (Backend, <-chan Change, error) {
	pb, err := w.m.cfg.NewPoll(w.lib, pollInterval(w.lib))
	if err != nil {
		return nil, nil, err
	}
	c, err := pb.Start(w.roots)
	if err != nil {
		_ = pb.Close()
		return nil, nil, err
	}
	return pb, c, nil
}

// stopWatch stops and forgets one watch, waiting for its goroutines. opMu held.
func (m *Manager) stopWatch(id int64) {
	m.mu.Lock()
	w := m.watches[id]
	delete(m.watches, id)
	m.mu.Unlock()
	if w == nil {
		return
	}
	w.cancel()
	m.mu.Lock()
	b := w.backend
	m.mu.Unlock()
	if b != nil {
		_ = b.Close()
	}
	w.wg.Wait()
	if m.cfg.Gate != nil {
		m.cfg.Gate.Unregister(id)
	}
}

// pump forwards backend changes through Suppressor and Gate into the
// debouncer and handles the inotify to poll fallback. It always drains the
// backend channel until it closes.
func (w *libWatch) pump(ch <-chan Change, ib FallbackBackend) {
	m := w.m
	defer close(w.in)
	for {
		for c := range ch {
			if w.ctx.Err() != nil {
				continue // drain so the backend can shut down
			}
			if m.cfg.Suppressor != nil && !m.cfg.Suppressor.Allow(w.lib.ID, c) {
				continue
			}
			if m.cfg.Gate != nil && !m.cfg.Gate.Admit(w.lib.ID) {
				continue
			}
			select {
			case w.in <- c:
			case <-w.ctx.Done():
			}
		}
		if w.ctx.Err() != nil {
			return
		}
		if ib == nil { // poll stopped on its own
			w.degrade(ReasonWatcherError)
			return
		}
		reason := ReasonWatcherError
		select {
		case fe := <-ib.Fallback():
			if fe != nil {
				reason = fe.Reason
			}
		default:
		}
		_ = ib.Close()
		ib = nil
		pb, c, err := w.startPoll()
		if err != nil {
			m.cfg.OnError(w.lib.ID, fmt.Errorf("poll fallback: %w", err))
			w.degrade(ReasonWatcherError)
			return
		}
		m.mu.Lock()
		w.backend = pb
		m.state[w.lib.ID] = LibraryHealth{Enabled: true, Mode: string(w.lib.WatchMode),
			Mechanism: MechanismPoll, FallbackReason: reason, Reachable: true}
		m.mu.Unlock()
		if w.ctx.Err() != nil { // Stop raced the swap and may have missed pb
			_ = pb.Close()
			return
		}
		m.publish(w.lib.ID)
		ch = c
	}
}

func (w *libWatch) degrade(reason string) {
	w.m.setState(w.lib.ID, LibraryHealth{Enabled: true, Mode: string(w.lib.WatchMode),
		Mechanism: MechanismOff, FallbackReason: reason, Reachable: true})
	w.m.publish(w.lib.ID)
}

// flush applies each settled batch.
func (w *libWatch) flush(out <-chan []Change) {
	for {
		select {
		case <-w.ctx.Done():
			return
		case batch := <-out:
			w.apply(batch)
		}
	}
}

func (w *libWatch) apply(batch []Change) {
	m, id := w.m, w.lib.ID
	if m.cfg.Locker != nil {
		release, ok, err := m.cfg.Locker.TryLock(w.ctx, id)
		if err != nil {
			if w.ctx.Err() == nil {
				m.cfg.OnError(id, err)
			}
			return
		}
		if !ok {
			return // a scan owns the library; it sees the final state
		}
		defer release()
	}
	batch, err := w.expandDeletes(batch)
	if err != nil {
		if w.ctx.Err() == nil {
			m.cfg.OnError(id, fmt.Errorf("expand directory deletions: %w", err))
		}
		return
	}
	known, err := m.cfg.KnownFiles(w.ctx, id)
	if err != nil {
		if w.ctx.Err() == nil {
			m.cfg.OnError(id, err)
		}
		return
	}
	end := m.cfg.Clock()
	dec, err := m.guard.Evaluate(Window{LibraryID: id, Roots: w.roots, KnownFiles: known,
		Changes: batch, Start: end, End: end})
	if err != nil {
		m.cfg.OnError(id, err)
		return
	}
	if !dec.Apply {
		return
	}
	if err := m.cfg.Apply(w.ctx, id, batch); err != nil && w.ctx.Err() == nil {
		m.cfg.OnError(id, err)
	}
}

// expandDeletes replaces a Deleted change for a directory (one that has
// indexed files under it) with one Deleted per distinct such path. A path that
// repeats in KnownUnder (a zip holding several present entries, A7) stays one
// change whose Weight is its multiplicity (A43), so the Guard counts the
// entries that vanish with the zip. Any other Deleted passes through, marked
// Unindexed unless KnownAmong says the index holds it (A142), and weighted by
// its KnownAmong multiplicity.
func (w *libWatch) expandDeletes(batch []Change) ([]Change, error) {
	out := make([]Change, 0, len(batch))
	seen := map[string]bool{}
	var passed []int // out indexes of deletions that did not expand
	for _, c := range batch {
		if c.Kind == ChangeDeleted {
			files, err := w.m.cfg.KnownUnder(w.ctx, w.lib.ID, c.Path)
			if err != nil {
				return nil, err
			}
			if len(files) > 0 {
				var order []string
				count := map[string]int{}
				for _, f := range files {
					if count[f] == 0 {
						order = append(order, f)
					}
					count[f]++
				}
				for _, f := range order {
					if seen[f] {
						continue
					}
					seen[f] = true
					out = append(out, Change{Kind: ChangeDeleted, Path: f, Weight: weightFor(count[f])})
				}
				continue
			}
			if seen[c.Path] {
				continue
			}
			seen[c.Path] = true
			passed = append(passed, len(out))
		}
		out = append(out, c)
	}
	if w.m.cfg.KnownAmong == nil || len(passed) == 0 {
		return out, nil
	}
	paths := make([]string, len(passed))
	for i, at := range passed {
		paths[i] = out[at].Path
	}
	known, err := w.m.cfg.KnownAmong(w.ctx, w.lib.ID, paths)
	if err != nil {
		return nil, err
	}
	indexed := make(map[string]int, len(known))
	for _, p := range known {
		indexed[p]++
	}
	for _, at := range passed {
		n := indexed[out[at].Path]
		out[at].Unindexed = n == 0
		out[at].Weight = weightFor(n)
	}
	return out, nil
}

// weightFor maps a multiplicity to Change.Weight (0 stands for 1).
func weightFor(n int) int {
	if n > 1 {
		return n
	}
	return 0
}

// NewInotifyFactory returns a ManagerConfig.NewInotify using real inotify.
func NewInotifyFactory(res *pathx.Resolver) func(domain.Library) FallbackBackend {
	return func(domain.Library) FallbackBackend { return NewInotifyBackend(res) }
}

// NewPollFactory returns a ManagerConfig.NewPoll over the index snapshot
// opener. open must be non-nil (wrap a store method with an explicit nil check).
func NewPollFactory(res *pathx.Resolver, open PollSnapshotOpener, onErr func(error)) func(domain.Library, time.Duration) (Backend, error) {
	return func(lib domain.Library, interval time.Duration) (Backend, error) {
		return NewPollBackend(PollConfig{LibraryID: lib.ID, Resolver: res, Snapshots: open,
			Interval: interval, OnError: onErr, ScanArchives: lib.ScanArchives})
	}
}
