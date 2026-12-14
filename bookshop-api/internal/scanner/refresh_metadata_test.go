package scanner

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/metadata"
)

// Red tests for the provenance-aware changed-file refresh in the scanner (spec
// 004-metadata, DEC-064 as amended in architecture 4.3; SC-002). The cover
// refresh now honours cover_locked and cover provenance; an all-locked book
// keeps its metadata while its DRM flag still refreshes. Same fixtures as
// refresh_test.go, real PostgreSQL.

func rfSetSources(t *testing.T, bookID int64, src map[string]string) {
	t.Helper()
	raw, err := json.Marshal(src)
	if err != nil {
		t.Fatal(err)
	}
	rfExec(t, `UPDATE book_metadata SET field_sources = $2::jsonb WHERE book_id = $1`, bookID, string(raw))
}

func rfSources(t *testing.T, bookID int64) map[string]string {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var raw []byte
	if err := pool.QueryRow(ctx, `SELECT field_sources FROM book_metadata WHERE book_id = $1`, bookID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// A changed file whose cover differs from the stored one: only the cover is
// different, so the assertions below are about the cover alone.
func rfChangeCover(t *testing.T, e *rfEnv, rel string, spec rfSpec) {
	t.Helper()
	spec.Cover = 90
	rfWriteEPUB(t, e.root, rel, spec, rfBase+300)
	e.scan(t)
}

// cover_locked keeps the stored cover (today the scanner ignores the lock),
// while an unlocked group of the same book still follows the file.
func TestRefreshProvenanceCoverLockedKeepsCover(t *testing.T) {
	e := rfSetup(t, false)
	rfWriteEPUB(t, e.root, "Dune.epub", rfOld, rfBase)
	e.scan(t)
	id := e.bookID(t, "Dune.epub")
	before := rfLoad(t, id)
	if before.CoverHash == "" {
		t.Fatal("precondition: the first scan stored a cover")
	}
	rfExec(t, `UPDATE book_metadata SET cover_locked = true WHERE book_id = $1`, id)

	spec := rfOld
	spec.Title = "New Title"
	rfChangeCover(t, e, "Dune.epub", spec)

	got := rfLoad(t, id)
	if got.CoverHash != before.CoverHash {
		t.Errorf("cover hash = %q, want the locked cover %q kept", got.CoverHash, before.CoverHash)
	}
	if !got.CoverAt.Equal(before.CoverAt) {
		t.Errorf("cover_updated_at bumped for a locked cover: %v -> %v", before.CoverAt, got.CoverAt)
	}
	if got.Title != "New Title" {
		t.Errorf("title = %q, want New Title (only the cover is locked)", got.Title)
	}
}

// Cover provenance decides whether a changed embedded cover replaces the stored
// one: PROVIDER and MANUAL covers are kept; EMBEDDED, GENERATED (A27) and a
// missing key follow the file.
func TestRefreshProvenanceCoverBySource(t *testing.T) {
	cases := []struct {
		name   string
		source string // "" = no key
		follow bool
	}{
		{"MANUAL kept", "MANUAL", false},
		{"PROVIDER kept", "PROVIDER:openlibrary", false},
		{"EMBEDDED followed", "EMBEDDED", true},
		{"GENERATED treated like EMBEDDED", "GENERATED", true},
		{"no key followed", "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := rfSetup(t, false)
			rfWriteEPUB(t, e.root, "Dune.epub", rfOld, rfBase)
			e.scan(t)
			id := e.bookID(t, "Dune.epub")
			before := rfLoad(t, id)
			if c.source != "" {
				rfSetSources(t, id, map[string]string{string(metadata.GroupCover): c.source})
			}

			rfChangeCover(t, e, "Dune.epub", rfOld)

			got := rfLoad(t, id)
			if c.follow {
				if got.CoverHash == before.CoverHash {
					t.Errorf("cover hash unchanged, want the new embedded cover to replace a %q cover", c.source)
				}
				if !got.CoverAt.After(before.CoverAt) {
					t.Errorf("cover_updated_at not bumped: %v -> %v", before.CoverAt, got.CoverAt)
				}
				// A replaced placeholder is no longer GENERATED.
				if s := rfSources(t, id)[string(metadata.GroupCover)]; s != "" && s != "EMBEDDED" {
					t.Errorf("field_sources[cover] = %q after an embedded cover replaced it, want EMBEDDED or no key", s)
				}
				return
			}
			if got.CoverHash != before.CoverHash {
				t.Errorf("cover hash = %q, want the %s cover %q kept", got.CoverHash, c.source, before.CoverHash)
			}
			if !got.CoverAt.Equal(before.CoverAt) {
				t.Errorf("cover_updated_at bumped for a %s cover: %v -> %v", c.source, before.CoverAt, got.CoverAt)
			}
			if s := rfSources(t, id)[string(metadata.GroupCover)]; s != c.source {
				t.Errorf("field_sources[cover] = %q, want %q kept", s, c.source)
			}
		})
	}
}

// A PROVIDER title survives a re-extract end to end while EMBEDDED groups of
// the same book (authors, categories) follow the file.
func TestRefreshProvenanceProviderTitleSurvivesReextract(t *testing.T) {
	e := rfSetup(t, false)
	rfWriteEPUB(t, e.root, "Dune.epub", rfOld, rfBase)
	e.scan(t)
	id := e.bookID(t, "Dune.epub")
	rfExec(t, `UPDATE book_metadata SET title = 'Provider Title' WHERE book_id = $1`, id)
	rfSetSources(t, id, map[string]string{"title": "PROVIDER:googlebooks"})

	rfWriteEPUB(t, e.root, "Dune.epub", rfNew, rfBase) // bigger file, new title/authors/categories
	e.scan(t)

	got := rfLoad(t, id)
	if got.Title != "Provider Title" {
		t.Errorf("title = %q, want the PROVIDER title kept", got.Title)
	}
	if !slices.Equal(got.Authors, []string{"New A", "New B"}) {
		t.Errorf("authors = %v, want [New A New B]", got.Authors)
	}
	if !slices.Equal(got.Categories, []string{"NewCat"}) {
		t.Errorf("categories = %v, want [NewCat]", got.Categories)
	}
	if s := rfSources(t, id)["title"]; s != "PROVIDER:googlebooks" {
		t.Errorf("field_sources[title] = %q, want PROVIDER:googlebooks", s)
	}
}

// A book with all 13 groups locked: a changed file leaves metadata, links and
// cover alone, yet its size, mtime and DRM flag refresh and one update goes out.
func TestRefreshProvenanceAllLockedBookKeepsMetadataRefreshesDRM(t *testing.T) {
	e := rfSetup(t, false)
	rfWriteEPUB(t, e.root, "Dune.epub", rfOld, rfBase)
	e.scan(t)
	id := e.bookID(t, "Dune.epub")
	before := rfLoad(t, id)
	if before.Files["Dune.epub"].DRM {
		t.Fatal("precondition: DRM false")
	}
	rfExec(t, `UPDATE book_metadata SET
	    title_locked = true, subtitle_locked = true, authors_locked = true, description_locked = true,
	    publisher_locked = true, published_date_locked = true, series_locked = true, isbn_locked = true,
	    page_count_locked = true, language_locked = true, categories_locked = true, tags_locked = true,
	    cover_locked = true
	  WHERE book_id = $1`, id)

	rfWriteEPUB(t, e.root, "Dune.epub", rfNew, rfBase) // new title, authors, categories, cover, DRM
	e.scan(t)

	got := rfLoad(t, id)
	if got.Title != "Old Title" {
		t.Errorf("title = %q, want Old Title kept", got.Title)
	}
	if !slices.Equal(got.Authors, before.Authors) || !slices.Equal(got.Categories, before.Categories) {
		t.Errorf("links changed: authors %v categories %v, want %v / %v",
			got.Authors, got.Categories, before.Authors, before.Categories)
	}
	if got.CoverHash != before.CoverHash || !got.CoverAt.Equal(before.CoverAt) {
		t.Errorf("cover changed for an all-locked book: %q -> %q", before.CoverHash, got.CoverHash)
	}
	f := got.Files["Dune.epub"]
	size, mtime := rfStat(t, e.root, "Dune.epub")
	if !f.DRM {
		t.Error("DRM flag not refreshed for an all-locked book")
	}
	if f.Size != size || f.ModUnix != mtime {
		t.Errorf("stored size/mtime = %d/%d, want %d/%d", f.Size, f.ModUnix, size, mtime)
	}
	e.wantOneUpdate(t, id)
}
