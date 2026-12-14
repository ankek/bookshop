package handler

import (
	"path"
	"strings"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// opdsExtMIME refines the per-type MIME by file extension where readers need
// the precise type (A5). REST keeps mimeForType.
var opdsExtMIME = map[string]string{
	".cb7":  "application/x-cb7-compressed",
	".cbz":  "application/vnd.comicbook+zip",
	".m4b":  "audio/mp4",
	".m4a":  "audio/mp4",
	".mp3":  "audio/mpeg",
	".opus": "audio/ogg",
}

// opdsMIME is the MIME type OPDS acquisition links and OPDS downloads use for
// file: the extension-refined type when known, else mimeForType.
func opdsMIME(file *domain.BookFile) string {
	ext := strings.ToLower(path.Ext(file.FileName))
	if m, ok := opdsExtMIME[ext]; ok {
		return m
	}
	return mimeForType(file.FileType)
}

// opdsDownloadable returns the files of book that OPDS may offer as
// acquisition links. The feed mapper and the OPDS download handler both call
// it so the feed and the route cannot disagree (R-10).
//
// A user without CAN_DOWNLOAD gets none. A file with no stored path is not
// present. Exactly one AUDIOBOOK file is linked; with more than one, those
// files get no link while the book's other files keep theirs (FR-017).
func opdsDownloadable(user *domain.User, book *domain.Book) []*domain.BookFile {
	if user == nil || !user.Can(domain.PermDownload) {
		return nil
	}
	audiobooks := 0
	for i := range book.Files {
		if book.Files[i].FileType == domain.FileTypeAudiobook {
			audiobooks++
		}
	}
	var out []*domain.BookFile
	for i := range book.Files {
		f := &book.Files[i]
		if f.FileSubPath == "" {
			continue
		}
		if f.FileType == domain.FileTypeAudiobook && audiobooks > 1 {
			continue
		}
		out = append(out, f)
	}
	return out
}
