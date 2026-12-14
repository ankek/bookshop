// Package metadata is the pure (no I/O, no app imports) metadata engine: field
// registry, provenance, tri-state values, the merge table of architecture 4.1,
// the match score of research R-6 and the validators of data-model.md.
package metadata

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Group is one of the 13 lock groups. The string value is the wire name.
type Group string

const (
	GroupTitle         Group = "title"
	GroupSubtitle      Group = "subtitle"
	GroupAuthors       Group = "authors"
	GroupDescription   Group = "description"
	GroupPublisher     Group = "publisher"
	GroupPublishedDate Group = "publishedDate"
	GroupSeries        Group = "series"
	GroupISBN          Group = "isbn"
	GroupPageCount     Group = "pageCount"
	GroupLanguage      Group = "language"
	GroupCategories    Group = "categories"
	GroupTags          Group = "tags"
	GroupCover         Group = "cover"
)

// Field describes one group in the registry.
type Field struct {
	Group    Group
	Columns  []string // storage columns the group maps to (series: 3, isbn: 2)
	Multi    bool     // multi-valued group, replaced as a set (authors, categories, tags)
	Validate func(Value) (Value, error)
}

// registry is in wire order. Multi-valued groups name their join table; cover
// names the column that records a cover change (the image lives on disk).
var registry = []Field{
	{GroupTitle, []string{"title"}, false, validateTitleValue},
	{GroupSubtitle, []string{"subtitle"}, false, textValidator(MaxShortText)},
	{GroupAuthors, []string{"book_authors"}, true, validateListValue},
	{GroupDescription, []string{"description"}, false, textValidator(MaxDescription)},
	{GroupPublisher, []string{"publisher"}, false, textValidator(MaxShortText)},
	{GroupPublishedDate, []string{"published_date"}, false, scalarValidator(ValidatePublishedDate)},
	{GroupSeries, []string{"series_name", "series_number", "series_total"}, false, validateSeriesValue},
	{GroupISBN, []string{"isbn10", "isbn13"}, false, scalarValidator(NormalizeISBN)},
	{GroupPageCount, []string{"page_count"}, false, scalarValidator(validatePageCountString)},
	{GroupLanguage, []string{"language"}, false, scalarValidator(ValidateLanguage)},
	{GroupCategories, []string{"book_categories"}, true, validateListValue},
	{GroupTags, []string{"book_tags"}, true, validateListValue},
	{GroupCover, []string{"cover_updated_at"}, false, textValidator(MaxShortText)},
}

var byGroup = func() map[Group]Field {
	m := make(map[Group]Field, len(registry))
	for _, f := range registry {
		m[f.Group] = f
	}
	return m
}()

// Groups returns the 13 groups in wire order:
// title, subtitle, authors, description, publisher, publishedDate, series,
// isbn, pageCount, language, categories, tags, cover.
func Groups() []Group {
	out := make([]Group, len(registry))
	for i, f := range registry {
		out[i] = f.Group
	}
	return out
}

// Registry returns the field registry in the order of Groups().
func Registry() []Field {
	out := make([]Field, len(registry))
	copy(out, registry)
	return out
}

// Lookup returns the registry entry of g.
func Lookup(g Group) (Field, bool) {
	f, ok := byGroup[g]
	return f, ok
}

// ParseGroup maps a wire name to its Group; unknown names are rejected.
func ParseGroup(s string) (Group, bool) {
	f, ok := byGroup[Group(s)]
	return f.Group, ok
}

// ---- per-group Value validators --------------------------------------------
//
// A null (or blank) value is a clear and passes for every group except title;
// the returned Value is meaningful only when the error is nil.

func validateTitleValue(v Value) (Value, error) {
	s, err := ValidateTitle(v.Str) // a null has Str "" and fails as required
	return StrValue(s), err
}

func validateListValue(v Value) (Value, error) {
	items, err := ValidateList(v.List) // a null clears to the empty set
	return ListValue(items...), err
}

func textValidator(max int) func(Value) (Value, error) {
	return scalarValidator(func(s string) (string, error) { return ValidateOptionalText(s, max) })
}

