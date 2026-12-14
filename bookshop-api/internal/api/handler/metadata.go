package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	"github.com/bookshop-app/bookshop/internal/api/middleware"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
)

// Metadata serves single-book metadata edits and candidate search
// (contracts/metadata-rest.md). CAN_EDIT_METADATA, chain 8.
//
// Update (T013, with the candidate apply of T028) and Candidates (T028) are
// live. Service and Books must be wired.
type Metadata struct {
	// Service performs the edit transaction.
	Service *enrich.Service
	// Books resolves the book through the caller's visibility and renders the
	// book resource of the response.
	Books *Book
}

// Update is PUT /api/v1/books/{id}/metadata.
//
// Order matters: the book is resolved through visibleBooks first, so an
// invisible or unknown book is 404 before the body is even read.
func (h *Metadata) Update(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	book, err := h.Books.load(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	var req dto.UpdateMetadataRequest
	if err := decodeMetadataRequest(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	in, err := editInput(book, &req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	res, err := h.Service.Edit(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, editError(err))
		return
	}

	fields := make([]string, 0, len(res.Fields))
	for _, g := range res.Fields {
		fields = append(fields, string(g))
	}
	locks := make([]string, 0, len(res.Locks))
	for _, l := range res.Locks {
		state := "unlocked"
		if l.Locked {
			state = "locked"
		}
		locks = append(locks, string(l.Group)+":"+state)
	}
	// Field names and lock changes only; never values.
	attrs := []any{"bookId", book.ID, "fields", fields, "locks", locks, "source", metadata.Manual.String()}
	if in.Source != nil {
		attrs = []any{"bookId", book.ID, "fields", fields, "locks", locks,
			"source", metadata.Provider(in.Source.Provider).String(), "externalId", in.Source.ExternalID}
	}
	audit(r, auditlog.ActionMetadataUpdate, attrs...)

	updated, err := h.Books.Books.ByID(r.Context(), user, book.ID)
	if err != nil {
		httpx.WriteError(w, r, bookError(err))
		return
	}
	out, err := h.Books.toDTOs(r.Context(), user, []*domain.Book{updated})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK, out[0])
}

// Candidates is POST /api/v1/books/{id}/metadata/candidates. It only reads: the
// book comes through the caller's visibility, the providers are queried
// server-side and nothing is written.
func (h *Metadata) Candidates(w http.ResponseWriter, r *http.Request) {
	book, err := h.Books.load(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	var req dto.CandidatesRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) { // an empty body is "no override"
		httpx.WriteError(w, r, httpx.WrapError(httpx.ErrValidationFailed, "Malformed request body", err))
		return
	}
	if dec.More() {
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrValidationFailed, "Malformed request body"))
		return
	}

	m := book.Metadata
	isbn := ""
	if m.ISBN13 != nil && *m.ISBN13 != "" {
		isbn = *m.ISBN13
	} else if m.ISBN10 != nil {
		isbn = *m.ISBN10
	}
	res, err := h.Service.Candidates(r.Context(), enrich.CandidatesInput{
		BookID:      book.ID,
		Identity:    metadata.Identity{ISBN: isbn, Title: m.Title, Authors: m.Authors},
		ExternalIDs: m.ExternalIDs,
		Override: enrich.CandidateOverride{
			ISBN: req.ISBN, Title: req.Title, Author: req.Author, Providers: req.Providers,
		},
	})
	if err != nil {
		httpx.WriteError(w, r, editError(err))
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK, candidatesDTO(res))
}

