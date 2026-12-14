package httpx

import (
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// DEC-085: the M2 codes, their wire strings and statuses.
func TestErrorStatusMapMetadataCodes(t *testing.T) {
	cases := []struct {
		code   Code
		wire   string
		status int
	}{
		{ErrMetadataRefreshAlreadyRunning, "METADATA_REFRESH_ALREADY_RUNNING", http.StatusConflict},
		{ErrProposalNotFound, "PROPOSAL_NOT_FOUND", http.StatusNotFound},
		{ErrProviderNotFound, "PROVIDER_NOT_FOUND", http.StatusNotFound},
		{ErrCoverInvalidImage, "COVER_INVALID_IMAGE", http.StatusUnprocessableEntity},
		{ErrCoverFetchFailed, "COVER_FETCH_FAILED", http.StatusBadGateway},
		{ErrCoverURLForbidden, "COVER_URL_FORBIDDEN", http.StatusUnprocessableEntity},
		{ErrBulkLimitExceeded, "BULK_LIMIT_EXCEEDED", http.StatusBadRequest},
	}
	for _, c := range cases {
		if string(c.code) != c.wire {
			t.Errorf("code %q, want wire string %q", c.code, c.wire)
		}
		if got := c.code.Status(); got != c.status {
			t.Errorf("%s.Status() = %d, want %d", c.code, got, c.status)
		}
	}
}

func TestErrorStatusMapArchiveCodes(t *testing.T) {
	cases := []struct {
		code   Code
		wire   string
		status int
	}{
		{ErrArchiveEntryNotDeletable, "ARCHIVE_ENTRY_NOT_DELETABLE", http.StatusConflict},
		{ErrServiceUnavailable, "SERVICE_UNAVAILABLE", http.StatusServiceUnavailable},
	}
	for _, c := range cases {
		if string(c.code) != c.wire {
			t.Errorf("code %q, want wire string %q", c.code, c.wire)
		}
		if got := c.code.Status(); got != c.status {
			t.Errorf("%s.Status() = %d, want %d", c.code, got, c.status)
		}
	}
}

// Every Err* Code constant declared in error.go must have an explicit status
// entry; the 500 fallback would otherwise mask a client error.
func TestErrorStatusMapComplete(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "error.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	declared := 0
	seen := map[Code]string{}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, s := range gd.Specs {
			vs := s.(*ast.ValueSpec)
			for i, n := range vs.Names {
				if !strings.HasPrefix(n.Name, "Err") {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok {
					t.Fatalf("%s must be a string literal const", n.Name)
				}
				c := Code(strings.Trim(lit.Value, `"`))
				declared++
				if prev, dup := seen[c]; dup {
					t.Errorf("%s and %s share wire string %q", prev, n.Name, c)
				}
				seen[c] = n.Name
				if _, ok := status[c]; !ok {
					t.Errorf("%s (%q) has no status map entry", n.Name, c)
				}
			}
		}
	}
	if declared != len(status) {
		t.Errorf("declared %d codes, status map has %d", declared, len(status))
	}
}

func TestErrorUnknownCodeFallsBackTo500(t *testing.T) {
	if got := Code("NO_SUCH_CODE").Status(); got != http.StatusInternalServerError {
		t.Errorf("unknown code status = %d, want 500", got)
	}
}

// The new codes render through the frozen ApiError body.
func TestWriteErrorMetadataCode(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/books/1/cover/fetch", nil)
	WriteError(rec, req, NewError(ErrCoverURLForbidden, "Cover URL is not allowed"))

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"code", "message", "status", "timestamp", "path", "details"} {
		if _, ok := body[k]; !ok {
			t.Errorf("body missing key %q", k)
		}
	}
	if body["code"] != "COVER_URL_FORBIDDEN" || body["status"] != float64(422) || body["details"] != nil {
		t.Errorf("unexpected body %v", body)
	}

	rec = httptest.NewRecorder()
	WriteError(rec, req, errors.New("boom"))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("plain error status = %d, want 500", rec.Code)
	}
}
