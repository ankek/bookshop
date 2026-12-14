package metadata

import "testing"

func TestProvenanceFormat(t *testing.T) {
	cases := []struct {
		p    Provenance
		want string
	}{
		{Embedded, "EMBEDDED"},
		{Manual, "MANUAL"},
		{Generated, "GENERATED"},
		{Provider("googlebooks"), "PROVIDER:googlebooks"},
		{Provider("openlibrary"), "PROVIDER:openlibrary"},
		{Provenance{}, ""},
	}
	for _, c := range cases {
		t.Run(c.want, func(t *testing.T) {
			if got := c.p.String(); got != c.want {
				t.Errorf("String() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestProvenanceParseValid(t *testing.T) {
	cases := map[string]Provenance{
		"EMBEDDED":             Embedded,
		"MANUAL":               Manual,
		"GENERATED":            Generated,
		"PROVIDER:googlebooks": Provider("googlebooks"),
		"PROVIDER:openlibrary": Provider("openlibrary"),
	}
	for in, want := range cases {
		t.Run(in, func(t *testing.T) {
			got, err := ParseProvenance(in)
			if err != nil {
				t.Fatalf("ParseProvenance(%q) error: %v", in, err)
			}
			if got != want {
				t.Errorf("ParseProvenance(%q) = %+v, want %+v", in, got, want)
			}
		})
	}
}

func TestProvenanceParseRejectsUnknown(t *testing.T) {
	for _, in := range []string{"", "embedded", "Manual", "PROVIDER", "PROVIDER:", "provider:x", "PROVIDER:a:b", "PROVIDER: x", "USER", "EMBEDDED ", "GENERATED:x"} {
		t.Run(in, func(t *testing.T) {
			if got, err := ParseProvenance(in); err == nil {
				t.Errorf("ParseProvenance(%q) = %+v, want error", in, got)
			}
		})
	}
}

func TestProvenanceRoundTrip(t *testing.T) {
	for _, p := range []Provenance{Embedded, Manual, Generated, Provider("googlebooks")} {
		got, err := ParseProvenance(p.String())
		if err != nil || got != p {
			t.Errorf("round trip of %+v = %+v, %v", p, got, err)
		}
	}
}
