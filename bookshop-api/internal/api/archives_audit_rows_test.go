package api_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
)

// T040 (FR-049, NFR-012, FR-039). Each test that starts a server is its own
// top-level test.

// mainAuditActions is the audit action registry of main, copied from
// internal/audit/actions.go (Actions()) at the merge-base
// 65d38ab0b565ba91f3ae664d5fcf6d8089521c33 (git show <sha>:bookshop-api/internal/audit/actions.go).
// FR-049: the zip feature adds no audit action.
var mainAuditActions = []string{
	"LIBRARY_SCAN_START", "USER_CREATE", "USER_PERMISSIONS_CHANGE", "USER_DELETE",
	"USER_PASSWORD_CHANGE", "BOOK_DELETE", "BOOK_FILE_DELETE", "LOGIN_SUCCESS",
	"LOGIN_FAILURE", "LOGOUT", "LOGIN_RATE_LIMITED", "REFRESH_RATE_LIMITED",
	"SETUP_COMPLETED", "LIBRARY_CREATE", "LIBRARY_UPDATE", "LIBRARY_DELETE",
	"SETTINGS_UPDATE", "TASK_CANCEL", "AUDIT_VERIFY_START", "BOOKS_PURGE",
	"AUDIT_PURGE", "SESSION_REVOKE", "OPDS_AUTH_FAILED", "OPDS_RATE_LIMITED",
	"OPDS_CREDENTIAL_CREATED", "OPDS_CREDENTIAL_REVOKED", "METADATA_UPDATE",
	"METADATA_BULK_EDIT", "METADATA_REFRESH_START", "METADATA_PROPOSALS_APPLY",
	"METADATA_PROPOSALS_REJECT", "COVER_UPDATE",
}

// mainPermissions is the capability list of main, copied from
// internal/domain/permission.go (AllPermissions) at the same merge-base.
// FR-049: the zip feature adds no permission.
var mainPermissions = []string{
	"CAN_UPLOAD", "CAN_DOWNLOAD", "CAN_EDIT_METADATA", "CAN_MANAGE_LIBRARY", "CAN_DELETE_BOOK",
	"CAN_EMAIL_BOOK", "CAN_ACCESS_OPDS", "CAN_ACCESS_BOOKDROP", "CAN_SYNC_KOBO", "CAN_SYNC_KOREADER",
	"CAN_VIEW_STATS", "CAN_MANAGE_TASKS", "CAN_MANAGE_FONTS", "CAN_MANAGE_ICONS",
	"CAN_BULK_EDIT", "CAN_BULK_DELETE", "CAN_BULK_METADATA_REFRESH", "CAN_BULK_EMAIL",
	"CAN_BULK_SHELF_ASSIGN", "CAN_BULK_MOVE_FILES",
}

