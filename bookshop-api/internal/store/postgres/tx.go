package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DB runs units of work inside a single database transaction.
type DB struct{ pool *pgxpool.Pool }

// NewDB wraps the pool.
func NewDB(pool *pgxpool.Pool) *DB { return &DB{pool: pool} }

// Tx is the transaction handed to a WithTx callback. It embeds pgx.Tx for
// queries; commit and rollback are owned by WithTx, so callbacks must not call
// them.
type Tx struct {
	pgx.Tx
	hooks *[]func()
}

// AfterCommit registers fn to run once, after the transaction commits. Hooks
// run in registration order on the committing goroutine. They are dropped if
// the transaction rolls back (error return or panic), so side effects such as
// push events never announce state that was not persisted.
func (t Tx) AfterCommit(fn func()) {
	*t.hooks = append(*t.hooks, fn)
}

// WithTx runs fn in a transaction. A nil return commits and then runs the
// AfterCommit hooks; an error return rolls back and is returned unchanged. A
// panic in fn rolls back and is re-raised.
func (d *DB) WithTx(ctx context.Context, fn func(Tx) error) (err error) {
	pgxTx, err := d.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}

	var hooks []func()
	tx := Tx{Tx: pgxTx, hooks: &hooks}

	defer func() {
		if p := recover(); p != nil {
			// The caller's context may be what caused the panic path; roll
			// back on a context that cannot be cancelled.
			_ = pgxTx.Rollback(context.WithoutCancel(ctx))
			panic(p)
		}
	}()

	if err := fn(tx); err != nil {
		if rbErr := pgxTx.Rollback(context.WithoutCancel(ctx)); rbErr != nil {
			return fmt.Errorf("%w (rollback: %v)", err, rbErr)
		}
		return err
	}

	if err := pgxTx.Commit(ctx); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}

	for _, h := range hooks {
		h()
	}
	return nil
}
