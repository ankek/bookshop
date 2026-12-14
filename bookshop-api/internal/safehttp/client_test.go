package safehttp

// RED suite (T003, FR-012, SC-005, NFR-04). No real sockets: a stub Resolver and
// a stub DialFunc that hands out net.Pipe connections served in-process.
// The stub dialer is called with the address the guard chose, so the tests can
// assert "validated IP literal, never the name" and "denied -> never dialled".

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

type handler func(c net.Conn, r *http.Request)

type harness struct {
	t        *testing.T
	resolver *stubResolver
	opts     Options // Resolver and Dial are filled in by fetch

	mu      sync.Mutex
	routes  map[string]handler // by request Host without port/brackets; "" = fallback
	dialed  []string
	reqs    []*http.Request
	dialErr error
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return &harness{
		t:        t,
		resolver: &stubResolver{hosts: map[string][]netip.Addr{}},
		routes:   map[string]handler{},
	}
}

func (h *harness) serve(host string, fn handler) { h.routes[host] = fn }

func (h *harness) dial(_ context.Context, _, addr string) (net.Conn, error) {
	h.mu.Lock()
	h.dialed = append(h.dialed, addr)
	err := h.dialErr
	h.mu.Unlock()
	if err != nil {
		return nil, err
	}
	cli, srv := net.Pipe()
	go h.serveConn(srv)
	return cli, nil
}

func (h *harness) serveConn(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	h.mu.Lock()
	h.reqs = append(h.reqs, req)
	fn, ok := h.routes[hostOnly(req.Host)]
	if !ok {
		fn = h.routes[""]
	}
	h.mu.Unlock()
	if fn == nil {
		writeResp(c, 404, nil, nil)
		return
	}
	fn(c, req)
}

func hostOnly(hp string) string {
	if h, _, err := net.SplitHostPort(hp); err == nil {
		return h
	}
	return strings.Trim(hp, "[]")
}

func (h *harness) client() *Client {
	o := h.opts
	o.Resolver = h.resolver
	o.Dial = h.dial
	return NewClient(o)
}

// fetch runs Fetch with a 5 s safety deadline so a red stub cannot hang.
func (h *harness) fetch(rawURL string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return h.client().Fetch(ctx, rawURL)
}

func (h *harness) dials() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.dialed...)
}

func (h *harness) requests() []*http.Request {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*http.Request(nil), h.reqs...)
}

func (h *harness) wantNoDial() {
	h.t.Helper()
	if d := h.dials(); len(d) != 0 {
		h.t.Fatalf("dialer must not be called, got %v", d)
	}
}

func (h *harness) wantDialed(want ...string) {
	h.t.Helper()
	got := h.dials()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		h.t.Fatalf("dialed %v, want exactly %v (validated IP literals)", got, want)
	}
}

func writeResp(c net.Conn, status int, hdr http.Header, body []byte) {
	if hdr == nil {
		hdr = http.Header{}
	}
	_ = (&http.Response{
		StatusCode: status, ProtoMajor: 1, ProtoMinor: 1, Header: hdr,
		Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Close: true,
	}).Write(c)
}

func okHandler(body string) handler {
	return func(c net.Conn, _ *http.Request) { writeResp(c, 200, nil, []byte(body)) }
}

func statusHandler(code int) handler {
	return func(c net.Conn, _ *http.Request) { writeResp(c, code, nil, []byte("nope")) }
}

func redirectHandler(loc string) handler {
	return func(c net.Conn, _ *http.Request) {
		writeResp(c, 302, http.Header{"Location": {loc}}, nil)
	}
}

func wantForbidden(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("err = %v, want ErrForbidden", err)
	}
	if errors.Is(err, ErrFetchFailed) {
		t.Fatalf("err = %v must not also be ErrFetchFailed", err)
	}
}

func wantFetchFailed(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrFetchFailed) {
		t.Fatalf("err = %v, want ErrFetchFailed", err)
	}
	if errors.Is(err, ErrForbidden) {
		t.Fatalf("err = %v must not also be ErrForbidden", err)
	}
}

