package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
)

func rsFixture(t *testing.T, pool *pgxpool.Pool, users int, books int) (userIDs, bookIDs []int64) {
	t.Helper()
	ctx := context.Background()
	for i := range users {
		id, err := NewUserStore(pool).Create(ctx, CreateParams{
			Username: "rs-user-" + string(rune('a'+i)), PasswordHash: "x",
		})
		if err != nil {
			t.Fatalf("create user: %v", err)
		}
		userIDs = append(userIDs, id)
	}
	libID, err := NewLibraryStore(pool).Create(ctx, CreateLibraryParams{
		Name: "lib", Paths: []string{"/books"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	bs := NewBookStore(pool)
	for i := range books {
		id, err := bs.InsertBook(ctx, NewBook{
			LibraryID: libID,
			Metadata:  domain.BookMetadata{Title: "rs-book-" + string(rune('a'+i))},
		})
		if err != nil {
			t.Fatalf("insert book: %v", err)
		}
		bookIDs = append(bookIDs, id)
	}
	return userIDs, bookIDs
}

func rsRowCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM user_book_status`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestReadStatusSetAndUnreadDeletesRow(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	s := NewReadStatusStore(pool)
	u, b := rsFixture(t, pool, 1, 1)

	got, err := s.StatusesFor(ctx, u[0], b)
	if err != nil {
		t.Fatal(err)
	}
	if got[b[0]] != ReadStatusUnread {
		t.Errorf("default = %q, want UNREAD", got[b[0]])
	}

	for _, st := range []ReadStatus{ReadStatusReading, ReadStatusRead, ReadStatusReading} {
		if err := s.SetStatus(ctx, u[0], b[0], st); err != nil {
			t.Fatalf("set %s: %v", st, err)
		}
		got, _ = s.StatusesFor(ctx, u[0], b)
		if got[b[0]] != st {
			t.Errorf("after set = %q, want %q", got[b[0]], st)
		}
		if n := rsRowCount(t, pool); n != 1 {
			t.Errorf("rows = %d, want 1 (upsert, not insert)", n)
		}
	}

	if err := s.SetStatus(ctx, u[0], b[0], ReadStatusUnread); err != nil {
		t.Fatal(err)
	}
	if n := rsRowCount(t, pool); n != 0 {
		t.Errorf("rows after UNREAD = %d, want 0", n)
	}
	// Clearing when nothing is stored is not an error.
	if err := s.SetStatus(ctx, u[0], b[0], ReadStatusUnread); err != nil {
		t.Errorf("UNREAD on absent row: %v", err)
	}
}

func TestReadStatusRejectsInvalidAndUnknownBook(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	s := NewReadStatusStore(pool)
	u, b := rsFixture(t, pool, 1, 1)

	if err := s.SetStatus(ctx, u[0], b[0], ReadStatus("FINISHED")); err == nil {
		t.Error("invalid status accepted")
	}
	if err := s.SetStatus(ctx, u[0], 999999, ReadStatusRead); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown book err = %v, want ErrNotFound", err)
	}
	if n := rsRowCount(t, pool); n != 0 {
		t.Errorf("rows = %d, want 0", n)
	}
}

func TestReadStatusIsolatedPerUser(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	s := NewReadStatusStore(pool)
	u, b := rsFixture(t, pool, 2, 3)

	if err := s.SetStatus(ctx, u[0], b[0], ReadStatusRead); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(ctx, u[0], b[1], ReadStatusReading); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(ctx, u[1], b[0], ReadStatusReading); err != nil {
		t.Fatal(err)
	}

	a, err := s.StatusesFor(ctx, u[0], b)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]ReadStatus{b[0]: ReadStatusRead, b[1]: ReadStatusReading, b[2]: ReadStatusUnread}
	if len(a) != len(want) {
		t.Errorf("user A map = %v, want %v", a, want)
	}
	for id, st := range want {
		if a[id] != st {
			t.Errorf("user A book %d = %q, want %q", id, a[id], st)
		}
	}

	c, _ := s.StatusesFor(ctx, u[1], b)
	if c[b[0]] != ReadStatusReading || c[b[1]] != ReadStatusUnread {
		t.Errorf("user B = %v, want b0 READING, b1 UNREAD", c)
	}

	// Clearing one user's status leaves the other's alone.
	if err := s.SetStatus(ctx, u[1], b[0], ReadStatusUnread); err != nil {
		t.Fatal(err)
	}
	a, _ = s.StatusesFor(ctx, u[0], b)
	if a[b[0]] != ReadStatusRead {
		t.Errorf("user A lost status after user B cleared theirs: %q", a[b[0]])
	}
}

func TestReadStatusesForEmptyInput(t *testing.T) {
	pool := TestPool(t)
	got, err := NewReadStatusStore(pool).StatusesFor(context.Background(), 1, nil)
	if err != nil || len(got) != 0 {
		t.Errorf("StatusesFor(nil) = %v, %v; want empty, nil", got, err)
	}
}

func TestReadStatusRowsCascade(t *testing.T) {
	pool := TestPool(t)
	ctx := context.Background()
	s := NewReadStatusStore(pool)
	u, b := rsFixture(t, pool, 2, 2)

	for _, uid := range u {
		for _, bid := range b {
			if err := s.SetStatus(ctx, uid, bid, ReadStatusRead); err != nil {
				t.Fatal(err)
			}
		}
	}
	if n := rsRowCount(t, pool); n != 4 {
		t.Fatalf("rows = %d, want 4", n)
	}

	// Deleting a book removes its rows for every user.
	if _, err := pool.Exec(ctx, `DELETE FROM books WHERE id = $1`, b[0]); err != nil {
		t.Fatal(err)
	}
	if n := rsRowCount(t, pool); n != 2 {
		t.Errorf("rows after book delete = %d, want 2", n)
	}

	// Deleting a user removes all of that user's rows.
	if err := NewUserStore(pool).Delete(ctx, u[0]); err != nil {
		t.Fatal(err)
	}
	if n := rsRowCount(t, pool); n != 1 {
		t.Errorf("rows after user delete = %d, want 1", n)
	}
	got, _ := s.StatusesFor(ctx, u[1], b[1:])
	if got[b[1]] != ReadStatusRead {
		t.Errorf("surviving user's status = %q, want READ", got[b[1]])
	}
}