func scalarValidator(fn func(string) (string, error)) func(Value) (Value, error) {
	return func(v Value) (Value, error) {
		if v.IsEmpty() {
			return NullValue(), nil
		}
		s, err := fn(strings.TrimSpace(v.Str))
		return StrValue(s), err
	}
}

func validatePageCountString(s string) (string, error) {
	n, err := strconv.Atoi(s)
	if err == nil {
		err = ValidatePageCount(n)
	}
	return strconv.Itoa(n), err
}

// ---- series (A53) -----------------------------------------------------------

// Series is the decoded series group: its three columns.
type Series struct {
	Name   string
	Number *float64
	Total  *int32
}

// maxSeriesNumber is the exclusive bound of series_number numeric(10,2).
const maxSeriesNumber = 1e8

// Value encodes s as the canonical series Value.Str (A53): compact JSON
// {"name":"…","number":<num|null>,"total":<int|null>} in that key order, the
// number without trailing zeros. An all-empty series is a null value.
func (s Series) Value() Value {
	if s.Name == "" && s.Number == nil && s.Total == nil {
		return NullValue()
	}
	var b strings.Builder
	b.WriteString(`{"name":`)
	var nb bytes.Buffer
	enc := json.NewEncoder(&nb)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s.Name) // encoding a string cannot fail
	b.WriteString(strings.TrimSuffix(nb.String(), "\n"))
	b.WriteString(`,"number":`)
	if s.Number != nil {
		b.WriteString(strconv.FormatFloat(*s.Number, 'f', -1, 64))
	} else {
		b.WriteString("null")
	}
	b.WriteString(`,"total":`)
	if s.Total != nil {
		b.WriteString(strconv.FormatInt(int64(*s.Total), 10))
	} else {
		b.WriteString("null")
	}
	b.WriteString("}")
	return StrValue(b.String())
}

// ParseSeries decodes and validates a series Value.Str: the name is trimmed
// and capped at MaxShortText, the number is >= 0 and rounded to the two
// decimals the column stores, the total is a non-negative integer. Unknown
// keys are rejected; a missing key is null.
func ParseSeries(str string) (Series, error) {
	var raw struct {
		Name   *string      `json:"name"`
		Number *json.Number `json:"number"`
		Total  *json.Number `json:"total"`
	}
	dec := json.NewDecoder(strings.NewReader(str))
	dec.UseNumber()
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return Series{}, fmt.Errorf("metadata: series %q: %w", str, err)
	}
	if dec.More() {
		return Series{}, fmt.Errorf("metadata: series %q: trailing data", str)
	}
	var s Series
	if raw.Name != nil {
		name, err := ValidateOptionalText(*raw.Name, MaxShortText)
		if err != nil {
			return Series{}, fmt.Errorf("series name: %w", err)
		}
		s.Name = name
	}
	if raw.Number != nil {
		n, err := raw.Number.Float64()
		if err == nil {
			err = ValidateSeriesNumber(n)
		}
		if err == nil && n >= maxSeriesNumber {
			err = fmt.Errorf("metadata: series number %v is too large", n)
		}
		if err != nil {
			return Series{}, fmt.Errorf("series number: %w", err)
		}
		n = math.Round(n*100) / 100
		s.Number = &n
	}
	if raw.Total != nil {
		t, err := strconv.ParseInt(raw.Total.String(), 10, 32)
		if err == nil && t < 0 {
			err = fmt.Errorf("metadata: series total %d is negative", t)
		}
		if err != nil {
			return Series{}, fmt.Errorf("series total: %w", err)
		}
		t32 := int32(t)
		s.Total = &t32
	}
	return s, nil
}

// validateSeriesValue parses the A53 encoding and returns its canonical form,
// so Merge equality covers name, number and total alike.
func validateSeriesValue(v Value) (Value, error) {
	if v.IsEmpty() {
		return NullValue(), nil
	}
	s, err := ParseSeries(strings.TrimSpace(v.Str))
	if err != nil {
		return Value{}, err
	}
	return s.Value(), nil
}
