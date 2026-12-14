package enrich

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
)

// effectiveSource is the provenance string of a group as the proposal sees it:
// "" for an empty group, EMBEDDED for a value without a recorded source.
func effectiveSource(st metadata.State, g metadata.Group) string {
	if st.Current[g].IsEmpty() {
		return ""
	}
	if p := st.Sources[g]; p.Kind != "" {
		return p.String()
	}
	return metadata.Embedded.String()
}

// valueKey is a canonical, comparison-stable text of a value: empty values are
// "", lists are order-insensitive and case-folded like Value.Equal.
func valueKey(v metadata.Value) string {
	switch {
	case v.IsEmpty():
		return ""
	case len(v.List) > 0:
		keys := make([]string, len(v.List))
		for i, it := range v.List {
			keys[i] = strings.ToLower(strings.TrimSpace(it))
		}
		slices.Sort(keys)
		return "L" + strings.Join(keys, "\x1f")
	}
	return "S" + v.Str
}

// BaseHash fingerprints one group's current value, lock flag and provenance.
// A proposal stores it per field; apply recomputes it from the fresh state and
// skips the field when it no longer matches (FR-027, SC-006).
func BaseHash(st metadata.State, g metadata.Group) string {
	sum := sha256.Sum256([]byte(string(g) + "\x00" + strconv.FormatBool(st.Locked[g]) + "\x00" +
		effectiveSource(st, g) + "\x00" + valueKey(st.Current[g])))
	return hex.EncodeToString(sum[:])
}

// ValueJSON encodes a group value for a proposal: null when empty, an array for
// multi-valued groups, a number for pageCount, a string otherwise (series and
// isbn keep their canonical string forms).
func ValueJSON(g metadata.Group, v metadata.Value) json.RawMessage {
	var out any
	switch {
	case v.IsEmpty():
		return json.RawMessage("null")
	case len(v.List) > 0:
		out = v.List
	case g == metadata.GroupPageCount:
		if n, err := strconv.Atoi(strings.TrimSpace(v.Str)); err == nil {
			out = n
		} else {
			out = v.Str
		}
	default:
		out = v.Str
	}
	b, err := json.Marshal(out)
	if err != nil {
		return json.RawMessage("null")
	}
	return b
}

// ValueFromJSON is the inverse of ValueJSON.
func ValueFromJSON(g metadata.Group, raw json.RawMessage) (metadata.Value, bool) {
	var any0 any
	if err := json.Unmarshal(raw, &any0); err != nil {
		return metadata.Value{}, false
	}
	switch x := any0.(type) {
	case nil:
		return metadata.NullValue(), true
	case string:
		return metadata.StrValue(x), true
	case float64:
		return metadata.StrValue(strconv.FormatInt(int64(x), 10)), true
	case []any:
		items := make([]string, 0, len(x))
		for _, it := range x {
			s, ok := it.(string)
			if !ok {
				return metadata.Value{}, false
			}
			items = append(items, s)
		}
		return metadata.ListValue(items...), true
	}
	return metadata.Value{}, false
}

// proposalFields builds the per-field diff of a patch against the state it was
// computed from, in wire order.
func proposalFields(st metadata.State, patch metadata.Patch) []domain.ProposalField {
	var out []domain.ProposalField
	for _, g := range patchGroups(patch) {
		out = append(out, domain.ProposalField{
			Field:         string(g),
			Current:       ValueJSON(g, st.Current[g]),
			Proposed:      ValueJSON(g, patch[g].Value),
			CurrentSource: effectiveSource(st, g),
			BaseHash:      BaseHash(st, g),
		})
	}
	return out
}
