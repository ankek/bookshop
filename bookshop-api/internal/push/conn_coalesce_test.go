package push_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/push"
)

func realClock(o *push.Options) { o.Clock = push.ClockFunc(time.Now) }

func TestEmitTaskProgressLastWinsPerWindowAndAlias(t *testing.T) {
	e := newHubEnv(t, realClock)
	e.users.set(&domain.User{ID: 1})
	_, sock := e.attach(t, 1)

	for i := 1; i <= 4; i++ {
		_ = e.hub.EmitTaskProgress("t1", map[string]any{"id": "t1", "type": "LIBRARY_SCAN", "n": i})
	}
	_ = e.hub.EmitTaskProgress("t2", map[string]any{"id": "t2", "type": "METADATA_REFRESH", "n": 9})
	expectNoFrame(t, sock) // still inside the window

	waitFrames(t, sock, 3) // t1, t2, alias(t1)
	expectNoFrame(t, sock)
	sock.mu.Lock()
	defer sock.mu.Unlock()
	counts := map[string]int{}
	for _, f := range sock.frames {
		counts[f.Topic]++
		var p map[string]any
		_ = json.Unmarshal(f.Payload, &p)
		if p["id"] == "t1" && p["n"].(float64) != 4 {
			t.Fatalf("t1 not last-wins: %v", p)
		}
	}
	if counts[push.TopicTaskProgress] != 2 || counts[push.TopicLibraryScanAlias] != 1 {
		t.Fatalf("counts = %v", counts)
	}
}

func TestEmitTaskProgressReachesEveryConnectedUser(t *testing.T) {
	e := newHubEnv(t, realClock)
	e.users.set(&domain.User{ID: 1})
	e.users.set(&domain.User{ID: 2})
	_, s1 := e.attach(t, 1)
	_, s2 := e.attach(t, 2)
	_ = e.hub.EmitTaskProgress("t", map[string]any{"id": "t", "type": "X"})
	waitFrames(t, s1, 1)
	waitFrames(t, s2, 1)
}

func TestEmitCoalescedHonoursBuilderRejectAndReserved(t *testing.T) {
	e := newHubEnv(t, realClock)
	e.users.set(&domain.User{ID: 1})
	_, sock := e.attach(t, 1)
	if err := e.hub.EmitCoalesced(push.TopicBookMetadataUpdate, func(*domain.User, *push.Coalescer) bool { return true }); err == nil {
		t.Fatal("reserved topic accepted")
	}
	_ = e.hub.EmitCoalesced(push.TopicTaskProgress, func(*domain.User, *push.Coalescer) bool { return false })
	select {
	case <-sock.written:
		t.Fatal("frame sent although callback declined")
	case <-time.After(700 * time.Millisecond):
	}
}
