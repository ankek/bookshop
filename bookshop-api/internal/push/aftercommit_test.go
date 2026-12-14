package push_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/push"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// Events are announced only after commit: a rolled-back transaction emits
// nothing, a committed one emits exactly once. Uses the store's WithTx /
// AfterCommit hooks (T003) against the integration database.
func TestAfterCommitEmitsOnlyOnCommit(t *testing.T) {
	pool := postgres.TestPool(t)
	db := postgres.NewDB(pool)
	hub, url := startHub(t, 0)
	alice := connect(t, url, idAlice, time.Minute)
	ctx := context.Background()

	// Rolled back: nothing may be emitted.
	errBoom := errors.New("boom")
	err := db.WithTx(ctx, func(tx postgres.Tx) error {
		if err := hub.EmitAfterCommit(tx, push.TopicBookAdd, 1, map[string]any{"libraryId": 1, "seq": "rolled-back"}); err != nil {
			t.Errorf("EmitAfterCommit (rollback case): %v", err)
		}
		return errBoom
	})
	if !errors.Is(err, errBoom) {
		t.Fatalf("WithTx error = %v, want boom", err)
	}

	// Committed: exactly one frame.
	err = db.WithTx(ctx, func(tx postgres.Tx) error {
		if err := hub.EmitAfterCommit(tx, push.TopicBookAdd, 1, map[string]any{"libraryId": 1, "seq": "committed"}); err != nil {
			t.Errorf("EmitAfterCommit (commit case): %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithTx commit: %v", err)
	}

	env, err := readEnvelope(alice, 2*time.Second)
	if err != nil || env.Topic != push.TopicBookAdd {
		t.Fatalf("committed path: got %+v err %v, want one %s frame", env, err, push.TopicBookAdd)
	}
	if !strings.Contains(string(env.Payload), `"committed"`) {
		t.Fatalf("first frame payload = %s, want the committed event (rolled-back must emit nothing)", env.Payload)
	}

	// No duplicate and nothing from the rollback.
	if extra, err := readEnvelope(alice, 500*time.Millisecond); err == nil {
		t.Fatalf("unexpected extra frame %s %s; committed path must emit exactly once", extra.Topic, extra.Payload)
	}
}
