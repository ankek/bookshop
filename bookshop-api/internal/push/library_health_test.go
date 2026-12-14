package push_test

import (
	"context"
	"errors"
	"testing"

	"github.com/bookshop-app/bookshop/internal/push"
	"github.com/bookshop-app/bookshop/internal/watcher"
)

func TestLibraryHealthEventsNilSafe(t *testing.T) {
	var e *push.LibraryHealthEvents
	e.Sink()(1, watcher.LibraryHealth{}) // must not panic
	(&push.LibraryHealthEvents{}).Sink()(1, watcher.LibraryHealth{})
}

func TestLibraryHealthEventsBuildError(t *testing.T) {
	called := 0
	e := &push.LibraryHealthEvents{
		Build: func(context.Context, int64) (any, error) { called++; return nil, errors.New("boom") },
	}
	e.Sink()(1, watcher.LibraryHealth{}) // no hub: still must not panic
	if called != 0 {
		t.Errorf("Build called without a hub")
	}
}
