package postgres

import (
	"context"
	"errors"
	"testing"
)

func txCount(t *testing.T, db *DB) int {
	t.Helper()
	var n int
	if err := db.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM app_settings WHERE key = 'tx-test'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func insertTxRow(ctx context.Context, tx Tx) error {
	_, err := tx.Exec(ctx, `INSERT INTO app_settings (key, value) VALUES ('tx-test', '"x"')`)
	return err
}

func TestWithTxCommitRunsHookOnce(t *testing.T) {
	db := NewDB(TestPool(t))
	ctx := context.Background()

	calls, rowsSeenByHook := 0, -1
	err := db.WithTx(ctx, func(tx Tx) error {
		if err := insertTxRow(ctx, tx); err != nil {
			return err
		}
		tx.AfterCommit(func() {
			calls++
			rowsSeenByHook = txCount(t, db)
		})
		if calls != 0 {
			t.Error("hook ran before commit")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("hook calls = %d, want 1", calls)
	}
	if rowsSeenByHook != 1 {
		t.Errorf("hook saw %d committed rows, want 1", rowsSeenByHook)
	}
}

func TestWithTxRollbackDropsHook(t *testing.T) {
	db := NewDB(TestPool(t))
	ctx := context.Background()
	boom := errors.New("boom")

	calls := 0
	err := db.WithTx(ctx, func(tx Tx) error {
		if err := insertTxRow(ctx, tx); err != nil {
			return err
		}
		tx.AfterCommit(func() { calls++ })
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if calls != 0 {
		t.Errorf("hook calls = %d, want 0", calls)
	}
	if n := txCount(t, db); n != 0 {
		t.Errorf("rows after rollback = %d, want 0", n)
	}
}

func TestWithTxPanicRollsBackAndRepanics(t *testing.T) {
	db := NewDB(TestPool(t))
	ctx := context.Background()

	calls := 0
	func() {
		defer func() {
			if r := recover(); r != "kaboom" {
				t.Errorf("recovered %v, want kaboom", r)
			}
		}()
		_ = db.WithTx(ctx, func(tx Tx) error {
			if err := insertTxRow(ctx, tx); err != nil {
				return err
			}
			tx.AfterCommit(func() { calls++ })
			panic("kaboom")
		})
		t.Error("WithTx returned instead of panicking")
	}()

	if calls != 0 {
		t.Errorf("hook calls = %d, want 0", calls)
	}
	if n := txCount(t, db); n != 0 {
		t.Errorf("rows after panic = %d, want 0", n)
	}
}
