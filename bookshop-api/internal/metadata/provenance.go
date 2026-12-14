package metadata

import (
	"fmt"
	"strings"
)

// Kind is the class of a provenance.
type Kind string

const (
	KindEmbedded  Kind = "EMBEDDED"
	KindManual    Kind = "MANUAL"
	KindGenerated Kind = "GENERATED" // cover only (A27)
	KindProvider  Kind = "PROVIDER"
)

// Provenance says where a stored value came from. The zero value means "none"
// (the group is empty). Provenance values are comparable with ==.
type Provenance struct {
	Kind Kind
	ID   string // provider id, only for KindProvider
}

var (
	Embedded  = Provenance{Kind: KindEmbedded}
	Manual    = Provenance{Kind: KindManual}
	Generated = Provenance{Kind: KindGenerated}
)

// Provider builds the provenance of a metadata provider.
func Provider(id string) Provenance { return Provenance{Kind: KindProvider, ID: id} }

const providerPrefix = string(KindProvider) + ":"

// String formats as EMBEDDED, MANUAL, GENERATED or PROVIDER:<id>; the zero value formats as "".
func (p Provenance) String() string {
	if p.Kind == KindProvider {
		return providerPrefix + p.ID
	}
	return string(p.Kind)
}

// ParseProvenance parses the stored string form. Unknown strings (including
// "PROVIDER:" with no id, wrong case and the empty string) are rejected.
func ParseProvenance(s string) (Provenance, error) {
	switch s {
	case string(KindEmbedded):
		return Embedded, nil
	case string(KindManual):
		return Manual, nil
	case string(KindGenerated):
		return Generated, nil
	}
	// A provider id is a single token: no separators and no whitespace.
	if id, ok := strings.CutPrefix(s, providerPrefix); ok && id != "" && !strings.ContainsAny(id, ": \t\r\n") {
		return Provider(id), nil
	}
	return Provenance{}, fmt.Errorf("metadata: unknown provenance %q", s)
}
