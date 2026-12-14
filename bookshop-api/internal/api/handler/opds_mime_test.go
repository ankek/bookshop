package handler

import (
	"testing"

	"github.com/bookshop-app/bookshop/internal/domain"
)

func TestOPDSMIME(t *testing.T) {
	tests := []struct {
		name string
		file domain.BookFile
		want string
	}{
		{"cb7", domain.BookFile{FileName: "a.cb7", FileType: domain.FileTypeCBX}, "application/x-cb7-compressed"},
		{"cbz", domain.BookFile{FileName: "a.cbz", FileType: domain.FileTypeCBX}, "application/vnd.comicbook+zip"},
		{"cbr falls back", domain.BookFile{FileName: "a.cbr", FileType: domain.FileTypeCBX}, "application/vnd.comicbook+zip"},
		{"m4b", domain.BookFile{FileName: "a.m4b", FileType: domain.FileTypeAudiobook}, "audio/mp4"},
		{"m4a", domain.BookFile{FileName: "a.m4a", FileType: domain.FileTypeAudiobook}, "audio/mp4"},
		{"mp3", domain.BookFile{FileName: "a.mp3", FileType: domain.FileTypeAudiobook}, "audio/mpeg"},
		{"opus", domain.BookFile{FileName: "a.opus", FileType: domain.FileTypeAudiobook}, "audio/ogg"},
		{"upper case ext", domain.BookFile{FileName: "A.M4B", FileType: domain.FileTypeAudiobook}, "audio/mp4"},
		{"epub falls back", domain.BookFile{FileName: "a.epub", FileType: domain.FileTypeEPUB}, "application/epub+zip"},
		{"pdf falls back", domain.BookFile{FileName: "a.pdf", FileType: domain.FileTypePDF}, "application/pdf"},
		{"unknown type", domain.BookFile{FileName: "a.xyz", FileType: domain.FileType("X")}, "application/octet-stream"},
		{"no extension", domain.BookFile{FileName: "a", FileType: domain.FileTypeFB2}, "application/x-fictionbook+xml"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := opdsMIME(&tt.file); got != tt.want {
				t.Errorf("opdsMIME(%q) = %q, want %q", tt.file.FileName, got, tt.want)
			}
		})
	}
}

func TestOPDSDownloadable(t *testing.T) {
	file := func(id int64, name string, ft domain.FileType) domain.BookFile {
		return domain.BookFile{ID: id, FileName: name, FileSubPath: "lib/" + name, FileType: ft}
	}
	allowed := &domain.User{Admin: true}
	denied := &domain.User{}

	tests := []struct {
		name    string
		user    *domain.User
		files   []domain.BookFile
		wantIDs []int64
	}{
		{"no download permission", denied, []domain.BookFile{file(1, "a.epub", domain.FileTypeEPUB)}, nil},
		{"nil user", nil, []domain.BookFile{file(1, "a.epub", domain.FileTypeEPUB)}, nil},
		{"epub and pdf", allowed, []domain.BookFile{file(1, "a.epub", domain.FileTypeEPUB), file(2, "a.pdf", domain.FileTypePDF)}, []int64{1, 2}},
		{"missing path skipped", allowed, []domain.BookFile{{ID: 1, FileName: "a.epub", FileType: domain.FileTypeEPUB}, file(2, "a.pdf", domain.FileTypePDF)}, []int64{2}},
		{"single audiobook linked", allowed, []domain.BookFile{file(1, "a.m4b", domain.FileTypeAudiobook)}, []int64{1}},
		{"two audiobooks unlinked, others kept", allowed, []domain.BookFile{file(1, "1.mp3", domain.FileTypeAudiobook), file(2, "2.mp3", domain.FileTypeAudiobook), file(3, "a.epub", domain.FileTypeEPUB)}, []int64{3}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := opdsDownloadable(tt.user, &domain.Book{Files: tt.files})
			if len(got) != len(tt.wantIDs) {
				t.Fatalf("got %d files, want %d", len(got), len(tt.wantIDs))
			}
			for i, f := range got {
				if f.ID != tt.wantIDs[i] {
					t.Errorf("file %d: id %d, want %d", i, f.ID, tt.wantIDs[i])
				}
			}
		})
	}
}
