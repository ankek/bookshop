package archive

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// T014 (FR-039, NFR-007): no archive code path opens a library file for
// writing. The library root is reachable only through pathx; the one writable
// place archive code touches is DATA_DIR/tmp (the spill), created through
// os.CreateTemp and swept by SweepTemp. This guard parses the non-test sources
// of internal/scanner and internal/archive and reports any write-flag open or
// other mutating filesystem call that is not the spill machinery.
//
// It may legitimately pass today: neither package opens a library path for
// writing. It turns red the moment one does.

// writeFlags are the os.O_* flags that make an open a write.
var writeFlags = map[string]bool{
	"O_WRONLY": true, "O_RDWR": true, "O_CREATE": true, "O_APPEND": true, "O_TRUNC": true, "O_EXCL": true,
}

// mutators always fail the guard in the audited packages.
var mutators = map[string]bool{
	"Create": true, "WriteFile": true, "Truncate": true, "Rename": true, "Symlink": true, "Link": true,
	"Chtimes": true, "Chown": true, "RemoveAll": true, "Mkdir": true, "MkdirTemp": true, "Lchown": true,
}

// spillOnly may appear only in the files that manage the DATA_DIR/tmp spill.
var spillOnly = map[string]map[string]bool{
	"CreateTemp": {"open.go": true},
	"Remove":     {"open.go": true, "sweep.go": true},
	"MkdirAll":   {"sweep.go": true},
	"Chmod":      {"sweep.go": true},
}

// pathxWrites are Resolver methods that write under the library root.
var pathxWrites = map[string]bool{"WriteFileAtomic": true}

// writeViolations lists every violation in one parsed file. base is the file's
// base name (it selects the spill exceptions).
func writeViolations(fset *token.FileSet, f *ast.File, base string) []string {
	var out []string
	report := func(n ast.Node, msg string) {
		out = append(out, fset.Position(n.Pos()).String()+": "+msg)
	}
	for _, imp := range f.Imports {
		switch p := strings.Trim(imp.Path.Value, `"`); p {
		case "syscall", "io/ioutil", "golang.org/x/sys/unix":
			report(imp, "imports "+p+" (raw file access bypasses the guard)")
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		name := sel.Sel.Name
		if pathxWrites[name] {
			report(call, name+" writes under the library root")
		}
		// Resolver.Remove(root, candidate) deletes a library file; os.Remove has
		// one argument, so two arguments identify the resolver form.
		if name == "Remove" && len(call.Args) == 2 {
			report(call, "Resolver.Remove deletes under the library root")
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok || pkg.Name != "os" {
			return true
		}
		switch {
		case name == "OpenFile":
			if len(call.Args) < 2 {
				return true
			}
			if why := writeFlagIn(call.Args[1]); why != "" {
				report(call, "os.OpenFile with "+why)
			}
		case mutators[name]:
			report(call, "os."+name+" mutates the filesystem")
		case spillOnly[name] != nil && !spillOnly[name][base]:
			report(call, "os."+name+" is only allowed in the spill files")
		}
		return true
	})
	return out
}

// writeFlagIn returns why the flag expression is a write open, or "" when it
// provably is not. Anything it cannot read statically counts as a write.
func writeFlagIn(e ast.Expr) string {
	if sel, ok := e.(*ast.SelectorExpr); ok {
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == "os" && sel.Sel.Name == "O_RDONLY" {
			return ""
		}
	}
	var why string
	ast.Inspect(e, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && id.Name == "os" && writeFlags[x.Sel.Name] {
				why = "os." + x.Sel.Name
			}
		case *ast.Ident:
			if x.Name != "os" && why == "" {
				why = "an opaque flag expression (" + x.Name + ")"
			}
		}
		return true
	})
	return why
}

func TestNoWriteFlagOpens(t *testing.T) {
	var bad []string
	checked := 0
	fset := token.NewFileSet()
	for _, dir := range []string{".", filepath.Join("..", "scanner")} {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" || d.Name() == "archivetest" {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(fset, p, nil, 0)
			if err != nil {
				return err
			}
			checked++
			bad = append(bad, writeViolations(fset, f, filepath.Base(p))...)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if checked < 5 {
		t.Fatalf("the guard parsed only %d source files; its paths are wrong", checked)
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Errorf("write to the filesystem in an archive or scanner path: %s", b)
	}
}

// TestWriteGuardDetects proves the detector fires on each forbidden shape and
// stays quiet on the sanctioned ones, so a green TestNoWriteFlagOpens means
// something.
func TestWriteGuardDetects(t *testing.T) {
	const header = "package p\nimport \"os\"\nvar _ = os.O_RDONLY\n"
	for _, tc := range []struct {
		name, body, file string
		want             int
	}{
		{"read-only open", `func f() { os.OpenFile("x", os.O_RDONLY, 0) }`, "a.go", 0},
		{"write open", `func f() { os.OpenFile("x", os.O_WRONLY, 0) }`, "a.go", 1},
		{"create flag", `func f() { os.OpenFile("x", os.O_RDONLY|os.O_CREATE, 0o644) }`, "a.go", 1},
		{"rdwr", `func f() { os.OpenFile("x", os.O_RDWR, 0) }`, "a.go", 1},
		{"opaque flag", `func f(fl int) { os.OpenFile("x", fl, 0) }`, "a.go", 1},
		{"os.Create", `func f() { os.Create("x") }`, "a.go", 1},
		{"os.WriteFile", `func f() { os.WriteFile("x", nil, 0) }`, "a.go", 1},
		{"resolver atomic write", `func f(r interface{ WriteFileAtomic(...any) error }) { r.WriteFileAtomic(1, "x", nil, 0) }`, "a.go", 1},
		{"resolver remove", `func f(r interface{ Remove(a, b any) error }) { r.Remove(1, "x") }`, "a.go", 1},
		{"spill create in open.go", `func f() { os.CreateTemp("", "zx-*") }`, "open.go", 0},
		{"spill create elsewhere", `func f() { os.CreateTemp("", "zx-*") }`, "index.go", 1},
		{"sweep remove", `func f() { os.Remove("x") }`, "sweep.go", 0},
		{"remove elsewhere", `func f() { os.Remove("x") }`, "scanner.go", 1},
		{"plain read", `func f() { os.Open("x"); os.ReadFile("x"); os.Stat("x") }`, "a.go", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, tc.file, header+tc.body, 0)
			if err != nil {
				t.Fatal(err)
			}
			if got := writeViolations(fset, f, tc.file); len(got) != tc.want {
				t.Errorf("violations = %v, want %d", got, tc.want)
			}
		})
	}
}
