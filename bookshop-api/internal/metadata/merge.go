package metadata

// Mode is one of the four columns of the merge table (architecture 4.1).
type Mode string

const (
	ModeFillGaps  Mode = "FILL_GAPS"
	ModeOverwrite Mode = "OVERWRITE"
	ModeManual    Mode = "MANUAL"
	ModeReExtract Mode = "REEXTRACT"
)

// SkipReason explains why an incoming group was not applied.
type SkipReason string

const (
	SkipLocked          SkipReason = "LOCKED"
	SkipNotEmpty        SkipReason = "NOT_EMPTY"
	SkipManualProtected SkipReason = "MANUAL_PROTECTED"
	SkipUnchanged       SkipReason = "UNCHANGED"
	SkipStale           SkipReason = "STALE"
)

// Skip reports one group that Merge did not apply.
type Skip struct {
	Group  Group
	Reason SkipReason
}

// State is the current metadata of one book: values, locks and provenance.
// Sources has no entry (or the zero Provenance) for an empty group.
type State struct {
	Current Values
	Locked  map[Group]bool
	Sources map[Group]Provenance
}

// Change is the outcome for one applied group.
type Change struct {
	Value  Value
	Source Provenance
	Locked bool // the lock state after the apply
}

// Patch holds one Change per applied group; consumed by store.ApplyMetadataPatch.
type Patch map[Group]Change

// AllLocked reports whether every one of the 13 groups is locked.
func AllLocked(st State) bool {
	for _, f := range registry {
		if !st.Locked[f.Group] {
			return false
		}
	}
	return true
}

// Merge applies the table of architecture 4.1. src is the source of the
// incoming values: Provider(x) for FillGaps/Overwrite, Manual for ModeManual,
// Embedded for ModeReExtract. Pure; groups absent from in are untouched.
//
// Patch and skips follow the wire order of Groups(); keys of in that are not a
// known group are ignored. An applied empty value carries the zero Provenance,
// because an empty group has no source.
func Merge(st State, in Values, mode Mode, src Provenance) (Patch, []Skip) {
	patch := Patch{}
	var skips []Skip
	for _, f := range registry {
		g := f.Group
		v, ok := in[g]
		if !ok {
			continue
		}
		if reason, skip := decide(st, g, v, mode, src); skip {
			skips = append(skips, Skip{Group: g, Reason: reason})
			continue
		}
		ch := Change{Value: v, Source: src, Locked: st.Locked[g] || mode == ModeManual}
		if v.IsEmpty() {
			ch.Source = Provenance{}
		}
		patch[g] = ch
	}
	return patch, skips
}

// decide returns the skip reason for one incoming group, or skip=false to apply.
func decide(st State, g Group, v Value, mode Mode, src Provenance) (SkipReason, bool) {
	locked := st.Locked[g]
	kind := currentKind(st, g)

	if v.Equal(st.Current[g]) {
		// Nothing to write for empty-over-empty or for a value already stored
		// under src; a value equal to a PROVIDER/MANUAL one keeps its
		// provenance (A19). A manual re-save still applies when it has to turn
		// provenance or lock into MANUAL.
		same := kind == "" || currentSource(st, g) == src
		switch {
		case mode == ModeManual:
			if same && (kind == "" || locked) {
				return SkipUnchanged, true
			}
		case same || kind == KindProvider || kind == KindManual:
			if r, skip := tableSkip(mode, locked, kind); skip {
				return r, true
			}
			return SkipUnchanged, true
		}
	}
	return tableSkip(mode, locked, kind)
}

// tableSkip is the merge table of architecture 4.1 for an incoming value that
// differs from the current one. kind "" is an empty group.
func tableSkip(mode Mode, locked bool, kind Kind) (SkipReason, bool) {
	if mode == ModeManual {
		return "", false // a human may edit a locked field (A31)
	}
	if locked {
		return SkipLocked, true
	}
	switch mode {
	case ModeFillGaps:
		if kind != "" && kind != KindGenerated { // GENERATED counts as empty (A27)
			return SkipNotEmpty, true
		}
	case ModeOverwrite:
		if kind == KindManual {
			return SkipManualProtected, true
		}
	case ModeReExtract:
		if kind == KindProvider || kind == KindManual { // never clear (DEC-064)
			return SkipManualProtected, true
		}
	}
	return "", false
}

// currentKind classifies the current value of g: "" when empty, else the kind
// of its provenance.
func currentKind(st State, g Group) Kind {
	if st.Current[g].IsEmpty() {
		return ""
	}
	return currentSource(st, g).Kind
}

// currentSource is the provenance of a non-empty g. A value without a recorded
// source is EMBEDDED (field_sources: a missing key means EMBEDDED-or-empty).
func currentSource(st State, g Group) Provenance {
	if p := st.Sources[g]; p.Kind != "" {
		return p
	}
	return Embedded
}
