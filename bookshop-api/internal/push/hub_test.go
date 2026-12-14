package push_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/push"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// Direct unit tests of Hub/Conn (no websocket): see A71.

type fakeSock struct {
	mu      sync.Mutex
	frames  []push.Envelope
	pings   int
	code    int
	closed  chan struct{}
	block   chan struct{} // when non-nil, WriteText blocks until closed
	written chan struct{}
}

func newFakeSock() *fakeSock {
	return &fakeSock{closed: make(chan struct{}), written: make(chan struct{}, 4096)}
}

func (s *fakeSock) WriteText(ctx context.Context, data []byte) error {
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	var env push.Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return err
	}
	s.mu.Lock()
	s.frames = append(s.frames, env)
	s.mu.Unlock()
	s.written <- struct{}{}
	return nil
}

func (s *fakeSock) Ping(context.Context) error {
	s.mu.Lock()
	s.pings++
	s.mu.Unlock()
	return nil
}

func (s *fakeSock) Close(code int, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.closed:
	default:
		s.code = code
		close(s.closed)
	}
	return nil
}

func (s *fakeSock) topics() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, f := range s.frames {
		out = append(out, f.Topic)
	}
	return out
}

func (s *fakeSock) closeCode() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.code
}

func (s *fakeSock) pingCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pings
}

func waitClosed(t *testing.T, s *fakeSock) {
	t.Helper()
	select {
	case <-s.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("socket was not closed")
	}
}

func waitFrames(t *testing.T, s *fakeSock, n int) {
	t.Helper()
	for i := range n {
		select {
		case <-s.written:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for frame %d/%d (got %v)", i+1, n, s.topics())
		}
	}
}

func expectNoFrame(t *testing.T, s *fakeSock) {
	t.Helper()
	select {
	case <-s.written:
		t.Fatalf("unexpected frame: %v", s.topics())
	case <-time.After(100 * time.Millisecond):
	}
}

// manualClock is a controllable Clock.
type manualClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *manualClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *manualClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type manualTicker struct{ ch chan time.Time }

func (t *manualTicker) C() <-chan time.Time { return t.ch }
func (t *manualTicker) Stop()               {}

// countingUsers wraps fakeUsers and counts ByID calls.
type countingUsers struct {
	*fakeUsers
	calls atomic.Int64
	mu    sync.Mutex
}

func (c *countingUsers) ByID(ctx context.Context, id int64) (*domain.User, error) {
	c.calls.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fakeUsers.ByID(ctx, id)
}

func (c *countingUsers) set(u *domain.User) {
	c.mu.Lock()
	c.users[u.ID] = u
	c.mu.Unlock()
}

type hubEnv struct {
	hub    *push.Hub
	users  *countingUsers
	clock  *manualClock
	ticker *manualTicker
}

func newHubEnv(t *testing.T, mod func(*push.Options)) *hubEnv {
	t.Helper()
	e := &hubEnv{
		users:  &countingUsers{fakeUsers: newUsers()},
		clock:  &manualClock{now: time.Unix(1_700_000_000, 0)},
		ticker: &manualTicker{ch: make(chan time.Time)},
	}
	opts := push.Options{
		Users: e.users,
		Clock: e.clock,
		NewTicker: func(d time.Duration) push.Ticker {
			if d != push.DefaultPingInterval {
				t.Errorf("ping interval = %v, want %v", d, push.DefaultPingInterval)
			}
			return e.ticker
		},
	}
	if mod != nil {
		mod(&opts)
	}
	e.hub = push.NewHub(opts)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = e.hub.Shutdown(ctx)
	})
	return e
}

func (e *hubEnv) attach(t *testing.T, uid int64) (*push.Conn, *fakeSock) {
	t.Helper()
	s := newFakeSock()
	c, err := e.hub.Attach(context.Background(), s, uid)
	if err != nil {
		t.Fatalf("Attach(%d): %v", uid, err)
	}
	return c, s
}

func TestHubRegistryByUser(t *testing.T) {
	e := newHubEnv(t, nil)
	c1, _ := e.attach(t, idAlice)
	_, _ = e.attach(t, idAlice)
	_, _ = e.attach(t, idBob)
	if got := e.hub.ConnCount(idAlice); got != 2 {
		t.Fatalf("alice conns = %d, want 2", got)
	}
	if got := e.hub.ConnCount(idBob); got != 1 {
		t.Fatalf("bob conns = %d, want 1", got)
	}
	if c1.UserID() != idAlice {
		t.Fatalf("UserID = %d", c1.UserID())
	}
	c1.Close(push.CloseUnauthorized, "bye")
	<-c1.Done()
	if got := e.hub.ConnCount(idAlice); got != 1 {
		t.Fatalf("alice conns after close = %d, want 1", got)
	}
}

