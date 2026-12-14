package push

import (
	"context"
	"sync"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// MaxAuthzTTL is the upper bound on how stale a delivery decision may be
// (contracts/ws-push.md: library/admin changes take effect within 5 s).
const MaxAuthzTTL = 5 * time.Second

type authzEntry struct {
	user    *domain.User
	expires time.Time
}

// authzCache caches the directory's view of a user (admin flag, assigned
// libraries) for a short TTL, so a hot emit path does not hit the database
// once per recipient per event. Invalidate forces the next check to re-read.
type authzCache struct {
	users UserDirectory
	clock Clock
	ttl   time.Duration

	mu      sync.Mutex
	entries map[int64]authzEntry
}

func newAuthzCache(users UserDirectory, clock Clock, ttl time.Duration) *authzCache {
	if ttl <= 0 || ttl > MaxAuthzTTL {
		ttl = MaxAuthzTTL
	}
	return &authzCache{users: users, clock: clock, ttl: ttl, entries: map[int64]authzEntry{}}
}

// get returns the user's current state, re-reading the directory when the
// cached entry is older than the TTL. A directory error (including "user
// deleted") is returned and nothing is cached.
func (a *authzCache) get(ctx context.Context, id int64) (*domain.User, error) {
	now := a.clock.Now()
	a.mu.Lock()
	if e, ok := a.entries[id]; ok && now.Before(e.expires) {
		a.mu.Unlock()
		return e.user, nil
	}
	a.mu.Unlock()

	u, err := a.users.ByID(ctx, id)
	if err != nil {
		a.Invalidate(id)
		return nil, err
	}
	a.mu.Lock()
	a.entries[id] = authzEntry{user: u, expires: now.Add(a.ttl)}
	a.mu.Unlock()
	return u, nil
}

// Invalidate drops the cached state for userID.
func (a *authzCache) Invalidate(id int64) {
	a.mu.Lock()
	delete(a.entries, id)
	a.mu.Unlock()
}
