package metadata

import (
	"fmt"
	"testing"
)

// ---- Value helpers -------------------------------------------------------

func TestValueIsEmpty(t *testing.T) {
	cases := []struct {
		name string
		v    Value
		want bool
	}{
		{"zero", Value{}, true},
		{"null", NullValue(), true},
		{"blank string", StrValue("   \t"), true},
		{"empty list", ListValue(), true},
		{"string", StrValue("x"), false},
		{"list", ListValue("a"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.v.IsEmpty(); got != c.want {
				t.Errorf("IsEmpty = %v, want %v", got, c.want)
			}
		})
	}
}

func TestValueEqual(t *testing.T) {
	if !StrValue("a").Equal(StrValue("a")) {
		t.Error("equal strings reported unequal")
	}
	if StrValue("a").Equal(StrValue("b")) {
		t.Error("different strings reported equal")
	}
	if !ListValue("A", "b").Equal(ListValue("B", "a")) {
		t.Error("lists are sets, case-insensitive: want equal")
	}
	if ListValue("a").Equal(ListValue("a", "b")) {
		t.Error("different sets reported equal")
	}
}

// ---- merge-table oracle --------------------------------------------------

// curKind enumerates the "current" dimension of the table.
type curKind int

const (
	curEmpty curKind = iota
	curEmbedded
	curProvider
	curManual
	curGenerated // cover only (A27)
)

func (c curKind) String() string {
	return [...]string{"empty", "EMBEDDED", "PROVIDER:x", "MANUAL", "GENERATED"}[c]
}

type outcome struct {
	apply  bool
	reason SkipReason
}

// oracle encodes architecture 4.1 independently of the implementation.
// Incoming values in the table always differ from the current one.
func oracle(mode Mode, locked bool, cur curKind) outcome {
	switch mode {
	case ModeManual:
		return outcome{apply: true} // a human may edit a locked field
	case ModeFillGaps:
		switch {
		case locked:
			return outcome{reason: SkipLocked}
		case cur == curEmpty || cur == curGenerated:
			return outcome{apply: true}
		default:
			return outcome{reason: SkipNotEmpty}
		}
	case ModeOverwrite:
		switch {
		case locked:
			return outcome{reason: SkipLocked}
		case cur == curManual:
			return outcome{reason: SkipManualProtected}
		default:
			return outcome{apply: true}
		}
	case ModeReExtract:
		switch {
		case locked:
			return outcome{reason: SkipLocked}
		case cur == curProvider || cur == curManual:
			return outcome{reason: SkipManualProtected}
		default:
			return outcome{apply: true}
		}
	}
	panic("unknown mode")
}

func sourceFor(mode Mode) Provenance {
	switch mode {
	case ModeManual:
		return Manual
	case ModeReExtract:
		return Embedded
	}
	return Provider("googlebooks")
}

func isMulti(g Group) bool { return g == GroupAuthors || g == GroupCategories || g == GroupTags }

func valueFor(g Group, s string) Value {
	if isMulti(g) {
		return ListValue(s)
	}
	return StrValue(s)
}

func stateFor(g Group, cur curKind, locked bool) State {
	st := State{Current: Values{}, Locked: map[Group]bool{}, Sources: map[Group]Provenance{}}
	if locked {
		st.Locked[g] = true
	}
	switch cur {
	case curEmpty:
		st.Current[g] = Value{}
	case curEmbedded:
		st.Current[g], st.Sources[g] = valueFor(g, "old"), Embedded
	case curProvider:
		st.Current[g], st.Sources[g] = valueFor(g, "old"), Provider("x")
	case curManual:
		st.Current[g], st.Sources[g] = valueFor(g, "old"), Manual
	case curGenerated:
		st.Current[g], st.Sources[g] = valueFor(g, "old"), Generated
	}
	return st
}

