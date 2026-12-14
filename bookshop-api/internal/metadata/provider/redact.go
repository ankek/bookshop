package provider

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// GoogleBooksKeyParam is the query parameter that carries the Google Books
// API key.
const GoogleBooksKeyParam = "key"

// redacted replaces secret values in any text this package produces.
const redacted = "REDACTED"

// KeyTransport adds an API key as a query parameter at the last possible
// moment, so the key never appears where callers can see it (R-12, A22):
//
//   - adapters build URLs without the key, so the *url.Error that
//     http.Client wraps around a failure names a key-free URL;
//   - the key is added to a clone of the outgoing request only;
//   - the response's Request is reset to the caller's key-free request;
//   - an error from the inner transport is replaced by one whose text has the
//     key scrubbed and that exposes no wrapped error carrying it.
//
// An empty key sends requests unchanged (keyless mode).
type KeyTransport struct {
	Base  http.RoundTripper // nil: http.DefaultTransport
	Param string            // query parameter name, e.g. GoogleBooksKeyParam
	Key   string
}

// RoundTrip implements http.RoundTripper.
func (t *KeyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	if t.Key == "" {
		return base.RoundTrip(req)
	}
	out := req.Clone(req.Context())
	q := out.URL.Query()
	q.Set(t.Param, t.Key)
	out.URL.RawQuery = q.Encode()
	resp, err := base.RoundTrip(out)
	if err != nil {
		return nil, redactError(err, t.Key)
	}
	resp.Request = req
	return resp, nil
}

// redactedError carries a scrubbed message. It unwraps only to context
// errors, so errors.Is(err, context.DeadlineExceeded) keeps working without
// handing anyone the original error text; Timeout mirrors the original.
type redactedError struct {
	msg     string
	timeout bool
	ctxErr  error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Timeout() bool { return e.timeout }
func (e *redactedError) Unwrap() error { return e.ctxErr }

func redactError(err error, secret string) error {
	re := &redactedError{msg: strings.ReplaceAll(err.Error(), secret, redacted)}
	var te interface{ Timeout() bool }
	if errors.As(err, &te) {
		re.timeout = te.Timeout()
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		re.ctxErr = context.DeadlineExceeded
	case errors.Is(err, context.Canceled):
		re.ctxErr = context.Canceled
	}
	return re
}

// RedactURL returns raw with the value of every param query parameter
// replaced, for the rare place a URL must be shown. Text that does not parse
// as a URL is returned with no query at all.
func RedactURL(raw, param string) string {
	u, err := url.Parse(raw)
	if err != nil {
		if before, _, ok := strings.Cut(raw, "?"); ok {
			return before
		}
		return raw
	}
	q := u.Query()
	if _, ok := q[param]; !ok {
		return raw
	}
	q.Set(param, redacted)
	u.RawQuery = q.Encode()
	return u.String()
}