func TestHubLibraryScopedDelivery(t *testing.T) {
	e := newHubEnv(t, nil)
	_, alice := e.attach(t, idAlice)
	_, bob := e.attach(t, idBob)
	_, admin := e.attach(t, idAdmin)

	if err := e.hub.EmitLibrary(push.TopicBookAdd, 1, map[string]any{"libraryId": 1}); err != nil {
		t.Fatal(err)
	}
	waitFrames(t, alice, 1)
	waitFrames(t, admin, 1)
	expectNoFrame(t, bob)

	if err := e.hub.EmitLibrary(push.TopicBookUpdate, 2, map[string]any{"libraryId": 2}); err != nil {
		t.Fatal(err)
	}
	waitFrames(t, bob, 1)
	waitFrames(t, admin, 1)
	expectNoFrame(t, alice)

	if got := alice.topics(); len(got) != 1 || got[0] != push.TopicBookAdd {
		t.Fatalf("alice frames = %v", got)
	}
}

func TestHubPerRecipientBuilderAndSubscribable(t *testing.T) {
	e := newHubEnv(t, nil)
	_, alice := e.attach(t, idAlice)
	_, admin := e.attach(t, idAdmin)
	// A builder can shape the payload per recipient and skip recipients.
	err := e.hub.Emit(push.TopicBookUpdate, func(u *domain.User) (any, bool) {
		if u.Admin {
			return map[string]string{"for": "admin"}, true
		}
		return map[string]string{"for": u.Username}, true
	})
	if err != nil {
		t.Fatal(err)
	}
	waitFrames(t, alice, 1)
	waitFrames(t, admin, 1)
	if got := string(alice.frames[0].Payload); got != `{"for":"alice"}` {
		t.Fatalf("alice payload = %s", got)
	}
	if got := string(admin.frames[0].Payload); got != `{"for":"admin"}` {
		t.Fatalf("admin payload = %s", got)
	}

	// /queue/log is subscribable: only subscribed connections receive it.
	adminConn, adminSock := e.attach(t, idAdmin)
	adminConn.Subscribe(push.TopicLog)
	if err := e.hub.Emit(push.TopicLog, func(*domain.User) (any, bool) { return push.LogPayload{}, true }); err != nil {
		t.Fatal(err)
	}
	waitFrames(t, adminSock, 1)
	expectNoFrame(t, admin)
	expectNoFrame(t, alice)
}

func TestHubReservedTopic(t *testing.T) {
	e := newHubEnv(t, nil)
	_, s := e.attach(t, idAdmin)
	for _, topic := range push.ReservedTopics {
		if err := e.hub.EmitLibrary(topic, 1, nil); !errors.Is(err, push.ErrReservedTopic) {
			t.Errorf("EmitLibrary(%s) = %v, want ErrReservedTopic", topic, err)
		}
		if err := e.hub.Emit(topic, func(*domain.User) (any, bool) { return nil, true }); !errors.Is(err, push.ErrReservedTopic) {
			t.Errorf("Emit(%s) = %v, want ErrReservedTopic", topic, err)
		}
	}
	expectNoFrame(t, s)
}

func TestHubSlowConsumerOverflow(t *testing.T) {
	e := newHubEnv(t, nil)
	c, s := e.attach(t, idAlice)
	s.block = make(chan struct{}) // the writer stalls on its first frame
	defer close(s.block)

	// 1 frame is taken by the stalled writer, 256 fill the buffer; the next
	// one overflows.
	sent := 0
	for i := 0; i < 300 && c.CloseCode() == 0; i++ {
		_ = e.hub.EmitLibrary(push.TopicBookAdd, 1, map[string]int{"n": i})
		sent++
		if i == 0 {
			time.Sleep(50 * time.Millisecond) // let the writer pick frame 0 up
		}
	}
	waitClosed(t, s)
	if got := s.closeCode(); got != push.CloseSlowConsumer {
		t.Fatalf("close code = %d, want %d", got, push.CloseSlowConsumer)
	}
	if sent != 1+push.DefaultQueueSize+1 {
		t.Fatalf("overflowed after %d emits, want %d", sent, 1+push.DefaultQueueSize+1)
	}
	<-c.Done()
	if e.hub.ConnCount(idAlice) != 0 {
		t.Fatal("overflowed conn still registered")
	}
	if c.Send([]byte(`{}`)) {
		t.Fatal("Send on closed conn reported success")
	}
}

func TestHubPingEvery30s(t *testing.T) {
	e := newHubEnv(t, nil)
	_, s := e.attach(t, idAlice)
	for i := 1; i <= 3; i++ {
		e.ticker.ch <- e.clock.Now()
		deadline := time.Now().Add(2 * time.Second)
		for s.pingCount() < i && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if s.pingCount() != i {
			t.Fatalf("pings = %d after tick %d", s.pingCount(), i)
		}
	}
}

func TestHubShutdownCloses1001(t *testing.T) {
	e := newHubEnv(t, nil)
	_, a := e.attach(t, idAlice)
	_, b := e.attach(t, idBob)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := e.hub.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	for _, s := range []*fakeSock{a, b} {
		waitClosed(t, s)
		if got := s.closeCode(); got != 1001 {
			t.Fatalf("close code = %d, want 1001", got)
		}
	}
	if _, err := e.hub.Attach(context.Background(), newFakeSock(), idAlice); !errors.Is(err, push.ErrHubClosed) {
		t.Fatalf("Attach after Shutdown = %v, want ErrHubClosed", err)
	}
}

