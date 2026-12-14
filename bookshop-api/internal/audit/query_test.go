package audit_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/audit"
)

type seed struct {
	action, actor string
	at            time.Time
}

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// seedEntries appends via Store.Append so the chain stays valid. Ids are
// assigned 1..n in order.
func seedEntries(t *testing.T, s audit.Store, in []seed) {
	t.Helper()
	for _, e := range in {
		if _, err := s.Append(context.Background(), audit.Entry{
			Action: e.action, Actor: e.actor, OccurredAt: e.at, RemoteAddr: "1.2.3.4",
			Details: map[string]any{"k": "v"},
		}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
}

func std() []seed {
	return []seed{
		{"auth.login", "Alice", t0},
		{"book.update", "bob", t0.Add(1 * time.Minute)},
		{"auth.login", "alice", t0.Add(2 * time.Minute)},
		{"user.create", "alicia", t0.Add(3 * time.Minute)},
		{"auth.logout", "Bob", t0.Add(3 * time.Minute)}, // same timestamp: tiebreak by id
	}
}

func ids(es []audit.Entry) []int64 {
	out := make([]int64, len(es))
	for i, e := range es {
		out[i] = e.ID
	}
	return out
}

func eq(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func list(t *testing.T, s audit.Store, f audit.Filter, p audit.Page) ([]audit.Entry, int64) {
	t.Helper()
	es, n, err := s.List(context.Background(), f, p)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	return es, n
}

func TestQueryDefaultSortNewestFirst(t *testing.T) {
	s, _ := newStore(t)
	seedEntries(t, s, std())
	es, n := list(t, s, audit.Filter{}, audit.Page{})
	if n != 5 || !eq(ids(es), []int64{5, 4, 3, 2, 1}) {
		t.Fatalf("got %v total %d", ids(es), n)
	}
	if es[0].Details["k"] != "v" || es[0].RemoteAddr != "1.2.3.4" || !es[4].OccurredAt.Equal(t0) {
		t.Fatalf("fields not populated: %+v", es[0])
	}
}

func TestQueryFilterAction(t *testing.T) {
	s, _ := newStore(t)
	seedEntries(t, s, std())
	es, n := list(t, s, audit.Filter{Action: "auth.login"}, audit.Page{})
	if n != 2 || !eq(ids(es), []int64{3, 1}) {
		t.Fatalf("single: %v %d", ids(es), n)
	}
	es, n = list(t, s, audit.Filter{Actions: []string{"auth.login", "user.create"}}, audit.Page{})
	if n != 3 || !eq(ids(es), []int64{4, 3, 1}) {
		t.Fatalf("repeated: %v %d", ids(es), n)
	}
	// Exact, not prefix.
	es, n = list(t, s, audit.Filter{Actions: []string{"auth"}}, audit.Page{})
	if n != 0 || len(es) != 0 {
		t.Fatalf("prefix matched: %v", ids(es))
	}
}

func TestQueryActorCaseInsensitiveExact(t *testing.T) {
	s, _ := newStore(t)
	seedEntries(t, s, std())
	es, n := list(t, s, audit.Filter{Actor: "ALICE"}, audit.Page{})
	if n != 2 || !eq(ids(es), []int64{3, 1}) {
		t.Fatalf("alice: %v %d", ids(es), n) // not alicia
	}
	_, n = list(t, s, audit.Filter{Actor: "ali"}, audit.Page{})
	if n != 0 {
		t.Fatalf("prefix matched: %d", n)
	}
	es, n = list(t, s, audit.Filter{Actor: "bob", Actions: []string{"auth.logout"}}, audit.Page{})
	if n != 1 || es[0].ID != 5 {
		t.Fatalf("combined: %v %d", ids(es), n)
	}
}

func TestQueryFromInclusiveToExclusive(t *testing.T) {
	s, _ := newStore(t)
	seedEntries(t, s, std())
	es, n := list(t, s, audit.Filter{From: t0.Add(time.Minute), To: t0.Add(3 * time.Minute)}, audit.Page{Sort: "occurredAt", Direction: "asc"})
	if n != 2 || !eq(ids(es), []int64{2, 3}) {
		t.Fatalf("[from,to): %v %d", ids(es), n)
	}
	_, n = list(t, s, audit.Filter{From: t0.Add(3 * time.Minute)}, audit.Page{})
	if n != 2 {
		t.Fatalf("from only: %d", n)
	}
	_, n = list(t, s, audit.Filter{To: t0}, audit.Page{})
	if n != 0 {
		t.Fatalf("to exclusive: %d", n)
	}
}

func TestQuerySortKeys(t *testing.T) {
	s, _ := newStore(t)
	seedEntries(t, s, std())
	cases := []struct {
		sort, dir string
		want      []int64
	}{
		{"occurredAt", "asc", []int64{1, 2, 3, 4, 5}},
		{"occurredAt", "desc", []int64{5, 4, 3, 2, 1}},
		// action: auth.login(1,3) auth.logout(5) book.update(2) user.create(4)
		{"action", "asc", []int64{1, 3, 5, 2, 4}},
		{"action", "desc", []int64{4, 2, 5, 3, 1}},
		// actor (case-insensitive): alice(1,3) alicia(4) bob(2,5)
		{"actor", "asc", []int64{1, 3, 4, 2, 5}},
		{"actor", "desc", []int64{5, 2, 4, 3, 1}},
	}
	for _, c := range cases {
		es, _ := list(t, s, audit.Filter{}, audit.Page{Sort: c.sort, Direction: c.dir})
		if !eq(ids(es), c.want) {
			t.Errorf("%s %s: got %v want %v", c.sort, c.dir, ids(es), c.want)
		}
	}
}

func TestQueryPagingAndTotal(t *testing.T) {
	s, _ := newStore(t)
	seedEntries(t, s, std())
	es, n := list(t, s, audit.Filter{}, audit.Page{Limit: 2, Offset: 2})
	if n != 5 || !eq(ids(es), []int64{3, 2}) {
		t.Fatalf("page 1: %v %d", ids(es), n)
	}
	es, n = list(t, s, audit.Filter{}, audit.Page{Limit: 2, Offset: 4})
	if n != 5 || !eq(ids(es), []int64{1}) {
		t.Fatalf("last page: %v %d", ids(es), n)
	}
	es, n = list(t, s, audit.Filter{}, audit.Page{Limit: 2, Offset: 10})
	if n != 5 || len(es) != 0 {
		t.Fatalf("past end: %v %d", ids(es), n)
	}
}

func TestQueryLimitCap(t *testing.T) {
	s, _ := newStore(t)
	seedEntries(t, s, std())
	es, _ := list(t, s, audit.Filter{}, audit.Page{Limit: 100000})
	if len(es) != 5 {
		t.Fatalf("got %d", len(es))
	}
	if audit.MaxLimit != 200 {
		t.Fatalf("MaxLimit = %d", audit.MaxLimit)
	}
}

func TestQueryInvalidSort(t *testing.T) {
	s, pool := newStore(t)
	seedEntries(t, s, std())
	bad := []audit.Page{
		{Sort: "details"},
		{Sort: "occurred_at"},
		{Sort: "id"},
		{Sort: "occurredAt; DROP TABLE audit_log"},
		{Sort: "action, (select 1)"},
		{Sort: "occurredAt", Direction: "desc; DROP TABLE audit_log"},
		{Sort: "occurredAt", Direction: "sideways"},
	}
	for _, p := range bad {
		_, _, err := s.List(context.Background(), audit.Filter{}, p)
		if !errors.Is(err, audit.ErrInvalidSort) {
			t.Errorf("%+v: err = %v, want ErrInvalidSort", p, err)
		}
	}
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_log`).Scan(&n); err != nil || n != 5 {
		t.Fatalf("table damaged: %d %v", n, err)
	}
}

func TestQueryInjectionInFilterValues(t *testing.T) {
	s, _ := newStore(t)
	seedEntries(t, s, std())
	es, n := list(t, s, audit.Filter{Actor: "x' OR '1'='1", Actions: []string{"a' OR 1=1 --"}}, audit.Page{})
	if n != 0 || len(es) != 0 {
		t.Fatalf("injection matched rows: %d", n)
	}
}

func TestQueryEmptyResult(t *testing.T) {
	s, _ := newStore(t)
	es, n := list(t, s, audit.Filter{}, audit.Page{})
	if es == nil || len(es) != 0 || n != 0 {
		t.Fatalf("want non-nil empty and 0, got %v (nil=%v) %d", es, es == nil, n)
	}
}
