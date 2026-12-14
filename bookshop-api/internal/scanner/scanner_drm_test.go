package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
)

func drmFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "format", "testdata", "drm", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func putBytes(t *testing.T, root, rel string, b []byte) {
	t.Helper()
	full := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// drmFlags reads book_files.drm_protected keyed by file name. It opens its own
// pool: postgres.TestPool truncates, which would wipe the scan under test.
func drmFlags(t *testing.T) map[string]bool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	rows, err := pool.Query(context.Background(), `SELECT file_name, drm_protected FROM book_files`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		var drm bool
		if err := rows.Scan(&name, &drm); err != nil {
			t.Fatal(err)
		}
		out[name] = drm
	}
	return out
}

func withMOBI(s *Scanner, lib *domain.Library) {
	s.Extractors = format.NewRegistry(format.EPUB{}, format.PDF{}, format.CBZ{}, format.MOBI{}, format.AZW3{}, format.FB2{})
	lib.AllowedFormats = append(lib.AllowedFormats, domain.FileTypeMOBI)
}

func TestScanPersistsDRMFlag(t *testing.T) {
	s, lib, root, _ := newFixture(t)
	withMOBI(s, lib)

	writeEPUB(t, root, "Plain.epub", "Plain")
	putBytes(t, root, "Locked.epub", drmFixture(t, "epub-content-encrypted.epub"))
	putBytes(t, root, "Fonts.epub", drmFixture(t, "epub-font-obfuscation-only.epub"))
	putBytes(t, root, "LockedMobi.mobi", drmFixture(t, "mobi-encrypted-type2.mobi"))

	if _, err := s.Scan(context.Background(), lib, nil); err != nil {
		t.Fatal(err)
	}

	want := map[string]bool{
		"Plain.epub":      false,
		"Locked.epub":     true,
		"Fonts.epub":      false, // font obfuscation is not DRM
		"LockedMobi.mobi": true,
	}
	got := drmFlags(t)
	for name, exp := range want {
		if v, ok := got[name]; !ok || v != exp {
			t.Errorf("%s: drm_protected = %v (present %v), want %v", name, v, ok, exp)
		}
	}
}

// A DRM file that is not the group's primary, and one attached to an existing
// book by a later scan, are probed individually.
func TestScanPersistsDRMFlagForNonPrimaryAndAttachedFiles(t *testing.T) {
	s, lib, root, _ := newFixture(t)
	withMOBI(s, lib)

	writeEPUB(t, root, "Same.epub", "Same")
	putBytes(t, root, "Same.mobi", drmFixture(t, "mobi-encrypted-type2.mobi"))
	if _, err := s.Scan(context.Background(), lib, nil); err != nil {
		t.Fatal(err)
	}
	got := drmFlags(t)
	if got["Same.epub"] || !got["Same.mobi"] {
		t.Fatalf("non-primary: epub=%v mobi=%v, want false/true", got["Same.epub"], got["Same.mobi"])
	}

	writeEPUB(t, root, "Other.epub", "Other")
	if _, err := s.Scan(context.Background(), lib, nil); err != nil {
		t.Fatal(err)
	}
	putBytes(t, root, "Other.mobi", drmFixture(t, "mobi-encrypted-type1.mobi"))
	if _, err := s.Scan(context.Background(), lib, nil); err != nil {
		t.Fatal(err)
	}
	got = drmFlags(t)
	if got["Other.epub"] || !got["Other.mobi"] {
		t.Fatalf("attached: epub=%v mobi=%v, want false/true", got["Other.epub"], got["Other.mobi"])
	}
}
