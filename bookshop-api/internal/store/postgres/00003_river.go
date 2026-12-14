package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
)

// Goose version 00003 installs (and removes) River's job-queue schema.
//
// Pinned River migration line (A28): "main", TargetVersion 8, the latest line
// shipped with github.com/riverqueue/river v0.49.0 (008_job_id_autoincrement).
// A later River schema bump is a NEW forward-only goose version that raises the
// target; this file's pin never changes once released.
//
// Transaction handling: goose hands Go migrations a *sql.Tx, but the River
// migrator is generic over the driver's native tx type (pgx.Tx for
// riverpgxv5) and the database/sql driver is not a dependency here. The
// migration is therefore registered NoTx, and River's whole migration run is
// executed inside ONE pgx transaction opened on a dedicated connection via
// MigrateTx: either every River step applies or none does.
//
// This Go migration lives in internal/store/postgres rather than migrations/
// because the embedded FS only carries SQL; goose merges registered Go
// migrations with the SQL ones by version number taken from this file's name.
const riverTargetVersion = 8

func init() {
	goose.AddMigrationNoTxContext(riverUp, riverDown)
}

func riverUp(ctx context.Context, db *sql.DB) error {
	return riverMigrate(ctx, db, rivermigrate.DirectionUp, riverTargetVersion)
}

func riverDown(ctx context.Context, db *sql.DB) error {
	// TargetVersion -1 removes every River migration; 0 would roll back one step.
	return riverMigrate(ctx, db, rivermigrate.DirectionDown, -1)
}

func riverMigrate(ctx context.Context, db *sql.DB, dir rivermigrate.Direction, target int) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("river migrate: acquire connection: %w", err)
	}
	defer conn.Close()

	return conn.Raw(func(driverConn any) error {
		sc, ok := driverConn.(*stdlib.Conn)
		if !ok {
			return fmt.Errorf("river migrate: unexpected driver connection %T", driverConn)
		}

		migrator, err := rivermigrate.New(riverpgxv5.New(nil), nil)
		if err != nil {
			return fmt.Errorf("river migrate: create migrator: %w", err)
		}

		tx, err := sc.Conn().BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			return fmt.Errorf("river migrate: begin: %w", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()

		if _, err := migrator.MigrateTx(ctx, tx, dir, &rivermigrate.MigrateOpts{TargetVersion: target}); err != nil {
			return fmt.Errorf("river migrate %s to %d: %w", dir, target, err)
		}
		return tx.Commit(ctx)
	})
}
