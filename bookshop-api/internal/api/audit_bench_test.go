package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// AC-W4-5: the login p95 increase caused by audit inserts is <= 5 ms.
//
// Audit work on the login path is one Append (one hash-chained, indexed insert
// under the advisory xact lock). Chain verification is never inline; the
// counting store below asserts Verify/Purge/List are never called.
const auditLoginBudget = 5 * time.Millisecond

// loginAuditProbe delegates to a real store and counts calls by kind.
type loginAuditProbe struct {
	inner                         auditlog.Store
	appends, verifies, purges, ls atomic.Int64
}

func (p *loginAuditProbe) Append(ctx context.Context, e auditlog.Entry) (int64, error) {
	p.appends.Add(1)
	return p.inner.Append(ctx, e)
}
func (p *loginAuditProbe) Verify(ctx context.Context) (*int64, error) {
	p.verifies.Add(1)
	return p.inner.Verify(ctx)
}
func (p *loginAuditProbe) Purge(ctx context.Context, t time.Time) (int64, error) {
	p.purges.Add(1)
	return p.inner.Purge(ctx, t)
}
func (p *loginAuditProbe) List(ctx context.Context, f auditlog.Filter, pg auditlog.Page) ([]auditlog.Entry, int64, error) {
	p.ls.Add(1)
	return p.inner.List(ctx, f, pg)
}

// noopAudit is the log-only baseline: the audit() helper still runs, but
// nothing is stored.
type noopAudit struct{}

func (noopAudit) Append(context.Context, auditlog.Entry) (int64, error) { return 0, nil }
func (noopAudit) Verify(context.Context) (*int64, error)                { return nil, nil }
func (noopAudit) Purge(context.Context, time.Time) (int64, error)       { return 0, nil }
func (noopAudit) List(context.Context, auditlog.Filter, auditlog.Page) ([]auditlog.Entry, int64, error) {
	return nil, 0, nil
}

func pct(sorted []time.Duration, p float64) time.Duration {
	idx := max(int(float64(len(sorted))*p+0.5)-1, 0)
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func sortedCopy(d []time.Duration) []time.Duration {
	c := append([]time.Duration(nil), d...)
	slices.Sort(c)
	return c
}

// loginOnce issues one login from a distinct client address and username, so
// neither the per-IP nor the per-username limiter engages.
func loginOnce(t testing.TB, h http.Handler, n int, user string) time.Duration {
	body, _ := json.Marshal(map[string]any{"username": user, "password": "benchpassword"})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = fmt.Sprintf("10.%d.%d.%d:4000", (n>>16)&255, (n>>8)&255, n&255)
	rec := httptest.NewRecorder()
	start := time.Now()
	h.ServeHTTP(rec, req)
	d := time.Since(start)
	if rec.Code != http.StatusOK {
		t.Fatalf("login %s = %d: %s", user, rec.Code, rec.Body)
	}
	return d
}

func TestAuditLoginOverhead(t *testing.T) {
	if testing.Short() {
		t.Skip("benchmark-style test; skipped under -short")
	}
	const warm, n = 30, 200

	// Every newServerFull truncates the database, so build both routers first
	// and seed users afterwards. The probe wraps a real PGStore on its own pool.
	base := newServerFull(t, nil, nil, nil, noopAudit{})
	pool := openBenchPool(t)
	probe := &loginAuditProbe{inner: auditlog.NewStore(pool)}
	audited := newServerFull(t, nil, nil, nil, probe)

	total := warm + n
	seedLoginUsers(t, pool, total)

	var withAudit, logOnly []time.Duration
	for i := range total {
		user := fmt.Sprintf("bench%d", i)
		// Interleave, alternating which side goes first, so drift and cache
		// warmth hit both sides equally. Distinct IP per request.
		first, second := audited.handler, base.handler
		firstIsAudit := i%2 == 0
		if !firstIsAudit {
			first, second = second, first
		}
		d1 := loginOnce(t, first, 2*i, user)
		d2 := loginOnce(t, second, 2*i+1, user)
		if i < warm {
			continue
		}
		if firstIsAudit {
			withAudit, logOnly = append(withAudit, d1), append(logOnly, d2)
		} else {
			withAudit, logOnly = append(withAudit, d2), append(logOnly, d1)
		}
	}

	// Structural: each audited login is exactly one Append; chain verification,
	// purge, and listing never run inline.
	if got := probe.appends.Load(); got != int64(total) {
		t.Errorf("audited Append calls = %d, want %d (one per login)", got, total)
	}
	if v, p, l := probe.verifies.Load(), probe.purges.Load(), probe.ls.Load(); v != 0 || p != 0 || l != 0 {
		t.Errorf("login path called Verify=%d Purge=%d List=%d, want 0 (verification is never inline)", v, p, l)
	}
	if _, rows, err := probe.inner.List(context.Background(),
		auditlog.Filter{Action: auditlog.ActionLoginSuccess}, auditlog.Page{Limit: 1}); err != nil || rows != int64(total) {
		t.Errorf("LOGIN_SUCCESS rows = %d (err %v), want %d: log-only side must store nothing", rows, err, total)
	}

	a, b := sortedCopy(withAudit), sortedCopy(logOnly)
	delta := pct(a, 0.95) - pct(b, 0.95)
	t.Logf("with audit : p50=%v p95=%v (n=%d)", pct(a, 0.50), pct(a, 0.95), len(a))
	t.Logf("log-only   : p50=%v p95=%v (n=%d)", pct(b, 0.50), pct(b, 0.95), len(b))
	t.Logf("delta p50=%v p95=%v budget=%v", pct(a, 0.50)-pct(b, 0.50), delta, auditLoginBudget)
	if raceBuild {
		t.Logf("race build: latency budget not asserted (delta p95=%v, budget=%v); CI asserts it in a non-race step", delta, auditLoginBudget)
		return
	}
	if delta > auditLoginBudget {
		t.Errorf("login p95 overhead from audit = %v, want <= %v", delta, auditLoginBudget)
	}
}

// openBenchPool opens a pool on the test database WITHOUT truncating it.
func openBenchPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; run scripts/test-db.sh to start one")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := postgres.Connect(ctx, postgres.Options{
		URL: url, MaxConns: 4, MinConns: 1, StatementTimeout: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("connect to test database: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func seedLoginUsers(t *testing.T, pool *pgxpool.Pool, n int) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("benchpassword"), bcryptTestCost)
	if err != nil {
		t.Fatal(err)
	}
	users := postgres.NewUserStore(pool)
	for i := range n {
		if _, err := users.Create(context.Background(), postgres.CreateParams{
			Username: fmt.Sprintf("bench%d", i), PasswordHash: string(hash),
		}); err != nil {
			t.Fatal(err)
		}
	}
}
