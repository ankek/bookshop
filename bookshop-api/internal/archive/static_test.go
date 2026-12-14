package archive

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Red in T006 (no spill exists yet, so the CreateTemp count is 0); green in
// T008. R-2: no write primitive by name; the only creation is the anonymous
// spill.

func TestNoWritePrimitives(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	// os functions that may appear, and the file that may contain them.
	allowedIn := map[string]map[string]bool{
		"CreateTemp": {"open.go": true}, // the spill, exactly once overall
		"Remove":     {"open.go": true, "sweep.go": true},
		"MkdirAll":   {"sweep.go": true},
		"Chmod":      {"sweep.go": true},
	}
	forbidden := regexp.MustCompile(`^(Create|OpenFile|WriteFile|Rename|Mkdir|MkdirAll|MkdirTemp|Remove|RemoveAll|Truncate|Symlink|Link|Chmod|Chown|Chtimes)$`)
	exportedDest := regexp.MustCompile(`(?i)^(dest|dst|out|target)(path|dir|file|name)?$`)
	createTemp := 0
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			if p := strings.Trim(imp.Path.Value, `"`); p == "io/ioutil" || p == "syscall" {
				t.Errorf("%s imports %s", name, p)
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				sel, ok := x.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); !ok || id.Name != "os" {
					return true
				}
				fn := sel.Sel.Name
				if fn == "CreateTemp" {
					createTemp++
				}
				if forbidden.MatchString(fn) || fn == "CreateTemp" {
					if !allowedIn[fn][name] {
						t.Errorf("%s: os.%s is not allowed here", fset.Position(x.Pos()), fn)
					}
				}
			case *ast.FuncDecl:
				if !x.Name.IsExported() || x.Type.Params == nil {
					return true
				}
				for _, p := range x.Type.Params.List {
					for _, id := range p.Names {
						if exportedDest.MatchString(id.Name) {
							t.Errorf("%s: exported %s takes a destination-looking parameter %q", fset.Position(x.Pos()), x.Name.Name, id.Name)
						}
					}
				}
			}
			return true
		})
	}
	if createTemp != 1 {
		t.Fatalf("found %d os.CreateTemp calls in internal/archive, want exactly 1 (the spill)", createTemp)
	}
}