// TestArchiveAuditAndPermissions: the toggle writes exactly one LIBRARY_UPDATE
// row; downloads (REST and OPDS) and the refused delete (409) write none; the
// action registry and the capability list equal main's.
func TestArchiveAuditAndPermissions(t *testing.T) {
	// Registry and capability list: identical to main's, in order.
	// The duplicate-review actions (feature 006, FR-034) are the only
	// additions since the merge-base; the zip feature itself adds none.
	// Spec 007 (simplify OPDS) removed the app-password actions and the
	// CAN_ACCESS_OPDS capability; nothing else may differ.
	wantActions := slices.DeleteFunc(slices.Clone(mainAuditActions), func(a string) bool {
		return a == "OPDS_CREDENTIAL_CREATED" || a == "OPDS_CREDENTIAL_REVOKED"
	})
	wantActions = append(wantActions,
		"BOOK_DUPLICATE_HIDE", "BOOK_DUPLICATE_UNHIDE", "BOOK_DUPLICATE_KEEPER_CHANGE", "BOOK_DUPLICATE_DISMISS")
	if got := auditlog.Actions(); !slices.Equal(got, wantActions) {
		t.Errorf("audit action registry differs from main plus the duplicate actions (FR-049: the zip feature adds none)\n got  %v\n want %v", got, wantActions)
	}
	var perms []string
	for _, p := range domain.AllPermissions {
		perms = append(perms, string(p))
	}
	wantPerms := slices.DeleteFunc(slices.Clone(mainPermissions), func(p string) bool { return p == "CAN_ACCESS_OPDS" })
	if !slices.Equal(perms, wantPerms) {
		t.Errorf("domain.AllPermissions differs from main minus CAN_ACCESS_OPDS (FR-049: no new permission)\n got  %v\n want %v", perms, wantPerms)
	}

	body1 := dlEPUB(t, "Rows Alpha", 11, 4000)
	body2 := dlEPUB(t, "Rows Beta", 12, 4000)
	l := newDlLayout().
		add("rows.zip", "alpha.epub", archivetest.Store, body1).
		add("rows.zip", "beta.epub", archivetest.Deflate, body2)
	e := newDlEnv(t, l, nil)
	s := e.server

	// The wire's capability list (what the API exposes per user) is main's too.
	var me struct {
		Permissions map[string]bool `json:"permissions"`
	}
	s.decode(s.expect(s.do(http.MethodGet, "/api/v1/auth/me", nil), http.StatusOK), &me)
	var wire []string
	for k := range me.Permissions {
		wire = append(wire, k)
	}
	want := slices.Clone(wantPerms)
	sort.Strings(wire)
	sort.Strings(want)
	if !slices.Equal(wire, want) {
		t.Errorf("the API capability list differs from main minus CAN_ACCESS_OPDS\n got  %v\n want %v", wire, want)
	}

	alpha, beta := e.row("rows.zip", "alpha.epub"), e.row("rows.zip", "beta.epub")
	base := s.auditTotal()

	// Downloads, stored and deflated, REST and OPDS, full and Range: no rows.
	for _, c := range []struct {
		row  archiveEntryRow
		body []byte
		kind downloadKind
	}{
		{alpha, body1, dlRESTFull}, {alpha, body1, dlRESTRange},
		{beta, body2, dlRESTFull}, {beta, body2, dlRESTRange},
		{alpha, body1, dlOPDSFull}, {alpha, body1, dlOPDSRange},
		{beta, body2, dlOPDSFull}, {beta, body2, dlOPDSRange},
	} {
		if err := e.fetchEntry(c.kind, c.row, c.body, e.authz); err != nil {
			t.Errorf("download: %v", err)
		}
	}
	if n := s.auditTotal(); n != base {
		t.Errorf("audit rows after downloads = %d, want %d: a download writes none (FR-049)", n, base)
	}

	// The refused delete (409): no audit row.
	rec := s.do(http.MethodDelete, fmt.Sprintf("/api/v1/books/%d?deleteFiles=true", alpha.BookID), nil)
	if rec.Code != http.StatusConflict || errorCode(t, rec) != "ARCHIVE_ENTRY_NOT_DELETABLE" {
		t.Errorf("DELETE ?deleteFiles=true on a zipped book = %d %s, want 409 ARCHIVE_ENTRY_NOT_DELETABLE", rec.Code, rec.Body)
	}
	if n := s.auditTotal(); n != base {
		t.Errorf("audit rows after the refused delete = %d, want %d: a refused delete writes none (FR-049)", n, base)
	}
	if rows := s.auditRows("LIBRARY_UPDATE"); len(rows) != 0 {
		t.Fatalf("LIBRARY_UPDATE rows before any toggle = %d, want 0", len(rows))
	}

	// One toggle, one LIBRARY_UPDATE row, and nothing else.
	path := fmt.Sprintf("/api/v1/libraries/%d", e.lib)
	s.expect(s.do(http.MethodPut, path, map[string]any{"scanArchives": false}), http.StatusOK)
	row := s.onlyAuditRow("LIBRARY_UPDATE")
	if row.Details["scanArchives"] != "true->false" {
		t.Errorf("LIBRARY_UPDATE details = %v, want scanArchives=true->false", row.Details)
	}
	if n := s.auditTotal(); n != base+1 {
		t.Errorf("audit rows after one toggle = %d, want %d (exactly one new row)", n, base+1)
	}
	s.expect(s.do(http.MethodPut, path, map[string]any{"scanArchives": true}), http.StatusOK)
	if rows := s.auditRows("LIBRARY_UPDATE"); len(rows) != 2 {
		t.Errorf("LIBRARY_UPDATE rows after the second toggle = %d, want 2", len(rows))
	}
	if n := s.auditTotal(); n != base+2 {
		t.Errorf("audit rows after two toggles = %d, want %d", n, base+2)
	}
}

