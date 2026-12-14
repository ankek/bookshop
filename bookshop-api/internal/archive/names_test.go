package archive

import (
	"testing"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
)

func TestNamesCP437(t *testing.T) {
	cases := []struct {
		name string
		raw  []byte
		flag uint16
		want string
	}{
		{"invalid UTF-8 decoded as CP437", []byte("caf\x82.epub"), 0, "café.epub"},
		{"CP437 umlauts", []byte("M\x81nchen.pdf"), 0, "München.pdf"},
		{"CP437 box char", []byte("a\xb3b.epub"), 0, "a│b.epub"},
		{"invalid UTF-8 even with flag 0x800", []byte("caf\x82.epub"), archivetest.FlagUTF8, "café.epub"},
		{"valid UTF-8 without flag 0x800 kept (A1)", []byte("книга.fb2"), 0, "книга.fb2"},
		{"valid UTF-8 with flag 0x800 kept", []byte("книга.fb2"), archivetest.FlagUTF8, "книга.fb2"},
		{"valid UTF-8 accents without flag kept", []byte("café.epub"), 0, "café.epub"},
		{"ASCII", []byte("plain.epub"), 0, "plain.epub"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := decodeName(tc.raw); got != tc.want {
				t.Errorf("decodeName(%q) = %q, want %q", tc.raw, got, tc.want)
			}
			ix, err := readIndex(t, archivetest.Build(spec{RawName: tc.raw, Flags: tc.flag, Body: []byte("x")}), DefaultLimits())
			if err != nil {
				t.Fatalf("ReadIndex: %v", err)
			}
			if got := names(ix); len(got) != 1 || got[0] != tc.want {
				t.Errorf("kept = %q, want [%q]", got, tc.want)
			}
		})
	}
}

func TestNormalizeName(t *testing.T) {
	l := DefaultLimits()
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"a.epub", "a.epub", true},
		{"a//b.epub", "a/b.epub", true},
		{"./a.epub", "a.epub", true},
		{"a/./b.epub", "a/b.epub", true},
		{"../a.epub", "", false},
		{"a/../b.epub", "", false},
		{"/a.epub", "", false},
		{"C:/a.epub", "", false},
		{"c:a.epub", "", false},
		{"a\x00b.epub", "", false},
		{`a\b.epub`, "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		got, ok := normalizeName(tc.in, l)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Errorf("normalizeName(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
