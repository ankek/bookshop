package dto

import (
	"bytes"
	"encoding/json"
)

// Optional is a tri-state request field for partial updates
// (contracts/metadata-rest.md, PUT …/metadata): absent (key not sent, leave
// unchanged), null (clear), or a value.
//
// A plain pointer cannot tell "absent" from "null": encoding/json leaves it nil
// in both cases. Optional relies on encoding/json calling UnmarshalJSON only
// for keys that are present in the document, including for a literal null.
//
// Its fields carry json:"-" because Optional serializes itself; the tag guard
// still walks Value, so a struct T is held to the same wire rules.
type Optional[T any] struct {
	// Set is true when the key was present in the request.
	Set bool `json:"-"`
	// Null is true when the key was present with a JSON null.
	Null bool `json:"-"`
	// Value is meaningful only when Set && !Null.
	Value T `json:"-"`
}

// Some returns a present, non-null Optional.
func Some[T any](v T) Optional[T] { return Optional[T]{Set: true, Value: v} }

// NullOptional returns a present, explicitly null Optional.
func NullOptional[T any]() Optional[T] { return Optional[T]{Set: true, Null: true} }

// Get returns the value and whether one was sent (present and not null).
func (o Optional[T]) Get() (T, bool) { return o.Value, o.Set && !o.Null }

// UnmarshalJSON records presence; a literal null marks the field as cleared.
func (o *Optional[T]) UnmarshalJSON(data []byte) error {
	var zero T
	o.Set = true
	o.Value = zero
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		o.Null = true
		return nil
	}
	o.Null = false
	return json.Unmarshal(data, &o.Value)
}

// MarshalJSON renders the value, or null when the field is absent or null, so
// an Optional echoed back never invents a key's content.
func (o Optional[T]) MarshalJSON() ([]byte, error) {
	if !o.Set || o.Null {
		return []byte("null"), nil
	}
	return json.Marshal(o.Value)
}
