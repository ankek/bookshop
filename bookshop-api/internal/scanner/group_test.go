package scanner

import (
	"testing"

	"github.com/bookshop-app/bookshop/internal/domain"
)

func file(subPath string, t domain.FileType) FoundFile {
	name := subPath
	for i := len(subPath) - 1; i >= 0; i-- {
		if subPath[i] == '/' {
			name = subPath[i+1:]
			break
		}
	}
	return FoundFile{SubPath: subPath, FileName: name, FileType: t}
}

// The headline behavior of AUTO_DETECT: the same title as EPUB and PDF is one
// book with two files (input.md §2B success criteria).
func TestAutoDetectGroupsSameBaseName(t *testing.T) {
	files := []FoundFile{
		file("fiction/Dune.epub", domain.FileTypeEPUB),
		file("fiction/Dune.pdf", domain.FileTypePDF),
		file("fiction/Messiah.epub", domain.FileTypeEPUB),
	}

	groups := GroupFiles(files, domain.ModeAutoDetect)
	if len(groups) != 2 {
		t.Fatalf("got %d groups, want 2: %+v", len(groups), groups)
	}

	var dune *Group
	for i := range groups {
		if len(groups[i].Files) == 2 {
			dune = &groups[i]
		}
	}
	if dune == nil {
		t.Fatal("no group collected both Dune files")
	}
}

// MariaDB compared case-insensitively and the Java grouping inherited that.
// Losing it turns one book into two across an entire migrated library.
func TestAutoDetectIsCaseInsensitive(t *testing.T) {
	files := []FoundFile{
		file("fiction/Dune.epub", domain.FileTypeEPUB),
		file("fiction/dune.pdf", domain.FileTypePDF),
		file("fiction/DUNE.mobi", domain.FileTypeMOBI),
	}

	groups := GroupFiles(files, domain.ModeAutoDetect)
	if len(groups) != 1 {
		t.Fatalf("got %d groups, want 1 — case must not split a book: %+v", len(groups), groups)
	}
	if len(groups[0].Files) != 3 {
		t.Fatalf("group holds %d files, want 3", len(groups[0].Files))
	}
}

// Two books with the same base name in different folders are different books.
func TestAutoDetectSeparatesIdenticalNamesInDifferentFolders(t *testing.T) {
	files := []FoundFile{
		file("herbert/Chapter 1.epub", domain.FileTypeEPUB),
		file("asimov/Chapter 1.epub", domain.FileTypeEPUB),
	}

	groups := GroupFiles(files, domain.ModeAutoDetect)
	if len(groups) != 2 {
		t.Fatalf("got %d groups, want 2", len(groups))
	}
}

func TestBookPerFile(t *testing.T) {
	files := []FoundFile{
		file("fiction/Dune.epub", domain.FileTypeEPUB),
		file("fiction/Dune.pdf", domain.FileTypePDF),
	}

	groups := GroupFiles(files, domain.ModeBookPerFile)
	if len(groups) != 2 {
		t.Fatalf("got %d groups, want 2 — every file is its own book", len(groups))
	}
}

// BOOK_PER_FOLDER is the audiobook-friendly mode: many files, one book.
func TestBookPerFolder(t *testing.T) {
	files := []FoundFile{
		file("audio/Dune/01.mp3", domain.FileTypeAudiobook),
		file("audio/Dune/02.mp3", domain.FileTypeAudiobook),
		file("audio/Dune/03.mp3", domain.FileTypeAudiobook),
		file("audio/Messiah/01.mp3", domain.FileTypeAudiobook),
	}

	groups := GroupFiles(files, domain.ModeBookPerFolder)
	if len(groups) != 2 {
		t.Fatalf("got %d groups, want 2", len(groups))
	}
	for _, g := range groups {
		if g.Key == "audio/Dune" && len(g.Files) != 3 {
			t.Errorf("Dune holds %d files, want 3", len(g.Files))
		}
	}
}

func TestGroupingIsDeterministic(t *testing.T) {
	files := []FoundFile{
		file("c.epub", domain.FileTypeEPUB),
		file("a.epub", domain.FileTypeEPUB),
		file("b.epub", domain.FileTypeEPUB),
	}

	first := GroupFiles(files, domain.ModeAutoDetect)
	for range 5 {
		next := GroupFiles(files, domain.ModeAutoDetect)
		for i := range first {
			if first[i].Key != next[i].Key {
				t.Fatal("grouping order is not stable across runs")
			}
		}
	}
}

// The preferred format is the one offered first (input.md §2B).
func TestPrimaryFileHonorsFormatPriority(t *testing.T) {
	files := []FoundFile{
		file("Dune.pdf", domain.FileTypePDF),
		file("Dune.epub", domain.FileTypeEPUB),
	}

	got := PrimaryFile(files, []domain.FileType{domain.FileTypeEPUB, domain.FileTypePDF})
	if got.FileType != domain.FileTypeEPUB {
		t.Errorf("primary = %s, want EPUB", got.FileType)
	}

	// A format absent from the priority list must still yield a file rather
	// than nothing.
	only := []FoundFile{file("Dune.mobi", domain.FileTypeMOBI)}
	if got := PrimaryFile(only, []domain.FileType{domain.FileTypeEPUB}); got.FileType != domain.FileTypeMOBI {
		t.Errorf("primary = %s, want the fallback MOBI", got.FileType)
	}
}

func TestTitleFromFileName(t *testing.T) {
	tests := []struct{ in, want string }{
		{"Dune.epub", "Dune"},
		{"The_Left_Hand_of_Darkness.epub", "The Left Hand of Darkness"},
		{"Neuromancer.v2.pdf", "Neuromancer v2"},
		{"  Spaced  Out .cbz", "Spaced Out"},
	}
	for _, tc := range tests {
		if got := TitleFromFileName(tc.in); got != tc.want {
			t.Errorf("TitleFromFileName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
