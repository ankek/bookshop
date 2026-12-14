package pathx

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func newTestResolver(t *testing.T, readOnly bool) (*Resolver, string, string) {
	t.Helper()
	base := t.TempDir()
	lib := filepath.Join(base, "library")
	imp := filepath.Join(base, "import")
	for _, d := range []string{lib, imp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r, err := New(lib, imp, readOnly)
	if err != nil {
		t.Fatal(err)
	}
	return r, lib, imp
}

func TestResolveConfinesToRoot(t *testing.T) {
	r, lib, _ := newTestResolver(t, false)

	tests := []struct {
		name      string
		candidate string
		wantErr   bool
	}{
		{"relative inside", "fiction/dune.epub", false},
		{"absolute inside", filepath.Join(lib, "fiction", "dune.epub"), false},
		{"root itself", lib, false},
		{"dot dot escape", "../etc/passwd", true},
		{"nested dot dot escape", "fiction/../../etc/passwd", true},
		{"absolute elsewhere", "/etc/passwd", true},
		{"prefix collision", lib + "-backup/dune.epub", true},
		{"embedded dot dot normalizes back inside", "fiction/../comics/x.cbz", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := r.Resolve(RootLibrary, tc.candidate)
			if tc.wantErr {
				if !errors.Is(err, ErrOutsideRoot) {
					t.Fatalf("want ErrOutsideRoot, got %v (%q)", err, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !isWithin(lib, got) {
				t.Fatalf("%q escaped root %q", got, lib)
			}
		})
	}
}

// A symlink inside the library that points outside it must not be servable.
// Resolve alone cannot catch this; ResolveExisting must.
func TestResolveExistingRejectsEscapingSymlink(t *testing.T) {
	r, lib, _ := newTestResolver(t, false)

	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(lib, "escape.epub")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if _, err := r.Resolve(RootLibrary, link); err != nil {
		t.Fatalf("Resolve should accept the lexical path: %v", err)
	}
	if _, err := r.ResolveExisting(RootLibrary, link); !errors.Is(err, ErrOutsideRoot) {
		t.Fatalf("want ErrOutsideRoot for escaping symlink, got %v", err)
	}
}

func TestRootsAreIndependent(t *testing.T) {
	r, lib, imp := newTestResolver(t, false)

	if _, err := r.Resolve(RootImport, filepath.Join(lib, "x.epub")); !errors.Is(err, ErrOutsideRoot) {
		t.Fatalf("a library path must not resolve under the import root, got %v", err)
	}
	if _, err := r.Resolve(RootLibrary, filepath.Join(imp, "x.epub")); !errors.Is(err, ErrOutsideRoot) {
		t.Fatalf("an import path must not resolve under the library root, got %v", err)
	}
}

func TestWriteFileAtomic(t *testing.T) {
	r, lib, _ := newTestResolver(t, false)

	if err := r.WriteFileAtomic(RootLibrary, "meta/info.json", []byte(`{"a":1}`), 0o644); err == nil {
		t.Fatal("expected failure writing into a missing directory")
	}

	if err := os.MkdirAll(filepath.Join(lib, "meta"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := r.WriteFileAtomic(RootLibrary, "meta/info.json", []byte(`{"a":1}`), 0o644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(lib, "meta", "info.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"a":1}` {
		t.Fatalf("got %q", got)
	}

	// No temporary files may survive a successful write.
	entries, err := os.ReadDir(filepath.Join(lib, "meta"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected exactly one file, got %d", len(entries))
	}
}

// Safe mode is the storage kill switch for network filesystems. Every mutating
// helper must refuse, so a caller that forgot to check cannot write anyway.
func TestReadOnlyModeRefusesWrites(t *testing.T) {
	r, lib, _ := newTestResolver(t, true)

	if err := os.WriteFile(filepath.Join(lib, "book.epub"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := r.WriteFileAtomic(RootLibrary, "new.json", []byte("{}"), 0o644); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("want ErrReadOnly from WriteFileAtomic, got %v", err)
	}
	if err := r.Remove(RootLibrary, "book.epub"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("want ErrReadOnly from Remove, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(lib, "book.epub")); err != nil {
		t.Fatalf("safe mode must not have removed the file: %v", err)
	}
}

func TestRelIsRootRelative(t *testing.T) {
	r, lib, _ := newTestResolver(t, false)

	got, err := r.Rel(RootLibrary, filepath.Join(lib, "fiction", "dune.epub"))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join("fiction", "dune.epub"); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
