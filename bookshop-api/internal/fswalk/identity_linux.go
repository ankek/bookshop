package fswalk

import (
	"io/fs"
	"syscall"
)

// identity returns the (device, inode) of fi.
func identity(fi fs.FileInfo) (dev, ino uint64, ok bool) {
	st, isStat := fi.Sys().(*syscall.Stat_t)
	if !isStat || st == nil {
		return 0, 0, false
	}
	return uint64(st.Dev), uint64(st.Ino), true //nolint:unconvert // widths differ per arch
}
