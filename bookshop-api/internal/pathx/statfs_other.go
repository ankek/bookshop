//go:build !linux

package pathx

// flagsReadOnly is always false off Linux.
func flagsReadOnly(flags uint64) bool { return false }

// IsReadOnlyMount is always false, nil off Linux.
func IsReadOnlyMount(path string) (bool, error) { return false, nil }
