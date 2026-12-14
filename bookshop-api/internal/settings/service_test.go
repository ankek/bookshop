package settings

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// fakeStore counts reads and writes so the cache can be observed rather than
// assumed.
type fakeStore struct {
	mu     sync.Mutex
	value  domain.Settings
	loads  int
	saves  int
	loadEr error
	saveEr error
}

func (f *fakeStore) Load(context.Context) (domain.Settings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loads++
	if f.loadEr != nil {
		return domain.Settings{}, f.loadEr
	}
	return f.value, nil
}

func (f *fakeStore) Save(_ context.Context, s domain.Settings) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saves++
	if f.saveEr != nil {
		return f.saveEr
	}
	f.value = s
	return nil
}

func (f *fakeStore) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.loads, f.saves
}

// newAt builds a service whose clock the test controls, so TTL behavior is
// asserted without sleeping.
func newAt(store Store, now *time.Time) *Service {
	s := New(store)
	s.now = func() time.Time { return *now }
	return s
}

// The sign-in screen reads the public subset on every anonymous visit. It must
// not become one query per visitor.
func TestGetCachesWithinTTL(t *testing.T) {
	clock := time.Now()
	store := &fakeStore{value: domain.Settings{AppName: "Cached", DefaultPageSize: 20}}
	svc := newAt(store, &clock)

	for range 5 {
		got, err := svc.Get(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if got.AppName != "Cached" {
			t.Fatalf("AppName = %q, want Cached", got.AppName)
		}
	}

	if loads, _ := store.counts(); loads != 1 {
		t.Errorf("loads = %d, want 1: reads after the first must come from cache", loads)
	}
}

func TestGetReloadsAfterTTL(t *testing.T) {
	clock := time.Now()
	store := &fakeStore{value: domain.Settings{AppName: "First", DefaultPageSize: 20}}
	svc := newAt(store, &clock)

	if _, err := svc.Get(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Another replica changes the value; this process only learns of it when
	// its own entry expires.
	store.mu.Lock()
	store.value.AppName = "Second"
	store.mu.Unlock()

	if got, _ := svc.Get(context.Background()); got.AppName != "First" {
		t.Errorf("within TTL AppName = %q, want the cached First", got.AppName)
	}

	clock = clock.Add(DefaultTTL + time.Second)

	if got, _ := svc.Get(context.Background()); got.AppName != "Second" {
		t.Errorf("after TTL AppName = %q, want the reloaded Second", got.AppName)
	}
	if loads, _ := store.counts(); loads != 2 {
		t.Errorf("loads = %d, want 2", loads)
	}
}

// A load failure is reported, not papered over: a server that renders defaults
// because the database is unreachable claims to be healthy when it is not.
func TestGetReportsLoadFailure(t *testing.T) {
	clock := time.Now()
	boom := errors.New("database unreachable")
	svc := newAt(&fakeStore{loadEr: boom}, &clock)

	got, err := svc.Get(context.Background())
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if want := domain.DefaultSettings(); !reflect.DeepEqual(got, want) {
		t.Errorf("on failure returned %+v, want the defaults %+v", got, want)
	}
}

// An administrator's save must be visible to the next request from this
// process immediately, without waiting out the TTL.
func TestUpdateRefreshesCacheImmediately(t *testing.T) {
	clock := time.Now()
	store := &fakeStore{value: domain.DefaultSettings()}
	svc := newAt(store, &clock)

	if _, err := svc.Get(context.Background()); err != nil {
		t.Fatal(err)
	}

	next := domain.Settings{AppName: "Renamed", DefaultPageSize: 50}
	if err := svc.Update(context.Background(), next); err != nil {
		t.Fatal(err)
	}

	got, err := svc.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, next) {
		t.Errorf("Get after Update = %+v, want %+v", got, next)
	}
	if loads, saves := store.counts(); loads != 1 || saves != 1 {
		t.Errorf("loads/saves = %d/%d, want 1/1: Update should refresh the cache, not invalidate it",
			loads, saves)
	}
}

// A failed write must leave readers seeing what is actually stored, not the
// value the administrator tried and failed to set.
func TestUpdateDoesNotCacheAFailedSave(t *testing.T) {
	clock := time.Now()
	boom := errors.New("disk full")
	store := &fakeStore{value: domain.Settings{AppName: "Stored", DefaultPageSize: 20}, saveEr: boom}
	svc := newAt(store, &clock)

	err := svc.Update(context.Background(), domain.Settings{AppName: "Never", DefaultPageSize: 99})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}

	got, err := svc.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.AppName != "Stored" {
		t.Errorf("AppName = %q, want the stored value to survive a failed save", got.AppName)
	}
}

