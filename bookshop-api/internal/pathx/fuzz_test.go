package pathx

import (
	"errors"
	"testing"
)

// FuzzLogicalPath: whatever the input, Real never panics; any accepted result
// lies inside the root set, and mapping back and forth is idempotent.
func FuzzLogicalPath(f *testing.F) {
	for _, s := range []string{
		"", ".", "..", "/", "a", "a/", "a/b", "a/../b", "../a", "a/../../b",
		"library2", "library2/ok/b.epub", "library2x/b.epub", "Library2/x",
		"bookdrop/x", "bookdrop2/x", "bookdrop-x/y", "a\x00b", `a\b`, "//a//b//",
		"/etc/passwd", "./a/./b", "library2/..", "library2/../library2/ok",
	} {
		f.Add(s)
	}
	w := newWorld(f)
	f.Fuzz(func(t *testing.T, in string) {
		real, err := w.r.Real(in)
		if err != nil {
			if !errors.Is(err, ErrOutsideRoot) {
				t.Fatalf("Real(%q) error %v is not ErrOutsideRoot", in, err)
			}
			return
		}
		if !w.r.Contains(real) {
			t.Fatalf("Real(%q) = %q is outside the set", in, real)
		}
		l1, err := w.r.Logical(real)
		if err != nil {
			t.Fatalf("Logical(%q): %v", real, err)
		}
		back, err := w.r.Real(l1)
		if err != nil || back != real {
			t.Fatalf("Real(Logical(%q)) = %q, %v (logical %q)", real, back, err, l1)
		}
		l2, err := w.r.Logical(back)
		if err != nil || l2 != l1 {
			t.Fatalf("clean is not idempotent: %q then %q (%v)", l1, l2, err)
		}
	})
}
