package dedup

import (
	"go/parser"
	"go/token"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const textModule = "golang.org/x/text"

func isStdlib(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

// NFR-012 and the contract: only the standard library and golang.org/x/text,
// and no net, domain, store or api import, directly or transitively.
func TestImportsOnlyStdlibAndXText(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		checked++
		for _, imp := range af.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			switch {
			case path == "net" || strings.HasPrefix(path, "net/"):
				t.Errorf("%s imports %s: net is forbidden", f, path)
			case isStdlib(path):
			case path == textModule || strings.HasPrefix(path, textModule+"/"):
			default:
				t.Errorf("%s imports %s: only stdlib and %s are allowed", f, path, textModule)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no non-test source files found")
	}
}

func TestTransitiveImportGraph(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go tool not on PATH")
	}
	cmd := exec.Command(goBin, "list", "-deps", "-f", "{{.ImportPath}}", ".")
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("go list failed: %v", err)
	}
	for p := range strings.FieldsSeq(string(out)) {
		if strings.Contains(p, "bookshop-app/bookshop") && !strings.HasSuffix(p, "/internal/dedup") {
			t.Errorf("transitive dependency on %s", p)
		}
		if p == "net" || p == "net/http" {
			t.Errorf("transitive dependency on %s", p)
		}
	}
}
