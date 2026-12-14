package handler

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
)

//go:fix inline
func strp(s string) *string { return new(s) }

// TestBookToDTOMetadataWire pins the M2 wire rules of bookToDTO that the REST
// goldens (a freshly scanned book) cannot reach: stored provenance, null for
// an empty group even when a source was recorded, EMBEDDED for a non-empty
// group without one, allLocked, the score and externalIds.
func TestBookToDTOMetadataWire(t *testing.T) {
	cover := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	score := int16(87)
	b := &domain.Book{ID: 1, LibraryID: 1, Metadata: domain.BookMetadata{
		Title:          "Dune",
		Subtitle:       new("   "), // blank: empty group
		Authors:        []string{"Frank Herbert"},
		Description:    new("Desert planet."),
		SeriesNumber:   new(float64(1)),
		ISBN10:         new("0441013597"),
		Tags:           []string{"favourite"},
		CoverUpdatedAt: &cover,
		TitleLocked:    true,
		TagsLocked:     true,
		FieldSources: map[string]string{
			"title":       "MANUAL",
			"subtitle":    "MANUAL", // recorded, but the group is empty now
			"description": "PROVIDER:openlibrary",
			"tags":        "MANUAL",
			"cover":       "GENERATED",
		},
		MatchScore:  &score,
		ExternalIDs: map[string]string{"openlibrary": "OL893415W"},
	}}

	got := bookToDTO(b, nil).Metadata
	want := map[string]any{
		"title": "MANUAL", "subtitle": nil, "authors": "EMBEDDED", "description": "PROVIDER:openlibrary",
		"publisher": nil, "publishedDate": nil, "series": "EMBEDDED", "isbn": "EMBEDDED",
		"pageCount": nil, "language": nil, "categories": nil, "tags": "MANUAL", "cover": "GENERATED",
	}
	raw, err := json.Marshal(got.FieldSources)
	if err != nil {
		t.Fatal(err)
	}
	var have map[string]any
	if err := json.Unmarshal(raw, &have); err != nil {
		t.Fatal(err)
	}
	if len(have) != 13 {
		t.Errorf("fieldSources has %d keys, want 13: %s", len(have), raw)
	}
	for k, w := range want {
		if have[k] != w {
			t.Errorf("fieldSources.%s = %v, want %v", k, have[k], w)
		}
	}
	if !got.TitleLocked || !got.TagsLocked || got.AuthorsLocked || got.AllLocked {
		t.Errorf("locks = title %v tags %v authors %v all %v", got.TitleLocked, got.TagsLocked, got.AuthorsLocked, got.AllLocked)
	}
	if got.MetadataMatchScore == nil || *got.MetadataMatchScore != 87 {
		t.Errorf("metadataMatchScore = %v, want 87", got.MetadataMatchScore)
	}
	if got.ExternalIDs["openlibrary"] != "OL893415W" || len(got.Tags) != 1 {
		t.Errorf("externalIds = %v, tags = %v", got.ExternalIDs, got.Tags)
	}
}

func TestBookToDTOMetadataDefaults(t *testing.T) {
	got := bookToDTO(&domain.Book{Metadata: domain.BookMetadata{Title: "x"}}, nil).Metadata
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for k, w := range map[string]string{
		"externalIds": "{}", "metadataMatchScore": "null", "allLocked": "false", "tags": "[]",
	} {
		if string(m[k]) != w {
			t.Errorf("%s = %s, want %s", k, m[k], w)
		}
	}
}

func TestBookToDTOAllLocked(t *testing.T) {
	md := domain.BookMetadata{
		TitleLocked: true, SubtitleLocked: true, AuthorsLocked: true, DescriptionLocked: true,
		PublisherLocked: true, PublishedDateLocked: true, SeriesLocked: true, ISBNLocked: true,
		PageCountLocked: true, LanguageLocked: true, CategoriesLocked: true, TagsLocked: true,
	}
	if bookToDTO(&domain.Book{Metadata: md}, nil).Metadata.AllLocked {
		t.Fatal("allLocked with cover unlocked")
	}
	md.CoverLocked = true
	if !bookToDTO(&domain.Book{Metadata: md}, nil).Metadata.AllLocked {
		t.Fatal("allLocked false with all 13 locked")
	}
}

//go:fix inline
func ptrFloat(f float64) *float64 { return new(f) }
