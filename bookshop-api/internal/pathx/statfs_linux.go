//go:build linux

package pathx

import "golang.org/x/sys/unix"

// flagsReadOnly reports whether statfs f_flags carries ST_RDONLY.
func flagsReadOnly(flags uint64) bool { return flags&uint64(unix.ST_RDONLY) != 0 }

// IsReadOnlyMount reports whether path lives on a read-only mount (statfs
// ST_RDONLY). A failing statfs returns the error and false.
func IsReadOnlyMount(path string) (bool, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return false, err
	}
	return flagsReadOnly(uint64(st.Flags)), nil
}
