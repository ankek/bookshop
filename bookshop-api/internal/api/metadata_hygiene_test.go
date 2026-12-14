package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/metadata/provider/providertest"
)

// T063 (SC-008, NFR-03, NFR-05, NFR-11): cross-cutting hygiene of every M2
// flow. m2Flow is the one place that drives every M2 mutation; the read-only,
// audit-coverage and secret-leak tests all run it, so the three guarantees are
// checked against the same set of operations.

// The sentinels are distinctive values that must never reach an audit row or a
// log line: field VALUES, the URL query and path of a fetched cover, an API key.
const (
	sentEditPublisher = "Zzq-Edit-Publisher-7731"
	sentEditDesc      = "Zzq-Edit-Description-7732"
	sentEditTag       = "Zzq-Edit-Tag-7733"
	sentApplyPub      = "Zzq-Apply-Publisher-7734"
	sentBulkPub       = "Zzq-Bulk-Publisher-7735"
	sentBulkTag       = "Zzq-Bulk-Tag-7736"
	sentProposalPub   = "Zzq-Proposal-Publisher-7737"
	sentRejectPub     = "Zzq-Reject-Publisher-7738"
	sentURLQuery      = "zzq-url-secret-4412"
	sentURLPath       = "zzq-path-seg-4413"
	sentAPIKey        = "zzq-api-key-9981"
)

var allSentinels = []string{
	sentEditPublisher, sentEditDesc, sentEditTag, sentApplyPub, sentBulkPub, sentBulkTag,
	sentProposalPub, sentRejectPub, sentURLQuery, sentURLPath, sentAPIKey,
}

// m2Step is one M2 mutation and the single audit action it must write.
type m2Step struct {
	name   string
	action string
	run    func()
}

type m2Flow struct {
	t     *testing.T
	s     *server
	bookA int64 // the Fantastic Mr. Fox book (provider replay matches it)
	bookB int64
	lib   int64
	steps []m2Step
}

func newM2Flow(t *testing.T, readOnly bool) *m2Flow {
	t.Helper()
	s := newServerStorage(t, readOnly, nil, nil, nil, nil).asAdmin()
	rp := newReplay(t, foxOpenLibrary(), duneGoogleBooks())
	s.mdSvc.Providers = rp.mgr
	s.mdSvc.Fetcher = coverFetcherStub(t, map[string][]byte{"covers.example.test": coverTestPNG(t, 8, 12)})

	writeEPUBWith(t, s.root, "hyg/fox.epub", "Fantastic Mr. Fox", "Roald Dahl")
	writeEPUBWith(t, s.root, "hyg/other.epub", "Hygiene Other", "Ann One")
	lib := s.createLibrary("Hygiene Library")
	s.scan(lib)

	f := &m2Flow{t: t, s: s, lib: lib}
	if err := s.pool.QueryRow(context.Background(),
		`SELECT book_id FROM book_metadata WHERE title = 'Fantastic Mr. Fox'`).Scan(&f.bookA); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(context.Background(),
		`SELECT book_id FROM book_metadata WHERE title = 'Hygiene Other'`).Scan(&f.bookB); err != nil {
		t.Fatal(err)
	}
	f.build()
	return f
}

func (f *m2Flow) build() {
	s, a, b := f.s, f.bookA, f.bookB
	src := map[string]any{"provider": "openlibrary", "externalId": foxOLID}
	f.steps = []m2Step{
		{"edit", auditlog.ActionMetadataUpdate, func() {
			s.expect(s.do(http.MethodPut, putPath(a), map[string]any{
				"publisher": sentEditPublisher, "description": sentEditDesc,
				"tags": []string{sentEditTag}, "isbn13": foxISBN,
			}), http.StatusOK)
		}},
		{"candidates (read only)", "", func() {
			s.candidates(a, map[string]any{})
		}},
		{"candidate apply", auditlog.ActionMetadataUpdate, func() {
			s.expect(s.do(http.MethodPut, putPath(a), map[string]any{"publisher": sentApplyPub, "source": src}), http.StatusOK)
		}},
		{"cover upload", auditlog.ActionCoverUpdate, func() {
			s.expect(s.upload(a, "file", "c.png", coverTestPNG(t0(f.t), 30, 40)), http.StatusOK)
		}},
		{"cover fetch", auditlog.ActionCoverUpdate, func() {
			s.expect(s.do(http.MethodPost, coverPath(a, "/fetch"), map[string]any{
				"url": "http://covers.example.test/" + sentURLPath + "/c.png?token=" + sentURLQuery + "#frag",
			}), http.StatusOK)
		}},
		{"cover generate", auditlog.ActionCoverUpdate, func() {
			s.expect(s.do(http.MethodPost, coverPath(a, "/generate"), nil), http.StatusOK)
		}},
		{"bulk edit", auditlog.ActionMetadataBulkEdit, func() {
			s.expect(s.do(http.MethodPost, bulkPath, map[string]any{
				"bookIds": []int64{a, b},
				"set":     map[string]any{"publisher": sentBulkPub},
				"add":     map[string]any{"tags": []string{sentBulkTag}},
			}), http.StatusOK)
		}},
		{"refresh", auditlog.ActionMetadataRefreshStart, func() {
			rec := s.expect(s.do(http.MethodPost, refreshPath, map[string]any{"libraryId": f.lib, "mode": "FILL_GAPS"}), http.StatusAccepted)
			id, _ := s.raw(rec)["id"].(string)
			if done := waitTask(f.t, s, id); done["status"] != "COMPLETED" {
				f.t.Fatalf("refresh task = %v", done)
			}
		}},
		{"proposal apply", auditlog.ActionMetadataProposalsApply, func() {
			id := seedProposal(f.t, s, b, 90, sentProposalPub)
			s.expect(s.do(http.MethodPost, proposalsPath+"/apply", map[string]any{"items": []map[string]any{{"id": id}}}), http.StatusOK)
		}},
		{"proposal reject", auditlog.ActionMetadataProposalsReject, func() {
			id := seedProposal(f.t, s, a, 50, sentRejectPub)
			s.expect(s.do(http.MethodPost, proposalsPath+"/reject", map[string]any{"ids": []int64{id}}), http.StatusOK)
		}},
		{"settings with an API key", auditlog.ActionSettingsUpdate, func() {
			putSettings(s, map[string]any{"metadata": map[string]any{
				"providers": []any{map[string]any{"id": "googlebooks", "apiKey": sentAPIKey}},
			}}, http.StatusOK)
		}},
	}
}

