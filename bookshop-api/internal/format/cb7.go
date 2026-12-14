package format

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"

	"github.com/bodgit/sevenzip"
)

// archiveEntry describes one file in a comic archive. Size is the size the
// archive header declares; for 7z (and zip) headers that is attacker
// controlled, so readers must also bound what they actually read.
type archiveEntry struct {
	Name  string
	Size  uint64
	IsDir bool
	idx   int // adapter-private index into the underlying file list
}

// comicArchive is the minimal view of an archive the comic extractor needs.
type comicArchive interface {
	Entries() []archiveEntry
	Open(e archiveEntry) (io.ReadCloser, error)
}

var sevenZipMagic = []byte{'7', 'z', 0xBC, 0xAF, 0x27, 0x1C}

// errEntryTooLarge is returned when an archive entry exceeds the read cap.
var errEntryTooLarge = errors.New("archive entry exceeds size limit")

// openComicArchive picks the container by magic bytes: 7z signature, else
// zip. Anything else falls through to the zip reader, whose error is the
// fallback (zip readers locate the end-of-central-directory record, so
// self-extracting or prefixed zips still work and keep prior CBZ behaviour).
func openComicArchive(r io.ReaderAt, size int64) (comicArchive, error) {
	head := make([]byte, len(sevenZipMagic))
	n, _ := r.ReadAt(head, 0)
	if n == len(head) && bytes.Equal(head, sevenZipMagic) {
		return openSevenZip(r, size)
	}
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, err
	}
	return zipArchive{zr}, nil
}

type zipArchive struct{ zr *zip.Reader }

func (a zipArchive) Entries() []archiveEntry {
	out := make([]archiveEntry, 0, len(a.zr.File))
	for i, f := range a.zr.File {
		out = append(out, archiveEntry{Name: f.Name, Size: f.UncompressedSize64, IsDir: f.FileInfo().IsDir(), idx: i})
	}
	return out
}

func (a zipArchive) Open(e archiveEntry) (io.ReadCloser, error) {
	return a.zr.File[e.idx].Open()
}

type sevenZipArchive struct{ zr *sevenzip.Reader }

// openSevenZip never panics on hostile input: the third-party parser is
// guarded so a malformed header is an error, not a crashed worker.
func openSevenZip(r io.ReaderAt, size int64) (a comicArchive, err error) {
	defer func() {
		if p := recover(); p != nil {
			a, err = nil, fmt.Errorf("malformed 7z archive: %v", p)
		}
	}()
	zr, err := sevenzip.NewReader(r, size)
	if err != nil {
		return nil, err
	}
	return sevenZipArchive{zr}, nil
}

func (a sevenZipArchive) Entries() []archiveEntry {
	out := make([]archiveEntry, 0, len(a.zr.File))
	for i, f := range a.zr.File {
		out = append(out, archiveEntry{Name: f.Name, Size: f.UncompressedSize, IsDir: f.FileInfo().IsDir(), idx: i})
	}
	return out
}

func (a sevenZipArchive) Open(e archiveEntry) (rc io.ReadCloser, err error) {
	defer func() {
		if p := recover(); p != nil {
			rc, err = nil, fmt.Errorf("malformed 7z entry: %v", p)
		}
	}()
	return a.zr.File[e.idx].Open()
}

// readEntryCapped reads one entry fully, failing if it exceeds limit. The
// declared size is checked before any decompression and the read itself is
// bounded too, because archive headers can lie about sizes.
func readEntryCapped(a comicArchive, e archiveEntry, limit int64) ([]byte, error) {
	if e.Size > uint64(limit) {
		return nil, fmt.Errorf("%w: %q declares %d bytes (limit %d)", errEntryTooLarge, e.Name, e.Size, limit)
	}
	rc, err := a.Open(e)
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: %q exceeds %d bytes", errEntryTooLarge, e.Name, limit)
	}
	return data, nil
}
