package jobs

import "errors"

// ErrAlreadyRunning is returned by Submit when a run of the same type is
// already active (maps to HTTP 409). Message mirrors internal/task so the
// wire mapping is unchanged when this package replaces the in-process runner.
var ErrAlreadyRunning = errors.New("a run of this type is already in progress")
