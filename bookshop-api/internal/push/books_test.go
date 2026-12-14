package push_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/push"
)

type fakeBooks struct{ libOf map[int64]int64 }

func (f fakeBooks) ByID(_ context.Context, u *domain.User, id int64) (*domain.Book, error) {
	if !u.Admin {
		return nil, fmt.Errorf("loader must read as admin")
	}
	return &domain.Book{ID: id, LibraryID: f.libOf[id]}, nil
}

// fakeRender tags each book with the recipient id, proving per-recipient rendering.
type fakeRender struct{}

func (fakeRender) RenderBooks(_ context.Context, u *domain.User, books []*domain.Book) ([]json.RawMessage, error) {
	out := make([]json.RawMessage, 0, len(books))
	for _, b := range books {
		out = append(out, json.RawMessage(fmt.Sprintf(`{"id":%d,"for":%d}`, b.ID, u.ID)))
	}
	return out, nil
}

func frames(s *fakeSock) []push.Envelope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]push.Envelope(nil), s.frames...)
}

func bookRealClock(o *push.Options) { o.Clock = push.ClockFunc(time.Now) }

func waitTopicFrames(t *testing.T, s *fakeSock, n int) []push.Envelope {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if fs := frames(s); len(fs) >= n {
			return fs
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d frames, have %v", n, s.topics())
	return nil
}

func TestBookEventsAuthorizedAndPerRecipient(t *testing.T) {
	e := newHubEnv(t, bookRealClock)
	_, alice := e.attach(t, idAlice)
	_, bob := e.attach(t, idBob)
	_, admin := e.attach(t, idAdmin)
	ev := &push.BookEvents{Hub: e.hub, Books: fakeBooks{libOf: map[int64]int64{10: 1}}, Render: fakeRender{}}
	ctx := context.Background()

	ev.BooksAdded(ctx, 1, 10)
	af := waitTopicFrames(t, alice, 1)
	adf := waitTopicFrames(t, admin, 1)
	if af[0].Topic != push.TopicBookAdd {
		t.Fatalf("topic = %s", af[0].Topic)
	}
	if got := string(af[0].Payload); got != `{"books":[{"id":10,"for":1}]}` {
		t.Fatalf("alice payload = %s", got)
	}
	if got := string(adf[0].Payload); got != `{"books":[{"id":10,"for":3}]}` {
		t.Fatalf("admin payload = %s", got)
	}
	time.Sleep(700 * time.Millisecond)
	if n := len(frames(bob)); n != 0 {
		t.Fatalf("unassigned user received %d frames", n)
	}

	ev.BooksUpdated(ctx, 1, 10)
	af = waitTopicFrames(t, alice, 2)
	if af[1].Topic != push.TopicBookUpdate {
		t.Fatalf("topic = %s", af[1].Topic)
	}
}

func TestBookEventsMergeSameIDInWindow(t *testing.T) {
	e := newHubEnv(t, bookRealClock)
	_, alice := e.attach(t, idAlice)
	ev := &push.BookEvents{Hub: e.hub, Books: fakeBooks{libOf: map[int64]int64{7: 1, 8: 1}}, Render: fakeRender{}}
	ev.BooksAdded(context.Background(), 1, 7)
	ev.BooksAdded(context.Background(), 1, 7, 8)
	fs := waitTopicFrames(t, alice, 1)
	time.Sleep(700 * time.Millisecond)
	fs = frames(alice)
	if len(fs) != 1 {
		t.Fatalf("got %d frames, want 1", len(fs))
	}
	var p push.BooksPayload
	_ = json.Unmarshal(fs[0].Payload, &p)
	if len(p.Books) != 2 {
		t.Fatalf("books = %s, want ids 7 and 8 once each", fs[0].Payload)
	}
}

func TestBookEventsCoalescedFramesCappedAt200(t *testing.T) {
	e := newHubEnv(t, bookRealClock)
	_, alice := e.attach(t, idAlice)
	lib := map[int64]int64{}
	var ids []int64
	for i := int64(1); i <= 450; i++ {
		lib[i] = 1
		ids = append(ids, i)
	}
	ev := &push.BookEvents{Hub: e.hub, Books: fakeBooks{libOf: lib}, Render: fakeRender{}}
	ev.BooksAdded(context.Background(), 1, ids...)
	fs := waitTopicFrames(t, alice, 3)
	seen := map[int64]bool{}
	for _, f := range fs {
		var p push.BooksPayload
		_ = json.Unmarshal(f.Payload, &p)
		if len(p.Books) > push.MaxBooksPerFrame {
			t.Fatalf("frame has %d books", len(p.Books))
		}
		for _, raw := range p.Books {
			var b struct {
				ID int64 `json:"id"`
			}
			_ = json.Unmarshal(raw, &b)
			seen[b.ID] = true
		}
	}
	if len(seen) != 450 {
		t.Fatalf("union has %d ids, want 450", len(seen))
	}
}

func TestBookEventsRemoveAndCoverDirect(t *testing.T) {
	e := newHubEnv(t, nil)
	_, alice := e.attach(t, idAlice)
	_, bob := e.attach(t, idBob)
	ev := &push.BookEvents{Hub: e.hub}
	ctx := context.Background()

	ev.BooksRemoved(ctx, 1, 4, 5)
	ev.CoverUpdated(ctx, 1, 4, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	waitFrames(t, alice, 2)
	expectNoFrame(t, bob)
	fs := frames(alice)
	if fs[0].Topic != push.TopicBooksRemove || string(fs[0].Payload) != `{"bookIds":[4,5],"libraryId":1}` {
		t.Fatalf("remove frame = %s %s", fs[0].Topic, fs[0].Payload)
	}
	if fs[1].Topic != push.TopicBookCoverUpdate || string(fs[1].Payload) != `{"bookId":4,"coverUpdatedAt":"2026-01-02T03:04:05.000Z"}` {
		t.Fatalf("cover frame = %s %s", fs[1].Topic, fs[1].Payload)
	}

	var nilEv *push.BookEvents
	nilEv.BooksAdded(ctx, 1, 1) // no-op, must not panic
}