func TestMergeTable(t *testing.T) {
	groups := []Group{
		GroupTitle, GroupSubtitle, GroupAuthors, GroupDescription, GroupPublisher, GroupPublishedDate,
		GroupSeries, GroupISBN, GroupPageCount, GroupLanguage, GroupCategories, GroupTags, GroupCover,
	}
	modes := []Mode{ModeFillGaps, ModeOverwrite, ModeManual, ModeReExtract}
	for _, g := range groups {
		for _, mode := range modes {
			for _, locked := range []bool{false, true} {
				for cur := curEmpty; cur <= curGenerated; cur++ {
					if cur == curGenerated && g != GroupCover {
						continue
					}
					name := fmt.Sprintf("%s/%s/locked=%v/%s", g, mode, locked, cur)
					t.Run(name, func(t *testing.T) {
						want := oracle(mode, locked, cur)
						src := sourceFor(mode)
						st := stateFor(g, cur, locked)
						patch, skips := Merge(st, Values{g: valueFor(g, "new")}, mode, src)

						ch, applied := patch[g]
						if applied != want.apply {
							t.Fatalf("applied = %v, want %v (skips %v)", applied, want.apply, skips)
						}
						if want.apply {
							if len(skips) != 0 {
								t.Errorf("unexpected skips %v", skips)
							}
							if ch.Source != src {
								t.Errorf("source = %+v, want %+v", ch.Source, src)
							}
							if !ch.Value.Equal(valueFor(g, "new")) || ch.Value.IsEmpty() {
								t.Errorf("value = %+v, want new", ch.Value)
							}
							wantLock := locked || mode == ModeManual // manual auto-locks; locked stays locked (A31)
							if ch.Locked != wantLock {
								t.Errorf("lock after apply = %v, want %v", ch.Locked, wantLock)
							}
							return
						}
						if len(skips) != 1 || skips[0].Group != g || skips[0].Reason != want.reason {
							t.Errorf("skips = %v, want [{%s %s}]", skips, g, want.reason)
						}
					})
				}
			}
		}
	}
}

// ---- individual rules ----------------------------------------------------

func TestMergeAbsentGroupUntouched(t *testing.T) {
	st := stateFor(GroupTitle, curEmbedded, false)
	for _, mode := range []Mode{ModeFillGaps, ModeOverwrite, ModeManual, ModeReExtract} {
		patch, skips := Merge(st, Values{GroupSubtitle: StrValue("s")}, mode, sourceFor(mode))
		if _, ok := patch[GroupTitle]; ok {
			t.Errorf("%s: absent group title patched", mode)
		}
		if _, ok := patch[GroupSubtitle]; !ok && mode != ModeFillGaps {
			// subtitle has no state entry at all: it is empty, so every mode applies it
			t.Errorf("%s: subtitle (empty) not applied", mode)
		}
		for _, s := range skips {
			if s.Group == GroupTitle {
				t.Errorf("%s: absent group reported as skipped: %v", mode, s)
			}
		}
	}
	// positive control so the stub cannot pass by returning nothing
	patch, _ := Merge(st, Values{GroupTitle: StrValue("n")}, ModeOverwrite, Provider("x"))
	if len(patch) != 1 {
		t.Error("control: overwrite of EMBEDDED title not applied")
	}
}

func TestMergeMultipleGroupsIndependent(t *testing.T) {
	st := State{
		Current: Values{GroupTitle: StrValue("old"), GroupDescription: StrValue("d"), GroupPublisher: Value{}},
		Locked:  map[Group]bool{GroupTitle: true},
		Sources: map[Group]Provenance{GroupTitle: Embedded, GroupDescription: Embedded},
	}
	in := Values{GroupTitle: StrValue("t"), GroupDescription: StrValue("n"), GroupPublisher: StrValue("p")}
	patch, skips := Merge(st, in, ModeOverwrite, Provider("openlibrary"))
	if len(patch) != 2 || patch[GroupDescription].Source != Provider("openlibrary") || patch[GroupPublisher].Source != Provider("openlibrary") {
		t.Errorf("patch = %+v", patch)
	}
	if _, ok := patch[GroupTitle]; ok {
		t.Error("locked title patched")
	}
	if len(skips) != 1 || skips[0] != (Skip{GroupTitle, SkipLocked}) {
		t.Errorf("skips = %v", skips)
	}
}

