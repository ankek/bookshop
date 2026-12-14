package scanner

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FR-029: the scanner and the watcher never read, write or reason about the
// duplicate pointer; hiding and promotion live entirely in the store and the
// dedup package. A restored or rescanned book keeps whatever the store decided.
//
// Test files (_test.go) are exempt: the guard protects PRODUCTION scanner and
// watcher code, and test fixtures legitimately seed the pointer through SQL. The
// needle is still assembled at run time so non-test files cannot trip it by accident.
func TestScannerNeverTouchesDuplicateOf(t *testing.T) {
	needle := "duplicate" + "_of"
	for _, root := range []string{".", filepath.Join("..", "watcher")} {
		if _, err := os.Stat(root); err != nil {
			continue // internal/watcher may not exist as its own package
		}
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(string(b), needle) {
				t.Errorf("%s contains %q: the scanner and watcher must not touch the duplicate pointer (FR-029)", path, needle)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
