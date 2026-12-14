package archive

import (
	"context"
	"sync"
)

const maxSessionZips = 4

type sessionKey struct{}

// session is a scan-scoped cache of open, indexed zips (R-3), least recently
// used first. Entries are reference counted, so evicting one never closes a
// zip a reader still uses.
type session struct {
	o      *Opener
	mu     sync.Mutex
	zips   map[string]*openZip
	order  []string // LRU first
	closed bool
}

// WithSession returns a context carrying a scan-scoped cache of at most 4
// open zips (R-3) and a release func that closes them all (idempotent).
// Downloads must not use a session.
func (o *Opener) WithSession(ctx context.Context) (context.Context, func()) {
	s := &session{o: o, zips: map[string]*openZip{}}
	return context.WithValue(ctx, sessionKey{}, s), s.close
}

func (s *session) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for k, z := range s.zips {
		z.release()
		delete(s.zips, k)
	}
	s.order = nil
}

// acquire returns the zip for zipSub, from the context's session when there is
// one. The caller owns one reference and must release it.
func (o *Opener) acquire(ctx context.Context, zipSub string) (*openZip, error) {
	s, _ := ctx.Value(sessionKey{}).(*session)
	if s == nil || s.o != o {
		return o.openZip(ctx, zipSub)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return o.openZip(ctx, zipSub)
	}
	if z, ok := s.zips[zipSub]; ok {
		z.retain()
		s.touch(zipSub)
		return z, nil
	}
	z, err := o.openZip(ctx, zipSub)
	if err != nil {
		return nil, err
	}
	for len(s.order) >= maxSessionZips {
		victim := s.order[0]
		s.order = s.order[1:]
		s.zips[victim].release()
		delete(s.zips, victim)
	}
	z.retain() // the session's own reference
	s.zips[zipSub] = z
	s.order = append(s.order, zipSub)
	return z, nil
}

func (s *session) touch(key string) {
	for i, k := range s.order {
		if k == key {
			s.order = append(append(s.order[:i:i], s.order[i+1:]...), key)
			return
		}
	}
}