func TestMergeAllLockedSkipsBook(t *testing.T) {
	st := State{Current: Values{}, Locked: map[Group]bool{}, Sources: map[Group]Provenance{}}
	in := Values{}
	for _, g := range Groups() {
		st.Locked[g] = true
	}
	for _, g := range []Group{
		GroupTitle, GroupSubtitle, GroupAuthors, GroupDescription, GroupPublisher, GroupPublishedDate,
		GroupSeries, GroupISBN, GroupPageCount, GroupLanguage, GroupCategories, GroupTags, GroupCover,
	} {
		st.Locked[g] = true
		st.Current[g] = valueFor(g, "old")
		st.Sources[g] = Embedded
		in[g] = valueFor(g, "new")
	}
	if !AllLocked(st) {
		t.Fatal("AllLocked = false with 13 locked groups")
	}
	for _, mode := range []Mode{ModeFillGaps, ModeOverwrite, ModeReExtract} {
		t.Run(string(mode), func(t *testing.T) {
			patch, skips := Merge(st, in, mode, sourceFor(mode))
			if len(patch) != 0 {
				t.Errorf("patch not empty: %v", patch)
			}
			if len(skips) != 13 {
				t.Fatalf("got %d skips, want 13", len(skips))
			}
			for _, s := range skips {
				if s.Reason != SkipLocked {
					t.Errorf("skip %v, want LOCKED", s)
				}
			}
		})
	}
	t.Run("manual edit still applies", func(t *testing.T) {
		patch, _ := Merge(st, in, ModeManual, Manual)
		if len(patch) != 13 {
			t.Errorf("manual patched %d groups, want 13", len(patch))
		}
		for g, ch := range patch {
			if !ch.Locked {
				t.Errorf("%s unlocked after manual edit", g)
			}
		}
	})
}

func TestAllLockedRequiresEveryGroup(t *testing.T) {
	st := State{Locked: map[Group]bool{}}
	for _, g := range Groups() {
		st.Locked[g] = true
	}
	delete(st.Locked, GroupTags)
	if AllLocked(st) {
		t.Error("AllLocked true with tags unlocked")
	}
	if AllLocked(State{}) {
		t.Error("AllLocked true for empty state")
	}
	st.Locked[GroupTags] = true
	if !AllLocked(st) {
		t.Error("AllLocked false with all 13 locked")
	}
}

func TestMergeManualEditOnLockedFieldStaysLocked(t *testing.T) { // A31
	st := stateFor(GroupDescription, curProvider, true)
	patch, skips := Merge(st, Values{GroupDescription: StrValue("curated")}, ModeManual, Manual)
	ch, ok := patch[GroupDescription]
	if !ok || len(skips) != 0 {
		t.Fatalf("patch = %+v skips = %v", patch, skips)
	}
	if !ch.Locked || ch.Source != Manual || ch.Value.Str != "curated" {
		t.Errorf("change = %+v", ch)
	}
}

func TestMergeManualAutoLocks(t *testing.T) {
	st := stateFor(GroupPublisher, curEmbedded, false)
	patch, _ := Merge(st, Values{GroupPublisher: StrValue("Ace")}, ModeManual, Manual)
	if ch := patch[GroupPublisher]; !ch.Locked || ch.Source != Manual {
		t.Errorf("change = %+v, want locked MANUAL", ch)
	}
}

func TestMergeProviderApplyDoesNotLock(t *testing.T) {
	st := stateFor(GroupPublisher, curEmpty, false)
	patch, _ := Merge(st, Values{GroupPublisher: StrValue("Ace")}, ModeFillGaps, Provider("googlebooks"))
	ch, ok := patch[GroupPublisher]
	if !ok || ch.Locked {
		t.Errorf("change = %+v ok=%v, want applied and unlocked", ch, ok)
	}
}