// publicHarness: cover.example and friends resolve to the public test IP.
func publicHarness(t *testing.T, names ...string) *harness {
	h := newHarness(t)
	h.resolver.hosts = map[string][]netip.Addr{}
	for _, n := range names {
		h.resolver.hosts[n] = addrs(publicIP)
	}
	return h
}

// ---- schemes, userinfo, malformed ------------------------------------------

func TestScheme_NonHTTPForbidden(t *testing.T) {
	for _, u := range []string{
		"file:///etc/passwd", "file://localhost/etc/passwd", "ftp://cover.example/a.jpg",
		"gopher://cover.example/_x", "data:text/plain;base64,AAAA", "javascript:alert(1)",
		"dict://cover.example/", "ws://cover.example/", "FILE:///etc/passwd",
	} {
		t.Run(u, func(t *testing.T) {
			h := publicHarness(t, "cover.example")
			_, err := h.fetch(u)
			wantForbidden(t, err)
			h.wantNoDial()
		})
	}
}

func TestUserinfoForbidden(t *testing.T) {
	for _, u := range []string{
		"http://user:pw@cover.example/a.jpg", "http://user@cover.example/", "http://:pw@cover.example/",
		"https://user:pw@cover.example/", "http://93.184.216.34@10.0.0.1/", "http://cover.example@169.254.169.254/",
	} {
		t.Run(u, func(t *testing.T) {
			h := publicHarness(t, "cover.example")
			_, err := h.fetch(u)
			wantForbidden(t, err)
			h.wantNoDial()
		})
	}
}

func TestMalformedURLFails(t *testing.T) {
	for _, u := range []string{"", "http://", "http://[::1", "//cover.example/a.jpg", "cover.example/a.jpg", "http://%zz/"} {
		t.Run(u, func(t *testing.T) {
			h := publicHarness(t, "cover.example")
			_, err := h.fetch(u)
			if err == nil {
				t.Fatal("want an error")
			}
			if !errors.Is(err, ErrForbidden) && !errors.Is(err, ErrFetchFailed) {
				t.Fatalf("err = %v, want ErrForbidden or ErrFetchFailed", err)
			}
			h.wantNoDial()
		})
	}
}

// ---- ports -------------------------------------------------------------------

func TestPortsUnrestricted(t *testing.T) {
	for _, p := range []string{"22", "25", "6379", "8080", "65535"} {
		t.Run(p, func(t *testing.T) {
			h := publicHarness(t, "cover.example")
			h.serve("cover.example", okHandler("IMG"))
			body, err := h.fetch("http://cover.example:" + p + "/a.jpg")
			if err != nil || string(body) != "IMG" {
				t.Fatalf("body=%q err=%v", body, err)
			}
			h.wantDialed(publicIP + ":" + p)
		})
	}
	t.Run("https-default-443", func(t *testing.T) {
		h := publicHarness(t, "cover.example")
		_, err := h.fetch("https://cover.example/a.jpg") // TLS cannot succeed on the stub; only the dial matters
		if errors.Is(err, ErrForbidden) {
			t.Fatalf("https to a public host must not be forbidden: %v", err)
		}
		h.wantDialed(publicIP + ":443")
	})
}

// ---- redirects ---------------------------------------------------------------

func TestRedirect_ToDeniedTargetForbidden(t *testing.T) {
	targets := []string{
		"http://10.0.0.1/", "http://169.254.169.254/latest/meta-data/", "http://[::1]/", "http://127.0.0.1:6379/",
		"http://internal.example/", "http://[::ffff:10.0.0.1]/", "http://2130706433/",
		"file:///etc/passwd", "ftp://cover.example/x", "http://user:pw@cover.example/",
	}
	for _, loc := range targets {
		t.Run(loc, func(t *testing.T) {
			h := publicHarness(t, "start.example", "cover.example")
			h.resolver.hosts["internal.example"] = addrs("10.0.0.9")
			h.resolver.hosts["2130706433"] = addrs("127.0.0.1")
			h.serve("start.example", redirectHandler(loc))
			h.serve("", okHandler("SECRET"))
			_, err := h.fetch("http://start.example/a.jpg")
			wantForbidden(t, err)
			h.wantDialed(publicIP + ":80") // only the first hop
		})
	}
}

