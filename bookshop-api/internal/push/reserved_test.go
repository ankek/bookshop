package push_test

import (
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/push"
)

var wantReserved = []string{
	push.TopicBookMetadataUpdate,
	push.TopicBookMetadataBatchUpdate,
	push.TopicBookMetadataBatchProgress,
	push.TopicBookImportFile,
}

// The registry reserves exactly the four destinations of FR-P-06.
func TestReservedTopicsRegistry(t *testing.T) {
	got := append([]string(nil), push.ReservedTopics...)
	want := append([]string(nil), wantReserved...)
	sort.Strings(got)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("ReservedTopics = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ReservedTopics = %v, want %v", got, want)
		}
	}
}

// Reserved topics are refused and never reach any connection, even an admin.
func TestReservedTopicsNeverEmitted(t *testing.T) {
	for _, topic := range wantReserved {
		t.Run(topic, func(t *testing.T) {
			hub, url := startHub(t, 0)
			admin := connect(t, url, idAdmin, time.Minute)

			if err := hub.EmitLibrary(topic, 1, map[string]any{"libraryId": 1}); !errors.Is(err, push.ErrReservedTopic) {
				t.Fatalf("EmitLibrary(%s) error = %v, want push.ErrReservedTopic", topic, err)
			}

			// Sentinel proves the reserved event was not queued ahead of it.
			if err := hub.EmitLibrary(push.TopicBookAdd, 1, map[string]any{"libraryId": 1}); err != nil {
				t.Fatalf("sentinel emit: %v", err)
			}
			env, err := readEnvelope(admin, 2*time.Second)
			if err != nil || env.Topic != push.TopicBookAdd {
				t.Fatalf("admin first frame = %+v err %v, want only %s", env, err, push.TopicBookAdd)
			}
		})
	}
}