// t0 adapts *testing.T for helpers declared with testing.TB.
func t0(t *testing.T) testing.TB { return t }

// allAuditIDs is every audit row id (all actions).
func (s *server) allAuditIDs() map[int64]auditlog.Entry {
	s.t.Helper()
	rows, _, err := s.audit.List(context.Background(), auditlog.Filter{}, auditlog.Page{Limit: 100, Direction: "desc"})
	if err != nil {
		s.t.Fatal(err)
	}
	out := map[int64]auditlog.Entry{}
	for _, e := range rows {
		out[e.ID] = e
	}
	return out
}

// noSentinel fails t for every sentinel found in hay.
func noSentinel(t *testing.T, what, hay string) {
	t.Helper()
	for _, sv := range allSentinels {
		if strings.Contains(hay, sv) {
			t.Errorf("%s contain the sentinel %q", what, sv)
		}
	}
	for _, bad := range []string{"token=" + sentURLQuery, "?token="} {
		if strings.Contains(hay, bad) {
			t.Errorf("%s contain a URL query string %q", what, bad)
		}
	}
}

// ---- no-live-dial guard (package-wide, installed by TestMain) ----

// liveDialGuard is the recorder the package-wide guard reports to. TestMain
// installs providertest.GuardDefaultTransport-equivalent behaviour for the
// whole run and fails the run when any non-loopback dial was attempted.
type liveDialRecorder struct {
	mu   sync.Mutex
	errs []string
}

func (r *liveDialRecorder) Helper()        {}
func (r *liveDialRecorder) Cleanup(func()) {}
func (r *liveDialRecorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}
func (r *liveDialRecorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.errs
	r.errs = nil
	return out
}

var pkgLiveDial = &liveDialRecorder{}

var _ providertest.TB = pkgLiveDial

// The guard must actually be installed (so the package-wide run is covered)
// and must refuse a live address while allowing loopback.
func TestMetadataHygieneNoLiveDialGuard(t *testing.T) {
	tr, ok := http.DefaultTransport.(*http.Transport)
	if !ok || tr.DialContext == nil || tr.Proxy != nil {
		t.Fatalf("http.DefaultTransport = %T is not the no-live-dial guard (TestMain installs it)", http.DefaultTransport)
	}
	pkgLiveDial.take() // drop anything recorded by earlier tests; TestMain fails the run on those
	_, err := tr.DialContext(context.Background(), "tcp", "203.0.113.7:443")
	if !errors.Is(err, providertest.ErrLiveDial) {
		t.Errorf("live dial err = %v, want ErrLiveDial", err)
	}
	if got := pkgLiveDial.take(); len(got) != 1 {
		t.Errorf("guard recorded %v, want exactly one refused live dial", got)
	}
}

// ---- secret-leak scan over every M2 flow ----

// No API key, URL query string or field value reaches a log line or an audit
// row, in any M2 flow (NFR-03, NFR-05).
func TestMetadataHygiene(t *testing.T) {
	ring, raw := captureLogs(t)
	f := newM2Flow(t, false)
	for _, st := range f.steps {
		st.run()
	}

	rows := f.s.allAuditIDs()
	dump, _ := json.Marshal(rows)
	ringJSON, _ := json.Marshal(ring.Snapshot())
	if ring.Len() == 0 || raw.Len() == 0 || len(rows) == 0 {
		t.Fatalf("nothing captured (ring=%d raw=%d audit=%d), so the scan proves nothing", ring.Len(), raw.Len(), len(rows))
	}
	noSentinel(t, "audit rows", string(dump))
	noSentinel(t, "raw logs", raw.String())
	noSentinel(t, "log ring", string(ringJSON))

	// The audit rows are really there: every flow's action is present.
	seen := map[string]bool{}
	for _, e := range rows {
		seen[e.Action] = true
	}
	for _, st := range f.steps {
		if st.action != "" && !seen[st.action] {
			t.Errorf("no %s audit row after step %q, so its leak scan is vacuous", st.action, st.name)
		}
	}
}
