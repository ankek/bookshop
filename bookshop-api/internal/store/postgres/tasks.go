package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// TaskStore persists background job runs.
//
// Job state lives in the database, not in process memory (input.md §3), so a
// task's history survives a restart. Execution is owned by internal/jobs
// (River); the startup reconciler there reclaims interrupted work.
type TaskStore struct{ pool *pgxpool.Pool }

// NewTaskStore builds a TaskStore.
func NewTaskStore(pool *pgxpool.Pool) *TaskStore { return &TaskStore{pool: pool} }

const taskColumns = `id, type, status, library_id, processed, total, current_file,
	error, started_at, finished_at, attempt, job_id`

// Create records a queued task.
//
// Returns ErrConflict when a run of the same type is already queued or
// running. The rule is enforced by a partial unique index rather than by a
// check-then-insert, so two API calls racing cannot both start a scan
// (input.md §3: one run per job type at a time).
func (s *TaskStore) Create(ctx context.Context, id string, t domain.TaskType, libraryID *int64) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO tasks (id, type, status, library_id) VALUES ($1, $2, 'QUEUED', $3)`,
		id, string(t), libraryID)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
			return ErrConflict
		}
		return fmt.Errorf("create task: %w", err)
	}
	return nil
}

// Execer is the minimal write surface the *Tx task methods need. Both
// postgres.Tx (which embeds pgx.Tx) and *pgxpool.Pool satisfy it, so the jobs
// projection adapter passes the transaction it shares with river.JobCompleteTx
// without this package importing River or internal/jobs.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// CreateTx records a queued task for a River job inside the caller's
// transaction, with attempt = 1 and the job id.
//
// Returns ErrConflict (the store's existing unique-violation sentinel, which
// callers map to their own already-running error) when a run of the same type
// is already queued or running. The statement fails the enclosing transaction
// in that case, so the caller must roll back.
func (s *TaskStore) CreateTx(ctx context.Context, q Execer, id string, t domain.TaskType, libraryID *int64, jobID int64) error {
	_, err := q.Exec(ctx,
		`INSERT INTO tasks (id, type, status, library_id, attempt, job_id)
		 VALUES ($1, $2, 'QUEUED', $3, 1, $4)`,
		id, string(t), libraryID, jobID)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
			return ErrConflict
		}
		return fmt.Errorf("create task: %w", err)
	}
	return nil
}

// FinishTx records a terminal status inside the caller's transaction, so the
// task row and river.JobCompleteTx commit together. Same rules as Finish.
func (s *TaskStore) FinishTx(ctx context.Context, q Execer, id string, status domain.TaskStatus, errMsg *string) error {
	if !status.Terminal() {
		return fmt.Errorf("finish task %s: %q is not terminal", id, status)
	}
	_, err := q.Exec(ctx,
		`UPDATE tasks SET status = $2, error = $3, finished_at = now(), current_file = ''
		  WHERE id = $1`, id, string(status), errMsg)
	return err
}

// ResetForRetryTx prepares an interrupted run for another attempt: attempt is
// incremented and the row returns to QUEUED with processed, total,
// current_file, error and finished_at cleared, so a client never sees the
// previous attempt's counters. started_at is kept (it is the history sort key
// and the run's first start). Only a non-terminal row is reset; a terminal or
// missing row yields ErrNotFound.
func (s *TaskStore) ResetForRetryTx(ctx context.Context, q Execer, id string) error {
	tag, err := q.Exec(ctx,
		`UPDATE tasks SET attempt = attempt + 1, status = 'QUEUED', processed = 0,
		        total = 0, current_file = '', error = NULL, finished_at = NULL
		  WHERE id = $1 AND status IN ('QUEUED', 'RUNNING')`, id)
	if err != nil {
		return fmt.Errorf("reset task %s for retry: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Start moves a queued task to RUNNING.
func (s *TaskStore) Start(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE tasks SET status = 'RUNNING', started_at = now() WHERE id = $1`, id)
	return err
}

// Progress updates the live counters a client polls.
func (s *TaskStore) Progress(ctx context.Context, id string, processed, total int64, currentFile string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE tasks SET processed = $2, total = $3, current_file = $4 WHERE id = $1`,
		id, processed, total, currentFile)
	return err
}

// Finish records a terminal status. A non-terminal status is a programming
// error: it would leave the partial unique index holding the type forever.
func (s *TaskStore) Finish(ctx context.Context, id string, status domain.TaskStatus, errMsg *string) error {
	if !status.Terminal() {
		return fmt.Errorf("finish task %s: %q is not terminal", id, status)
	}
	_, err := s.pool.Exec(ctx,
		`UPDATE tasks SET status = $2, error = $3, finished_at = now(), current_file = ''
		  WHERE id = $1`, id, string(status), errMsg)
	return err
}

// ByID reads one task.
func (s *TaskStore) ByID(ctx context.Context, id string) (*domain.Task, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id = $1`, id)
	t, err := scanTask(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return t, err
}

// List returns task history, newest first.
func (s *TaskStore) List(ctx context.Context, limit, offset int32) ([]*domain.Task, int64, error) {
	var total int64
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM tasks`).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := s.pool.Query(ctx,
		`SELECT `+taskColumns+` FROM tasks ORDER BY started_at DESC LIMIT $1 OFFSET $2`,
		limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := []*domain.Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, t)
	}
	return out, total, rows.Err()
}

// ReapOrphans fails tasks left QUEUED or RUNNING by a previous process.
//
// No longer called by the server: internal/jobs reconciles interrupted tasks
// at startup (retrying them where possible), and reaping first would defeat
// that. Kept for the in-process fallback and its store tests.
//
// A task that was running when an in-process server stopped is not running now. Without this the one-run-per-type index
// would hold that type forever and every later scan would return 409
// SCAN_ALREADY_RUNNING with nothing actually running — a wedged installation
// recoverable only by hand-editing the database.
func (s *TaskStore) ReapOrphans(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE tasks SET status = 'FAILED', finished_at = now(), current_file = '',
		        error = 'Interrupted by a server restart'
		  WHERE status IN ('QUEUED', 'RUNNING')`)
	if err != nil {
		return 0, fmt.Errorf("reap orphaned tasks: %w", err)
	}
	return tag.RowsAffected(), nil
}

func scanTask(row pgx.Row) (*domain.Task, error) {
	var t domain.Task
	var typ, status string
	err := row.Scan(&t.ID, &typ, &status, &t.LibraryID,
		&t.Progress.Processed, &t.Progress.Total, &t.Progress.CurrentFile,
		&t.Error, &t.StartedAt, &t.FinishedAt, &t.Attempt, &t.JobID)
	if err != nil {
		return nil, err
	}
	t.Type = domain.TaskType(typ)
	t.Status = domain.TaskStatus(status)
	return &t, nil
}

// LastScanByLibrary returns, per library, the start time of its latest
// LIBRARY_SCAN task in any status. Libraries never scanned are absent. The
// periodic rescan uses it to pick the most overdue library.
func (s *TaskStore) LastScanByLibrary(ctx context.Context) (map[int64]time.Time, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT library_id, max(started_at) FROM tasks
		  WHERE type = 'LIBRARY_SCAN' AND library_id IS NOT NULL GROUP BY library_id`)
	if err != nil {
		return nil, fmt.Errorf("last scan by library: %w", err)
	}
	defer rows.Close()
	out := map[int64]time.Time{}
	for rows.Next() {
		var id int64
		var at time.Time
		if err := rows.Scan(&id, &at); err != nil {
			return nil, fmt.Errorf("scan last scan row: %w", err)
		}
		out[id] = at
	}
	return out, rows.Err()
}
