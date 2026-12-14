// Package httpx holds the wire-level primitives that every endpoint shares.
//
// Gate G3 (input.md §5): the pagination envelope is implemented exactly once,
// here. Every paginated endpoint depends on it and getting it wrong breaks the
// entire web client at once.
package httpx

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// DefaultPageSize and MaxPageSize bound the `size` query parameter.
//
// DefaultPageSize is the built-in fallback. An administrator may raise or
// lower it for the whole server (domain.SettingDefaultPageSize); MaxPageSize
// is a hard ceiling and is not configurable, because it is what keeps one
// request from dumping a 50,000-book library.
const (
	DefaultPageSize = 20
	MaxPageSize     = 200
)

type contextKey string

const defaultPageSizeKey contextKey = "defaultPageSize"

// WithDefaultPageSize carries the administrator-configured page size for this
// request.
//
// It travels in the context rather than as a parameter to every list handler
// because the alternative is six handlers each growing a settings dependency
// they otherwise do not need — and the seventh, added later, silently keeping
// the built-in default. A value outside the valid range is ignored.
func WithDefaultPageSize(ctx context.Context, size int32) context.Context {
	if size < 1 || size > MaxPageSize {
		return ctx
	}
	return context.WithValue(ctx, defaultPageSizeKey, size)
}

// defaultPageSizeFrom returns the configured default, or the built-in one for
// a request that never passed through the middleware — an unauthenticated
// route, or a handler under test.
func defaultPageSizeFrom(ctx context.Context) int32 {
	if size, ok := ctx.Value(defaultPageSizeKey).(int32); ok {
		return size
	}
	return DefaultPageSize
}

// Sort mirrors the `sort` object Spring emits inside the page envelope.
//
// Field names and the sorted/unsorted/empty triple are frozen by C5.
type Sort struct {
	Sorted   bool `json:"sorted"`
	Unsorted bool `json:"unsorted"`
	Empty    bool `json:"empty"`
}

// Page reproduces Spring's `PagedModel` serialization
// (@EnableSpringDataWebSupport(pageSerializationMode = VIA_DTO)).
//
// FROZEN BY C5 — see api-structure.md §4. Do not add, remove, or rename a
// field, and do not add omitempty to any of them: the Angular services parse
// this shape on every list screen.
type Page[T any] struct {
	Content          []T   `json:"content"`
	TotalElements    int64 `json:"totalElements"`
	TotalPages       int32 `json:"totalPages"`
	Number           int32 `json:"number"`
	Size             int32 `json:"size"`
	First            bool  `json:"first"`
	Last             bool  `json:"last"`
	NumberOfElements int32 `json:"numberOfElements"`
	Empty            bool  `json:"empty"`
	Sort             Sort  `json:"sort"`
}

// NewPage builds the envelope from a materialized slice and the total count.
//
// content must never be nil: the envelope carries [] for an empty page, and a
// nil slice would serialize as null and break client code that iterates it.
func NewPage[T any](content []T, req PageRequest, totalElements int64) Page[T] {
	if content == nil {
		content = []T{}
	}

	size := req.Size
	if size <= 0 {
		size = DefaultPageSize
	}

	var totalPages int32
	if totalElements > 0 {
		totalPages = int32((totalElements + int64(size) - 1) / int64(size))
	}

	return Page[T]{
		Content:          content,
		TotalElements:    totalElements,
		TotalPages:       totalPages,
		Number:           req.Page,
		Size:             size,
		First:            req.Page == 0,
		Last:             totalPages == 0 || req.Page >= totalPages-1,
		NumberOfElements: int32(len(content)),
		Empty:            len(content) == 0,
		Sort: Sort{
			Sorted:   len(req.Sort) > 0,
			Unsorted: len(req.Sort) == 0,
			Empty:    len(req.Sort) == 0,
		},
	}
}

// ParseLimit reads a bare `limit` parameter for the non-paginated typeahead
// surfaces, clamped to the same ceiling as a page size so one endpoint cannot
// be used to dump the whole library in a single request.
func ParseLimit(raw string) (int32, error) {
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, NewError(ErrValidationFailed, "limit must be a positive integer")
	}
	if n > MaxPageSize {
		n = MaxPageSize
	}
	return int32(n), nil
}

// SortOrder is one parsed `field,direction` pair.
type SortOrder struct {
	Field      string
	Descending bool
}

// PageRequest is the parsed pagination triple: page, size, sort.
type PageRequest struct {
	Page int32
	Size int32
	Sort []SortOrder
}

// Offset is the SQL OFFSET for this request.
func (p PageRequest) Offset() int32 { return p.Page * p.Size }

// Limit is the SQL LIMIT for this request.
func (p PageRequest) Limit() int32 { return p.Size }

// OrderBy renders the sort orders as a SQL ORDER BY clause body.
//
// Every field is looked up in allowed, which maps an API-visible sort field to
// a vetted SQL expression. An unknown field is rejected rather than
// interpolated — the sort parameter is the one place a list endpoint would
// otherwise concatenate user input into SQL.
func (p PageRequest) OrderBy(allowed map[string]string, fallback string) (string, error) {
	if len(p.Sort) == 0 {
		return fallback, nil
	}

	parts := make([]string, 0, len(p.Sort))
	for _, o := range p.Sort {
		expr, ok := allowed[o.Field]
		if !ok {
			return "", NewError(ErrInvalidSortField, fmt.Sprintf("unknown sort field %q", o.Field))
		}
		if o.Descending {
			expr += " DESC"
		} else {
			expr += " ASC"
		}
		parts = append(parts, expr)
	}
	return strings.Join(parts, ", "), nil
}

// ParsePageRequest reads page, size, and the repeatable sort parameter.
//
// Zero-based page numbering matches Spring. An out-of-range size is clamped
// rather than rejected, matching the Java app's forgiving behavior.
func ParsePageRequest(r *http.Request) (PageRequest, error) {
	q := r.URL.Query()

	req := PageRequest{Page: 0, Size: defaultPageSizeFrom(r.Context())}

	if v := q.Get("page"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return req, NewError(ErrValidationFailed, "page must be a non-negative integer")
		}
		req.Page = int32(n)
	}

	if v := q.Get("size"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return req, NewError(ErrValidationFailed, "size must be a positive integer")
		}
		if n > MaxPageSize {
			n = MaxPageSize
		}
		req.Size = int32(n)
	}

	for _, raw := range q["sort"] {
		if raw == "" {
			continue
		}
		field, dir, found := strings.Cut(raw, ",")
		field = strings.TrimSpace(field)
		if field == "" {
			return req, NewError(ErrValidationFailed, "sort field must not be empty")
		}
		order := SortOrder{Field: field}
		if found {
			switch strings.ToLower(strings.TrimSpace(dir)) {
			case "desc":
				order.Descending = true
			case "asc", "":
			default:
				return req, NewError(ErrValidationFailed, "sort direction must be asc or desc")
			}
		}
		req.Sort = append(req.Sort, order)
	}

	return req, nil
}