// TestDeleteArchiveEntryOnlyRefused (T027 gap a, FR-038): DELETE
// ?deleteFiles=true on an ENTRY-ONLY book (one archive-entry file, no loose
// file) is 409 over HTTP and removes nothing.
func TestDeleteArchiveEntryOnlyRefused(t *testing.T) {
	body := dlEPUB(t, "Only Entry", 21, 3000)
	e := newDlEnv(t, newDlLayout().add("only.zip", "only.epub", archivetest.Store, body), nil)
	s := e.server
	row := e.row("only.zip", "only.epub")
	if n := s.bookFileRows(row.BookID); n != 1 {
		t.Fatalf("precondition: the book has %d files, want 1 (entry only)", n)
	}
	before := snapshotTree(t, s.root)
	base := s.auditTotal()

	rec := s.do(http.MethodDelete, fmt.Sprintf("/api/v1/books/%d?deleteFiles=true", row.BookID), nil)
	if rec.Code != http.StatusConflict || errorCode(t, rec) != "ARCHIVE_ENTRY_NOT_DELETABLE" {
		t.Errorf("DELETE ?deleteFiles=true on an entry-only book = %d %s, want 409 ARCHIVE_ENTRY_NOT_DELETABLE", rec.Code, rec.Body)
	}
	requireTreeUnchanged(t, "the library after the refused delete", before, snapshotTree(t, s.root))
	if got, _ := os.ReadFile(filepath.Join(s.root, "only.zip")); string(got) != string(e.zips["only.zip"]) {
		t.Error("the zip's bytes changed")
	}
	if !s.bookExists(row.BookID) || s.bookFileRows(row.BookID) != 1 {
		t.Error("the book or its file row was removed by a refused delete")
	}
	s.expect(s.do(http.MethodGet, fmt.Sprintf("/api/v1/books/%d", row.BookID), nil), http.StatusOK)
	if n := s.auditTotal(); n != base {
		t.Errorf("audit rows = %d, want %d", n, base)
	}
}

// noDialPaths are the archive code paths guarded against network access: the
// archive package, the scanner, and the archive handler files, relative to
// internal/api. Every non-test .go file of the directories, and exactly the
// named files of the handler directory, is parsed.
var noDialDirs = []string{"../archive", "../scanner"}
var noDialFiles = []string{"handler/book_archive.go", "handler/streams.go", "handler/archive_guard.go"}

// forbiddenImports reach the network by themselves. net/http itself is
// allowed (the handlers serve over it); its client side is not.
var forbiddenImports = map[string]bool{
	"net": true, "net/rpc": true, "net/smtp": true, "net/http/httputil": true,
	"net/http/httptrace": true, "crypto/tls": true,
}

// forbiddenHTTP are net/http client constructs.
var forbiddenHTTP = map[string]bool{
	"Client": true, "DefaultClient": true, "Transport": true, "DefaultTransport": true,
	"Get": true, "Post": true, "PostForm": true, "Head": true,
	"NewRequest": true, "NewRequestWithContext": true,
}

// dialViolations lists network use in one parsed file.
func dialViolations(fset *token.FileSet, f *ast.File) []string {
	var out []string
	report := func(n ast.Node, msg string) { out = append(out, fset.Position(n.Pos()).String()+": "+msg) }
	httpName := ""
	for _, imp := range f.Imports {
		p := strings.Trim(imp.Path.Value, `"`)
		if forbiddenImports[p] {
			report(imp, "imports "+p)
		}
		if p == "net/http" {
			httpName = "http"
			if imp.Name != nil {
				httpName = imp.Name.Name
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if x, ok := sel.X.(*ast.Ident); ok {
			if httpName != "" && x.Name == httpName && forbiddenHTTP[sel.Sel.Name] {
				report(sel, "uses http."+sel.Sel.Name+" (a client construct)")
			}
			if x.Name == "net" && strings.HasPrefix(sel.Sel.Name, "Dial") {
				report(sel, "uses net."+sel.Sel.Name)
			}
		}
		if strings.HasPrefix(sel.Sel.Name, "DialContext") {
			report(sel, "uses "+sel.Sel.Name)
		}
		return true
	})
	return out
}

// TestArchiveNoNetworkGuard (NFR-012 hygiene; follows the shape of the
// metadata no-live-dial guards): archive code paths never dial the network.
// Static: no net import, no net.Dial*, no net/http client construct in the
// archive package, the scanner, or the archive-related handler files. The
// guard is proven live by a probe on a synthetic offender.
func TestArchiveNoNetworkGuard(t *testing.T) {
	var files []string
	for _, dir := range noDialDirs {
		ents, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), "_test.go") {
				files = append(files, filepath.Join(dir, e.Name()))
			}
		}
	}
	files = append(files, noDialFiles...)
	if len(files) < 10 {
		t.Fatalf("only %d files audited, the guard is vacuous: %v", len(files), files)
	}
	fset := token.NewFileSet()
	for _, path := range files {
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, v := range dialViolations(fset, f) {
			t.Errorf("archive code reaches the network: %s", v)
		}
	}

	// Probe: the detector flags each construct it claims to catch.
	probe := `package p
import ("net"; "net/http")
func f() { net.Dial("tcp", "x"); http.Get("u"); _ = http.DefaultClient }`
	pf, err := parser.ParseFile(token.NewFileSet(), "probe.go", probe, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := dialViolations(token.NewFileSet(), pf); len(got) < 4 {
		t.Errorf("the detector found %d violations in the probe, want at least 4: %v", len(got), got)
	}
}
