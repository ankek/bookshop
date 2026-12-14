package scanner

import (
	"testing"

	"github.com/bookshop-app/bookshop/internal/domain"
)

func TestFoundFileKeyDirDisplay(t *testing.T) {
	tests := []struct {
		name    string
		f       FoundFile
		key     domain.FileKey
		dir     string
		display string
	}{
		{"loose nested", FoundFile{SubPath: "fiction/Dune.epub"}, domain.FileKey{SubPath: "fiction/Dune.epub"}, "fiction", "fiction/Dune.epub"},
		{"loose root", FoundFile{SubPath: "Dune.epub"}, domain.FileKey{SubPath: "Dune.epub"}, ".", "Dune.epub"},
		{"entry root", FoundFile{SubPath: "fiction/books.zip", Entry: "Dune.epub"},
			domain.FileKey{SubPath: "fiction/books.zip", Entry: "Dune.epub"}, "fiction/books.zip", "fiction/books.zip › Dune.epub"},
		{"entry nested", FoundFile{SubPath: "books.zip", Entry: "sf/classics/Dune.epub"},
			domain.FileKey{SubPath: "books.zip", Entry: "sf/classics/Dune.epub"}, "books.zip/sf/classics", "books.zip › sf/classics/Dune.epub"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.f.Key(); got != tc.key {
				t.Errorf("Key = %+v, want %+v", got, tc.key)
			}
			if got := tc.f.Dir(); got != tc.dir {
				t.Errorf("Dir = %q, want %q", got, tc.dir)
			}
			if got := tc.f.Display(); got != tc.display {
				t.Errorf("Display = %q, want %q", got, tc.display)
			}
		})
	}
}

// A loose file and an entry of a zip with the same path are different keys,
// and the key is usable as a map key.
func TestFileKeyDistinguishesLooseAndEntry(t *testing.T) {
	m := map[domain.FileKey]int{}
	m[FoundFile{SubPath: "a.zip"}.Key()] = 1
	m[FoundFile{SubPath: "a.zip", Entry: "x.epub"}.Key()] = 2
	m[FoundFile{SubPath: "a.zip", Entry: "y.epub"}.Key()] = 3
	if len(m) != 3 {
		t.Fatalf("got %d keys, want 3", len(m))
	}
	pf := PrimaryFile([]FoundFile{
		{SubPath: "a.zip", Entry: "x.pdf", FileType: domain.FileTypePDF},
		{SubPath: "a.zip", Entry: "y.epub", FileType: domain.FileTypeEPUB},
	}, []domain.FileType{domain.FileTypeEPUB})
	if pf.Key() != (domain.FileKey{SubPath: "a.zip", Entry: "y.epub"}) {
		t.Fatalf("primary = %+v", pf.Key())
	}
}

// Grouping table for a loose-only library: Dir/Key refactor must not change
// who groups with whom in any mode.
func TestGroupFilesLooseOnlyTable(t *testing.T) {
	files := []FoundFile{
		file("Dune.epub", domain.FileTypeEPUB),
		file("Dune.pdf", domain.FileTypePDF),
		file("fiction/Dune.epub", domain.FileTypeEPUB),
		file("fiction/dune.pdf", domain.FileTypePDF),
		file("fiction/Messiah.epub", domain.FileTypeEPUB),
		file("scifi/Solo.mobi", domain.FileTypeMOBI),
	}
	tests := []struct {
		mode domain.OrganizationMode
		want [][]string // sorted groups, files sorted by sub-path
	}{
		{domain.ModeAutoDetect, [][]string{
			{"Dune.epub", "Dune.pdf"},
			{"fiction/Dune.epub", "fiction/dune.pdf"},
			{"fiction/Messiah.epub"},
			{"scifi/Solo.mobi"},
		}},
		{domain.ModeBookPerFolder, [][]string{
			{"Dune.epub", "Dune.pdf"},
			{"fiction/Dune.epub", "fiction/Messiah.epub", "fiction/dune.pdf"},
			{"scifi/Solo.mobi"},
		}},
		{domain.ModeBookPerFile, [][]string{
			{"Dune.epub"}, {"Dune.pdf"}, {"fiction/Dune.epub"}, {"fiction/Messiah.epub"},
			{"fiction/dune.pdf"}, {"scifi/Solo.mobi"},
		}},
	}
	for _, tc := range tests {
		t.Run(string(tc.mode), func(t *testing.T) {
			groups := GroupFiles(files, tc.mode)
			if len(groups) != len(tc.want) {
				t.Fatalf("got %d groups, want %d: %+v", len(groups), len(tc.want), groups)
			}
			for i, g := range groups {
				var got []string
				for _, f := range g.Files {
					got = append(got, f.SubPath)
				}
				if len(got) != len(tc.want[i]) {
					t.Fatalf("group %d (%q) = %v, want %v", i, g.Key, got, tc.want[i])
				}
				for j := range got {
					if got[j] != tc.want[i][j] {
						t.Fatalf("group %d (%q) = %v, want %v", i, g.Key, got, tc.want[i])
					}
				}
			}
		})
	}
}

// Group keys of a loose library are exactly what they were before the
// refactor (sub-path for BOOK_PER_FILE, lower-cased dir/base for AUTO_DETECT,
// directory for BOOK_PER_FOLDER).
func TestGroupKeysLooseUnchanged(t *testing.T) {
	files := []FoundFile{file("Fiction/Dune.epub", domain.FileTypeEPUB)}
	if k := GroupFiles(files, domain.ModeBookPerFile)[0].Key; k != "Fiction/Dune.epub" {
		t.Errorf("per-file key = %q", k)
	}
	if k := GroupFiles(files, domain.ModeAutoDetect)[0].Key; k != "fiction/dune" {
		t.Errorf("auto key = %q", k)
	}
	if k := GroupFiles(files, domain.ModeBookPerFolder)[0].Key; k != "Fiction" {
		t.Errorf("folder key = %q", k)
	}
}
