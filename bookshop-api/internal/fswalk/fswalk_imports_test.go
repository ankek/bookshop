package fswalk

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestImportGraph pins the package's production imports: stdlib, pathx and
// format only (contracts/follow-walker.md).
func TestImportGraph(t *testing.T) {
	allowed := map[string]bool{
		"github.com/bookshop-app/bookshop/internal/pathx":  true,
		"github.com/bookshop-app/bookshop/internal/format": true,
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		for _, imp := range af.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			first, _, _ := strings.Cut(p, "/")
			if !strings.Contains(first, ".") {
				continue // stdlib
			}
			if !allowed[p] {
				t.Errorf("%s imports %q; allowed: stdlib, pathx, format", f, p)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no production files parsed")
	}
}
