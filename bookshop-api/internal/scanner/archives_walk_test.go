package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/bookshop-app/bookshop/internal/pathx"
)

// TestWalkArchiveCandidates: with scanArchives on a .zip is a candidate (never
// a FoundFile), dot-files and dot-dirs are skipped as for books, overlapping
// library paths do not duplicate it, and with the flag off zips are ignored.
func TestWalkArchiveCandidates(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "library")
	imp := filepath.Join(base, "import")
	files := map[string]string{
		"a/books.zip":      "zip",
		"a/Upper.ZIP":      "zip",
		"a/Loose.epub":     "epub",
		"a/.hidden.zip":    "zip",
		".dotdir/in.zip":   "zip",
		"a/notes.txt":      "txt",
		"a/archive.cbz":    "cbz",
		"b/nested/two.zip": "zip",
	}
	for rel, body := range files {
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(imp, 0o755); err != nil {
		t.Fatal(err)
	}
	resolver, err := pathx.New(root, imp, false)
	if err != nil {
		t.Fatal(err)
	}

	found, cands, err := Walk(context.Background(), resolver, []string{".", "a"}, true)
	if err != nil {
		t.Fatal(err)
	}
	var subs []string
	for _, c := range cands {
		subs = append(subs, c.SubPath)
		if c.Size != 3 || c.ModUnix == 0 {
			t.Errorf("candidate %s: size %d mtime %d", c.SubPath, c.Size, c.ModUnix)
		}
	}
	if want := []string{"a/Upper.ZIP", "a/books.zip", "b/nested/two.zip"}; !sameStrings(subs, want) {
		t.Errorf("candidates = %q, want %q (deduped, no dot files)", subs, want)
	}
	if len(found) != 2 {
		t.Errorf("found = %d files, want the epub and the cbz only", len(found))
	}

	found, cands, err = Walk(context.Background(), resolver, []string{"."}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 0 || len(found) != 2 {
		t.Errorf("flag off: %d candidates, %d found; want 0 and 2", len(cands), len(found))
	}
}
