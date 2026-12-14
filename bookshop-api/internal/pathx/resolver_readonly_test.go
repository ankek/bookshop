package pathx

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

// statfsFor returns a Statfs seam that reports read-only for the listed paths.
func statfsFor(roPaths ...string) func(string) (bool, error) {
	return func(p string) (bool, error) {
		if slices.Contains(roPaths, p) {
			return true, nil
		}
		return false, nil
	}
}

func TestReadOnlyAt(t *testing.T) {
	w := newWorld(t)
	nested := filepath.Join(w.lib, "ro")
	mustWrite(t, filepath.Join(nested, "f.epub"), "x")

	t.Run("root flag", func(t *testing.T) {
		set := w.set
		set.Extras = append([]ContentRoot(nil), w.set.Extras...)
		set.Extras[0].ReadOnly = true // bookdrop
		r := w.resolver(t, set)
		r.statfs = statfsFor() // statfs says writable everywhere
		if !r.ReadOnlyAt(filepath.Join(w.bookdrop, "x")) {
			t.Error("a file under a read-only root must be read-only")
		}
		if r.ReadOnlyAt(filepath.Join(w.bookdrop2, "x")) {
			t.Error("a sibling root must not inherit the flag")
		}
		if r.ReadOnlyAt(filepath.Join(w.lib, "a.epub")) {
			t.Error("the primary root is writable")
		}
	})

	t.Run("primary root flag", func(t *testing.T) {
		set := w.set
		set.Primary.ReadOnly = true
		r := w.resolver(t, set)
		r.statfs = statfsFor()
		if !r.ReadOnlyAt(filepath.Join(w.lib, "a.epub")) {
			t.Error("a file under a read-only primary must be read-only")
		}
		if r.ReadOnlyAt(filepath.Join(w.lib2, "ok", "b.epub")) {
			t.Error("extras are independent of the primary flag")
		}
	})

	t.Run("nested read-only directory", func(t *testing.T) {
		r := w.resolver(t, w.set)
		r.statfs = statfsFor(nested)
		if !r.ReadOnlyAt(filepath.Join(nested, "f.epub")) {
			t.Error("a file in a nested read-only mount must be read-only")
		}
		if r.ReadOnlyAt(filepath.Join(w.lib, "a.epub")) {
			t.Error("a file outside the nested mount must be writable")
		}
	})

	t.Run("statfs failure is not read-only", func(t *testing.T) {
		r := w.resolver(t, w.set)
		r.statfs = func(string) (bool, error) { return true, errors.New("statfs: boom") }
		if r.ReadOnlyAt(filepath.Join(w.lib, "a.epub")) {
			t.Error("a failing statfs must yield false (A26)")
		}
	})

	t.Run("writable by default", func(t *testing.T) {
		r := w.resolver(t, w.set)
		r.statfs = statfsFor()
		if r.ReadOnlyAt(filepath.Join(w.lib2, "ok", "b.epub")) {
			t.Error("expected writable")
		}
	})
}

func TestRemoveSeam(t *testing.T) {
	newR := func(t *testing.T, w *world, seam func(string) error, ro ...string) *Resolver {
		r := w.resolver(t, w.set)
		r.statfs = statfsFor(ro...)
		r.removeFn = seam
		return r
	}

	t.Run("seam receives the confined real path", func(t *testing.T) {
		w := newWorld(t)
		var got []string
		r := newR(t, w, func(p string) error { got = append(got, p); return nil })
		if err := r.Remove(RootLibrary, "library2/ok/b.epub"); err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(w.lib2, "ok", "b.epub")
		if len(got) != 1 || got[0] != want {
			t.Fatalf("seam calls = %v; want [%s]", got, want)
		}
	})

	for name, errno := range map[string]error{"EROFS": syscall.EROFS, "EACCES": syscall.EACCES} {
		t.Run(name+" maps to ErrReadOnly", func(t *testing.T) {
			w := newWorld(t)
			r := newR(t, w, func(string) error { return &os.PathError{Op: "remove", Path: "x", Err: errno} })
			if err := r.Remove(RootLibrary, "a.epub"); !errors.Is(err, ErrReadOnly) {
				t.Fatalf("err = %v; want ErrReadOnly", err)
			}
		})
	}

	t.Run("other errors pass through", func(t *testing.T) {
		w := newWorld(t)
		boom := errors.New("boom")
		r := newR(t, w, func(string) error { return boom })
		err := r.Remove(RootLibrary, "a.epub")
		if !errors.Is(err, boom) || errors.Is(err, ErrReadOnly) {
			t.Fatalf("err = %v; want the seam error unchanged", err)
		}
	})

	t.Run("read-only path refused before the seam", func(t *testing.T) {
		w := newWorld(t)
		called := false
		r := newR(t, w, func(string) error { called = true; return nil }, w.lib)
		if err := r.Remove(RootLibrary, "a.epub"); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("err = %v; want ErrReadOnly", err)
		}
		if called {
			t.Fatal("seam must not be reached for a read-only path")
		}
		mustExist(t, filepath.Join(w.lib, "a.epub"))
	})

	t.Run("read-only root flag refused before the seam", func(t *testing.T) {
		w := newWorld(t)
		set := w.set
		set.Extras = append([]ContentRoot(nil), w.set.Extras...)
		set.Extras[2].ReadOnly = true // library2
		called := false
		r := w.resolver(t, set)
		r.statfs = statfsFor()
		r.removeFn = func(string) error { called = true; return nil }
		if err := r.Remove(RootLibrary, "library2/ok/b.epub"); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("err = %v; want ErrReadOnly", err)
		}
		if called {
			t.Fatal("seam must not be reached")
		}
	})

	t.Run("READ_ONLY_STORAGE unchanged", func(t *testing.T) {
		w := newWorld(t)
		called := false
		r, err := NewMulti(w.set, w.imp, true)
		if err != nil {
			t.Fatal(err)
		}
		r.removeFn = func(string) error { called = true; return nil }
		if err := r.Remove(RootLibrary, "a.epub"); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("err = %v; want ErrReadOnly", err)
		}
		if called {
			t.Fatal("seam must not be reached")
		}
		mustExist(t, filepath.Join(w.lib, "a.epub"))
	})

	t.Run("outside the set never reaches the seam", func(t *testing.T) {
		w := newWorld(t)
		called := false
		r := newR(t, w, func(string) error { called = true; return nil })
		if err := r.Remove(RootLibrary, "../outside/f.epub"); !errors.Is(err, ErrOutsideRoot) {
			t.Fatalf("err = %v; want ErrOutsideRoot", err)
		}
		if called {
			t.Fatal("seam must not be reached")
		}
	})
}

