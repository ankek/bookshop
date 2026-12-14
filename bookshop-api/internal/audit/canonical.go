package audit

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"
)

// occurredAtLayout is the fixed UTC, 6-fractional-digit timestamp format
// hashed into the canonical row (A42).
const occurredAtLayout = "2006-01-02T15:04:05.000000Z"

// Canonical returns the canonical encoding hashed into row_hash: compact JSON
// with sorted keys at every level over {id, occurredAt (UTC, microseconds),
// action, actor, actorId (null when absent), remoteAddr, details}.
func Canonical(e Entry) ([]byte, error) {
	details, err := normalizeDetails(e.Details)
	if err != nil {
		return nil, fmt.Errorf("audit: canonical details: %w", err)
	}
	// encoding/json emits map keys in sorted order at every level.
	out, err := json.Marshal(map[string]any{
		"id":         e.ID,
		"occurredAt": e.OccurredAt.UTC().Format(occurredAtLayout),
		"action":     e.Action,
		"actor":      e.Actor,
		"actorId":    e.ActorID,
		"remoteAddr": e.RemoteAddr,
		"details":    details,
	})
	if err != nil {
		return nil, fmt.Errorf("audit: canonical encode: %w", err)
	}
	return out, nil
}

// RowHash returns SHA-256(prev || canonical).
func RowHash(prev, canonical []byte) ([]byte, error) {
	h := sha256.New()
	h.Write(prev)
	h.Write(canonical)
	return h.Sum(nil), nil
}

// normalizeDetails round-trips details through JSON (numbers kept verbatim via
// json.Number) so that a value built in Go and the same value re-read from
// jsonb encode identically. nil becomes an empty object.
func normalizeDetails(d map[string]any) (any, error) {
	if d == nil {
		return map[string]any{}, nil
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	return decodeJSON(raw)
}

func decodeJSON(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// truncMicro drops sub-microsecond precision so the value survives a
// timestamptz round trip unchanged.
func truncMicro(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }
