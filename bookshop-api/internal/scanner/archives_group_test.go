package scanner

import (
	"testing"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
)

// TestArchiveGrouping: the zip is a folder boundary for all three
// organization modes (FR-009).
func TestArchiveGrouping(t *testing.T) {
	cases := []struct {
		name  string
		mode  domain.OrganizationMode
		zip   []archivetest.Spec
		loose map[string][]byte
		want  []string
	}{
		{
			name: "AUTO_DETECT zip entries group by base name, a loose file beside the zip stays apart",
			mode: domain.ModeAutoDetect,
			zip: []archivetest.Spec{
				{Name: "Dune.epub", Body: epubWith(t, "Dune", false, 0)},
				{Name: "Dune.pdf", Body: pdfBytes()},
			},
			loose: map[string][]byte{"Dune.pdf": pdfBytes()},
			want: []string{
				"Dune.pdf",
				"books.zip!Dune.epub|books.zip!Dune.pdf",
			},
		},
		{
			name: "BOOK_PER_FOLDER each directory in the zip, root included, is one book",
			mode: domain.ModeBookPerFolder,
			zip: []archivetest.Spec{
				{Name: "a.epub", Body: epubWith(t, "A", false, 0)},
				{Name: "sub/b.epub", Body: epubWith(t, "B", false, 0)},
				{Name: "sub/c.pdf", Body: pdfBytes()},
				{Name: "sub/deep/d.epub", Body: epubWith(t, "D", false, 0)},
			},
			loose: map[string][]byte{"Loose.epub": epubWith(t, "Loose", false, 0)},
			want: []string{
				"Loose.epub",
				"books.zip!a.epub",
				"books.zip!sub/b.epub|books.zip!sub/c.pdf",
				"books.zip!sub/deep/d.epub",
			},
		},
		{
			name: "BOOK_PER_FILE every entry is a book",
			mode: domain.ModeBookPerFile,
			zip: []archivetest.Spec{
				{Name: "Dune.epub", Body: epubWith(t, "Dune", false, 0)},
				{Name: "Dune.pdf", Body: pdfBytes()},
			},
			loose: map[string][]byte{"Dune.pdf": pdfBytes()},
			want: []string{
				"Dune.pdf",
				"books.zip!Dune.epub",
				"books.zip!Dune.pdf",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newArchiveFixture(t, archiveOpts{mode: tc.mode})
			fx.put(t, "books.zip", archivetest.Build(tc.zip...))
			for p, b := range tc.loose {
				fx.put(t, p, b)
			}
			fx.scan(t, nil)
			if got := fx.bookGroups(t); !sameStrings(got, tc.want) {
				t.Errorf("books = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestArchiveAllowedFormatsAndPriority: the library's allowedFormats and
// formatPriority apply to entries exactly as to loose files (FR-008).
func TestArchiveAllowedFormatsAndPriority(t *testing.T) {
	t.Run("allowed formats filter entries", func(t *testing.T) {
		fx := newArchiveFixture(t, archiveOpts{
			allowed:  []domain.FileType{domain.FileTypeEPUB},
			priority: []domain.FileType{domain.FileTypeEPUB},
		})
		fx.put(t, "books.zip", archivetest.Build(
			archivetest.Spec{Name: "Dune.epub", Body: epubWith(t, "Dune", false, 0)},
			archivetest.Spec{Name: "Dune.pdf", Body: pdfBytes()},
			archivetest.Spec{Name: "notes.txt", Body: []byte("not a book")},
		))
		fx.scan(t, nil)

		want := []string{"books.zip!Dune.epub"}
		if got := fx.bookGroups(t); !sameStrings(got, want) {
			t.Errorf("books = %q, want %q (PDF not allowed, txt is no book)", got, want)
		}
		if n := fx.count(t, `SELECT count(*) FROM book_files WHERE file_type = 'PDF'`); n != 0 {
			t.Errorf("%d PDF rows for a library that does not allow PDF", n)
		}
	})

	for _, tc := range []struct {
		name     string
		priority []domain.FileType
		want     string
	}{
		{"EPUB first supplies the metadata", []domain.FileType{domain.FileTypeEPUB, domain.FileTypePDF}, "Dune From EPUB"},
		{"PDF first supplies the metadata", []domain.FileType{domain.FileTypePDF, domain.FileTypeEPUB}, "Dune From PDF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newArchiveFixture(t, archiveOpts{
				priority: tc.priority,
				registry: format.NewRegistry(format.EPUB{}, pdfStub{title: "Dune From PDF"}, format.CBZ{}),
			})
			fx.put(t, "books.zip", archivetest.Build(
				archivetest.Spec{Name: "Dune.epub", Body: epubWith(t, "Dune From EPUB", false, 0)},
				archivetest.Spec{Name: "Dune.pdf", Body: pdfBytes()},
			))
			fx.scan(t, nil)

			groups := fx.bookGroups(t)
			if len(groups) != 1 || groups[0] != "books.zip!Dune.epub|books.zip!Dune.pdf" {
				t.Fatalf("books = %q, want one book with both entries", groups)
			}
			if got := fx.titlesByFile(t)["Dune.epub"]; got != tc.want {
				t.Errorf("title = %q, want %q", got, tc.want)
			}
		})
	}
}
