package metadata

import "testing"

// A53: the series group Value.Str is canonical compact JSON with a fixed key
// order and the number without trailing zeros; an empty series is null.
func TestSeriesValidatorCanonicalises(t *testing.T) {
	f, _ := Lookup(GroupSeries)
	for _, tc := range []struct {
		in, want string
		null     bool
	}{
		{in: `{"name":"Dune","number":1,"total":6}`, want: `{"name":"Dune","number":1,"total":6}`},
		{in: ` {"total":6, "number":1.50, "name":"  Dune "} `, want: `{"name":"Dune","number":1.5,"total":6}`},
		{in: `{"name":"A & B <x>"}`, want: `{"name":"A & B <x>","number":null,"total":null}`},
		{in: `{"name":"S","number":2.005}`, want: `{"name":"S","number":2.01,"total":null}`},
		{in: `{"name":"","number":null,"total":null}`, null: true},
		{in: `{}`, null: true},
		{in: ``, null: true},
	} {
		got, err := f.Validate(StrValue(tc.in))
		if err != nil {
			t.Errorf("Validate(%q): %v", tc.in, err)
			continue
		}
		if tc.null {
			if !got.Null {
				t.Errorf("Validate(%q) = %+v, want null", tc.in, got)
			}
			continue
		}
		if got.Str != tc.want {
			t.Errorf("Validate(%q) = %q, want %q", tc.in, got.Str, tc.want)
		}
	}
	if got, err := f.Validate(NullValue()); err != nil || !got.Null {
		t.Errorf("Validate(null) = %+v, %v", got, err)
	}

	for _, bad := range []string{
		`Dune`, `{"name":"x","number":-1}`, `{"name":"x","total":1.5}`, `{"name":"x","total":-2}`,
		`{"name":"x","extra":1}`, `{"name":"x"} {}`, `{"name":"x","number":100000000}`,
	} {
		if _, err := f.Validate(StrValue(bad)); err == nil {
			t.Errorf("Validate(%q) accepted", bad)
		}
	}
}

func TestSeriesValueRoundTrip(t *testing.T) {
	n, tot := 3.0, int32(9)
	v := Series{Name: "File Series", Number: &n, Total: &tot}.Value()
	if v.Str != `{"name":"File Series","number":3,"total":9}` {
		t.Fatalf("Value() = %q", v.Str)
	}
	s, err := ParseSeries(v.Str)
	if err != nil || s.Name != "File Series" || *s.Number != 3 || *s.Total != 9 {
		t.Errorf("ParseSeries = %+v, %v", s, err)
	}
	if !(Series{}).Value().Null {
		t.Error("empty Series is not a null value")
	}
	// Equality covers number and total, not only the name.
	m := 4.0
	if v.Equal(Series{Name: "File Series", Number: &m, Total: &tot}.Value()) {
		t.Error("series differing only in number compare equal")
	}
}
