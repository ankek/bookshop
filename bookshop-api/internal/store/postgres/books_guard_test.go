package postgres

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// FR-020..FR-022 guard (T006, research R-3, contracts/store-and-visibility.md).
//
// Every non-test Go file under internal/store/postgres and internal/metadata is
// parsed. Two textual rules apply to its string literals, per enclosing top-level
// declaration (function, method, or package-level const/var):
//
//	A. a literal containing "NOT b.deleted", "NOT deleted" or "NOT books.deleted"
//	   is a hand-rolled visibility predicate: it must use ActiveBookPred instead,
//	   unless the declaration is in guardAllow.
//	B. a literal containing "FROM books b" or "JOIN books b" is a read of books
//	   under the alias the shared predicate uses: the declaration must reference
//	   ActiveBookPred (or call visibleBooks / proposalVisible, which do), unless it
//	   is in guardAllow. A Go literal cannot "contain" an identifier, so "lacks
//	   ActiveBookPred" is evaluated on the enclosing declaration (CHK412).
//
// A guardAllow entry that matches no finding is stale and fails the test.

// guardAllow maps a declaration name to the reason it may bypass the predicate.
var guardAllow = map[string]string{
	"SoftDeleteBooks":    "write guard AND NOT deleted: a state transition, not a read; promotion hook attaches here",
	"SoftDeleteBook":     "write guard AND NOT deleted: a state transition, not a read; promotion hook attaches here",
	"ExistingFiles":      "scanner identity (LoadKnown snapshot): must see deleted and hidden rows so a reappearing file is matched, never reads duplicate_of (FR-029)",
	"watchRowsSQL":       "scanner identity: watch snapshot of every recorded file, hidden copies included (FR-029)",
	"KnownUnder":         "scanner identity: watch snapshot of every recorded file (FR-029)",
	"KnownAmong":         "scanner identity: watch snapshot of every recorded file (FR-029)",
	"KnownFileCount":     "scanner identity: watch snapshot of every recorded file (FR-029)",
	"MoveArchive":        "scanner identity: archive path collision check sees every recorded file (FR-029)",
	"hydrate":            "loads by id with no filter: ids come from a visible query, and Copies deliberately hydrates hidden ids",
	"BooksWithoutFiles":  "scanner lifecycle: orphan soft-delete must include hidden copies (A35)",
	"FileStats":          "FR-036 files of hidden copies still exist: the health file count keeps NOT b.deleted only",
	"duplicateSelectSQL": "shared detection SELECT (FROM books b) behind duplicateRowsSQL and promoteCandidatesSQL: both read hidden copies by design (FR-016, FR-028)",
	"duplicateRowsSQL":   "detection must see hidden copies (FR-016) and a soft-deleted keeper that still has live copies (A16, A37)",
	"DuplicateExtras":    "reads listing extras for ids already chosen by detection, which includes hidden copies (FR-016); ActiveBookPred would drop exactly the hidden members the review list shows",
	"HiddenCopyCounts":   "counts non-deleted hidden copies of the given keepers by duplicate_of; ActiveBookPred would exclude exactly the rows counted (A5)",
	"Copies":             "lists the hidden copies of a keeper, which ActiveBookPred excludes by definition",
	"CopyFileByID":       "reads one file of a hidden copy through its live keeper (FR-031, A46): the copy is by definition outside ActiveBookPred; it checks NOT deleted on copy and keeper and the caller's library itself",
	"proposalSelect":     "base SELECT of the proposal reads: every caller applies proposalVisible first, itself guarded by rule A",
}

var (
	deletedLiteral = []string{"NOT b.deleted", "NOT deleted", "NOT books.deleted"}
	booksAlias     = regexp.MustCompile(`\b(FROM|JOIN) books b\b`)
	coveringIdents = map[string]bool{"ActiveBookPred": true, "visibleBooks": true, "proposalVisible": true}
)

type guardFinding struct {
	file, decl, rule, text string
}

func collectGuardFindings(t *testing.T) []guardFinding {
	t.Helper()
	var out []guardFinding
	fset := token.NewFileSet()
	for _, root := range []string{".", filepath.Join("..", "..", "metadata")} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "migrations" || d.Name() == "testdata" {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			for _, decl := range f.Decls {
				name := declName(decl)
				if name == "ActiveBookPred" {
					continue // the definition itself
				}
				covered := false
				var lits []string
				ast.Inspect(decl, func(n ast.Node) bool {
					switch x := n.(type) {
					case *ast.Ident:
						if coveringIdents[x.Name] {
							covered = true
						}
					case *ast.BasicLit:
						if x.Kind == token.STRING {
							if s, err := strconv.Unquote(x.Value); err == nil {
								lits = append(lits, s)
							}
						}
					}
					return true
				})
				for _, s := range lits {
					for _, needle := range deletedLiteral {
						if strings.Contains(s, needle) {
							out = append(out, guardFinding{path, name, "A", needle})
							break
						}
					}
					if booksAlias.MatchString(s) && !covered {
						out = append(out, guardFinding{path, name, "B", booksAlias.FindString(s)})
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func declName(d ast.Decl) string {
	switch x := d.(type) {
	case *ast.FuncDecl:
		return x.Name.Name
	case *ast.GenDecl:
		for _, sp := range x.Specs {
			switch s := sp.(type) {
			case *ast.ValueSpec:
				if len(s.Names) > 0 {
					return s.Names[0].Name
				}
			case *ast.TypeSpec:
				return s.Name.Name
			}
		}
	}
	return ""
}

func TestActiveBookGuard(t *testing.T) {
	findings := collectGuardFindings(t)

	hit := map[string]bool{}
	var bad []string
	for _, f := range findings {
		if _, ok := guardAllow[f.decl]; ok {
			hit[f.decl] = true
			continue
		}
		if f.rule == "A" {
			bad = append(bad, f.file+": "+f.decl+" hand-rolls "+strconv.Quote(f.text)+"; use ActiveBookPred (FR-020)")
		} else {
			bad = append(bad, f.file+": "+f.decl+" reads "+strconv.Quote(f.text)+" without ActiveBookPred (CHK412)")
		}
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Error(b)
	}

	var stale []string
	for name, reason := range guardAllow {
		if reason == "" {
			t.Errorf("allow-list entry %q has no reason", name)
		}
		if !hit[name] {
			stale = append(stale, name)
		}
	}
	sort.Strings(stale)
	for _, n := range stale {
		t.Errorf("stale allow-list entry %q: no longer matches any literal", n)
	}
}
