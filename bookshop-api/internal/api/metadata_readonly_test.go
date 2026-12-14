package api_test

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// T063 (SC-004, NFR-11): with READ_ONLY_STORAGE=true every M2 operation works
// and nothing under the library root is opened for writing; covers land under
// DATA_DIR only.

// libraryFingerprint is path, mode, size, mtime and content hash of every
// entry under root: any create, write, rename or delete changes it.
func libraryFingerprint(t *testing.T, root string) string {
	t.Helper()
	var sb strings.Builder
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		sum := ""
		if !d.IsDir() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			sum = fmt.Sprintf("%x", sha256.Sum256(b))
		}
		fmt.Fprintf(&sb, "%s %v %d %d %s\n", p, info.Mode(), info.Size(), info.ModTime().UnixNano(), sum)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return sb.String()
}

// lockLibrary makes the library root read-only on disk (dirs 0555, files
// 0444) so any write attempt fails with EACCES, and restores write access at
// cleanup so the temp dir can be removed. It reports whether the lock is
// effective: a root user ignores the permission bits, in which case the
// caller relies on the fingerprint comparison alone.
func lockLibrary(t *testing.T, root string) (enforced bool) {
	t.Helper()
	chmodTree := func(dir, file os.FileMode) {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				_ = os.Chmod(p, dir)
			} else {
				_ = os.Chmod(p, file)
			}
			return nil
		})
	}
	// Files first would be fine, but a 0555 dir must not block the walk's own
	// later entries, so lock bottom-up via two passes: files, then dirs.
	var files, dirs []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil {
			if d.IsDir() {
				dirs = append(dirs, p)
			} else {
				files = append(files, p)
			}
		}
		return nil
	})
	for _, p := range files {
		if err := os.Chmod(p, 0o444); err != nil {
			t.Fatal(err)
		}
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := os.Chmod(dirs[i], 0o555); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { chmodTree(0o755, 0o644) })

	if len(files) == 0 {
		t.Fatal("library root has no files to lock")
	}
	if f, err := os.OpenFile(files[0], os.O_WRONLY, 0); err == nil {
		_ = f.Close()
		t.Logf("library lock is NOT enforced (euid=%d): relying on the content/mtime snapshot", os.Geteuid())
		return false
	}
	return true
}

func TestMetadataReadOnly(t *testing.T) {
	f := newM2Flow(t, true)
	s := f.s

	enforced := lockLibrary(t, s.root)
	if os.Geteuid() != 0 && !enforced {
		t.Fatal("running as a non-root user but the read-only lock is not enforced")
	}
	before := libraryFingerprint(t, s.root)

	for _, st := range f.steps {
		st.run() // each step asserts its own success status
	}

	if after := libraryFingerprint(t, s.root); after != before {
		t.Errorf("the library root changed under READ_ONLY_STORAGE:\n--- before\n%s--- after\n%s", before, after)
	}

	// Covers live under DATA_DIR and nowhere in the library root.
	for _, id := range []int64{f.bookA} {
		if b := s.storedCover(id); len(b) == 0 {
			t.Errorf("no cover stored under DATA_DIR for book %d", id)
		}
	}
	err := filepath.WalkDir(s.root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.HasSuffix(p, ".epub") {
			t.Errorf("unexpected non-book file under the library root: %s", p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if src, locked := s.coverMeta(f.bookA); src == "" || !locked {
		t.Errorf("cover source=%q locked=%v after upload/fetch/generate", src, locked)
	}
}