// candidatesDTO maps the service result onto the wire (architecture 7.2).
func candidatesDTO(res enrich.CandidatesResult) dto.CandidatesResponse {
	out := dto.CandidatesResponse{
		BookID: res.BookID,
		Query: dto.CandidateQuery{
			ISBN: strPtr(res.Query.ISBN), Title: strPtr(res.Query.Title), Authors: res.Query.Authors,
		},
		Providers:  make([]dto.CandidateProviderStatus, 0, len(res.Providers)),
		Candidates: make([]dto.Candidate, 0, len(res.Candidates)),
	}
	for _, p := range res.Providers {
		out.Providers = append(out.Providers, dto.CandidateProviderStatus{ID: p.ID, Status: p.Status, Error: strPtr(p.Error)})
	}
	for _, c := range res.Candidates {
		out.Candidates = append(out.Candidates, dto.Candidate{
			Provider: c.Provider, ExternalID: c.ExternalID, MatchScore: c.MatchScore,
			Metadata: candidateMetadata(c.Values), CoverURL: strPtr(c.CoverURL),
		})
	}
	return out
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// candidateMetadata maps a provider record's values onto the book metadata
// keys. Absent groups are null (lists: empty). The ISBN group yields isbn13
// and, for a 978 prefix, the derived isbn10 (A54).
func candidateMetadata(v metadata.Values) dto.CandidateMetadata {
	str := func(g metadata.Group) *string { return strPtr(strings.TrimSpace(v[g].Str)) }
	list := func(g metadata.Group) []string {
		if l := v[g].List; len(l) > 0 {
			return l
		}
		return []string{}
	}
	m := dto.CandidateMetadata{
		Title: str(metadata.GroupTitle), Subtitle: str(metadata.GroupSubtitle),
		Authors: list(metadata.GroupAuthors), Description: str(metadata.GroupDescription),
		Publisher: str(metadata.GroupPublisher), Language: str(metadata.GroupLanguage),
		Categories: list(metadata.GroupCategories),
	}
	if s := str(metadata.GroupPublishedDate); s != nil {
		if d, err := metadata.ValidatePublishedDate(*s); err == nil {
			if t, err := time.Parse(time.DateOnly, d); err == nil {
				m.PublishedDate = dto.PtrTime(&t)
			}
		}
	}
	if s := str(metadata.GroupSeries); s != nil {
		if se, err := metadata.ParseSeries(*s); err == nil {
			m.SeriesName, m.SeriesNumber, m.SeriesTotal = strPtr(se.Name), se.Number, se.Total
		}
	}
	if s := str(metadata.GroupISBN); s != nil {
		if d, err := metadata.NormalizeISBN(*s); err == nil {
			m.ISBN13 = &d
			m.ISBN10 = isbn13To10(d)
		}
	}
	if s := str(metadata.GroupPageCount); s != nil {
		if n, err := strconv.Atoi(*s); err == nil && n > 0 {
			pc := int32(n)
			m.PageCount = &pc
		}
	}
	return m
}

// isbn13To10 returns the ISBN-10 of a 978-prefixed ISBN-13, or nil.
func isbn13To10(d string) *string {
	if len(d) != 13 || !strings.HasPrefix(d, "978") {
		return nil
	}
	sum := 0
	for i := range 9 {
		c := d[3+i]
		if c < '0' || c > '9' {
			return nil
		}
		sum += (10 - i) * int(c-'0')
	}
	check := (11 - sum%11) % 11
	out := d[3:12] + strconv.Itoa(check)
	if check == 10 {
		out = d[3:12] + "X"
	}
	return &out
}

var unknownFieldRe = regexp.MustCompile(`unknown field "([^"]*)"`)

// decodeMetadataRequest decodes the body strictly: an unknown or read-only key
// is 400 VALIDATION_FAILED naming the key.
func decodeMetadataRequest(r *http.Request, req *dto.UpdateMetadataRequest) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(req); err != nil {
		e := httpx.WrapError(httpx.ErrValidationFailed, "Malformed request body", err)
		if m := unknownFieldRe.FindStringSubmatch(err.Error()); m != nil {
			e.Message = "Invalid metadata"
			e.WithDetails([]string{m[1] + ": unknown field"})
		}
		return e
	}
	if dec.More() {
		return httpx.NewError(httpx.ErrValidationFailed, "Malformed request body")
	}
	return nil
}

func editInput(book *domain.Book, req *dto.UpdateMetadataRequest) (enrich.EditInput, error) {
	in := enrich.EditInput{BookID: book.ID, LibraryID: book.LibraryID, Locks: map[metadata.Group]bool{}}
	in.Title = opt(req.Title)
	in.Subtitle = opt(req.Subtitle)
	in.Authors = opt(req.Authors)
	in.Description = opt(req.Description)
	in.Publisher = opt(req.Publisher)
	in.PublishedDate = opt(req.PublishedDate)
	in.SeriesName = opt(req.SeriesName)
	in.SeriesNumber = opt(req.SeriesNumber)
	in.SeriesTotal = opt(req.SeriesTotal)
	in.ISBN10 = opt(req.ISBN10)
	in.ISBN13 = opt(req.ISBN13)
	in.PageCount = opt(req.PageCount)
	in.Language = opt(req.Language)
	in.Categories = opt(req.Categories)
	in.Tags = opt(req.Tags)
	if req.Source != nil {
		in.Source = &enrich.ProviderSource{Provider: req.Source.Provider, ExternalID: req.Source.ExternalID}
	}

	var details []string
	for _, l := range []struct {
		key   string
		group metadata.Group
		val   dto.Optional[bool]
	}{
		{"titleLocked", metadata.GroupTitle, req.TitleLocked},
		{"subtitleLocked", metadata.GroupSubtitle, req.SubtitleLocked},
		{"authorsLocked", metadata.GroupAuthors, req.AuthorsLocked},
		{"descriptionLocked", metadata.GroupDescription, req.DescriptionLocked},
		{"publisherLocked", metadata.GroupPublisher, req.PublisherLocked},
		{"publishedDateLocked", metadata.GroupPublishedDate, req.PublishedDateLocked},
		{"seriesLocked", metadata.GroupSeries, req.SeriesLocked},
		{"isbnLocked", metadata.GroupISBN, req.ISBNLocked},
		{"pageCountLocked", metadata.GroupPageCount, req.PageCountLocked},
		{"languageLocked", metadata.GroupLanguage, req.LanguageLocked},
		{"categoriesLocked", metadata.GroupCategories, req.CategoriesLocked},
		{"tagsLocked", metadata.GroupTags, req.TagsLocked},
		{"coverLocked", metadata.GroupCover, req.CoverLocked},
	} {
		if !l.val.Set {
			continue
		}
		v, ok := l.val.Get()
		if !ok {
			details = append(details, l.key+": must be true or false")
			continue
		}
		in.Locks[l.group] = v
	}
	if len(details) > 0 {
		return in, httpx.NewError(httpx.ErrValidationFailed, "Invalid metadata").WithDetails(details)
	}
	return in, nil
}

func opt[T any](o dto.Optional[T]) enrich.Opt[T] {
	return enrich.Opt[T]{Set: o.Set, Null: o.Null, Value: o.Value}
}

// editError maps a service error to its API error.
func editError(err error) error {
	var ve *enrich.ValidationError
	switch {
	case errors.As(err, &ve):
		return httpx.NewError(httpx.ErrValidationFailed, "Invalid metadata").WithDetails(ve.Details)
	case errors.Is(err, enrich.ErrBookNotFound):
		return httpx.NewError(httpx.ErrBookNotFound, "No such book")
	case errors.Is(err, enrich.ErrProviderNotFound):
		return httpx.NewError(httpx.ErrProviderNotFound, "No such provider")
	}
	return err
}