func TestMergeReExtractNullClearsEmbedded(t *testing.T) { // DEC-043 via DEC-064
	for _, cur := range []curKind{curEmbedded, curEmpty} {
		st := stateFor(GroupSubtitle, cur, false)
		patch, _ := Merge(st, Values{GroupSubtitle: NullValue()}, ModeReExtract, Embedded)
		if cur == curEmpty {
			continue // nothing to clear; either no patch or a null patch is fine
		}
		ch, ok := patch[GroupSubtitle]
		if !ok || !ch.Value.Null {
			t.Errorf("%s: nil value did not clear: %+v ok=%v", cur, ch, ok)
		}
	}
}

func TestMergeReExtractNullNeverClearsProviderOrManual(t *testing.T) {
	for _, cur := range []curKind{curProvider, curManual} {
		st := stateFor(GroupSubtitle, cur, false)
		patch, skips := Merge(st, Values{GroupSubtitle: NullValue()}, ModeReExtract, Embedded)
		if _, ok := patch[GroupSubtitle]; ok {
			t.Errorf("%s: cleared by re-extract", cur)
		}
		if len(skips) != 1 || skips[0].Reason != SkipManualProtected {
			t.Errorf("%s: skips = %v", cur, skips)
		}
	}
}

func TestMergeGeneratedCoverReplacedByRealCover(t *testing.T) { // A27
	st := stateFor(GroupCover, curGenerated, false)
	for _, mode := range []Mode{ModeFillGaps, ModeOverwrite, ModeReExtract} {
		patch, _ := Merge(st, Values{GroupCover: StrValue("real")}, mode, sourceFor(mode))
		if ch, ok := patch[GroupCover]; !ok || ch.Source != sourceFor(mode) {
			t.Errorf("%s: GENERATED cover not replaced: %+v", mode, patch)
		}
	}
}

// ---- A19: equal-value provenance rule ------------------------------------

func TestMergeEqualValueProvenance(t *testing.T) {
	src := Provider("googlebooks")
	same := StrValue("old")
	cases := []struct {
		name       string
		cur        curKind
		mode       Mode
		wantChange bool // provenance changes to the provider
	}{
		{"EMBEDDED overwrite adopts provenance", curEmbedded, ModeOverwrite, true},
		{"EMBEDDED fill_gaps leaves it alone (not empty)", curEmbedded, ModeFillGaps, false},
		{"PROVIDER:x overwrite leaves provenance", curProvider, ModeOverwrite, false},
		{"MANUAL overwrite never turns into provider", curManual, ModeOverwrite, false},
		{"MANUAL fill_gaps never turns into provider", curManual, ModeFillGaps, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := stateFor(GroupPublisher, c.cur, false)
			patch, skips := Merge(st, Values{GroupPublisher: same}, c.mode, src)
			ch, ok := patch[GroupPublisher]
			if c.wantChange {
				if !ok || ch.Source != src {
					t.Fatalf("change = %+v ok=%v, want provenance %v", ch, ok, src)
				}
				return
			}
			if ok {
				t.Errorf("provenance/value changed for equal value: %+v", ch)
			}
			if len(skips) != 1 || skips[0].Group != GroupPublisher {
				t.Errorf("skips = %v, want one skip for publisher", skips)
			}
		})
	}
	t.Run("PROVIDER:x equal value reports UNCHANGED", func(t *testing.T) {
		st := stateFor(GroupPublisher, curProvider, false)
		_, skips := Merge(st, Values{GroupPublisher: same}, ModeOverwrite, src)
		if len(skips) != 1 || skips[0].Reason != SkipUnchanged {
			t.Errorf("skips = %v, want UNCHANGED", skips)
		}
	})
}