func TestHubAuthzCacheTTLAndInvalidate(t *testing.T) {
	// A TTL above the cap is clamped to 5 s.
	e := newHubEnv(t, func(o *push.Options) { o.AuthzTTL = time.Hour })
	_, alice := e.attach(t, idAlice)

	emit := func() { _ = e.hub.EmitLibrary(push.TopicBookAdd, 2, map[string]int{"libraryId": 2}) }

	// Alice is not assigned library 2.
	emit()
	expectNoFrame(t, alice)
	before := e.users.calls.Load()
	emit()
	if e.users.calls.Load() != before {
		t.Fatal("second emit within TTL re-read the directory (cache not used)")
	}

	// Assignment changes; the stale cache still denies until the TTL...
	e.users.set(&domain.User{ID: idAlice, Username: "alice", LibraryIDs: []int64{1, 2}})
	emit()
	expectNoFrame(t, alice)

	// ...which is at most 5 s.
	e.clock.Advance(push.MaxAuthzTTL + time.Millisecond)
	emit()
	waitFrames(t, alice, 1)

	// Invalidate forces an immediate re-check, well within the TTL.
	e.users.set(&domain.User{ID: idAlice, Username: "alice", LibraryIDs: []int64{1}})
	emit()
	waitFrames(t, alice, 1) // still cached (allowed)
	e.hub.Invalidate(idAlice)
	emit()
	expectNoFrame(t, alice)
}

func TestHubRevokeClosesOnlyThatUser(t *testing.T) {
	e := newHubEnv(t, nil)
	_, a1 := e.attach(t, idAlice)
	_, a2 := e.attach(t, idAlice)
	_, bob := e.attach(t, idBob)

	if err := e.hub.Revoke(idAlice, "PASSWORD_RESET"); err != nil {
		t.Fatal(err)
	}
	for _, s := range []*fakeSock{a1, a2} {
		waitFrames(t, s, 1)
		waitClosed(t, s)
		if got := s.topics(); len(got) != 1 || got[0] != push.TopicSessionRevoked {
			t.Fatalf("alice frames = %v, want one %s", got, push.TopicSessionRevoked)
		}
		var p push.SessionRevokedPayload
		if err := json.Unmarshal(s.frames[0].Payload, &p); err != nil || p.Reason != "PASSWORD_RESET" {
			t.Fatalf("payload = %s (%v)", s.frames[0].Payload, err)
		}
		if got := s.closeCode(); got != push.CloseUnauthorized {
			t.Fatalf("close code = %d, want %d", got, push.CloseUnauthorized)
		}
	}
	expectNoFrame(t, bob)
	select {
	case <-bob.closed:
		t.Fatal("bob was closed by alice's revoke")
	default:
	}
	if e.hub.ConnCount(idBob) != 1 || e.hub.ConnCount(idAlice) != 0 {
		t.Fatalf("registry after revoke: alice=%d bob=%d", e.hub.ConnCount(idAlice), e.hub.ConnCount(idBob))
	}
}

func TestHubEmitAfterCommit(t *testing.T) {
	pool := postgres.TestPool(t)
	db := postgres.NewDB(pool)
	e := newHubEnv(t, nil)
	_, alice := e.attach(t, idAlice)
	ctx := context.Background()

	boom := errors.New("boom")
	err := db.WithTx(ctx, func(tx postgres.Tx) error {
		if err := e.hub.EmitAfterCommit(tx, push.TopicBookAdd, 1, map[string]string{"seq": "rolled-back"}); err != nil {
			t.Errorf("EmitAfterCommit: %v", err)
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("WithTx = %v", err)
	}
	expectNoFrame(t, alice)

	err = db.WithTx(ctx, func(tx postgres.Tx) error {
		if err := e.hub.EmitAfterCommit(tx, push.TopicBookAdd, 1, map[string]string{"seq": "committed"}); err != nil {
			t.Errorf("EmitAfterCommit: %v", err)
		}
		// Nothing is announced before commit.
		select {
		case <-alice.written:
			t.Error("frame delivered before commit")
		case <-time.After(50 * time.Millisecond):
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	waitFrames(t, alice, 1)
	expectNoFrame(t, alice)
	if got := string(alice.frames[0].Payload); got != `{"seq":"committed"}` {
		t.Fatalf("payload = %s", got)
	}

	// Reserved topics are refused inside the transaction.
	err = db.WithTx(ctx, func(tx postgres.Tx) error {
		return e.hub.EmitAfterCommit(tx, push.TopicBookImportFile, 1, nil)
	})
	if !errors.Is(err, push.ErrReservedTopic) {
		t.Fatalf("reserved EmitAfterCommit = %v, want ErrReservedTopic", err)
	}
}
