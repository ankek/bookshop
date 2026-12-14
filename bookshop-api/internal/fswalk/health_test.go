package fswalk

import (
	"reflect"
	"sync"
	"testing"
)

func sampleStats(n int) Stats {
	return Stats{Followed: n, Escaped: 1, Loops: 2, Dangling: 3,
		Items: []Item{{Path: "a", Reason: ReasonDangling}, {Path: "b", Reason: ReasonLoop}}}
}

func TestHealthStoreSetGet(t *testing.T) {
	var h HealthStore
	want := sampleStats(7)
	h.Set(1, want)
	if got := h.Get(1); !reflect.DeepEqual(got, want) {
		t.Fatalf("Get(1) = %+v, want %+v", got, want)
	}
}

func TestHealthStoreZeroValueGet(t *testing.T) {
	var h HealthStore
	got := h.Get(42)
	if got.Followed != 0 || got.Escaped != 0 || got.Loops != 0 || got.Dangling != 0 || len(got.Items) != 0 {
		t.Fatalf("zero-value Get = %+v, want zero Stats", got)
	}
}

func TestHealthStoreOverwrite(t *testing.T) {
	var h HealthStore
	h.Set(1, sampleStats(1))
	h.Set(1, sampleStats(2))
	if got := h.Get(1).Followed; got != 2 {
		t.Fatalf("Followed = %d, want 2 after overwrite", got)
	}
}

func TestHealthStoreIsolatesLibraries(t *testing.T) {
	var h HealthStore
	h.Set(1, sampleStats(1))
	h.Set(2, sampleStats(2))
	if h.Get(1).Followed != 1 || h.Get(2).Followed != 2 {
		t.Fatalf("libraries bleed: %+v %+v", h.Get(1), h.Get(2))
	}
}

func TestHealthStoreDelete(t *testing.T) {
	var h HealthStore
	h.Set(1, sampleStats(1))
	h.Set(2, sampleStats(2))
	h.Delete(1)
	h.Delete(99) // unknown id is a no-op
	if got := h.Get(1); got.Followed != 0 || len(got.Items) != 0 {
		t.Fatalf("Get(1) after Delete = %+v, want zero", got)
	}
	if h.Get(2).Followed != 2 {
		t.Fatalf("Delete(1) disturbed library 2: %+v", h.Get(2))
	}
}

func TestHealthStoreCopiesItems(t *testing.T) {
	var h HealthStore
	in := sampleStats(1)
	h.Set(1, in)
	in.Items[0].Path = "mutated-by-caller"
	got := h.Get(1)
	if len(got.Items) != 2 {
		t.Fatalf("Items = %v, want 2 stored items", got.Items)
	}
	if got.Items[0].Path != "a" {
		t.Fatalf("Set kept caller's slice: %q", got.Items[0].Path)
	}
	got.Items[0].Path = "mutated-by-reader"
	if h.Get(1).Items[0].Path != "a" {
		t.Fatal("Get returned the stored slice")
	}
}

func TestHealthStoreConcurrent(t *testing.T) {
	var h HealthStore
	const ids, rounds = 8, 200
	var wg sync.WaitGroup
	for id := int64(1); id <= ids; id++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range rounds {
				h.Set(id, sampleStats(int(id)))
			}
		}()
		go func() {
			defer wg.Done()
			for i := range rounds {
				_ = h.Get(id)
				if i%50 == 0 {
					h.Delete(id + 100)
				}
			}
		}()
	}
	wg.Wait()
	for id := int64(1); id <= ids; id++ {
		if got := h.Get(id).Followed; got != int(id) {
			t.Errorf("Get(%d).Followed = %d, want %d", id, got, id)
		}
	}
}
