package audit

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
)

func TestAuditActionsNoDuplicatesAndWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for _, a := range Actions() {
		if seen[a] {
			t.Errorf("duplicate action value %q", a)
		}
		seen[a] = true
		if a == "" || a != strings.ToUpper(a) || strings.ContainsAny(a, " -") {
			t.Errorf("action %q must be non-empty UPPER_SNAKE_CASE", a)
		}
	}
	// 36 until spec 007 removed OPDS_CREDENTIAL_CREATED/REVOKED.
	if len(seen) != 34 {
		t.Errorf("expected 34 actions, got %d", len(seen))
	}
}

// The M2 metadata actions (DEC-077) are persisted strings: pin their values.
func TestAuditActionsMetadataValues(t *testing.T) {
	want := map[string]string{
		ActionMetadataUpdate:          "METADATA_UPDATE",
		ActionMetadataBulkEdit:        "METADATA_BULK_EDIT",
		ActionMetadataRefreshStart:    "METADATA_REFRESH_START",
		ActionMetadataProposalsApply:  "METADATA_PROPOSALS_APPLY",
		ActionMetadataProposalsReject: "METADATA_PROPOSALS_REJECT",
		ActionCoverUpdate:             "COVER_UPDATE",
	}
	reg := map[string]bool{}
	for _, a := range Actions() {
		reg[a] = true
	}
	for got, exp := range want {
		if got != exp {
			t.Errorf("constant value %q, want %q", got, exp)
		}
		if !reg[exp] {
			t.Errorf("%q missing from Actions()", exp)
		}
	}
}

// Every Action* constant declared in actions.go must be in Actions().
func TestAuditActionsRegistryComplete(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "actions.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, s := range gd.Specs {
			vs := s.(*ast.ValueSpec)
			for i, n := range vs.Names {
				if !strings.HasPrefix(n.Name, "Action") {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok {
					t.Fatalf("%s must be a string literal const", n.Name)
				}
				v, _ := strconv.Unquote(lit.Value)
				declared[v] = true
			}
		}
	}
	reg := map[string]bool{}
	for _, a := range Actions() {
		reg[a] = true
	}
	for v := range declared {
		if !reg[v] {
			t.Errorf("constant value %q missing from Actions()", v)
		}
	}
	if len(declared) != len(reg) {
		t.Errorf("declared %d constants, registry has %d", len(declared), len(reg))
	}
}
