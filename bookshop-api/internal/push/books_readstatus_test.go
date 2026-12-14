package push_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/bookshop-app/bookshop/internal/api/handler"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/push"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// rsLookup is a per-user read-status table: userID -> bookID -> status.
type rsLookup map[int64]map[int64]postgres.ReadStatus

func (rsLookup) SetStatus(context.Context, int64, int64, postgres.ReadStatus) error { return nil }

func (l rsLookup) StatusesFor(_ context.Context, userID int64, ids []int64) (map[int64]postgres.ReadStatus, error) {
	out := map[int64]postgres.ReadStatus{}
	for _, id := range ids {
		if s, ok := l[userID][id]; ok {
			out[id] = s
		}
	}
	return out, nil
}

type rsLibraries struct{}

func (rsLibraries) ByID(_ context.Context, id int64) (*domain.Library, error) {
	return &domain.Library{ID: id}, nil
}

// Two recipients of the same book-add/book-update get their own readStatus,
// rendered by the real handler.Book.RenderBooks (A90, T094).
func TestBookEventsReadStatusPerRecipient(t *testing.T) {
	e := newHubEnv(t, bookRealClock)
	// Bob is normally assigned library 2; give him library 1 too.
	e.users.set(&domain.User{ID: idBob, Username: "bob", LibraryIDs: []int64{1}})
	_, alice := e.attach(t, idAlice)
	_, bob := e.attach(t, idBob)

	render := &handler.Book{
		Libraries:  rsLibraries{},
		ReadStatus: rsLookup{idAlice: {10: postgres.ReadStatusRead}},
	}
	ev := &push.BookEvents{Hub: e.hub, Books: fakeBooks{libOf: map[int64]int64{10: 1}}, Render: render}
	ctx := context.Background()

	check := func(topic string, n int) {
		t.Helper()
		for name, want := range map[string]struct {
			s      *fakeSock
			status string
		}{"alice": {alice, "READ"}, "bob": {bob, "UNREAD"}} {
			fs := waitTopicFrames(t, want.s, n)
			f := fs[n-1]
			if f.Topic != topic {
				t.Fatalf("%s: topic = %s, want %s", name, f.Topic, topic)
			}
			var p struct {
				Books []struct {
					ID         int64  `json:"id"`
					ReadStatus string `json:"readStatus"`
				} `json:"books"`
			}
			if err := json.Unmarshal(f.Payload, &p); err != nil || len(p.Books) != 1 {
				t.Fatalf("%s: payload %s (%v)", name, f.Payload, err)
			}
			if p.Books[0].ID != 10 || p.Books[0].ReadStatus != want.status {
				t.Fatalf("%s: readStatus = %q, want %q (%s)", name, p.Books[0].ReadStatus, want.status, f.Payload)
			}
		}
	}

	ev.BooksAdded(ctx, 1, 10)
	check(push.TopicBookAdd, 1)
	ev.BooksUpdated(ctx, 1, 10)
	check(push.TopicBookUpdate, 2)
}