// A29: a file link is removed itself, the target is never touched.
func TestRemoveFileLinkUnlinksLinkOnly(t *testing.T) {
	cases := map[string]func(w *world) (target string){
		"target in another root": func(w *world) string { return filepath.Join(w.lib2, "ok", "b.epub") },
		"target in same root":    func(w *world) string { return filepath.Join(w.lib, "a.epub") },
		"target outside the set": func(w *world) string { return filepath.Join(w.outside, "f.epub") },
	}
	for name, targetOf := range cases {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			target := targetOf(w)
			link := filepath.Join(w.lib, "book.epub")
			mustLink(t, target, link)

			if err := w.r.Remove(RootLibrary, "book.epub"); err != nil {
				t.Fatalf("Remove: %v", err)
			}
			if exists(link) {
				t.Error("the link must be removed")
			}
			if b, err := os.ReadFile(target); err != nil || len(b) == 0 {
				t.Errorf("target must be untouched: %q, %v", b, err)
			}
		})
	}
}

func TestWriteFileAtomicReadOnly(t *testing.T) {
	t.Run("refused on a read-only path", func(t *testing.T) {
		w := newWorld(t)
		r := w.resolver(t, w.set)
		r.statfs = statfsFor(w.lib)
		err := r.WriteFileAtomic(RootLibrary, "new.epub", []byte("x"), 0o644)
		if !errors.Is(err, ErrReadOnly) {
			t.Fatalf("err = %v; want ErrReadOnly", err)
		}
		if exists(filepath.Join(w.lib, "new.epub")) {
			t.Error("nothing may be written")
		}
		entries, _ := os.ReadDir(w.lib)
		for _, e := range entries {
			if e.Name() != "a.epub" {
				t.Errorf("unexpected entry %q (temp file left behind?)", e.Name())
			}
		}
	})

	t.Run("refused under a read-only extra root", func(t *testing.T) {
		w := newWorld(t)
		set := w.set
		set.Extras = append([]ContentRoot(nil), w.set.Extras...)
		set.Extras[2].ReadOnly = true
		r := w.resolver(t, set)
		r.statfs = statfsFor()
		err := r.WriteFileAtomic(RootLibrary, filepath.Join(w.lib2, "ok", "n.epub"), []byte("x"), 0o644)
		if !errors.Is(err, ErrReadOnly) {
			t.Fatalf("err = %v; want ErrReadOnly", err)
		}
		if exists(filepath.Join(w.lib2, "ok", "n.epub")) {
			t.Error("nothing may be written")
		}
	})

	t.Run("allowed on a writable path", func(t *testing.T) {
		w := newWorld(t)
		r := w.resolver(t, w.set)
		r.statfs = statfsFor()
		if err := r.WriteFileAtomic(RootLibrary, "new.epub", []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		mustExist(t, filepath.Join(w.lib, "new.epub"))
	})

	t.Run("import root is unaffected by library read-only state", func(t *testing.T) {
		w := newWorld(t)
		r := w.resolver(t, w.set)
		r.statfs = statfsFor(w.lib)
		if err := r.WriteFileAtomic(RootImport, "n.epub", []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("READ_ONLY_STORAGE unchanged", func(t *testing.T) {
		w := newWorld(t)
		r, err := NewMulti(w.set, w.imp, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.WriteFileAtomic(RootImport, "n.epub", []byte("x"), 0o644); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("err = %v; want ErrReadOnly", err)
		}
	})
}
