package archive

import (
	"os"
	"path/filepath"
)

// SweepTemp creates dir with mode 0700 and removes every regular file in it
// (leftover spills from a crash). Directories and symlinks are left alone and
// never followed. It returns how many files it removed.
func SweepTemp(dir string) (removed int, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return 0, err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	var first error
	for _, e := range ents {
		if !e.Type().IsRegular() {
			continue
		}
		if rerr := os.Remove(filepath.Join(dir, e.Name())); rerr != nil {
			if first == nil {
				first = rerr
			}
			continue
		}
		removed++
	}
	return removed, first
}