func TestInvalidateForcesReload(t *testing.T) {
	clock := time.Now()
	store := &fakeStore{value: domain.DefaultSettings()}
	svc := newAt(store, &clock)

	if _, err := svc.Get(context.Background()); err != nil {
		t.Fatal(err)
	}
	svc.Invalidate()
	if _, err := svc.Get(context.Background()); err != nil {
		t.Fatal(err)
	}

	if loads, _ := store.counts(); loads != 2 {
		t.Errorf("loads = %d, want 2", loads)
	}
}

// The cache is shared by every request goroutine. Run under -race.
func TestConcurrentGetAndUpdate(t *testing.T) {
	clock := time.Now()
	store := &fakeStore{value: domain.DefaultSettings()}
	svc := newAt(store, &clock)

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			if i%4 == 0 {
				_ = svc.Update(context.Background(),
					domain.Settings{AppName: "Concurrent", DefaultPageSize: 30})
				return
			}
			if _, err := svc.Get(context.Background()); err != nil {
				t.Errorf("Get: %v", err)
			}
		})
	}
	wg.Wait()
}

// The job and audit defaults are what a fresh install runs with (A23): both
// periodic jobs off, 30-day deleted-books window, 24 h rescan, 365-day audit.
func TestDefaultSettingsJobsAndAudit(t *testing.T) {
	d := domain.DefaultSettings()
	if d.Jobs.DeletedBooksCleanup.Enabled || d.Jobs.LibraryRescan.Enabled {
		t.Error("periodic jobs must be disabled by default")
	}
	if d.Jobs.DeletedBooksCleanup.RetentionDays != 30 || d.Jobs.LibraryRescan.IntervalHours != 24 ||
		d.Audit.RetentionDays != 365 {
		t.Errorf("defaults = %+v", d)
	}
}

// The new nested values travel through Update and the cache unchanged.
func TestUpdateCachesJobsAndAudit(t *testing.T) {
	clock := time.Now()
	store := &fakeStore{value: domain.DefaultSettings()}
	svc := newAt(store, &clock)

	next := domain.DefaultSettings()
	next.Jobs.LibraryRescan = domain.LibraryRescanSettings{Enabled: true, IntervalHours: 6}
	next.Audit.RetentionDays = 90
	if err := svc.Update(context.Background(), next); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, next) {
		t.Errorf("Get = %+v, want %+v", got, next)
	}
}

func TestMetadataAccessors(t *testing.T) {
	clock := time.Now()
	in := domain.DefaultSettings()
	in.Metadata.AutoEnrichNewBooks = true
	in.Metadata.Providers[0].Enabled = false
	in.Metadata.Providers[1].APIKey = "k"
	in.Metadata.Providers[1].RateLimitPerSec = 3
	svc := newAt(&fakeStore{value: in}, &clock)
	ctx := context.Background()

	if !svc.AutoEnrichNewBooks(ctx) {
		t.Error("AutoEnrichNewBooks = false, want true")
	}
	ps, err := svc.ProviderSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ol, _ := ps.Lookup("openlibrary")
	gb, _ := ps.Lookup("googlebooks")
	if ol.Enabled || gb.APIKey != "k" || gb.RateLimitPerSec != 3 || !gb.Enabled {
		t.Errorf("provider settings = %+v", ps)
	}
}

// A failed read turns auto-enrich off rather than failing the caller.
func TestAutoEnrichNewBooksOffOnLoadFailure(t *testing.T) {
	clock := time.Now()
	svc := newAt(&fakeStore{loadEr: errors.New("down")}, &clock)
	if svc.AutoEnrichNewBooks(context.Background()) {
		t.Error("AutoEnrichNewBooks = true on a load failure")
	}
}
