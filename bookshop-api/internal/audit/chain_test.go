package audit_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// newStore connects to the integration database and returns a clean audit
// store. The audit tables arrive with migration 00006 (T057); until then the
// reset is skipped so the first failure is the not-implemented error from
// Append/Verify, not a missing table.
func newStore(t *testing.T) (*audit.PGStore, *pgxpool.Pool) {
	t.Helper()
	pool := postgres.TestPool(t)
	ctx := context.Background()

	var exists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('audit_log') IS NOT NULL`).Scan(&exists); err != nil {
		t.Fatalf("probe audit_log: %v", err)
	}
	if exists {
		if _, err := pool.Exec(ctx, `TRUNCATE audit_log, audit_checkpoints RESTART IDENTITY`); err != nil {
			t.Fatalf("reset audit tables: %v", err)
		}
	}
	return audit.NewStore(pool), pool
}

func appendN(t *testing.T, s audit.Store, n int) []int64 {
	t.Helper()
	ids := make([]int64, 0, n)
	for i := range n {
		uid := int64(i%3 + 1)
		id, err := s.Append(context.Background(), audit.Entry{
			Action:     "test.event",
			ActorID:    &uid,
			Actor:      fmt.Sprintf("user%d", uid),
			RemoteAddr: "10.0.0.1",
			Details:    map[string]any{"seq": i, "note": "n"},
		})
		if err != nil {
			t.Fatalf("append #%d: %v", i, err)
		}
		ids = append(ids, id)
	}
	return ids
}

type chainRow struct {
	id       int64
	prev, rh []byte
}

func chainRows(t *testing.T, pool *pgxpool.Pool) []chainRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT id, prev_hash, row_hash FROM audit_log ORDER BY id`)
	if err != nil {
		t.Fatalf("read chain: %v", err)
	}
	defer rows.Close()
	var out []chainRow
	for rows.Next() {
		var r chainRow
		if err := rows.Scan(&r.id, &r.prev, &r.rh); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestCanonicalEncoding pins the canonical row: sorted keys, UTC microsecond
// timestamp, null actorId when absent, no insignificant whitespace.
func TestCanonicalEncoding(t *testing.T) {
	uid := int64(5)
	e := audit.Entry{
		ID:         7,
		OccurredAt: time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.FixedZone("x", 3600)),
		Action:     "user.login",
		ActorID:    &uid,
		Actor:      "alice",
		RemoteAddr: "10.0.0.1",
		Details:    map[string]any{"b": 1, "a": 2},
	}
	want := `{"action":"user.login","actor":"alice","actorId":5,"details":{"a":2,"b":1},` +
		`"id":7,"occurredAt":"2026-01-02T02:04:05.123456Z","remoteAddr":"10.0.0.1"}`
	got, err := audit.Canonical(e)
	if err != nil {
		t.Fatalf("Canonical: %v", err)
	}
	if string(got) != want {
		t.Errorf("canonical =\n%s\nwant\n%s", got, want)
	}

	e.ActorID = nil
	got, err = audit.Canonical(e)
	if err != nil {
		t.Fatalf("Canonical (nil actor): %v", err)
	}
	if !strings.Contains(string(got), `"actorId":null`) {
		t.Errorf("nil ActorID must encode as null: %s", got)
	}
}

// TestRowHashIsSHA256OfPrevAndCanonical pins row_hash = SHA-256(prev || canonical).
func TestRowHashIsSHA256OfPrevAndCanonical(t *testing.T) {
	prev := bytes.Repeat([]byte{0}, 32)
	canon := []byte(`{"id":1}`)
	sum := sha256.Sum256(append(append([]byte{}, prev...), canon...))
	got, err := audit.RowHash(prev, canon)
	if err != nil {
		t.Fatalf("RowHash: %v", err)
	}
	if !bytes.Equal(got, sum[:]) {
		t.Errorf("RowHash = %x, want %x", got, sum[:])
	}
}

