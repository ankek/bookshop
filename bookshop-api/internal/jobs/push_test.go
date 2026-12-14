package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/riverqueue/river"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/push"
)

type pubCall struct {
	id   string
	task dto.Task
}

type recPub struct {
	mu    sync.Mutex
	calls []pubCall
}

func (r *recPub) EmitTaskProgress(id string, payload any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, pubCall{id, payload.(dto.Task)})
	return nil
}

func (r *recPub) snapshot() []pubCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]pubCall(nil), r.calls...)
}

func TestProjectionPublishesAfterEachCommittedWrite(t *testing.T) {
	pool, p := projNew(t)
	pub := &recPub{}
	p.SetPublisher(pub)

	done := make(chan struct{})
	projRun(t, pool, p, func(wctx context.Context, job *river.Job[ScanArgs]) {
		defer close(done)
		_ = p.Start(wctx, "task-1")
		_ = p.Progress(wctx, "task-1", 3, 10, "a.epub")

		// A failed Finish commits nothing and must announce nothing.
		before := len(pub.snapshot())
		p.beforeCommit = func() error { return errors.New("boom") }
		_ = Finish(wctx, p, job, "task-1", domain.TaskCompleted, nil)
		p.beforeCommit = nil
		if got := len(pub.snapshot()); got != before {
			t.Errorf("failed Finish published %d frames", got-before)
		}
		_ = Finish(wctx, p, job, "task-1", domain.TaskCompleted, nil)
	})
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not finish")
	}

	calls := pub.snapshot()
	var statuses []string
	for _, c := range calls {
		if c.id != "task-1" || c.task.ID != "task-1" || c.task.Type != string(domain.TaskTypeLibraryScan) {
			t.Fatalf("bad call %+v", c)
		}
		statuses = append(statuses, c.task.Status)
	}
	want := []string{"QUEUED", "RUNNING", "RUNNING", "COMPLETED"}
	if len(statuses) != len(want) {
		t.Fatalf("statuses = %v, want %v", statuses, want)
	}
	for i := range want {
		if statuses[i] != want[i] {
			t.Fatalf("statuses = %v, want %v", statuses, want)
		}
	}
	if pr := calls[2].task.Progress; pr.Processed != 3 || pr.Total != 10 || pr.CurrentFile != "a.epub" {
		t.Fatalf("progress frame = %+v", pr)
	}
	if calls[3].task.FinishedAt == nil {
		t.Fatal("terminal frame has no finishedAt")
	}
}

func TestProjectionPublishNoPublisherIsNoop(t *testing.T) {
	_, p := projNew(t)
	p.Publish(context.Background(), "missing") // must not panic
}

// --- end to end through a real hub -----------------------------------------

type wsSock struct {
	mu     sync.Mutex
	frames []push.Envelope
	got    chan struct{}
}

func (s *wsSock) WriteText(_ context.Context, data []byte) error {
	var e push.Envelope
	if err := json.Unmarshal(data, &e); err != nil {
		return err
	}
	s.mu.Lock()
	s.frames = append(s.frames, e)
	s.mu.Unlock()
	s.got <- struct{}{}
	return nil
}
func (s *wsSock) Ping(context.Context) error { return nil }
func (s *wsSock) Close(int, string) error    { return nil }

func (s *wsSock) byTopic(topic string) []push.Envelope {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []push.Envelope
	for _, f := range s.frames {
		if f.Topic == topic {
			out = append(out, f)
		}
	}
	return out
}

type dirOne struct{ u *domain.User }

func (d dirOne) ByID(context.Context, int64) (*domain.User, error) { return d.u, nil }

func TestTaskProgressCoalescedPerConnectionWithScanAlias(t *testing.T) {
	_, p := projNew(t)
	hub := push.NewHub(push.Options{Users: dirOne{&domain.User{ID: 7}}})
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
	p.SetPublisher(hub)

	sock := &wsSock{got: make(chan struct{}, 64)}
	if _, err := hub.Attach(context.Background(), sock, 7); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := p.Submit(ctx, "task-1", domain.TaskTypeLibraryScan, nil,
		ScanArgs{V: ScanArgsVersion, TaskID: "task-1"}, &river.InsertOpts{MaxAttempts: 1}); err != nil {
		t.Fatal(err)
	}
	// Burst: persisted counters 1..5 in well under one window, each announced.
	for i := int64(1); i <= 5; i++ {
		if err := p.tasks.Progress(ctx, "task-1", i, 5, "f"); err != nil {
			t.Fatal(err)
		}
		p.Publish(ctx, "task-1")
	}

	// Two frames (task-progress + alias) after the window closes.
	for range 2 {
		select {
		case <-sock.got:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out; frames=%v", sock.frames)
		}
	}
	time.Sleep(700 * time.Millisecond) // nothing else may follow
	tp, alias := sock.byTopic(push.TopicTaskProgress), sock.byTopic(push.TopicLibraryScanAlias)
	if len(tp) != 1 || len(alias) != 1 || len(sock.frames) != 2 {
		t.Fatalf("frames = %d (task=%d alias=%d), want 2 total", len(sock.frames), len(tp), len(alias))
	}
	var got dto.Task
	if err := json.Unmarshal(tp[0].Payload, &got); err != nil {
		t.Fatal(err)
	}
	if got.Progress.Processed != 5 || got.ID != "task-1" {
		t.Fatalf("last-wins violated: %+v", got)
	}
	if string(alias[0].Payload) != string(tp[0].Payload) {
		t.Fatalf("alias payload differs:\n%s\n%s", alias[0].Payload, tp[0].Payload)
	}
}
