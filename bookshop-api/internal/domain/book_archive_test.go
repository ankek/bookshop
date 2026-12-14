package domain

import "testing"

func TestBookHasArchiveEntry(t *testing.T) {
	e := "a/b.epub"
	tests := []struct {
		name  string
		files []BookFile
		want  bool
	}{
		{"no files", nil, false},
		{"loose only", []BookFile{{FileSubPath: "a.pdf"}}, false},
		{"entry only", []BookFile{{FileSubPath: "z.zip", ArchiveEntry: &e}}, true},
		{"loose then entry", []BookFile{{FileSubPath: "a.pdf"}, {FileSubPath: "z.zip", ArchiveEntry: &e}}, true},
	}
	for _, tc := range tests {
		if got := (Book{Files: tc.files}).HasArchiveEntry(); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}
