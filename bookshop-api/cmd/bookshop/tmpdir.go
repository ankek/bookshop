package main

import (
	"fmt"
	"log/slog"
	"path/filepath"

	"github.com/bookshop-app/bookshop/internal/archive"
)

// prepareArchiveTmp creates DATA_DIR/tmp (0700) and removes the spill files a
// crash may have left behind. It runs before anything can scan, so no live
// spill is ever swept. The spills themselves are unlinked at creation; this
// only matters after a kill between create and unlink.
func prepareArchiveTmp(dataDir string) (string, error) {
	dir := filepath.Join(dataDir, "tmp")
	removed, err := archive.SweepTemp(dir)
	if err != nil {
		return "", fmt.Errorf("prepare temp dir %s: %w", dir, err)
	}
	if removed > 0 {
		slog.Info("removed leftover archive spill files", "dir", dir, "files", removed)
	}
	return dir, nil
}
