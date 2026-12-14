package postgres_test

import (
	"context"
	"testing"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

func TestVisibleBookLibraries(t *testing.T) {
	pool := postgres.TestPool(t)
	ctx := context.Background()
	libs := postgres.NewLibraryStore(pool)
	mk := func(name string) int64 {
		id, err := libs.Create(ctx, postgres.CreateLibraryParams{Name: name, Paths: []string{"/" + name}, OrganizationMode: domain.ModeAutoDetect})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	l1, l2 := mk("one"), mk("two")
	var a, b, c int64
	for lib, dst := range map[int64]*int64{l1: &a, l2: &b} {
		if err := pool.QueryRow(ctx, `INSERT INTO books (library_id) VALUES ($1) RETURNING id`, lib).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	if err := pool.QueryRow(ctx, `INSERT INTO books (library_id, deleted) VALUES ($1, true) RETURNING id`, l1).Scan(&c); err != nil {
		t.Fatal(err)
	}

	s := postgres.NewBookStore(pool)
	resolve := func(user *domain.User, ids ...int64) map[int64]int64 {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		got, err := s.VisibleBookLibraries(ctx, tx, user, ids)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	admin := resolve(&domain.User{Admin: true}, a, b, c, 999_999_999, a)
	if len(admin) != 2 || admin[a] != l1 || admin[b] != l2 {
		t.Errorf("admin sees %v, want a and b only (deleted and unknown are absent)", admin)
	}
	member := resolve(&domain.User{LibraryIDs: []int64{l1}}, a, b, c)
	if len(member) != 1 || member[a] != l1 {
		t.Errorf("member of library 1 sees %v, want only a", member)
	}
	if got := resolve(&domain.User{LibraryIDs: []int64{l1}}); len(got) != 0 {
		t.Errorf("no ids resolved to %v", got)
	}
}
