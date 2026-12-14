// Package jobs is the background job service: a River-backed implementation
// (see New) that replaces the in-process internal/task runner.
package jobs

import (
	"context"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// Service submits and controls background jobs.
type Service interface {
	// Submit enqueues a job and returns its task. ErrAlreadyRunning maps to 409.
	Submit(ctx context.Context, t domain.TaskType, libraryID *int64, args Args) (*domain.Task, error)
	// Cancel requests cancellation; it reports whether a running task was found.
	Cancel(ctx context.Context, taskID string) bool
	// Start starts the queue and runs the startup reconciler.
	Start(ctx context.Context) error
	// Shutdown performs a soft stop.
	Shutdown(ctx context.Context) error
}
