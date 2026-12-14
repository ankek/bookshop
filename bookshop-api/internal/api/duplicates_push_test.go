package api_test

// T017 (red until T018): the push-socket helper for the duplicate mutation
// tests (FR-037). The frames themselves are asserted next to each mutation in
// duplicates_mutations_test.go (TestDuplicatesHideAndPush,
// TestDuplicatesUnhideRestoresStatus, TestDuplicatesKeeperChange).
//
// The socket is dialled through a real loopback listener over the same
// handler as the REST calls, authenticated as the server's current user, and
// must be dialled BEFORE the mutation: frames are not replayed. Book frames
// are coalesced (500 ms window), so await polls for several seconds.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/bookshop-app/bookshop/internal/push"
)

const dupFrameWait = 5 * time.Second

type dupSocket struct {
	t      *testing.T
	mu     sync.Mutex
	frames []push.Envelope
}

// dialDupSocket opens /ws on a loopback server and authenticates with s.token.
func dialDupSocket(t *testing.T, s *server) *dupSocket {
	t.Helper()
	srv := httptest.NewServer(s.handler)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); srv.Close() })

	dialCtx, dialCancel := context.WithTimeout(ctx, 10*time.Second)
	defer dialCancel()
	c, _, err := websocket.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatalf("dial /ws: %v", err)
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	if err := wsjson.Write(dialCtx, c, push.ClientFrame{Type: push.FrameAuth, Token: s.token}); err != nil {
		t.Fatal(err)
	}
	var env push.Envelope
	if err := wsjson.Read(dialCtx, c, &env); err != nil || env.Topic != push.TopicControlAuthed {
		t.Fatalf("auth ack = %+v, %v", env, err)
	}

	sock := &dupSocket{t: t}
	go func() {
		for {
			var e push.Envelope
			if err := wsjson.Read(ctx, c, &e); err != nil {
				return
			}
			sock.mu.Lock()
			sock.frames = append(sock.frames, e)
			sock.mu.Unlock()
		}
	}()
	return sock
}

// await returns the payload of the first frame on /queue/<topic> that match
// accepts, failing the test (listing what did arrive) after dupFrameWait.
func (k *dupSocket) await(topic string, match func(map[string]any) bool) map[string]any {
	k.t.Helper()
	want := "/queue/" + topic
	deadline := time.Now().Add(dupFrameWait)
	for {
		k.mu.Lock()
		for _, f := range k.frames {
			if f.Topic != want {
				continue
			}
			var p map[string]any
			if err := json.Unmarshal(f.Payload, &p); err == nil && match(p) {
				k.mu.Unlock()
				return p
			}
		}
		seen := make([]string, 0, len(k.frames))
		for _, f := range k.frames {
			seen = append(seen, fmt.Sprintf("%s %.120s", f.Topic, f.Payload))
		}
		k.mu.Unlock()
		if time.Now().After(deadline) {
			k.t.Fatalf("no matching %s frame within %s; frames seen: %v", want, dupFrameWait, seen)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// awaitBook returns the book resource with the given id from a book-add or
// book-update frame ({books: [Book...]}).
func (k *dupSocket) awaitBook(topic string, id int64) map[string]any {
	k.t.Helper()
	var found map[string]any
	k.await(topic, func(p map[string]any) bool {
		books, _ := p["books"].([]any)
		for _, b := range books {
			if m, ok := b.(map[string]any); ok && m["id"] == float64(id) {
				found = m
				return true
			}
		}
		return false
	})
	return found
}