func TestRedirect_PublicAndRelativeFollowed(t *testing.T) {
	h := publicHarness(t, "a.example", "b.example")
	h.serve("a.example", func(c net.Conn, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			writeResp(c, 302, http.Header{"Location": {"/next"}}, nil)
		default:
			writeResp(c, 302, http.Header{"Location": {"http://b.example/final"}}, nil)
		}
	})
	h.serve("b.example", okHandler("IMG"))
	body, err := h.fetch("http://a.example/start")
	if err != nil || string(body) != "IMG" {
		t.Fatalf("body=%q err=%v", body, err)
	}
	h.wantDialed(publicIP+":80", publicIP+":80", publicIP+":80")
}

func chainHandler(total int) handler {
	return func(c net.Conn, r *http.Request) {
		var n int
		fmt.Sscanf(r.URL.Path, "/hop%d", &n)
		if n >= total {
			writeResp(c, 200, nil, []byte("IMG"))
			return
		}
		writeResp(c, 302, http.Header{"Location": {fmt.Sprintf("/hop%d", n+1)}}, nil)
	}
}

func TestRedirect_Limit(t *testing.T) {
	t.Run("3-hops-ok", func(t *testing.T) {
		h := publicHarness(t, "r.example")
		h.serve("r.example", chainHandler(3))
		body, err := h.fetch("http://r.example/hop0")
		if err != nil || string(body) != "IMG" {
			t.Fatalf("body=%q err=%v, want success at exactly 3 redirects", body, err)
		}
	})
	t.Run("4-hops-fails", func(t *testing.T) {
		h := publicHarness(t, "r.example")
		h.serve("r.example", chainHandler(4))
		_, err := h.fetch("http://r.example/hop0")
		wantFetchFailed(t, err)
	})
	t.Run("loop-fails", func(t *testing.T) {
		h := publicHarness(t, "r.example")
		h.serve("r.example", redirectHandler("/hop0"))
		_, err := h.fetch("http://r.example/hop0")
		wantFetchFailed(t, err)
	})
	t.Run("custom-MaxRedirects", func(t *testing.T) {
		h := publicHarness(t, "r.example")
		h.opts.MaxRedirects = 1
		h.serve("r.example", chainHandler(2))
		_, err := h.fetch("http://r.example/hop0")
		wantFetchFailed(t, err)
	})
}

// ---- size, time ----------------------------------------------------------------

func bodyHandler(n int, withLength bool) handler {
	return func(c net.Conn, _ *http.Request) {
		body := bytes.Repeat([]byte{'x'}, n)
		resp := &http.Response{
			StatusCode: 200, ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{},
			Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(n), Close: true,
		}
		if !withLength {
			resp.ContentLength = -1 // streamed until close
		}
		_ = resp.Write(c)
	}
}

func TestBodyLimit(t *testing.T) {
	for _, withLen := range []bool{true, false} {
		mode := map[bool]string{true: "content-length", false: "streamed"}[withLen]
		t.Run("default-10MB-exact-ok/"+mode, func(t *testing.T) {
			h := publicHarness(t, "big.example")
			h.serve("big.example", bodyHandler(DefaultMaxBytes, withLen))
			body, err := h.fetch("http://big.example/a.jpg")
			if err != nil || len(body) != DefaultMaxBytes {
				t.Fatalf("len=%d err=%v, want %d,nil", len(body), err, DefaultMaxBytes)
			}
		})
		t.Run("default-10MB-plus-1-fails/"+mode, func(t *testing.T) {
			h := publicHarness(t, "big.example")
			h.serve("big.example", bodyHandler(DefaultMaxBytes+1, withLen))
			_, err := h.fetch("http://big.example/a.jpg")
			wantFetchFailed(t, err)
		})
		t.Run("custom-limit/"+mode, func(t *testing.T) {
			h := publicHarness(t, "big.example")
			h.opts.MaxBytes = 1024
			h.serve("big.example", bodyHandler(1025, withLen))
			_, err := h.fetch("http://big.example/a.jpg")
			wantFetchFailed(t, err)
		})
	}
}

