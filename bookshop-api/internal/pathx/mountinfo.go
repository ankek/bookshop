package pathx

import (
	"bufio"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// MountSet is the set of mount points read from /proc/self/mountinfo.
type MountSet map[string]struct{}

// IsMountPoint reports whether the cleaned path is a mount point.
func (m MountSet) IsMountPoint(path string) bool {
	_, ok := m[filepath.Clean(path)]
	return ok
}

// ParseMountInfo parses mountinfo content: mount point = field 5, with octal
// escapes decoded; malformed lines are skipped.
func ParseMountInfo(r io.Reader) MountSet {
	set := MountSet{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		// id parent maj:min root mountpoint opts ... - fstype source superopts
		if len(fields) < 5 || !strings.HasPrefix(fields[4], "/") {
			continue
		}
		set[filepath.Clean(unescapeMountField(fields[4]))] = struct{}{}
	}
	return set
}

// ReadMountSet opens and parses mountinfo; any open/read failure yields an
// empty set.
func ReadMountSet(open func() (io.Reader, error)) MountSet {
	r, err := open()
	if err != nil || r == nil {
		slog.Warn("cannot read mountinfo; no legacy library roots will be discovered", "error", err)
		return MountSet{}
	}
	if c, ok := r.(io.Closer); ok {
		defer c.Close()
	}
	return ParseMountInfo(r)
}

// openMountInfo is the production opener.
func openMountInfo() (io.Reader, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	return f, nil
}

// unescapeMountField decodes the \ooo octal escapes the kernel uses for
// space, tab, newline and backslash in mountinfo fields.
func unescapeMountField(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && isOct(s[i+1]) && isOct(s[i+2]) && isOct(s[i+3]) {
			b.WriteByte((s[i+1]-'0')<<6 | (s[i+2]-'0')<<3 | (s[i+3] - '0'))
			i += 3
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isOct(c byte) bool { return c >= '0' && c <= '7' }
