package handler

import "testing"

func TestInflateSemaphore(t *testing.T) {
	for i := range inflateSlots {
		if !tryAcquireInflate() {
			t.Fatalf("slot %d of %d refused", i+1, inflateSlots)
		}
	}
	if tryAcquireInflate() {
		t.Fatal("slot beyond the limit was granted")
	}
	releaseInflate()
	if !tryAcquireInflate() {
		t.Fatal("no slot after a release")
	}
	for range inflateSlots {
		releaseInflate()
	}
}

func TestParseEntryCRC(t *testing.T) {
	cases := []struct {
		in   string
		want uint32
		ok   bool
	}{
		{"crc32:0000ffff", 0xffff, true},
		{"crc32:deadbeef", 0xdeadbeef, true},
		{"", 0, false},
		{"sha:abcd", 0, false},
		{"crc32:zz", 0, false},
		{"crc32:1ffffffff", 0, false},
	}
	for _, c := range cases {
		got, err := parseEntryCRC(c.in)
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("parseEntryCRC(%q) = %#x, %v", c.in, got, err)
		}
	}
}
