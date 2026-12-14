// Package cover stores extracted cover images on disk.
//
// Covers live under DATA_DIR, not in the database: the schema records only the
// pointer and the change-detection hash (baseline schema, book_covers). Media
// is served from the filesystem so that a 20,000-book library does not put
// gigabytes of image data through the connection pool.
package cover

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	// Registered for DecodeConfig only. A cover whose format is not one of
	// these still stores fine; it simply records zero dimensions.
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
)

// Store writes and reads cover images.
type Store struct{ dir string }

// New prepares the cover directory under dataDir.
func New(dataDir string) (*Store, error) {
	dir := filepath.Join(dataDir, "covers")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create cover directory: %w", err)
	}
	return &Store{dir: dir}, nil
}

// Info describes a stored cover.
type Info struct {
	Hash   string
	Width  int32
	Height int32
}

// Put writes a book's cover, replacing any previous one.
//
// The write goes to a temporary file and is then renamed into place, so a
// crash mid-write leaves the previous cover intact rather than a truncated
// image (input.md §4, FILE FORMATS). The rule applies to generated media as
// much as to a user's own files: a half-written cover is served as a broken
// image on every subsequent request.
func (s *Store) Put(bookID int64, data []byte) (Info, error) {
	sum := sha256.Sum256(data)
	info := Info{Hash: hex.EncodeToString(sum[:16])}

	if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		info.Width = int32(cfg.Width)
		info.Height = int32(cfg.Height)
	}

	final := s.Path(bookID)
	tmp, err := os.CreateTemp(s.dir, ".cover-*")
	if err != nil {
		return info, fmt.Errorf("create temp cover: %w", err)
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return info, fmt.Errorf("write cover: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return info, err
	}
	if err := os.Rename(tmp.Name(), final); err != nil {
		return info, fmt.Errorf("install cover: %w", err)
	}
	return info, nil
}

// Path is where a book's cover is stored.
//
// The name is derived from an integer id, never from user input, so this path
// cannot escape the cover directory and does not need the pathx resolver —
// which confines the content and import roots, not application data.
func (s *Store) Path(bookID int64) string {
	return filepath.Join(s.dir, strconv.FormatInt(bookID, 10)+".img")
}

// Open returns the stored cover for reading.
func (s *Store) Open(bookID int64) (*os.File, os.FileInfo, error) {
	f, err := os.Open(s.Path(bookID))
	if err != nil {
		return nil, nil, err
	}
	stat, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, stat, nil
}

// Remove deletes a book's cover, ignoring a cover that was never written.
func (s *Store) Remove(bookID int64) error {
	err := os.Remove(s.Path(bookID))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// ContentType sniffs the stored format.
//
// The bytes are stored exactly as they were embedded in the book file rather
// than re-encoded, so the type is whatever the publisher used and is detected
// on read instead of being recorded in a column.
func ContentType(head []byte) string {
	ct := http.DetectContentType(head)
	if ct == "application/octet-stream" {
		return "image/jpeg"
	}
	return ct
}
