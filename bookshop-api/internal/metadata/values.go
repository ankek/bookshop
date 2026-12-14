package metadata

import "strings"

// Value is the tri-state value of one group. Absence is expressed by a missing
// key in Values; Null{} is an explicit null (clear); otherwise Str carries a
// scalar group (series, isbn use a canonical string form) and List a
// multi-valued group.
type Value struct {
	Null bool
	Str  string
	List []string
}

// Values is the field set used by edits, candidates and proposals. A group that
// is not a key is "absent": the merge leaves it alone and reports no skip.
type Values map[Group]Value

// NullValue returns an explicit null.
func NullValue() Value { return Value{Null: true} }

// StrValue returns a scalar value.
func StrValue(s string) Value { return Value{Str: s} }

// ListValue returns a multi-valued value.
func ListValue(items ...string) Value { return Value{List: items} }

// IsEmpty reports whether the value counts as empty: null, an empty string
// after trimming, or an empty list.
func (v Value) IsEmpty() bool {
	return v.Null || (len(v.List) == 0 && strings.TrimSpace(v.Str) == "")
}

// Equal reports value equality (strings compared as stored, lists as sets
// compared case-insensitively after trim). Two empty values are equal, so a
// null never "changes" an empty group.
func (v Value) Equal(o Value) bool {
	ve, oe := v.IsEmpty(), o.IsEmpty()
	if ve || oe {
		return ve && oe
	}
	if len(v.List) == 0 && len(o.List) == 0 {
		return v.Str == o.Str
	}
	a, b := listKeys(v.List), listKeys(o.List)
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// listKey is the identity of a list entry: trimmed and case-folded (A33).
func listKey(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func listKeys(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[listKey(s)] = true
	}
	return m
}
