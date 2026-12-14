package dto

import (
	"strings"
	"time"
)

// Time is a wire timestamp that always serializes as UTC with a Z suffix.
//
// FROZEN BY C5. The Java app ran with UTC everywhere
// (reverse-engineering.md §7), so Jackson emitted
// "2026-09-02T20:28:48.831126Z". Go's time.Time marshals with whatever offset
// the value carries, and pgx hands back timestamptz values in the process's
// local zone — so a server running in Europe/Riga would emit "+03:00" and any
// client doing a string comparison, a prefix match, or a naive parse would
// see a different value for the same instant.
//
// Implemented once, here, rather than by remembering .UTC() at every mapping
// site.
//
// OPEN AGAINST G1: the exact fractional-second precision Jackson emitted is not
// recorded in reverse-engineering.md. Go trims trailing zeros; Jackson may pad
// to milliseconds. Confirm against a captured response before freezing.
type Time struct {
	time.Time
}

// NewTime wraps t, normalizing to UTC.
func NewTime(t time.Time) Time { return Time{Time: t.UTC()} }

// PtrTime wraps a nullable timestamp, preserving nil.
func PtrTime(t *time.Time) *Time {
	if t == nil {
		return nil
	}
	u := NewTime(*t)
	return &u
}

// MarshalJSON renders the instant as RFC 3339 in UTC.
func (t Time) MarshalJSON() ([]byte, error) {
	b := make([]byte, 0, len(time.RFC3339Nano)+2)
	b = append(b, '"')
	b = t.Time.UTC().AppendFormat(b, time.RFC3339Nano)
	b = append(b, '"')
	return b, nil
}

// UnmarshalJSON accepts RFC 3339 in any offset and normalizes to UTC.
func (t *Time) UnmarshalJSON(data []byte) error {
	s := strings.Trim(string(data), `"`)
	if s == "" || s == "null" {
		return nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return err
	}
	t.Time = parsed.UTC()
	return nil
}
