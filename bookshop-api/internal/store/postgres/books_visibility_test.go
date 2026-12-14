package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// T006 (red until T007): every read site that bypasses visibleBooks must exclude
// a hidden duplicate copy (FR-020..FR-022). K1..K7 are the bypass sites of
// research R-2. The health file count is the deliberate exception (FR-036).
//
// Seed: library with a keeper, a hidden copy (duplicate_of = keeper) and a
// second hidden copy whose only file is missing (for the BooksWithoutFiles read).

type visSeed struct {
	pool                    *pgxpool.Pool
	lib                     int64
	keeper, hidden, hiddenM int64
}

func newVisSeed(t *testing.T) *visSeed {
	t.Helper()
	ctx := context.Background()
	pool := postgres.TestPool(t)
	lib, err := postgres.NewLibraryStore(pool).Create(ctx, postgres.CreateLibraryParams{
		Name: "vis", Paths: []string{"/books"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	books := postgres.NewBookStore(pool)
	add := func(title string) int64 {
		id, err := books.InsertBook(ctx, postgres.NewBook{
			LibraryID: lib, Metadata: domain.BookMetadata{Title: title},
			Files: []postgres.NewFile{{
				SubPath: title + ".epub", FileName: title + ".epub", FileType: domain.FileTypeEPUB,
				SizeBytes: 1, ModifiedAt: time.Unix(1_700_000_000, 0).UTC(),
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	s := &visSeed{pool: pool, lib: lib, keeper: add("Keeper"), hidden: add("Hidden"), hiddenM: add("HiddenMissing")}
	for _, id := range []int64{s.hidden, s.hiddenM} {
		if _, err := pool.Exec(ctx, `UPDATE books SET duplicate_of = $2, duplicate_hidden_at = now() WHERE id = $1`, id, s.keeper); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE book_files SET missing = true WHERE book_id = $1`, s.hiddenM); err != nil {
		t.Fatal(err)
	}
	return s
}

// finishedTask creates a task row (ledger FK) and completes it so it never
// counts as the single active refresh task.
func (s *visSeed) finishedTask(t *testing.T, id string) {
	t.Helper()
	ts := postgres.NewTaskStore(s.pool)
	if err := ts.Create(context.Background(), id, domain.TaskTypeMetadataRefresh, nil); err != nil {
		t.Fatal(err)
	}
	if err := ts.Finish(context.Background(), id, domain.TaskCompleted, nil); err != nil {
		t.Fatal(err)
	}
}

func TestVisibleBooksHidden(t *testing.T) {
	s := newVisSeed(t)
	ctx := context.Background()
	admin := &domain.User{ID: 1, Username: "admin", Admin: true}

	t.Run("K1 library book count", func(t *testing.T) {
		n, err := postgres.NewLibraryStore(s.pool).BookCount(ctx, s.lib)
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("BookCount = %d, want 1 (hidden copies excluded)", n)
		}
	})

	t.Run("K2 book counts per library", func(t *testing.T) {
		m, err := postgres.NewLibraryStore(s.pool).BookCounts(ctx, []int64{s.lib})
		if err != nil {
			t.Fatal(err)
		}
		if m[s.lib] != 1 {
			t.Fatalf("BookCounts[lib] = %d, want 1 (hidden copies excluded)", m[s.lib])
		}
	})

	t.Run("K3 health file count keeps hidden files (FR-036)", func(t *testing.T) {
		total, _, err := postgres.NewLibraryStore(s.pool).FileStats(ctx, s.lib)
		if err != nil {
			t.Fatal(err)
		}
		// keeper + hidden present files; the missing one is excluded by NOT bf.missing.
		if total != 2 {
			t.Fatalf("FileStats total = %d, want 2 (files of hidden copies still exist)", total)
		}
	})

	t.Run("K4 books without files keeps hidden (A35) and random ids hide them", func(t *testing.T) {
		books := postgres.NewBookStore(s.pool)
		ids, err := books.BooksWithoutFiles(ctx, s.lib)
		if err != nil {
			t.Fatal(err)
		}
		// A35: the orphan soft-delete path must see hidden copies.
		if !slices.Contains(ids, s.hiddenM) {
			t.Fatalf("BooksWithoutFiles omitted hidden copy %d whose files are all missing (A35)", s.hiddenM)
		}
		rnd, err := books.Random(ctx, admin, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range rnd {
			if b.ID == s.hidden || b.ID == s.hiddenM {
				t.Fatalf("Random returned hidden copy %d", b.ID)
			}
		}
	})

	t.Run("K5 proposals", func(t *testing.T) {
		ps := postgres.NewProposalStore(s.pool)
		now := time.Now().UTC()
		err := postgres.NewDB(s.pool).WithTx(ctx, func(tx postgres.Tx) error {
			for _, id := range []int64{s.keeper, s.hidden} {
				if _, err := ps.UpsertProposalTx(ctx, tx.Tx, domain.Proposal{
					BookID: id, Provider: "openlibrary", ExternalID: "OL1M", MatchScore: 90,
					Fields: []domain.ProposalField{{
						Field: "description", Current: json.RawMessage(`null`), Proposed: json.RawMessage(`"A fox."`),
						CurrentSource: "EMBEDDED", BaseHash: "h1",
					}},
					ExpiresAt: now.Add(time.Hour),
				}); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		rows, total, err := ps.ListProposals(ctx, s.pool, admin, postgres.ProposalFilter{}, postgres.ProposalSortScore, true, now, 50, 0)
		if err != nil {
			t.Fatal(err)
		}
		if total != 1 || len(rows) != 1 || rows[0].BookID != s.keeper {
			t.Fatalf("ListProposals total=%d rows=%d, want only the keeper's proposal", total, len(rows))
		}
		var hiddenPID int64
		if err := s.pool.QueryRow(ctx, `SELECT id FROM metadata_proposals WHERE book_id = $1`, s.hidden).Scan(&hiddenPID); err != nil {
			t.Fatal(err)
		}
		if _, err := ps.ProposalByID(ctx, s.pool, admin, hiddenPID, now); !errors.Is(err, postgres.ErrNotFound) {
			t.Fatalf("ProposalByID(hidden copy) err = %v, want ErrNotFound", err)
		}
	})

	t.Run("K6a refresh items insert", func(t *testing.T) {
		s.finishedTask(t, "vis-k6a")
		led := postgres.NewRefreshLedger(s.pool)
		var n int64
		err := postgres.NewDB(s.pool).WithTx(ctx, func(tx postgres.Tx) error {
			var err error
			n, err = led.InsertRefreshItemsTx(ctx, tx.Tx, "vis-k6a", nil, postgres.RefreshScope{LibraryID: &s.lib})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("InsertRefreshItemsTx inserted %d rows, want 1 (keeper only)", n)
		}
	})

	t.Run("K6b refresh outcome counts", func(t *testing.T) {
		s.finishedTask(t, "vis-k6b")
		for _, id := range []int64{s.keeper, s.hidden} {
			if _, err := s.pool.Exec(ctx, `INSERT INTO metadata_refresh_items (task_id, book_id) VALUES ('vis-k6b', $1)`, id); err != nil {
				t.Fatal(err)
			}
		}
		counts, err := postgres.NewRefreshLedger(s.pool).RefreshOutcomeCounts(ctx, "vis-k6b", nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := counts[domain.RefreshPending]; got != 1 {
			t.Fatalf("RefreshOutcomeCounts pending = %d, want 1 (hidden copy excluded)", got)
		}
	})

	// K7: enrich readItem is unexported; it is reached through the exported
	// Service.ProcessItem. A hidden copy must read as "not found" (outcome FAILED,
	// no library resolved) exactly like a soft-deleted book. An empty provider
	// registry keeps a leak an assertion failure (NO_MATCH) rather than a network call.
	t.Run("K7 enrich readItem via ProcessItem", func(t *testing.T) {
		s.finishedTask(t, "vis-k7")
		if _, err := s.pool.Exec(ctx, `INSERT INTO metadata_refresh_items (task_id, book_id) VALUES ('vis-k7', $1)`, s.hidden); err != nil {
			t.Fatal(err)
		}
		mgr := provider.NewManager(provider.ManagerOptions{
			Settings: provider.SettingsFunc(func(context.Context) (provider.Settings, error) {
				return provider.Settings{}, nil
			}),
		})
		reg, err := mgr.Registry(ctx)
		if err != nil {
			t.Fatal(err)
		}
		svc := &enrich.Service{
			DB: postgres.NewDB(s.pool), Store: postgres.NewBookStore(s.pool), Providers: mgr,
			Ledger: postgres.NewRefreshLedger(s.pool), Proposals: postgres.NewProposalStore(s.pool),
		}
		res, err := svc.ProcessItem(ctx, enrich.ItemInput{TaskID: "vis-k7", BookID: s.hidden, Registry: reg})
		if err != nil {
			t.Fatal(err)
		}
		if res.Outcome != domain.RefreshFailed || res.LibraryID != 0 {
			t.Fatalf("ProcessItem(hidden copy) = outcome %v library %d, want FAILED and no library (not found)", res.Outcome, res.LibraryID)
		}
	})
}
