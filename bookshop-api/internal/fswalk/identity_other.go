//go:build !linux

package fswalk

import "io/fs"

// identity is unavailable off Linux; callers fall back to path identity.
func identity(fi fs.FileInfo) (dev, ino uint64, ok bool) { return 0, 0, false }
