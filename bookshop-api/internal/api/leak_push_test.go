package api_test

// T019: push frames (FR-021, FR-037, CHK404, CHK409). After a hide:
//   - the only frame that names a hidden id is books-remove, carrying exactly
//     the ids clients already know as visible;
//   - no book-add, book-update or book-cover-update frame carries a hidden
//     book, not even one queued before the hide (frames are coalesced for
//     500 ms, so a book-add queued by an unhide just before a re-hide is
//     flushed after the hide);
//   - the library-health frame counts the visible books only;
//   - a user who cannot see the library receives no frame for it.

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/push"
)

// frameBooks is the ids carried by a frame's payload: books[].id, bookIds,
// bookId.
func frameBooks(t *testing.T, f push.Envelope) []int64 {
	t.Helper()
	var p struct {
		Books []struct {
			ID int64 `json:"id"`
		} `json:"books"`
		BookIDs []int64 `json:"bookIds"`
		BookID  int64   `json:"bookId"`
	}
	if err := json.Unmarshal(f.Payload, &p); err != nil {
		return nil
	}
	var out []int64
	for _, b := range p.Books {
		out = append(out, b.ID)
	}
	out = append(out, p.BookIDs...)
	if p.BookID != 0 {
		out = append(out, p.BookID)
	}
	return out
}

func (k *dupSocket) snapshot() []push.Envelope {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.frames)
}

// TestLeakPush: book-* frames and library-health after a hide.
func TestLeakPush(t *testing.T) {
	w := newLeakWorld(t)
	c1, c2, k := w.id("C1"), w.id("C2"), w.id("K")

	// The sockets are dialled before the mutation (frames are not replayed):
	// the administrator, who must see everything about library A, and the
	// member of library B only, who must see nothing about it.
	admin := dialDupSocket(t, w.s)
	other := dialDupSocket(t, w.client("other"))

	w.hide()

	// books-remove carries exactly the hidden ids, for library A.
	rm := admin.await("books-remove", func(p map[string]any) bool {
		return slices.Equal(intIDs(t, p["bookIds"]), sortedIDs(c1, c2))
	})
	if rm["libraryId"] != float64(w.libA) {
		t.Errorf("books-remove libraryId = %v, want %d", rm["libraryId"], w.libA)
	}

	// library-health counts the visible books of library A: K, V1, V2.
	hl := admin.await("library-health", func(p map[string]any) bool {
		dup, ok := p["duplicates"].(map[string]any)
		return ok && dup["hiddenBooks"] == float64(2)
	})
	if hl["bookCount"] != float64(3) {
		t.Errorf("library-health bookCount = %v, want 3 (K, V1, V2; hidden copies are not books)", hl["bookCount"])
	}

	// The keeper's book-update carries its new hiddenCopyCount and nothing of the copies.
	upd := admin.awaitBook("book-update", k)
	if upd["hiddenCopyCount"] != float64(2) {
		t.Errorf("book-update of K hiddenCopyCount = %v, want 2", upd["hiddenCopyCount"])
	}

	// CHK409 stale frame: unhide C1 (queues a book-add) and hide it again
	// inside the coalescing window. The queued book-add must not be delivered
	// after the second hide.
	w.d.postOK("unhide", w.d.idsReq(c1))
	w.d.postOK("hide", w.d.hideReq(dupHideGroup{KeeperID: k, BookIDs: []int64{c1}}))
	time.Sleep(1500 * time.Millisecond) // two coalescing windows

	for _, who := range []struct {
		name string
		sock *dupSocket
	}{{"admin", admin}, {"other", other}} {
		frames := who.sock.snapshot()
		lastRemove := -1
		for i, f := range frames {
			if f.Topic == "/queue/books-remove" && slices.Contains(frameBooks(t, f), c1) {
				lastRemove = i
			}
		}
		for i, f := range frames {
			topic := strings.TrimPrefix(f.Topic, "/queue/")
			switch topic {
			case "book-add", "book-update", "book-cover-update":
				for _, id := range frameBooks(t, f) {
					// C1 was visible for a moment (the unhide), so a frame that
					// was flushed before its last books-remove is legitimate;
					// C2 was never visible again.
					if id == c2 || (id == c1 && i > lastRemove) {
						t.Errorf("%s received a %s frame carrying hidden book %s after it was hidden: %.200s", who.name, topic, w.name(id), f.Payload)
					}
				}
			case "books-remove":
				// The only frame that may name a hidden id; for the user who cannot
				// see the library it must not exist at all.
				if who.name == "other" {
					t.Errorf("other (library B only) received a books-remove frame for library A: %.200s", f.Payload)
				}
				for _, id := range frameBooks(t, f) {
					if id != c1 && id != c2 {
						t.Errorf("books-remove names %d, which is not a hidden copy: %.200s", id, f.Payload)
					}
				}
			}
		}
	}

	// Nothing about library A reaches the member of library B.
	for _, f := range other.snapshot() {
		topic := strings.TrimPrefix(f.Topic, "/queue/")
		if !strings.HasPrefix(f.Topic, "/queue/") || topic == "task-progress" {
			continue
		}
		var p map[string]any
		_ = json.Unmarshal(f.Payload, &p)
		if p["libraryId"] == float64(w.libA) {
			t.Errorf("other (library B only) received a %s frame for library A: %.200s", topic, f.Payload)
		}
		for _, id := range frameBooks(t, f) {
			if w.byName[w.nameOf(id)] != nil && w.byName[w.nameOf(id)].lib == w.libA {
				t.Errorf("other (library B only) received a %s frame carrying library A book %s", topic, w.name(id))
			}
		}
	}
}
