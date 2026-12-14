package watcher

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// LibraryLock serialises scans and watcher application per library (plan.md,
// watcher section). It combines a per-process map (cheap, used on the hot
// event path) with a session-scoped Postgres advisory lock
// pg_try_advisory_lock(hashtext('library:'||id)) so that a second process
// cannot scan or apply the same library concurrently.
//
// Advisory locks belong to a database session, so each held lock owns one
// dedicated pooled connection for its whole lifetime; release unlocks on
// that same connection before handing it back. If the unlock cannot be
// confirmed the connection is closed (which drops the session lock) instead
// of being returned to the pool.
type LibraryLock struct {
	pool *pgxpool.Pool

	mu   sync.Mutex
	held map[int64]struct{}
	obs  []LockObserver
}

// LockObserver is told when this process takes or drops a library lock. The
// Manager (T048) implements it to discard in-flight events and clear the
// debouncer's pending set while a scan owns the library.
type LockObserver interface {
	// LibraryLocked runs after the lock is acquired, before TryLock returns.
	LibraryLocked(libraryID int64)
	// LibraryUnlocked runs after the lock is released.
	LibraryUnlocked(libraryID int64)
}

// NewLibraryLock builds a lock manager over pool.
func NewLibraryLock(pool *pgxpool.Pool) *LibraryLock {
	return &LibraryLock{pool: pool, held: map[int64]struct{}{}}
}

// Observe registers an observer. Safe to call before use; not removable.
func (l *LibraryLock) Observe(o LockObserver) {
	l.mu.Lock()
	l.obs = append(l.obs, o)
	l.mu.Unlock()
}

const (
	lockSQL   = `SELECT pg_try_advisory_lock(hashtext('library:' || $1::bigint::text))`
	unlockSQL = `SELECT pg_advisory_unlock(hashtext('library:' || $1::bigint::text))`
)

// TryLock tries to take the library lock without waiting. ok is false (and
// release nil) when this or another process holds it. On ok, release must be
// called exactly once or more (it is idempotent) and is safe from any
// goroutine; defer it so a panic still unlocks.
func (l *LibraryLock) TryLock(ctx context.Context, libraryID int64) (release func(), ok bool, err error) {
	return l.tryLock(ctx, libraryID, false)
}

// TryLockQuiet is TryLock for holders that apply a FIXED change set (the
// LIBRARY_SYNC worker). It takes the same advisory lock, so scans and other
// syncs still exclude it, but it neither marks the library as locked for the
// EventGate nor notifies observers: the gate would otherwise drop events (and
// wipe the debouncer's unsettled files) that arrive while the job runs, and
// unlike a full scan the job does not see them, so they would be lost until
// the next scan.
func (l *LibraryLock) TryLockQuiet(ctx context.Context, libraryID int64) (release func(), ok bool, err error) {
	return l.tryLock(ctx, libraryID, true)
}

func (l *LibraryLock) tryLock(ctx context.Context, libraryID int64, quiet bool) (release func(), ok bool, err error) {
	if l == nil || l.pool == nil {
		return nil, false, errors.New("watcher: LibraryLock has no pool")
	}
	forget := func() {}
	if !quiet {
		l.mu.Lock()
		if _, busy := l.held[libraryID]; busy {
			l.mu.Unlock()
			return nil, false, nil
		}
		l.held[libraryID] = struct{}{} // reserve before the DB round trip
		l.mu.Unlock()

		forget = func() {
			l.mu.Lock()
			delete(l.held, libraryID)
			l.mu.Unlock()
		}
	}

	conn, err := l.pool.Acquire(ctx)
	if err != nil {
		forget()
		return nil, false, fmt.Errorf("library lock %d: acquire conn: %w", libraryID, err)
	}
	var got bool
	if err := conn.QueryRow(ctx, lockSQL, libraryID).Scan(&got); err != nil {
		// The statement may have run server-side; closing the session drops
		// any lock it took.
		_ = conn.Conn().Close(context.Background())
		conn.Release()
		forget()
		return nil, false, fmt.Errorf("library lock %d: try lock: %w", libraryID, err)
	}
	if !got {
		conn.Release()
		forget()
		return nil, false, nil
	}

	if !quiet {
		l.notify(func(o LockObserver) { o.LibraryLocked(libraryID) })
	}

	var once sync.Once
	release = func() {
		once.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var unlocked bool
			if err := conn.QueryRow(ctx, unlockSQL, libraryID).Scan(&unlocked); err != nil || !unlocked {
				// Cannot prove the lock is gone: kill the session so the
				// server drops it, and never pool this connection again.
				_ = conn.Conn().Close(context.Background())
			}
			conn.Release()
			forget()
			if !quiet {
				l.notify(func(o LockObserver) { o.LibraryUnlocked(libraryID) })
			}
		})
	}
	return release, true, nil
}

