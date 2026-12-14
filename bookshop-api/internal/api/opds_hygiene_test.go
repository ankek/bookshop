package api_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/bookshop-app/bookshop/internal/logtail"
)

// Secrets hygiene (SC-008, FR-032, architecture 11 and 14.7): the password an
// OPDS reader sends (the account password, spec 007) must appear in no audit
// row and no log line, in any form it travels in: as typed, and inside the
// base64 Basic token.

// captureLogs routes the default logger through logtail, as the running
// service does, and returns the ring plus the raw lines the wrapped handler
// wrote. Both are searched: the ring holds redacted lines, the buffer holds
// what redaction was given.
func captureLogs(t *testing.T) (*logtail.Ring, *syncBuffer) {
	t.Helper()
	raw := &syncBuffer{}
	ring := logtail.NewRing(logtail.DefaultCapacity)
	old := slog.Default()
	slog.SetDefault(slog.New(logtail.New(
		slog.NewJSONHandler(raw, &slog.HandlerOptions{Level: slog.LevelDebug}), ring, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return ring, raw
}

// syncBuffer is a bytes.Buffer safe for concurrent use: request goroutines
// and background jobs log through slog.Default while the test reads the
// captured lines, which raced on a plain bytes.Buffer under -race.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

// secretForms are the spellings of a password that must never be stored or
// logged.
func secretForms(user, password string) map[string]string {
	return map[string]string{
		"password as typed":  password,
		"Basic token":        base64.StdEncoding.EncodeToString([]byte(user + ":" + password)),
		"password as base64": base64.StdEncoding.EncodeToString([]byte(password)),
	}
}

// auditDump is every audit_log row, whole, as JSON text.
func (s *opdsServer) auditDump() string {
	s.t.Helper()
	rows, err := s.pool.Query(context.Background(), `SELECT row_to_json(a)::text FROM audit_log a`)
	if err != nil {
		s.t.Fatal(err)
	}
	defer rows.Close()
	var all []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			s.t.Fatal(err)
		}
		all = append(all, row)
	}
	if err := rows.Err(); err != nil {
		s.t.Fatal(err)
	}
	return strings.Join(all, "\n")
}

func TestOPDSSecretsHygiene(t *testing.T) {
	ring, raw := captureLogs(t)
	s := newOPDSServer(t)
	s.opdsReader("reader")

	const wrong = "zz-Wrong-Password-7654"

	// A wrong password first, then the right one, over the real router.
	s.wantUnauthorized(s.routerReq(http.MethodGet, opdsPath, basic("reader", wrong)), "the wrong password")
	s.wantUnauthorized(s.routerReq(http.MethodGet, opdsPath, basic("nobody", wrong)), "an unknown user")
	if rec := s.routerReq(http.MethodGet, opdsPath, login("reader")); rec.Code != http.StatusOK {
		t.Fatalf("the right password = %d %q, want 200", rec.Code, rec.Body)
	}
	s.wantReached(s.get(login("reader")), "the right password through the gate")

	if len(s.auditRows(actionOPDSAuthFailed)) < 2 {
		t.Fatalf("audit rows are missing, so the scan below proves nothing: failed=%d",
			len(s.auditRows(actionOPDSAuthFailed)))
	}

	ringJSON, err := json.Marshal(ring.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if ring.Len() == 0 {
		t.Fatal("the logtail ring is empty, so the scan below proves nothing")
	}

	sinks := map[string]string{
		"audit_log":    s.auditDump(),
		"logtail ring": string(ringJSON),
		"raw log":      raw.String(),
	}
	for _, c := range []struct{ user, password string }{
		{"reader", passwordOf("reader")}, {"reader", wrong}, {"nobody", wrong},
	} {
		for form, needle := range secretForms(c.user, c.password) {
			for sink, text := range sinks {
				if strings.Contains(text, needle) {
					t.Errorf("%s contains the %s (%.8s...)", sink, form, needle)
				}
			}
		}
	}
}