func TestAppend100ThenVerifyOK(t *testing.T) {
	s, pool := newStore(t)
	ctx := context.Background()
	ids := appendN(t, s, 100)

	broken, err := s.Verify(ctx)
	if err != nil || broken != nil {
		t.Fatalf("Verify = (%v, %v), want (nil, nil)", broken, err)
	}

	rows := chainRows(t, pool)
	if len(rows) != 100 {
		t.Fatalf("rows = %d, want 100", len(rows))
	}
	if rows[0].id != ids[0] {
		t.Errorf("first id = %d, want %d", rows[0].id, ids[0])
	}
	if !bytes.Equal(rows[0].prev, make([]byte, 32)) {
		t.Errorf("genesis prev_hash = %x, want 32 zero bytes", rows[0].prev)
	}
	for i := 1; i < len(rows); i++ {
		if !bytes.Equal(rows[i].prev, rows[i-1].rh) {
			t.Fatalf("row %d prev_hash does not equal row %d row_hash", rows[i].id, rows[i-1].id)
		}
	}
}

// TestRowHashMatchesIndependentRecomputation recomputes a stored row's hash
// from its columns with a test-local encoder, not the package under test.
func TestRowHashMatchesIndependentRecomputation(t *testing.T) {
	s, pool := newStore(t)
	ctx := context.Background()
	appendN(t, s, 3)

	var (
		id          int64
		occurred    time.Time
		action      string
		actorID     *int64
		actor, addr string
		details     []byte
		prev, rh    []byte
	)
	err := pool.QueryRow(ctx, `SELECT id, occurred_at, action, actor_id, actor, remote_addr, details, prev_hash, row_hash
		FROM audit_log ORDER BY id DESC LIMIT 1`).
		Scan(&id, &occurred, &action, &actorID, &actor, &addr, &details, &prev, &rh)
	if err != nil {
		t.Fatalf("read last row: %v", err)
	}
	var d any
	if err := json.Unmarshal(details, &d); err != nil {
		t.Fatal(err)
	}
	canon, err := json.Marshal(map[string]any{ // encoding/json sorts map keys
		"id": id, "occurredAt": occurred.UTC().Format("2006-01-02T15:04:05.000000Z"),
		"action": action, "actor": actor, "actorId": actorID, "remoteAddr": addr, "details": d,
	})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(append(append([]byte{}, prev...), canon...))
	if !bytes.Equal(rh, sum[:]) {
		t.Errorf("stored row_hash %x != independent SHA-256(prev||canonical) %x", rh, sum[:])
	}
}

