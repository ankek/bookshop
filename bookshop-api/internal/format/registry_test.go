package format

import (
	"testing"

	"github.com/bookshop-app/bookshop/internal/domain"
)

func TestMetadataDRMProtectedZeroValueIsFalse(t *testing.T) {
	var m Metadata
	if m.DRMProtected {
		t.Fatal("zero Metadata must have DRMProtected == false")
	}
	if !m.Empty() {
		t.Fatal("zero Metadata must be Empty")
	}
}

func TestTypeForPathRecognisesExtensions(t *testing.T) {
	tests := []struct {
		path string
		want domain.FileType
	}{
		{"a.pdf", domain.FileTypePDF},
		{"a.epub", domain.FileTypeEPUB},
		{"a.cbz", domain.FileTypeCBX},
		{"a.cbr", domain.FileTypeCBX},
		{"a.cb7", domain.FileTypeCBX},
		{"a.fb2", domain.FileTypeFB2},
		{"a.mobi", domain.FileTypeMOBI},
		{"a.azw", domain.FileTypeAZW3},
		{"a.azw3", domain.FileTypeAZW3},
		{"a.m4b", domain.FileTypeAudiobook},
		{"/lib/Dir/Book.FB2", domain.FileTypeFB2},
		{"/lib/Dir/Book.AZW3", domain.FileTypeAZW3},
	}
	for _, tc := range tests {
		got, ok := TypeForPath(tc.path)
		if !ok || got != tc.want {
			t.Errorf("TypeForPath(%q) = %q, %v; want %q, true", tc.path, got, ok, tc.want)
		}
	}
}

func TestTypeForPathRejectsUnknown(t *testing.T) {
	for _, p := range []string{"a.txt", "a.docx", "noext", "a.fb2.bak", ""} {
		if got, ok := TypeForPath(p); ok {
			t.Errorf("TypeForPath(%q) = %q, true; want unrecognised", p, got)
		}
	}
}

func TestRegistryKnownFormatWithoutExtractor(t *testing.T) {
	r := NewRegistry()
	for _, ext := range []string{".fb2", ".mobi", ".azw3", ".azw", ".cb7"} {
		ft, ok := TypeForPath("book" + ext)
		if !ok {
			t.Fatalf("%s not recognised", ext)
		}
		if r.Supported(ft) {
			t.Errorf("%s: empty registry must not claim support", ext)
		}
		if e, ok := r.Extractor(ft); ok || e != nil {
			t.Errorf("%s: want no extractor yet, got %v", ext, e)
		}
	}
}

func TestDomainKnowsEveryRecognisedType(t *testing.T) {
	for ext, ft := range extensions {
		if !domain.ValidFileType(ft) {
			t.Errorf("%s maps to %q which the domain does not know", ext, ft)
		}
	}
}