func TestSlowLorisTimeout(t *testing.T) {
	stall := func(c net.Conn, _ *http.Request) { _, _ = io.Copy(io.Discard, c) } // never answers
	trickle := func(c net.Conn, _ *http.Request) {
		_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 100000\r\n\r\n")
		for {
			if _, err := c.Write([]byte("x")); err != nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	for name, fn := range map[string]handler{"stalled-headers": stall, "trickled-body": trickle} {
		t.Run(name, func(t *testing.T) {
			h := publicHarness(t, "slow.example")
			h.opts.Timeout = 250 * time.Millisecond
			h.serve("slow.example", fn)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			start := time.Now()
			_, err := h.client().Fetch(ctx, "http://slow.example/a.jpg")
			wantFetchFailed(t, err)
			if d := time.Since(start); d > 2*time.Second {
				t.Fatalf("took %v; the client's own timeout (250ms) must fire first", d)
			}
		})
	}
}

// ---- hygiene -----------------------------------------------------------------------

func TestRequestHygiene(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://proxy.invalid:3128")
	t.Setenv("http_proxy", "http://proxy.invalid:3128")
	t.Setenv("HTTPS_PROXY", "http://proxy.invalid:3128")
	t.Setenv("https_proxy", "http://proxy.invalid:3128")
	t.Setenv("NO_PROXY", "")
	h := publicHarness(t, "cover.example")
	h.opts.UserAgent = "bookshop-test/1.0"
	h.serve("cover.example", okHandler("IMG"))
	if _, err := h.fetch("http://cover.example/a.jpg"); err != nil {
		t.Fatal(err)
	}
	h.wantDialed(publicIP + ":80") // proxy ignored: the target IP is dialled, not the proxy
	r := h.requests()[0]
	if got := r.Header.Get("User-Agent"); got != "bookshop-test/1.0" {
		t.Errorf("User-Agent = %q, want the configured identifying agent", got)
	}
	if got := r.Header.Get("Accept-Encoding"); got != "identity" {
		t.Errorf("Accept-Encoding = %q, want identity (no transport decompression)", got)
	}
	for _, k := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		if v := r.Header.Get(k); v != "" {
			t.Errorf("%s = %q, want absent", k, v)
		}
	}
	if !r.Close {
		t.Error("want Connection: close (keep-alives disabled)")
	}
}

func TestDefaultUserAgentIsIdentifying(t *testing.T) {
	h := publicHarness(t, "cover.example")
	h.serve("cover.example", okHandler("IMG"))
	if _, err := h.fetch("http://cover.example/a.jpg"); err != nil {
		t.Fatal(err)
	}
	ua := h.requests()[0].Header.Get("User-Agent")
	if ua == "" || strings.HasPrefix(ua, "Go-http-client") {
		t.Fatalf("User-Agent = %q, want a non-default identifying value", ua)
	}
}

func TestNoCookieJar(t *testing.T) {
	h := publicHarness(t, "a.example")
	h.serve("a.example", func(c net.Conn, r *http.Request) {
		if r.URL.Path == "/start" {
			writeResp(c, 302, http.Header{"Location": {"/next"}, "Set-Cookie": {"sid=abc; Path=/"}}, nil)
			return
		}
		writeResp(c, 200, nil, []byte("IMG"))
	})
	if _, err := h.fetch("http://a.example/start"); err != nil {
		t.Fatal(err)
	}
	reqs := h.requests()
	if len(reqs) != 2 {
		t.Fatalf("got %d requests, want 2", len(reqs))
	}
	if c := reqs[1].Header.Get("Cookie"); c != "" {
		t.Fatalf("second hop sent Cookie %q; there must be no cookie jar", c)
	}
}

// ---- error mapping ---------------------------------------------------------------------

func TestErrorMapping(t *testing.T) {
	t.Run("2xx-ok", func(t *testing.T) {
		h := publicHarness(t, "cover.example")
		h.serve("cover.example", okHandler("IMG"))
		body, err := h.fetch("http://cover.example/a.jpg")
		if err != nil || string(body) != "IMG" {
			t.Fatalf("body=%q err=%v", body, err)
		}
	})
	for _, code := range []int{301 /* no Location */, 400, 403, 404, 429, 500, 502, 503} {
		t.Run(fmt.Sprintf("upstream-%d", code), func(t *testing.T) {
			h := publicHarness(t, "cover.example")
			h.serve("cover.example", statusHandler(code))
			_, err := h.fetch("http://cover.example/a.jpg")
			wantFetchFailed(t, err)
		})
	}
	t.Run("dial-error", func(t *testing.T) {
		h := publicHarness(t, "cover.example")
		h.dialErr = errors.New("connection refused")
		_, err := h.fetch("http://cover.example/a.jpg")
		wantFetchFailed(t, err)
	})
	t.Run("connection-closed-without-response", func(t *testing.T) {
		h := publicHarness(t, "cover.example")
		h.serve("cover.example", func(c net.Conn, _ *http.Request) { c.Close() })
		_, err := h.fetch("http://cover.example/a.jpg")
		wantFetchFailed(t, err)
	})
}

// Errors must not leak path, query or fragment (host-only logging, NFR-11).
func TestErrorsDoNotLeakURLDetails(t *testing.T) {
	cases := map[string]func(*testing.T, *harness) error{
		"scheme": func(t *testing.T, h *harness) error {
			_, err := h.fetch("file:///etc/passwd?token=SECRET#frag")
			return err
		},
		"private": func(t *testing.T, h *harness) error {
			_, err := h.fetch("http://10.0.0.1/p/a/t/h?token=SECRET#frag")
			return err
		},
		"upstream": func(t *testing.T, h *harness) error {
			h.serve("cover.example", statusHandler(404))
			_, err := h.fetch("http://cover.example/p/a/t/h?token=SECRET#frag")
			return err
		},
		"dial": func(t *testing.T, h *harness) error {
			h.dialErr = errors.New("refused")
			_, err := h.fetch("http://cover.example/p/a/t/h?token=SECRET#frag")
			return err
		},
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			h := publicHarness(t, "cover.example")
			err := run(t, h)
			if err == nil {
				t.Fatal("want an error")
			}
			for _, leak := range []string{"SECRET", "token", "p/a/t/h", "frag"} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("error %q leaks %q", err.Error(), leak)
				}
			}
		})
	}
}

func TestHostForLog(t *testing.T) {
	cases := map[string]string{
		"http://u:p@example.com:8080/a/b?q=secret#frag": "example.com",
		"https://cover.example/a.jpg?key=SECRET":        "cover.example",
		"http://[2606:4700:4700::1111]:8443/x":          "2606:4700:4700::1111",
		"http://example.com":                            "example.com",
		"file:///etc/passwd":                            "",
		"://bad":                                        "",
		"":                                              "",
	}
	for in, want := range cases {
		t.Run(in, func(t *testing.T) {
			got := HostForLog(in)
			if got != want {
				t.Fatalf("HostForLog(%q) = %q, want %q", in, got, want)
			}
			for _, leak := range []string{"secret", "SECRET", "frag", "/a", "u:p"} {
				if strings.Contains(got, leak) {
					t.Fatalf("HostForLog leaks %q in %q", leak, got)
				}
			}
		})
	}
}
