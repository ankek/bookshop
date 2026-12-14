package pathx_test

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

// R2 guard (spec Risk R2, NFR-001, research R-2). Content paths must be
// derived through the multi-root resolver (Real/Logical/Contains/Resolve*),
// never through the primary-root-only helpers Rel(RootLibrary, ...) and
// RootPath(RootLibrary).
//
// A site is keyed "<file>:<function>:<method>" (file relative to bookshop-api,
// slash-separated; method is the call the RootLibrary argument is passed to,
// "-" when it is not a call argument). Keys carry no line numbers so line drift
// does not break the guard.

// allowed: verified unchanged once the resolver is multi-root (class A of R-2)
// plus the definition/comment lines. A stale entry fails.
var allowed = map[string]string{
	"internal/pathx/resolver.go:(package):-":                  "definition of the identifier",
	"internal/pathx/resolver.go:comment:-":                    "doc comments on the definition and ErrUseLogical",
	"internal/archive/open.go:comment:-":                      "doc comment on Opener",
	"internal/archive/open.go:openZip:Open":                   "logical sub path into Open; correct via the resolver alone (T010 verified)",
	"internal/scanner/robustness.go:runExtractor:Open":        "logical sub path into Open (T010 verified)",
	"internal/scanner/archives.go:readIndex:Open":             "logical sub path into Open (T010 verified)",
	"internal/scanner/reconcile.go:statArchive:Stat":          "logical sub path into Stat (T010 verified)",
	"internal/scanner/reconcile.go:statBook:Stat":             "logical sub path into Stat (T010 verified)",
	"internal/scanner/walk.go:PathsReachable:ResolveExisting": "logical library path into ResolveExisting (T010 verified)",
	"internal/watcher/poll.go:rootSubPaths:ResolveExisting":   "logical library path into ResolveExisting (T011 verified)",
	"internal/api/handler/opds_media.go:Download:Open":        "logical FileSubPath into Open (T018 verified)",
	"internal/api/handler/book.go:serveFileAs:Open":           "logical FileSubPath into Open (T018 verified)",
	"internal/api/handler/book.go:removeFiles:Remove":         "logical sub path into Remove; new read-only semantics land in T020",
	"cmd/bookshop/watch.go:newWatchManager:Resolve":           "Resolve of a logical sub then os.Stat (T013 verified); see pending for the p.Path site",
	"internal/api/handler/library.go:confine:ResolveExisting": "logical path into ResolveExisting (T018 verified); the Rel in confine is pending",
	"internal/fswalk/walk.go:resolve:ResolveExisting":         "absolute path inside the set into ResolveExisting: link confinement per link (T008 verified)",
}

// pending: the 13 B sites of R-2 that still derive content paths through the
// primary root. Each migrating task deletes its entries; T030 and T035 assert
// the map is empty. The value names the migrating task.
var pending = map[string]string{
	"internal/watcher/poll.go:rootSubPaths:Rel":                         "T011 (poll.go:241 -> Logical)",
	"internal/watcher/poll.go:diff:RootPath":                            "T011 (poll.go:338 -> fswalk from Real(sub))",
	"internal/watcher/inotify.go:Start:Resolve":                         "T013 (inotify.go:95)",
	"internal/watcher/inotify.go:addTree:Resolve":                       "T013 (inotify.go:163)",
	"internal/watcher/inotify.go:handle:Resolve":                        "T013 (inotify.go:227)",
	"internal/watcher/inotify.go:subPath:Rel":                           "T013 (inotify.go:274)",
	"cmd/bookshop/watch.go:newWatchManager:Resolve:p":                   "T013 (watch.go:49)",
	"internal/api/handler/library.go:healthFor:Resolve":                 "T016 (library.go:362)",
	"internal/api/handler/library.go:BrowseDirectories:ResolveExisting": "T018 (library.go:398)",
	"internal/api/handler/library.go:BrowseDirectories:Rel":             "T018 (library.go:415)",
	"internal/api/handler/library.go:confine:Rel":                       "T018 (library.go:630)",
}

type site struct {
	key  string
	pos  token.Position
	call string // method name or "-"
}

