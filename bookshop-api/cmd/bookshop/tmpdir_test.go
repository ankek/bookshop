package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Startup creates DATA_DIR/tmp with mode 0700 and removes leftover spill files
// from a previous crash; it leaves directories alone and never follows links.
func TestStartupCreatesAndSweepsTmp(t *testing.T) {
	data := t.TempDir()
	tmp := filepath.Join(data, "tmp")

	got, err := prepareArchiveTmp(data)
	if err != nil || got != tmp {
		t.Fatalf("prepareArchiveTmp = %q, %v", got, err)
	}
	if st, err := os.Stat(tmp); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
		t.Fatalf("tmp dir: %v %v", st, err)
	}

	// A crash left spills behind, and the directory was loosened.
	for _, n := range []string{"zx-1", "zx-2"} {
		if err := os.WriteFile(filepath.Join(tmp, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(data, "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(tmp, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(tmp, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := prepareArchiveTmp(data); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(tmp); st.Mode().Perm() != 0o700 {
		t.Fatalf("mode after sweep = %v", st.Mode().Perm())
	}
	for _, n := range []string{"zx-1", "zx-2"} {
		if _, err := os.Lstat(filepath.Join(tmp, n)); !os.IsNotExist(err) {
			t.Fatalf("%s survived the sweep", n)
		}
	}
	for _, n := range []string{"link", "sub"} {
		if _, err := os.Lstat(filepath.Join(tmp, n)); err != nil {
			t.Fatalf("%s must be left alone: %v", n, err)
		}
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != "keep" {
		t.Fatalf("symlink target touched: %q %v", b, err)
	}
}

// A DATA_DIR that cannot hold tmp stops startup instead of failing later in a
// scan.
func TestStartupTmpFailureIsFatal(t *testing.T) {
	data := t.TempDir()
	if err := os.WriteFile(filepath.Join(data, "tmp"), []byte("a file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareArchiveTmp(data); err == nil {
		t.Fatal("expected an error when tmp is a regular file")
	}
}
