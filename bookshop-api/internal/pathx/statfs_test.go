package pathx

import (
	"path/filepath"
	"runtime"
	"testing"
)

const stRdonly = 0x1 // ST_RDONLY

func TestStatfsFlagReadOnly(t *testing.T) {
	if runtime.GOOS != "linux" {
		if flagsReadOnly(stRdonly) {
			t.Fatal("non-Linux builds are never read-only by statfs")
		}
		return
	}
	cases := []struct {
		name  string
		flags uint64
		want  bool
	}{
		{"zero", 0, false},
		{"rdonly", stRdonly, true},
		{"rdonly with other flags", stRdonly | 0x2 | 0x400, true},
		{"other flags only", 0x2 | 0x400, false},
	}
	for _, c := range cases {
		if got := flagsReadOnly(c.flags); got != c.want {
			t.Errorf("%s: flagsReadOnly(%#x) = %v, want %v", c.name, c.flags, got, c.want)
		}
	}
}

func TestStatfsMissingPathReturnsError(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("statfs is Linux only")
	}
	ro, err := IsReadOnlyMount(filepath.Join(t.TempDir(), "does-not-exist"))
	if err == nil {
		t.Fatal("statfs on a missing path must return an error")
	}
	if ro {
		t.Fatal("a failing statfs must report not read-only")
	}
}

func TestStatfsWritableDirIsNotReadOnly(t *testing.T) {
	ro, err := IsReadOnlyMount(t.TempDir())
	if err != nil {
		t.Fatalf("statfs on a temp dir: %v", err)
	}
	if ro {
		t.Fatal("a temp dir is writable, not a read-only mount")
	}
}