func scanRootLibrarySites(t *testing.T, root string) []site {
	t.Helper()
	var sites []site
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == "vendor" || n == "node_modules" || strings.HasPrefix(n, ".") && p != root {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(fset, p, nil, parser.ParseComments)
		if perr != nil {
			t.Fatalf("parse %s: %v", p, perr)
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		inPathx := strings.HasPrefix(rel, "internal/pathx/")

		for _, cg := range f.Comments {
			if strings.Contains(cg.Text(), "RootLibrary") {
				sites = append(sites, site{rel + ":comment:-", fset.Position(cg.Pos()), "-"})
			}
		}
		for _, decl := range f.Decls {
			fn := "(package)"
			if fd, ok := decl.(*ast.FuncDecl); ok {
				fn = fd.Name.Name
			}
			seen := map[token.Pos]bool{}
			add := func(id ast.Node, method string) {
				if seen[id.Pos()] {
					return
				}
				seen[id.Pos()] = true
				sites = append(sites, site{rel + ":" + fn + ":" + method, fset.Position(id.Pos()), method})
			}
			isRL := func(e ast.Expr) bool {
				if se, ok := e.(*ast.SelectorExpr); ok {
					x, ok := se.X.(*ast.Ident)
					return ok && x.Name == "pathx" && se.Sel.Name == "RootLibrary"
				}
				return false
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch v := n.(type) {
				case *ast.CallExpr:
					for _, a := range v.Args {
						if isRL(a) {
							m := "-"
							if se, ok := v.Fun.(*ast.SelectorExpr); ok {
								m = se.Sel.Name
							}
							add(a, m)
						}
					}
				case *ast.SelectorExpr:
					if isRL(v) {
						add(v, "-")
					}
				case *ast.Ident:
					// Inside package pathx the identifier is used unqualified.
					if inPathx && v.Name == "RootLibrary" {
						add(v, "-")
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return sites
}

func TestNoContentPathFromRootLibrary(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	sites := scanRootLibrarySites(t, root)

	foundAllowed := map[string]bool{}
	foundPending := map[string]bool{}
	var failures []string

	for _, s := range sites {
		inPathx := strings.HasPrefix(s.key, "internal/pathx/")
		// (1) forbidden primary-root helpers outside internal/pathx.
		if !inPathx && (s.call == "Rel" || s.call == "RootPath") {
			if _, ok := pending[s.key]; !ok {
				failures = append(failures, "forbidden "+s.call+"(pathx.RootLibrary, ...) outside internal/pathx at "+s.pos.String()+" (use Logical/Real/Contains)")
				continue
			}
		}
		// Keys with a trailing ":p" disambiguate the pending watch.go site; the
		// code keys are the first three fields.
		k := s.key
		if _, ok := allowed[k]; ok {
			foundAllowed[k] = true
			continue
		}
		if _, ok := pending[k]; ok {
			foundPending[k] = true
			continue
		}
		if k == "cmd/bookshop/watch.go:newWatchManager:Resolve" {
			continue // handled below (two sites share a key; see watchSites)
		}
		failures = append(failures, "pathx.RootLibrary use not in allowed/pending at "+s.pos.String()+" key "+k)
	}

	// cmd/bookshop/watch.go has two Resolve sites in one function: the p.Path
	// site (pending, T013) and the sub site (allowed). They share a key, so the
	// guard counts them: exactly two while pending, exactly one afterwards.
	const watchKey = "cmd/bookshop/watch.go:newWatchManager:Resolve"
	n := 0
	for _, s := range sites {
		if s.key == watchKey {
			n++
		}
	}
	_, watchPending := pending[watchKey+":p"]
	switch {
	case watchPending && n == 2:
		foundPending[watchKey+":p"] = true
		foundAllowed[watchKey] = true
	case !watchPending && n == 1:
		foundAllowed[watchKey] = true
	case n != 0 || watchPending:
		failures = append(failures, "cmd/bookshop/watch.go newWatchManager: unexpected number of Resolve(pathx.RootLibrary) sites")
	}

	// (2)/(3) stale entries.
	for k, why := range allowed {
		if !foundAllowed[k] {
			failures = append(failures, "stale allowed entry (site gone): "+k+" - "+why)
		}
	}
	for k, why := range pending {
		if !foundPending[k] {
			failures = append(failures, "stale pending entry (migrated? delete it): "+k+" - "+why)
		}
	}

	sort.Strings(failures)
	for _, f := range failures {
		t.Error(f)
	}
	t.Logf("sites=%d allowed=%d pending=%d", len(sites), len(allowed), len(pending))
}
