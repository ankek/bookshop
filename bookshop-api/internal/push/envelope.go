package push

import (
	"encoding/json"
	"fmt"
)

// ErrUnknownTopic is returned for a destination outside the registry.
var ErrUnknownTopic = errorString("push: unknown topic")

type errorString string

func (e errorString) Error() string { return string(e) }

// Envelope is every server-to-client frame: {"topic":..., "payload":...}.
type Envelope struct {
	Topic   string          `json:"topic"`
	Payload json.RawMessage `json:"payload"`
}

// NewEnvelope marshals payload into an envelope for topic.
func NewEnvelope(topic string, payload any) (Envelope, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return Envelope{}, fmt.Errorf("push: marshal %s payload: %w", topic, err)
	}
	return Envelope{Topic: topic, Payload: raw}, nil
}

// Marshal encodes the envelope as a JSON text frame.
func (e Envelope) Marshal() ([]byte, error) { return json.Marshal(e) }

// Control error codes carried by /control/error.
const (
	ErrCodeBadFrame  = "BAD_FRAME"
	ErrCodeForbidden = "FORBIDDEN"
)

// Client-to-server frame types.
const (
	FrameAuth        = "auth"
	FrameSubscribe   = "subscribe"
	FrameUnsubscribe = "unsubscribe"
)

// ClientFrame is a client-to-server frame.
type ClientFrame struct {
	Type  string `json:"type"`
	Token string `json:"token,omitempty"`
	Topic string `json:"topic,omitempty"`
}

// AuthenticatedPayload is the /control/authenticated payload.
type AuthenticatedPayload struct {
	ExpiresIn int64 `json:"expiresIn"`
}

// ControlErrorPayload is the /control/error payload.
type ControlErrorPayload struct {
	Code string `json:"code"`
}

// SessionRevokedPayload is the /queue/session-revoked payload.
type SessionRevokedPayload struct {
	Reason string `json:"reason"`
}

// BooksPayload is the book-add / book-update payload (<= MaxBooksPerFrame).
type BooksPayload struct {
	Books []json.RawMessage `json:"books"`
}

// MaxBooksPerFrame bounds a batched book-add frame.
const MaxBooksPerFrame = 200

// BooksRemovePayload is the books-remove payload.
type BooksRemovePayload struct {
	BookIDs   []int64 `json:"bookIds"`
	LibraryID int64   `json:"libraryId"`
}

// BookCoverUpdatePayload is the book-cover-update payload.
type BookCoverUpdatePayload struct {
	BookID         int64  `json:"bookId"`
	CoverUpdatedAt string `json:"coverUpdatedAt"`
}

// LogLine is one redacted log entry.
type LogLine struct {
	Time  string         `json:"time"`
	Level string         `json:"level"`
	Msg   string         `json:"msg"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

// LogPayload is the /queue/log payload.
type LogPayload struct {
	Lines []LogLine `json:"lines"`
}