func TestMutatedDetailsBreaksChainAtThatRow(t *testing.T) {
	s, pool := newStore(t)
	ctx := context.Background()
	ids := appendN(t, s, 20)
	target := ids[9]

	if broken, err := s.Verify(ctx); err != nil || broken != nil {
		t.Fatalf("pre-tamper Verify = (%v, %v), want (nil, nil)", broken, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE audit_log SET details = '{"tampered":true}'::jsonb WHERE id = $1`, target); err != nil {
		t.Fatalf("tamper: %v", err)
	}

	broken, err := s.Verify(ctx)
	if broken == nil || *broken != target {
		t.Fatalf("brokenAt = %v, want %d", broken, target)
	}
	want := fmt.Sprintf("audit chain broken at id %d", target)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want it to contain %q", err, want)
	}
}

func TestPurgeWritesCheckpointAndVerifyStillOK(t *testing.T) {
	s, pool := newStore(t)
	ctx := context.Background()
	ids := appendN(t, s, 10)
	lastOld := ids[4]

	var anchor []byte
	if err := pool.QueryRow(ctx, `SELECT row_hash FROM audit_log WHERE id = $1`, lastOld).Scan(&anchor); err != nil {
		t.Fatalf("read anchor row: %v", err)
	}
	old := time.Now().UTC().Add(-48 * time.Hour)
	if _, err := pool.Exec(ctx, `UPDATE audit_log SET occurred_at = $1 WHERE id <= $2`, old, lastOld); err != nil {
		t.Fatalf("backdate: %v", err)
	}

	n, err := s.Purge(ctx, time.Now().UTC().Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("Purge: %v", err)
	}
	if n != 5 {
		t.Errorf("purged = %d, want 5", n)
	}

	var cpCount int
	var through int64
	var cpAnchor []byte
	if err := pool.QueryRow(ctx, `SELECT count(*), coalesce(max(purged_through_id),0), coalesce((array_agg(anchor_hash))[1], ''::bytea)
		FROM audit_checkpoints`).Scan(&cpCount, &through, &cpAnchor); err != nil {
		t.Fatalf("read checkpoint: %v", err)
	}
	if cpCount != 1 || through != lastOld || !bytes.Equal(cpAnchor, anchor) {
		t.Errorf("checkpoint = (n=%d through=%d anchor=%x), want (1, %d, %x)", cpCount, through, cpAnchor, lastOld, anchor)
	}

	if broken, err := s.Verify(ctx); err != nil || broken != nil {
		t.Fatalf("post-purge Verify = (%v, %v), want (nil, nil)", broken, err)
	}

	// Appends after a purge chain onto the surviving tail.
	appendN(t, s, 2)
	if broken, err := s.Verify(ctx); err != nil || broken != nil {
		t.Fatalf("Verify after post-purge appends = (%v, %v), want (nil, nil)", broken, err)
	}
}

func TestPurgeEverythingThenAppendChainsOntoCheckpointAnchor(t *testing.T) {
	s, pool := newStore(t)
	ctx := context.Background()
	ids := appendN(t, s, 3)

	var anchor []byte
	if err := pool.QueryRow(ctx, `SELECT row_hash FROM audit_log WHERE id = $1`, ids[2]).Scan(&anchor); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Purge(ctx, time.Now().UTC().Add(time.Hour)); err != nil || n != 3 {
		t.Fatalf("Purge = (%d, %v), want (3, nil)", n, err)
	}
	appendN(t, s, 1)
	rows := chainRows(t, pool)
	if len(rows) != 1 || !bytes.Equal(rows[0].prev, anchor) {
		t.Fatalf("first row after full purge must chain onto checkpoint anchor %x, got %+v", anchor, rows)
	}
	if broken, err := s.Verify(ctx); err != nil || broken != nil {
		t.Fatalf("Verify = (%v, %v), want (nil, nil)", broken, err)
	}
}

// TestConcurrentAppendsKeepPrevHashLinear: with the advisory lock (A20) every
// row's prev_hash is the previous id's row_hash, whatever the interleaving.
func TestConcurrentAppendsKeepPrevHashLinear(t *testing.T) {
	s, pool := newStore(t)
	ctx := context.Background()

	const workers, each = 8, 10
	var wg sync.WaitGroup
	errs := make(chan error, workers*each)
	for w := range workers {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := range each {
				if _, err := s.Append(ctx, audit.Entry{
					Action: "test.concurrent", Actor: fmt.Sprintf("w%d", w),
					Details: map[string]any{"w": w, "i": i},
				}); err != nil {
					errs <- err
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent append: %v", err)
	}

	rows := chainRows(t, pool)
	if len(rows) != workers*each {
		t.Fatalf("rows = %d, want %d", len(rows), workers*each)
	}
	if !bytes.Equal(rows[0].prev, make([]byte, 32)) {
		t.Errorf("genesis prev_hash = %x, want 32 zero bytes", rows[0].prev)
	}
	for i := 1; i < len(rows); i++ {
		if !bytes.Equal(rows[i].prev, rows[i-1].rh) {
			t.Fatalf("chain forked at id %d", rows[i].id)
		}
	}
	if broken, err := s.Verify(ctx); err != nil || broken != nil {
		t.Fatalf("Verify = (%v, %v), want (nil, nil)", broken, err)
	}
}
