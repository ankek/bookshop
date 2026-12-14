package safehttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Defaults applied by NewClient when the matching Options field is zero.
const (
	DefaultTimeout      = 10 * time.Second
	DefaultMaxBytes     = 10 << 20 // body limit; one more byte is an error
	DefaultMaxRedirects = 3
	// DefaultUserAgent identifies the fetcher to upstream hosts (A40).
	DefaultUserAgent = "BookShop/dev (+https://github.com/bookshop-app/bookshop; self-hosted)"
)

// maxResponseHeaderBytes bounds the upstream response header block.
const maxResponseHeaderBytes = 64 << 10

var (
	// ErrForbidden: scheme, userinfo, destination address or redirect target
	// violates the guard (maps to COVER_URL_FORBIDDEN).
	ErrForbidden = errors.New("safehttp: forbidden")
	// ErrFetchFailed: upstream non-2xx, timeout, oversize body, too many
	// redirects, DNS or transport failure (maps to COVER_FETCH_FAILED).
	ErrFetchFailed = errors.New("safehttp: fetch failed")
)

// DialFunc is the base dialer. The guard calls it with the VALIDATED
// "ip:port" literal only (never a host name). Tests inject a stub that returns
// in-memory connections.
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// Options configures NewClient. Zero values select the defaults above.
type Options struct {
	Resolver     Resolver      // nil: net.DefaultResolver
	Dial         DialFunc      // nil: a net.Dialer with Control: GuardControl
	Timeout      time.Duration // total request timeout
	MaxBytes     int64         // body limit (read through LimitReader(MaxBytes+1))
	MaxRedirects int           // redirect hops allowed
	UserAgent    string        // identifying User-Agent
}

// Client is an SSRF-guarded fetcher. It is safe for concurrent use.
type Client struct {
	hc        *http.Client
	timeout   time.Duration
	maxBytes  int64
	userAgent string
}

// NewClient builds the guarded client.
func NewClient(opts Options) *Client {
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = DefaultMaxBytes
	}
	if opts.MaxRedirects <= 0 {
		opts.MaxRedirects = DefaultMaxRedirects
	}
	if opts.UserAgent == "" {
		opts.UserAgent = DefaultUserAgent
	}
	if opts.Resolver == nil {
		opts.Resolver = net.DefaultResolver
	}
	if opts.Dial == nil {
		opts.Dial = (&net.Dialer{Timeout: opts.Timeout, Control: GuardControl}).DialContext
	}
	gd := &guardedDialer{resolver: opts.Resolver, dial: opts.Dial}
	tr := &http.Transport{
		Proxy:                  nil, // A24: a proxy would defeat IP validation
		DialContext:            gd.DialContext,
		DisableKeepAlives:      true,
		DisableCompression:     true,
		TLSHandshakeTimeout:    opts.Timeout,
		ResponseHeaderTimeout:  opts.Timeout,
		MaxResponseHeaderBytes: maxResponseHeaderBytes,
	}
	maxRedirects := opts.MaxRedirects
	return &Client{
		hc: &http.Client{
			Transport: tr,
			Jar:       nil,
			Timeout:   opts.Timeout,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) > maxRedirects {
					return fmt.Errorf("%w: too many redirects", ErrFetchFailed)
				}
				return checkURL(req.URL) // the dial guard re-checks the address
			},
		},
		timeout:   opts.Timeout,
		maxBytes:  opts.MaxBytes,
		userAgent: opts.UserAgent,
	}
}

// checkURL enforces the scheme and userinfo rules. Address rules are applied
// at dial time, where the actual destination is known.
func checkURL(u *url.URL) error {
	switch {
	case u.Scheme != "http" && u.Scheme != "https":
		return fmt.Errorf("%w: scheme not allowed", ErrForbidden)
	case u.User != nil:
		return fmt.Errorf("%w: userinfo not allowed", ErrForbidden)
	case u.Opaque != "" || u.Hostname() == "":
		return fmt.Errorf("%w: missing host", ErrForbidden)
	}
	return nil
}

// fetchError is the error Fetch returns. Its message carries the host only;
// never path, query, fragment or userinfo. errors.Is matches its kind
// (ErrForbidden or ErrFetchFailed); errors.As reaches the cause.
type fetchError struct {
	kind   error
	host   string
	reason string
	cause  error
}

func (e *fetchError) Error() string {
	if e.host == "" {
		return e.kind.Error() + ": " + e.reason
	}
	return fmt.Sprintf("%s: host %q: %s", e.kind, e.host, e.reason)
}

func (e *fetchError) Unwrap() []error {
	if e.cause == nil {
		return []error{e.kind}
	}
	return []error{e.kind, e.cause}
}

// classify maps any error from the request/response cycle onto one of the two
// sentinels without ever including the URL in the message.
func classify(host string, err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err // url.Error's message embeds the full URL
	}
	for _, kind := range []error{ErrForbidden, ErrFetchFailed} {
		if errors.Is(err, kind) {
			// Our own messages and net.OpError carry addresses only.
			reason := strings.TrimPrefix(strings.TrimPrefix(err.Error(), kind.Error()), ": ")
			return &fetchError{kind: kind, host: host, reason: reason, cause: err}
		}
	}
	reason := "transport error"
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		reason = "timeout"
	} else if errors.Is(err, context.Canceled) {
		reason = "canceled"
	}
	return &fetchError{kind: ErrFetchFailed, host: host, reason: reason, cause: err}
}

// Fetch GETs rawURL and returns the body (at most MaxBytes).
func (c *Client) Fetch(ctx context.Context, rawURL string) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		// url.Parse errors quote the input; do not propagate the text.
		return nil, &fetchError{kind: ErrForbidden, reason: "malformed URL"}
	}
	host := u.Hostname()
	if err := checkURL(u); err != nil {
		return nil, classify(host, err)
	}

	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, &fetchError{kind: ErrForbidden, host: host, reason: "malformed URL"}
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept-Encoding", "identity")
	req.Close = true

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, classify(host, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, &fetchError{kind: ErrFetchFailed, host: host, reason: fmt.Sprintf("upstream status %d", resp.StatusCode)}
	}
	if resp.ContentLength > c.maxBytes {
		return nil, &fetchError{kind: ErrFetchFailed, host: host, reason: "body exceeds limit"}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBytes+1))
	if err != nil {
		return nil, classify(host, err)
	}
	if int64(len(body)) > c.maxBytes {
		return nil, &fetchError{kind: ErrFetchFailed, host: host, reason: "body exceeds limit"}
	}
	return body, nil
}

// HostForLog returns only the host name of rawURL for logs and audit rows:
// never userinfo, port, path, query or fragment. Unparseable input yields "".
func HostForLog(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
