// Package scanner walks library folders, groups files into books, and
// reconciles the result against what the database already holds.
package scanner

import (
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// FoundFile is one book file discovered on disk.
type FoundFile struct {
	// SubPath is relative to the content root, never absolute.
	SubPath  string
	FileName string
	FileType domain.FileType
	Size     int64
	ModUnix  int64

	// Entry is the '/'-separated path inside the zip at SubPath; empty for a
	// loose file.
	Entry string
	// Hash is crc32:%08x for an entry, empty for a loose file.
	Hash string
	// ArchiveSize and ArchiveModUnix are the zip's own size and mtime, set on
	// entries only.
	ArchiveSize    int64
	ArchiveModUnix int64
}

// Key is the file's identity: the zip path plus entry (Entry "" when loose).
func (f FoundFile) Key() domain.FileKey { return domain.FileKey{SubPath: f.SubPath, Entry: f.Entry} }

// Dir is the folder the file groups under. For an entry the zip is a folder
// boundary: SubPath + "/" + path.Dir(Entry), so a root entry lives in SubPath.
func (f FoundFile) Dir() string {
	if f.Entry == "" {
		return filepath.Dir(f.SubPath)
	}
	if d := path.Dir(f.Entry); d != "." {
		return f.SubPath + "/" + d
	}
	return f.SubPath
}

// Display is the human-readable location used in progress and logs.
func (f FoundFile) Display() string {
	if f.Entry == "" {
		return f.SubPath
	}
	return f.SubPath + " \u203a " + f.Entry
}

// Group is a set of files that together form one book.
type Group struct {
	// Key identifies the group within a scan. It is the grouping criterion —
	// base name, folder, or path — and is used only during a single scan.
	Key   string
	Files []FoundFile
}

// GroupFiles collapses discovered files into books according to the library's
// organization mode (reverse-engineering.md §5, BookGroupingService).
//
// Grouping is pure: it takes files and returns groups, with no database and no
// filesystem access, so the three modes can be tested exhaustively.
func GroupFiles(files []FoundFile, mode domain.OrganizationMode) []Group {
	switch mode {
	case domain.ModeBookPerFile:
		return groupPerFile(files)
	case domain.ModeBookPerFolder:
		return groupPerFolder(files)
	default:
		return groupByBaseName(files)
	}
}

func groupPerFile(files []FoundFile) []Group {
	groups := make([]Group, 0, len(files))
	for _, f := range files {
		groups = append(groups, Group{Key: f.Display(), Files: []FoundFile{f}})
	}
	return sortGroups(groups)
}

func groupPerFolder(files []FoundFile) []Group {
	byDir := map[string][]FoundFile{}
	for _, f := range files {
		dir := f.Dir()
		byDir[dir] = append(byDir[dir], f)
	}
	return collect(byDir)
}

// groupByBaseName is AUTO_DETECT: Title.epub and Title.pdf are one book in two
// formats.
//
// The key is lower-cased because MariaDB compared case-insensitively and the
// Java app's grouping inherited that. Without it, "Dune.epub" and "dune.pdf"
// become two books where they used to be one — a silent behavior change that
// would show up as duplicates across an entire migrated library
// (input.md §3, §4).
func groupByBaseName(files []FoundFile) []Group {
	byBase := map[string][]FoundFile{}
	for _, f := range files {
		dir := f.Dir()
		base := strings.TrimSuffix(f.FileName, filepath.Ext(f.FileName))
		// The directory is part of the key: two books called "Chapter 1" in
		// different author folders are different books.
		key := strings.ToLower(filepath.Join(dir, base))
		byBase[key] = append(byBase[key], f)
	}
	return collect(byBase)
}

func collect(m map[string][]FoundFile) []Group {
	groups := make([]Group, 0, len(m))
	for key, files := range m {
		sort.Slice(files, func(i, j int) bool { return keyLess(files[i], files[j]) })
		groups = append(groups, Group{Key: key, Files: files})
	}
	return sortGroups(groups)
}

// sortGroups gives a scan a deterministic order, so progress reporting and
// test assertions are stable.
func sortGroups(groups []Group) []Group {
	sort.Slice(groups, func(i, j int) bool { return groups[i].Key < groups[j].Key })
	return groups
}

// PrimaryFile picks the file to serve for a group, using the library's format
// priority and falling back to the first file.
func PrimaryFile(files []FoundFile, priority []domain.FileType) FoundFile {
	for _, want := range priority {
		for _, f := range files {
			if f.FileType == want {
				return f
			}
		}
	}
	return files[0]
}

// TitleFromFileName derives a display title from a filename, for books whose
// files carry no embedded metadata.
//
// Deliberately conservative: it strips the extension and tidies separators,
// but does not try to parse authors or series out of the name. Guessing
// structure that is not there produces confidently wrong metadata, which is
// worse than a plain title the user can correct.
func TitleFromFileName(name string) string {
	base := strings.TrimSuffix(name, filepath.Ext(name))
	base = strings.NewReplacer("_", " ", ".", " ").Replace(base)
	return strings.Join(strings.Fields(base), " ")
}

// keyLess orders files by SubPath, then Entry. For loose files (Entry "")
// this is exactly the former SubPath ordering.
func keyLess(a, b FoundFile) bool {
	if a.SubPath != b.SubPath {
		return a.SubPath < b.SubPath
	}
	return a.Entry < b.Entry
}
