package dto

import (
	"encoding/json"
	"reflect"
	"testing"
)

type optionalProbe struct {
	Title   Optional[string]   `json:"title"`
	Pages   Optional[int32]    `json:"pages"`
	Authors Optional[[]string] `json:"authors"`
}

func TestOptionalUnmarshalTriState(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		want    optionalProbe
		wantErr bool
	}{
		{name: "absent", body: `{}`, want: optionalProbe{}},
		{
			name: "null",
			body: `{"title":null,"pages":null,"authors":null}`,
			want: optionalProbe{
				Title:   NullOptional[string](),
				Pages:   NullOptional[int32](),
				Authors: NullOptional[[]string](),
			},
		},
		{
			name: "values",
			body: `{"title":"Dune","pages":412,"authors":["Frank Herbert"]}`,
			want: optionalProbe{
				Title:   Some("Dune"),
				Pages:   Some(int32(412)),
				Authors: Some([]string{"Frank Herbert"}),
			},
		},
		{
			name: "zero values are values, not absent",
			body: `{"title":"","pages":0,"authors":[]}`,
			want: optionalProbe{Title: Some(""), Pages: Some(int32(0)), Authors: Some([]string{})},
		},
		{name: "mixed", body: `{"title":"X","pages":null}`, want: optionalProbe{Title: Some("X"), Pages: NullOptional[int32]()}},
		{name: "wrong type", body: `{"pages":"many"}`, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got optionalProbe
			err := json.Unmarshal([]byte(tc.body), &got)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Unmarshal(%s) succeeded, want error", tc.body)
				}
				return
			}
			if err != nil {
				t.Fatalf("Unmarshal(%s): %v", tc.body, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Unmarshal(%s) = %+v, want %+v", tc.body, got, tc.want)
			}
		})
	}
}

// A decoder reused across documents (or a struct pre-filled with a value)
// must not leak the earlier state into a later null.
func TestOptionalUnmarshalResets(t *testing.T) {
	o := Some("old")
	if err := json.Unmarshal([]byte(`null`), &o); err != nil {
		t.Fatal(err)
	}
	if !o.Set || !o.Null || o.Value != "" {
		t.Errorf("after null: %+v, want Set, Null, zero Value", o)
	}
	if err := json.Unmarshal([]byte(`"new"`), &o); err != nil {
		t.Fatal(err)
	}
	if v, ok := o.Get(); !ok || v != "new" || o.Null {
		t.Errorf("after value: %+v", o)
	}
}

func TestOptionalGet(t *testing.T) {
	if _, ok := (Optional[string]{}).Get(); ok {
		t.Error("absent Get reported a value")
	}
	if _, ok := NullOptional[string]().Get(); ok {
		t.Error("null Get reported a value")
	}
	if v, ok := Some("a").Get(); !ok || v != "a" {
		t.Errorf("Some Get = %q, %v", v, ok)
	}
}

func TestOptionalMarshal(t *testing.T) {
	got, err := json.Marshal(optionalProbe{Title: Some("Dune"), Pages: NullOptional[int32]()})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"title":"Dune","pages":null,"authors":null}`
	if string(got) != want {
		t.Errorf("Marshal = %s, want %s", got, want)
	}
}
