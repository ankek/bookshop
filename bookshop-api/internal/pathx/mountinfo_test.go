package pathx

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func miReader(lines ...string) func() (io.Reader, error) {
	return func() (io.Reader, error) {
		return strings.NewReader(strings.Join(lines, "\n") + "\n"), nil
	}
}

func TestMountinfoParsesMountPoints(t *testing.T) {
	set := ParseMountInfo(strings.NewReader(strings.Join([]string{
		"22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw",
		"36 22 98:0 /mnt1 /library2 ro,noatime master:1 - ext4 /dev/sdb1 rw,errors=continue",
		"37 22 98:1 / /libraries/bookdrop rw - ext4 /dev/sdc1 rw",
	}, "\n")))
	for _, p := range []string{"/", "/library2", "/libraries/bookdrop"} {
		if !set.IsMountPoint(p) {
			t.Errorf("IsMountPoint(%q) = false, want true", p)
		}
	}
	for _, p := range []string{"/library3", "/libraries", "/library", "/libraries/bookdrop/sub"} {
		if set.IsMountPoint(p) {
			t.Errorf("IsMountPoint(%q) = true, want false", p)
		}
	}
}

func TestMountinfoIsMountPointCleansArgument(t *testing.T) {
	set := ParseMountInfo(strings.NewReader("36 22 98:0 / /library2 rw - ext4 /dev/sdb1 rw\n"))
	if !set.IsMountPoint("/library2/") {
		t.Error("trailing slash must not defeat the lookup")
	}
	if !set.IsMountPoint("/library2/../library2") {
		t.Error("unclean path must be cleaned before the lookup")
	}
}

func TestMountinfoDecodesOctalEscapes(t *testing.T) {
	set := ParseMountInfo(strings.NewReader(strings.Join([]string{
		`40 22 98:0 / /my\040disk rw - ext4 /dev/sdb1 rw`,
		`41 22 98:1 / /tab\011dir rw - ext4 /dev/sdb2 rw`,
		`42 22 98:2 / /nl\012dir rw - ext4 /dev/sdb3 rw`,
		`43 22 98:3 / /back\134slash rw - ext4 /dev/sdb4 rw`,
	}, "\n")))
	for _, p := range []string{"/my disk", "/tab\tdir", "/nl\ndir", `/back\slash`} {
		if !set.IsMountPoint(p) {
			t.Errorf("IsMountPoint(%q) = false, want true (escape decoded)", p)
		}
	}
	if set.IsMountPoint(`/my\040disk`) {
		t.Error("the raw escaped form must not be in the set")
	}
}

func TestMountinfoSkipsMalformedLines(t *testing.T) {
	set := ParseMountInfo(strings.NewReader(strings.Join([]string{
		"",
		"garbage",
		"1 2 3",
		"1 2 3 /",
		"36 22 98:0 / /library2 rw - ext4 /dev/sdb1 rw",
		"   ",
		"37 22 98:1 / /library3 rw - ext4 /dev/sdc1 rw",
	}, "\n")))
	for _, p := range []string{"/library2", "/library3"} {
		if !set.IsMountPoint(p) {
			t.Errorf("valid line for %q lost after malformed ones", p)
		}
	}
	if set.IsMountPoint("garbage") || set.IsMountPoint("/") {
		t.Error("malformed lines must contribute nothing")
	}
}

func TestMountinfoReadFailureIsEmptySet(t *testing.T) {
	set := ReadMountSet(func() (io.Reader, error) { return nil, errors.New("no /proc") })
	if set == nil {
		t.Fatal("read failure must return a usable empty set, got nil")
	}
	if len(set) != 0 || set.IsMountPoint("/library2") {
		t.Fatalf("read failure must yield an empty set, got %v", set)
	}
}

func TestMountinfoReadMountSetParses(t *testing.T) {
	set := ReadMountSet(miReader("36 22 98:0 / /library2 rw - ext4 /dev/sdb1 rw"))
	if !set.IsMountPoint("/library2") {
		t.Fatal("ReadMountSet must parse what the opener returns")
	}
}
