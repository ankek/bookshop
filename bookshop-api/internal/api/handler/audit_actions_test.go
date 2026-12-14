package handler

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
)

const auditPkgPath = "github.com/bookshop-app/bookshop/internal/audit"

// registeredActionConsts reads the exported Action* constant names declared in
// internal/audit/actions.go.
func registeredActionConsts(t *testing.T) map[string]bool {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "..", "audit", "actions.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, d := range f.Decls {
		if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.CONST {
			for _, s := range gd.Specs {
				for _, n := range s.(*ast.ValueSpec).Names {
					if n.IsExported() && strings.HasPrefix(n.Name, "Action") {
						names[n.Name] = true
					}
				}
			}
		}
	}
	return names
}

// checkAuditCalls returns a violation message for every audit(...) call whose
// action argument is not <alias of internal/audit>.<registered constant>.
func checkAuditCalls(fset *token.FileSet, f *ast.File, registered map[string]bool) []string {
	aliases := map[string]bool{}
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if p != auditPkgPath {
			continue
		}
		name := "audit"
		if imp.Name != nil {
			name = imp.Name.Name
		}
		aliases[name] = true
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		id, ok := call.Fun.(*ast.Ident)
		if !ok || id.Name != "audit" {
			return true
		}
		pos := fset.Position(call.Pos())
		if len(call.Args) < 2 {
			out = append(out, pos.String()+": audit call has no action argument")
			return true
		}
		sel, ok := call.Args[1].(*ast.SelectorExpr)
		if !ok {
			out = append(out, pos.String()+": action must be a registered audit.Action* constant, not a literal or expression")
			return true
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok || !aliases[x.Name] || !registered[sel.Sel.Name] {
			out = append(out, pos.String()+": action "+sel.Sel.Name+" is not a registered internal/audit constant")
		}
		return true
	})
	return out
}

func TestAuditActionsCallSitesUseRegisteredConstants(t *testing.T) {
	registered := registeredActionConsts(t)
	if len(registered) == 0 {
		t.Fatal("no registered constants found")
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "audit" {
					calls++
				}
			}
			return true
		})
		for _, v := range checkAuditCalls(fset, f, registered) {
			t.Error(v)
		}
	}
	if calls == 0 {
		t.Fatal("found no audit(...) call sites; the scan is not seeing the handlers")
	}
}

// Negative control: the checker must flag literals and unregistered names.
func TestAuditActionsCheckerFlagsViolations(t *testing.T) {
	registered := map[string]bool{"ActionUserCreate": true}
	cases := map[string]struct {
		src  string
		want int
	}{
		"literal":      {`audit(r, "USER_CREATE")`, 1},
		"unregistered": {`audit(r, auditlog.ActionNope)`, 1},
		"wrong pkg":    {`audit(r, other.ActionUserCreate)`, 1},
		"bare ident":   {`audit(r, ActionUserCreate)`, 1},
		"ok":           {`audit(r, auditlog.ActionUserCreate, "k", 1)`, 0},
	}
	for name, c := range cases {
		src := "package handler\nimport auditlog \"" + auditPkgPath + "\"\nfunc f(){ " + c.src + " }\n"
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "x.go", src, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(checkAuditCalls(fset, f, registered)); got != c.want {
			t.Errorf("%s: got %d violations, want %d", name, got, c.want)
		}
	}
}

func TestAuditActionsRegistryMatchesConsts(t *testing.T) {
	if got := len(registeredActionConsts(t)); got != len(auditlog.Actions()) {
		t.Errorf("%d consts vs %d registry entries", got, len(auditlog.Actions()))
	}
}

// T011 (red until T012): the four duplicate-review actions are in the
// registry with their persisted names (wire.md "Audit"). The constants'
// Go names are not pinned; TestAuditActionsRegistryMatchesConsts keeps the
// registry and the constants in step.
func TestAuditActionsIncludeDuplicateActions(t *testing.T) {
	in := map[string]bool{}
	for _, a := range auditlog.Actions() {
		in[a] = true
	}
	for _, v := range []string{
		"BOOK_DUPLICATE_HIDE", "BOOK_DUPLICATE_UNHIDE",
		"BOOK_DUPLICATE_KEEPER_CHANGE", "BOOK_DUPLICATE_DISMISS",
	} {
		if !in[v] {
			t.Errorf("audit.Actions() lacks %s", v)
		}
	}
}

// §12.18 + DEC-077: apiKey and url are dropped from stored details in every
// spelling the normaliser folds together; neighbouring keys survive.
func TestRedactAuditDetailsDropsAPIKeyAndURL(t *testing.T) {
	d := auditDetails([]any{
		"apiKey", "k-123",
		"api_key", "k-123",
		"API-KEY", "k-123",
		"url", "https://covers.example.org/a.jpg?sig=abc",
		"URL", "https://covers.example.org/a.jpg",
		"host", "covers.example.org",
		"coverSource", "URL",
		"fields", []string{"title"},
	})
	for _, k := range []string{"apiKey", "api_key", "API-KEY", "url", "URL"} {
		if _, ok := d[k]; ok {
			t.Errorf("denied key %q was stored: %v", k, d[k])
		}
	}
	for _, k := range []string{"host", "coverSource", "fields"} {
		if _, ok := d[k]; !ok {
			t.Errorf("allowed key %q was dropped", k)
		}
	}
	if d["host"] != "covers.example.org" {
		t.Errorf("host = %v, want covers.example.org", d["host"])
	}
	for _, k := range []string{"apiKey", "url"} {
		if !deniedAuditKey(k) {
			t.Errorf("deniedAuditKey(%q) = false", k)
		}
	}
	for _, k := range []string{"host", "coverUrl", "urlHost", "keys"} {
		if deniedAuditKey(k) {
			t.Errorf("deniedAuditKey(%q) = true, want exact-match only", k)
		}
	}
}
