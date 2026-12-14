package dto

import (
	"encoding/json"
	"testing"
	"time"
)

// A server running outside UTC must still emit Z, as the Java app did with its
// UTC-everywhere configuration. Without this, a client doing a string compare
// or a naive parse sees a different value for the same instant.
func TestWireTimeAlwaysSerializesUTC(t *testing.T) {
	riga := time.FixedZone("EEST", 3*60*60)
	local := time.Date(2026, 9, 2, 23, 28, 48, 831126000, riga)

	buf, err := json.Marshal(NewTime(local))
	if err != nil {
		t.Fatal(err)
	}

	const want = `"2026-09-02T20:28:48.831126Z"`
	if string(buf) != want {
		t.Fatalf("got %s, want %s", buf, want)
	}
}

func TestWireTimeRoundTrip(t *testing.T) {
	original := NewTime(time.Date(2026, 9, 2, 20, 28, 48, 0, time.UTC))

	buf, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}

	var got Time
	if err := json.Unmarshal(buf, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Time.Equal(original.Time) {
		t.Fatalf("got %v, want %v", got.Time, original.Time)
	}
	if got.Time.Location() != time.UTC {
		t.Fatalf("decoded time is in %v, want UTC", got.Time.Location())
	}
}

// A nullable timestamp must stay null rather than becoming the zero instant.
func TestPtrTimePreservesNil(t *testing.T) {
	if PtrTime(nil) != nil {
		t.Fatal("nil must stay nil")
	}

	buf, err := json.Marshal(struct {
		At *Time `json:"at"`
	}{At: PtrTime(nil)})
	if err != nil {
		t.Fatal(err)
	}
	if string(buf) != `{"at":null}` {
		t.Fatalf("got %s, want {\"at\":null}", buf)
	}
}
