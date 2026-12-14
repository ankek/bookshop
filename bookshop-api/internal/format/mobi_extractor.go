package format

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format/mobi"
	"github.com/bookshop-app/bookshop/internal/metadata"
)

// MOBI extracts metadata and the embedded cover from Mobipocket files.
type MOBI struct{}

// AZW3 extracts metadata and the embedded cover from AZW3 / KF8 files (and
// legacy .azw, which share the PalmDB container). It shares all logic with
// MOBI; only the reported file type differs.
type AZW3 struct{}

// FileType implements Extractor.
func (MOBI) FileType() domain.FileType { return domain.FileTypeMOBI }

// FileType implements Extractor.
func (AZW3) FileType() domain.FileType { return domain.FileTypeAZW3 }

// Extract implements Extractor.
func (MOBI) Extract(ctx context.Context, r io.ReaderAt, size int64) (Metadata, error) {
	return extractMOBI(ctx, r, size)
}

// Extract implements Extractor.
func (AZW3) Extract(ctx context.Context, r io.ReaderAt, size int64) (Metadata, error) {
	return extractMOBI(ctx, r, size)
}

// Cover implements Extractor.
func (MOBI) Cover(ctx context.Context, r io.ReaderAt, size int64) (Cover, error) {
	return coverMOBI(ctx, r, size)
}

// Cover implements Extractor.
func (AZW3) Cover(ctx context.Context, r io.ReaderAt, size int64) (Cover, error) {
	return coverMOBI(ctx, r, size)
}

// parseMOBI runs the PalmDB parser under recover(): the parser is bounds
// checked, but a hostile file must never crash a scan worker.
func parseMOBI(ctx context.Context, r io.ReaderAt, size int64) (b *mobi.Book, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	defer func() {
		if p := recover(); p != nil {
			b, err = nil, fmt.Errorf("mobi: malformed file: %v", p)
		}
	}()
	b, err = mobi.Parse(r, size)
	if err != nil {
		return nil, err
	}
	return b, nil
}

func extractMOBI(ctx context.Context, r io.ReaderAt, size int64) (Metadata, error) {
	b, err := parseMOBI(ctx, r, size)
	if err != nil {
		return Metadata{}, err
	}
	m := Metadata{
		Title:        strings.TrimSpace(b.FullName),
		Publisher:    strings.TrimSpace(b.Publisher),
		Description:  strings.TrimSpace(b.Description),
		Language:     normalizeLanguage(b.Language),
		DRMProtected: b.IsDRM(),
	}
	if m.Title == "" {
		m.Title = strings.TrimSpace(b.UpdateTitle)
	}
	for _, a := range b.Authors {
		if a = strings.TrimSpace(a); a != "" {
			m.Authors = append(m.Authors, a)
		}
	}
	if m.Language == "" {
		m.Language = b.LocaleLanguage
	}
	m.Categories = append(m.Categories, b.Subjects...)
	for _, raw := range b.ISBNs {
		if d, err := metadata.ValidISBN13(raw); err == nil {
			if m.ISBN13 == "" {
				m.ISBN13 = d
			}
		} else if d, err := metadata.ValidISBN10(raw); err == nil && m.ISBN10 == "" {
			m.ISBN10 = d
		}
	}
	if t, ok := parseFlexibleDate(b.PubDate); ok {
		m.PublishedAt = &t
	}
	return m, nil
}

func coverMOBI(ctx context.Context, r io.ReaderAt, size int64) (c Cover, err error) {
	b, err := parseMOBI(ctx, r, size)
	if err != nil {
		return Cover{}, err
	}
	defer func() {
		if p := recover(); p != nil {
			c, err = Cover{}, fmt.Errorf("mobi: malformed cover: %v", p)
		}
	}()
	data, err := b.ReadCover()
	if err != nil {
		if errors.Is(err, mobi.ErrNoCover) {
			return Cover{}, ErrNoMetadata
		}
		return Cover{}, err
	}
	return Cover{Data: data, ContentType: sniffImageType(data)}, nil
}
