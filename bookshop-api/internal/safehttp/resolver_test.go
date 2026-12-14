package safehttp

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"
)

// stubResolver is a table-driven Resolver; no real DNS.
type stubResolver struct {
	mu    sync.Mutex
	hosts map[string][]netip.Addr
	err   error
	calls []string
	// seq, when set, overrides hosts: it gets the 1-based call number of host.
	seq func(call int, host string) ([]netip.Addr, error)
	n   map[string]int
}

func (r *stubResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, host)
	if r.n == nil {
		r.n = map[string]int{}
	}
	r.n[host]++
	if r.seq != nil {
		return r.seq(r.n[host], host)
	}
	if r.err != nil {
		return nil, r.err
	}
	if a, ok := r.hosts[host]; ok {
		return a, nil
	}
	return nil, errors.New("stub resolver: no such host " + host)
}

func addrs(ss ...string) []netip.Addr {
	out := make([]netip.Addr, 0, len(ss))
	for _, s := range ss {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

const publicIP = "93.184.216.34"

// Every denied range, reached through a name that RESOLVES into it.
func TestResolved_DeniedRanges(t *testing.T) {
	for _, tc := range deniedCases {
		t.Run(tc.name+"/"+tc.addr, func(t *testing.T) {
			h := newHarness(t)
			h.serve("evil.example", okHandler("x"))
			h.resolver.hosts = map[string][]netip.Addr{"evil.example": addrs(tc.addr)}
			_, err := h.fetch("http://evil.example/cover.jpg")
			wantForbidden(t, err)
			h.wantNoDial()
		})
	}
}

// One private answer among public ones poisons the whole answer set.
func TestResolved_MixedAnswersForbidden(t *testing.T) {
	for _, bad := range []string{"10.0.0.1", "169.254.169.254", "::1", "::ffff:127.0.0.1"} {
		t.Run(bad, func(t *testing.T) {
			h := newHarness(t)
			h.serve("mixed.example", okHandler("x"))
			h.resolver.hosts = map[string][]netip.Addr{"mixed.example": addrs(publicIP, bad)}
			_, err := h.fetch("http://mixed.example/")
			wantForbidden(t, err)
			h.wantNoDial()
		})
	}
}

// The validated IP literal is dialled, never the host name.
func TestResolved_PublicDialsValidatedLiteral(t *testing.T) {
	h := newHarness(t)
	h.serve("cover.example", okHandler("IMG"))
	h.resolver.hosts = map[string][]netip.Addr{"cover.example": addrs(publicIP)}
	body, err := h.fetch("http://cover.example/a.jpg")
	if err != nil || string(body) != "IMG" {
		t.Fatalf("body=%q err=%v, want IMG,nil", body, err)
	}
	h.wantDialed(publicIP + ":80")
}

// DNS rebinding: public on the first lookup, private afterwards. The guard must
// resolve once, validate, and dial that validated public literal; it must never
// let a second (private) answer reach the dialer.
func TestResolved_DNSRebinding(t *testing.T) {
	h := newHarness(t)
	h.serve("rebind.example", okHandler("IMG"))
	h.resolver.seq = func(call int, _ string) ([]netip.Addr, error) {
		if call == 1 {
			return addrs(publicIP), nil
		}
		return addrs("169.254.169.254"), nil
	}
	body, err := h.fetch("http://rebind.example/a.jpg")
	if err != nil || string(body) != "IMG" {
		t.Fatalf("body=%q err=%v, want IMG,nil (validated public IP dialled)", body, err)
	}
	h.wantDialed(publicIP + ":80")
	for _, d := range h.dials() {
		if strings.Contains(d, "169.254") {
			t.Fatalf("dialer received a rebound private address: %s", d)
		}
	}
}

// Rebinding on a redirect hop: hop 2's name resolves private.
func TestResolved_RebindingOnRedirectHop(t *testing.T) {
	h := newHarness(t)
	h.serve("a.example", redirectHandler("http://b.example/x"))
	h.serve("b.example", okHandler("secret"))
	h.resolver.hosts = map[string][]netip.Addr{
		"a.example": addrs(publicIP),
		"b.example": addrs("10.0.0.7"),
	}
	_, err := h.fetch("http://a.example/start")
	wantForbidden(t, err)
	h.wantDialed(publicIP + ":80") // only hop 1
}

func TestResolved_DNSFailureIsFetchFailed(t *testing.T) {
	cases := map[string]*stubResolver{
		"nxdomain": {hosts: map[string][]netip.Addr{}},
		"error":    {err: errors.New("i/o timeout")},
		"empty":    {hosts: map[string][]netip.Addr{"empty.example": nil}},
	}
	for name, r := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.resolver = r
			_, err := h.fetch("http://empty.example/")
			wantFetchFailed(t, err)
			h.wantNoDial()
		})
	}
}

// Numeric host spellings: a libc-style resolver turns them into loopback. The
// guard must refuse them (by validation, not string inspection).
func TestHostSpellings(t *testing.T) {
	loop := addrs("127.0.0.1")
	spellings := []string{"2130706433", "0177.0.0.1", "0x7f.1", "127.1", "0x7f000001", "017700000001", "127.0.1"}
	for _, host := range spellings {
		t.Run(host, func(t *testing.T) {
			h := newHarness(t)
			h.serve(host, okHandler("x"))
			h.resolver.hosts = map[string][]netip.Addr{host: loop}
			_, err := h.fetch("http://" + host + "/cover.jpg")
			wantForbidden(t, err)
			h.wantNoDial()
		})
	}
}

// Bracketed IPv6 literal forms, including zone ids and IPv4-in-IPv6.
func TestIPv6BracketForms(t *testing.T) {
	denied := []string{
		"[::1]", "[0:0:0:0:0:0:0:1]", "[fe80::1%25eth0]", "[fe80::1%25en0]",
		"[::ffff:127.0.0.1]", "[::ffff:7f00:1]", "[0:0:0:0:0:ffff:7f00:1]", "[::ffff:169.254.169.254]",
		"[::127.0.0.1]", "[::7f00:1]", "[64:ff9b::7f00:1]", "[64:ff9b::127.0.0.1]",
		"[fd00::1]", "[fc00::1]", "[::]", "[ff02::1]",
	}
	for _, host := range denied {
		t.Run(host, func(t *testing.T) {
			h := newHarness(t)
			h.serve("", okHandler("x"))
			_, err := h.fetch("http://" + host + "/")
			wantForbidden(t, err)
			h.wantNoDial()
		})
	}
	t.Run("public-literal-allowed", func(t *testing.T) {
		h := newHarness(t)
		h.serve("", okHandler("IMG"))
		body, err := h.fetch("http://[2606:4700:4700::1111]/a.jpg")
		if err != nil || string(body) != "IMG" {
			t.Fatalf("body=%q err=%v", body, err)
		}
		h.wantDialed("[2606:4700:4700::1111]:80")
	})
}

// IPv4 / IPv6 denied literals in the URL host: the resolver is not needed.
func TestLiteralHosts_Denied(t *testing.T) {
	for _, tc := range deniedCases {
		host := tc.addr
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		t.Run(tc.name+"/"+tc.addr, func(t *testing.T) {
			h := newHarness(t)
			h.serve("", okHandler("x"))
			_, err := h.fetch("http://" + host + "/")
			wantForbidden(t, err)
			h.wantNoDial()
		})
	}
}
