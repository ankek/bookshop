package archive

import (
	"os"
	"path/filepath"
	"testing"
)

// Red in T006; green in T008.

func TestTempSweepAtStartup(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "data", "tmp") // does not exist yet
	outside := filepath.Join(base, "outside.txt")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	removed, err := SweepTemp(dir)
	if err != nil || removed != 0 {
		t.Fatalf("first sweep = %d, %v; want 0, nil", removed, err)
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		t.Fatalf("SweepTemp must create %s: %v", dir, err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("created dir mode = %o, want 0700", st.Mode().Perm())
	}

	// Leftovers: two regular files, a subdirectory with a file, a symlink out.
	for _, n := range []string{"zx-1", "zx-2"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}

	removed, err = SweepTemp(dir)
	if err != nil || removed != 2 {
		t.Fatalf("sweep = %d, %v; want 2, nil", removed, err)
	}
	for _, n := range []string{"zx-1", "zx-2"} {
		if _, err := os.Lstat(filepath.Join(dir, n)); !os.IsNotExist(err) {
			t.Fatalf("%s should be removed (err=%v)", n, err)
		}
	}
	// Only regular files go: directories, their contents and symlinks stay,
	// and a symlink's target is never followed.
	for _, p := range []string{filepath.Join(dir, "sub", "f"), filepath.Join(dir, "link"), outside} {
		if _, err := os.Lstat(p); err != nil {
			t.Fatalf("%s must survive: %v", p, err)
		}
	}
	if removed, err = SweepTemp(dir); err != nil || removed != 0 {
		t.Fatalf("idempotent sweep = %d, %v", removed, err)
	}
}