func (l *LibraryLock) notify(f func(LockObserver)) {
	l.mu.Lock()
	obs := append([]LockObserver(nil), l.obs...)
	l.mu.Unlock()
	for _, o := range obs {
		f(o)
	}
}

// IsLocked reports whether THIS process holds the library lock. It is a
// memory-only check, cheap enough for every filesystem event.
func (l *LibraryLock) IsLocked(libraryID int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.held[libraryID]
	return ok
}

// IsLockedAnywhere also detects holders in other processes by probing the
// advisory lock (try, then immediately unlock).
func (l *LibraryLock) IsLockedAnywhere(ctx context.Context, libraryID int64) (bool, error) {
	if l.IsLocked(libraryID) {
		return true, nil
	}
	conn, err := l.pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()
	var got bool
	if err := conn.QueryRow(ctx, lockSQL, libraryID).Scan(&got); err != nil {
		_ = conn.Conn().Close(context.Background())
		return false, err
	}
	if !got {
		return true, nil
	}
	var unlocked bool
	if err := conn.QueryRow(ctx, unlockSQL, libraryID).Scan(&unlocked); err != nil || !unlocked {
		_ = conn.Conn().Close(context.Background())
	}
	return false, nil
}

// PendingResetter drops everything a debouncer is holding for a library.
type PendingResetter interface{ ResetPending() }

// ResetPending clears the debouncer's pending files and deletions (the
// recorded sizes of settled files are kept: they describe the index, not
// in-flight events).
func (d *Debouncer) ResetPending() {
	d.mu.Lock()
	d.files = map[string]*pendingFile{}
	d.deletes = map[string]*pendingDelete{}
	d.mu.Unlock()
}

// EventGate discards events for a library while LibraryLock is held (a scan
// will see the final state anyway) and clears the library's pending set the
// moment the lock is taken. It is a LockObserver; the Manager registers each
// library's debouncer and routes every raw change through Admit.
type EventGate struct {
	lock *LibraryLock

	mu      sync.Mutex
	pending map[int64]PendingResetter
	dropped map[int64]int
}

// NewEventGate builds a gate over lock and registers it as an observer.
func NewEventGate(lock *LibraryLock) *EventGate {
	g := &EventGate{lock: lock, pending: map[int64]PendingResetter{}, dropped: map[int64]int{}}
	lock.Observe(g)
	return g
}

// Register sets the pending set cleared when libraryID gets locked.
func (g *EventGate) Register(libraryID int64, p PendingResetter) {
	g.mu.Lock()
	g.pending[libraryID] = p
	g.mu.Unlock()
}

// Unregister forgets libraryID.
func (g *EventGate) Unregister(libraryID int64) {
	g.mu.Lock()
	delete(g.pending, libraryID)
	delete(g.dropped, libraryID)
	g.mu.Unlock()
}

// Admit reports whether a change for libraryID should be fed to the
// debouncer. It is false (and the change counted as dropped) while the
// library lock is held by this process.
func (g *EventGate) Admit(libraryID int64) bool {
	if !g.lock.IsLocked(libraryID) {
		return true
	}
	g.mu.Lock()
	g.dropped[libraryID]++
	g.mu.Unlock()
	return false
}

// Dropped returns the number of changes discarded for libraryID.
func (g *EventGate) Dropped(libraryID int64) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.dropped[libraryID]
}

// LibraryLocked implements LockObserver: clear the pending set.
func (g *EventGate) LibraryLocked(libraryID int64) {
	g.mu.Lock()
	p := g.pending[libraryID]
	g.mu.Unlock()
	if p != nil {
		p.ResetPending()
	}
}

// LibraryUnlocked implements LockObserver. Events dropped during the lock are
// not replayed; a clean slate matches what the scan indexed. Clearing again
// removes anything that slipped in between the scan's last read and unlock.
func (g *EventGate) LibraryUnlocked(libraryID int64) {
	g.LibraryLocked(libraryID)
}
