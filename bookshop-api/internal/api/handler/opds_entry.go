package handler

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/opds"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

const (
	relAcquisition = "http://opds-spec.org/acquisition"
	relImage       = "http://opds-spec.org/image"
	relThumbnail   = "http://opds-spec.org/image/thumbnail"

	// opdsCoverType is the declared type of cover links. The cover store keeps
	// whatever image the extractor found; the route sends the sniffed type.
	opdsCoverType = "image/jpeg"
)

// entryMapper turns books into OPDS entries for one request. It caches each
// library's format priority so a page of books costs one lookup per library.
type entryMapper struct {
	libraries  LibraryLookup
	user       *domain.User
	priorities map[int64][]domain.FileType
}

func newEntryMapper(libraries LibraryLookup, user *domain.User) *entryMapper {
	return &entryMapper{libraries: libraries, user: user, priorities: map[int64][]domain.FileType{}}
}

// entries maps books in order.
func (m *entryMapper) entries(ctx context.Context, books []*domain.Book) ([]opds.Entry, error) {
	out := make([]opds.Entry, 0, len(books))
	for _, b := range books {
		e, err := m.entry(ctx, b)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

// entry maps one book (FR-014..FR-018).
func (m *entryMapper) entry(ctx context.Context, b *domain.Book) (opds.Entry, error) {
	priority, err := m.priority(ctx, b.LibraryID)
	if err != nil {
		return opds.Entry{}, err
	}
	md := &b.Metadata

	e := opds.Entry{
		ID:         fmt.Sprintf("urn:bookshop:book:%d", b.ID),
		Title:      bookTitle(md),
		Updated:    b.UpdatedAt,
		Authors:    md.Authors,
		Language:   deref(md.Language),
		Publisher:  deref(md.Publisher),
		Identifier: isbnURN(md),
		Issued:     md.PublishedDate,
		Categories: md.Categories,
		Summary: opds.BuildSummary(opds.SummaryInput{
			Description:  deref(md.Description),
			SeriesName:   deref(md.SeriesName),
			SeriesNumber: md.SeriesNumber,
			DRM:          hasDRM(b),
		}),
	}
	e.Links = append(imageLinks(b), m.acquisitionLinks(b, priority)...)
	return e, nil
}

func (m *entryMapper) priority(ctx context.Context, libraryID int64) ([]domain.FileType, error) {
	if p, ok := m.priorities[libraryID]; ok {
		return p, nil
	}
	var p []domain.FileType
	lib, err := m.libraries.ByID(ctx, libraryID)
	switch {
	case err == nil:
		p = lib.FormatPriority
	case errors.Is(err, postgres.ErrNotFound):
	default:
		return nil, fmt.Errorf("library %d: %w", libraryID, err)
	}
	m.priorities[libraryID] = p
	return p, nil
}

// acquisitionLinks is one link per downloadable file, the library's primary
// format first. Eligibility is opdsDownloadable's, shared with the download
// route (R-10).
func (m *entryMapper) acquisitionLinks(b *domain.Book, priority []domain.FileType) []opds.Link {
	files := opdsDownloadable(m.user, b)
	if len(files) == 0 {
		return nil
	}
	if primary := b.PrimaryFile(priority); primary != nil {
		if i := slices.IndexFunc(files, func(f *domain.BookFile) bool { return f.ID == primary.ID }); i > 0 {
			files = slices.Concat(files[i:i+1], files[:i], files[i+1:])
		}
	}
	links := make([]opds.Link, 0, len(files))
	for _, f := range files {
		links = append(links, opds.Link{
			Rel:    relAcquisition,
			Href:   fmt.Sprintf("%s/books/%d/files/%d/download", opdsBase, b.ID, f.ID),
			Type:   opdsMIME(f),
			Title:  string(f.FileType),
			Length: f.SizeBytes,
		})
	}
	return links
}

// imageLinks are the cover and thumbnail links, absent without a cover. The
// version parameter is ignored by the route; it only changes the URL when the
// cover does, so clients may cache the image for a day (FR-018).
func imageLinks(b *domain.Book) []opds.Link {
	at := b.Metadata.CoverUpdatedAt
	if at == nil {
		return nil
	}
	v := "?v=" + strconv.FormatInt(at.Unix(), 10)
	base := fmt.Sprintf("%s/books/%d/", opdsBase, b.ID)
	return []opds.Link{
		{Rel: relImage, Href: base + "cover" + v, Type: opdsCoverType},
		{Rel: relThumbnail, Href: base + "thumbnail" + v, Type: opdsCoverType},
	}
}

func bookTitle(md *domain.BookMetadata) string {
	if sub := strings.TrimSpace(deref(md.Subtitle)); sub != "" {
		return md.Title + ": " + sub
	}
	return md.Title
}

// isbnURN prefers ISBN-13 over ISBN-10 and is empty without either.
func isbnURN(md *domain.BookMetadata) string {
	for _, isbn := range []*string{md.ISBN13, md.ISBN10} {
		if v := strings.TrimSpace(deref(isbn)); v != "" {
			return "urn:isbn:" + v
		}
	}
	return ""
}

func hasDRM(b *domain.Book) bool {
	return slices.ContainsFunc(b.Files, func(f domain.BookFile) bool { return f.DRMProtected })
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
