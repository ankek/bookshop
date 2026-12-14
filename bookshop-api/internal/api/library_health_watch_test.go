package api_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/bookshop-app/bookshop/internal/api/handler"
	"github.com/bookshop-app/bookshop/internal/watcher"
)

type fakeWatch map[int64]watcher.LibraryHealth

func (f fakeWatch) Health(id int64) watcher.LibraryHealth {
	if h, ok := f[id]; ok {
		return h
	}
	return watcher.LibraryHealth{Mechanism: watcher.MechanismOff, Reachable: true}
}

func watchBlock(t *testing.T, got map[string]any) map[string]any {
	t.Helper()
	w, ok := got["watch"].(map[string]any)
	if !ok {
		t.Fatalf("health has no watch object: %v", got)
	}
	return w
}

// Without a watcher the block is present and reports disabled/OFF.
func TestLibraryHealthWatchAbsentManager(t *testing.T) {
	s := newServer(t).asAdmin()
	id := s.createLibrary("Fiction")
	got := s.raw(s.expect(s.do(http.MethodGet, fmt.Sprintf("/api/v1/libraries/%d/health", id), nil), http.StatusOK))
	w := watchBlock(t, got)
	if w["enabled"] != false || w["mode"] != "AUTO" || w["mechanism"] != "OFF" {
		t.Errorf("watch = %v", w)
	}
	if v, present := w["fallbackReason"]; !present || v != nil {
		t.Errorf("fallbackReason must be present and null, got %v (present=%v)", v, present)
	}
	if got["reachable"] != true {
		t.Errorf("reachable = %v", got["reachable"])
	}
}

func TestLibraryHealthWatchStates(t *testing.T) {
	for name, tc := range map[string]struct {
		h         watcher.LibraryHealth
		mechanism string
		reason    any
		reachable bool
	}{
		"inotify": {watcher.LibraryHealth{Enabled: true, Mode: "AUTO", Mechanism: watcher.MechanismInotify, Reachable: true},
			"INOTIFY", nil, true},
		"fallback": {watcher.LibraryHealth{Enabled: true, Mode: "AUTO", Mechanism: watcher.MechanismPoll,
			FallbackReason: watcher.ReasonInotifyLimit, Reachable: true}, "POLL", "INOTIFY_LIMIT", true},
		"latched": {watcher.LibraryHealth{Enabled: true, Mode: "AUTO", Mechanism: watcher.MechanismInotify,
			FallbackReason: watcher.ReasonMassDisappearance, Reachable: false}, "INOTIFY", "MASS_DISAPPEARANCE", false},
	} {
		t.Run(name, func(t *testing.T) {
			fw := fakeWatch{}
			s := newServerWith(t, func(l *handler.Library) { l.Watcher = fw }).asAdmin()
			id := s.createLibrary("Fiction")
			fw[id] = tc.h
			got := s.raw(s.expect(s.do(http.MethodGet, fmt.Sprintf("/api/v1/libraries/%d/health", id), nil), http.StatusOK))
			w := watchBlock(t, got)
			if w["enabled"] != true || w["mode"] != "AUTO" || w["mechanism"] != tc.mechanism || w["fallbackReason"] != tc.reason {
				t.Errorf("watch = %v", w)
			}
			if got["reachable"] != tc.reachable {
				t.Errorf("reachable = %v, want %v", got["reachable"], tc.reachable)
			}
		})
	}
}
