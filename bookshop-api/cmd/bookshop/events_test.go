package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/settings"
)

type recEvents struct{ added [][]int64 }

func (r *recEvents) BooksAdded(_ context.Context, _ int64, ids ...int64) {
	r.added = append(r.added, ids)
}
func (*recEvents) BooksUpdated(context.Context, int64, ...int64)         {}
func (*recEvents) BooksRemoved(context.Context, int64, ...int64)         {}
func (*recEvents) CoverUpdated(context.Context, int64, int64, time.Time) {}

func TestAutoEnrichEventsSettingOffQueuesNothingButStillForwards(t *testing.T) {
	inner := &recEvents{}
	queued := 0
	e := &autoEnrichEvents{
		Events:  inner,
		enabled: func(context.Context) bool { return false },
		queue:   func(context.Context, []int64) error { queued++; return nil },
	}
	e.BooksAdded(context.Background(), 1, 10, 11)
	if queued != 0 {
		t.Errorf("queue called %d times with the setting off, want 0", queued)
	}
	if len(inner.added) != 1 || !slices.Equal(inner.added[0], []int64{10, 11}) {
		t.Errorf("forwarded = %v, want [[10 11]]", inner.added)
	}
}

func TestAutoEnrichEventsSettingOnQueuesAndQueueErrorsAreSwallowed(t *testing.T) {
	inner := &recEvents{}
	var got [][]int64
	fail := false
	on := true
	e := &autoEnrichEvents{
		Events:  inner,
		enabled: func(context.Context) bool { return on },
		queue: func(_ context.Context, ids []int64) error {
			got = append(got, ids)
			if fail {
				return errors.New("db down")
			}
			return nil
		},
	}
	e.BooksAdded(context.Background(), 1, 5)
	fail = true
	e.BooksAdded(context.Background(), 1, 6) // must not panic or surface the error
	e.BooksAdded(context.Background(), 1)    // no ids: nothing queued
	on = false                               // read per call
	e.BooksAdded(context.Background(), 1, 7)
	if len(got) != 2 || got[0][0] != 5 || got[1][0] != 6 {
		t.Errorf("queued = %v, want [[5] [6]]", got)
	}
	if len(inner.added) != 4 {
		t.Errorf("forwarded %d BooksAdded calls, want 4", len(inner.added))
	}
}

type memSettingsStore struct{ s domain.Settings }

func (m *memSettingsStore) Load(context.Context) (domain.Settings, error) { return m.s, nil }
func (m *memSettingsStore) Save(_ context.Context, s domain.Settings) error {
	m.s = s
	return nil
}

// A85: the decorator's switch is the typed metadata.autoEnrichNewBooks
// setting, as run.go wires it (settings.Service.AutoEnrichNewBooks).
func TestAutoEnrichEventsFollowTheMetadataSetting(t *testing.T) {
	store := &memSettingsStore{s: domain.DefaultSettings()}
	svc := settings.New(store)
	queued := 0
	e := &autoEnrichEvents{
		Events:  &recEvents{},
		enabled: svc.AutoEnrichNewBooks,
		queue:   func(context.Context, []int64) error { queued++; return nil },
	}
	ctx := context.Background()

	e.BooksAdded(ctx, 1, 1)
	if queued != 0 {
		t.Fatalf("queued = %d with the default (off) setting, want 0", queued)
	}

	on := domain.DefaultSettings()
	on.Metadata.AutoEnrichNewBooks = true
	if err := svc.Update(ctx, on); err != nil {
		t.Fatal(err)
	}
	e.BooksAdded(ctx, 1, 2)
	if queued != 1 {
		t.Fatalf("queued = %d after enabling, want 1", queued)
	}

	if err := svc.Update(ctx, domain.DefaultSettings()); err != nil {
		t.Fatal(err)
	}
	e.BooksAdded(ctx, 1, 3)
	if queued != 1 {
		t.Fatalf("queued = %d after disabling, want still 1", queued)
	}
}
