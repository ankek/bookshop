// Package clientip resolves the source address of an HTTP request.
//
// It is the single resolver shared by the rate limiter and the audit trail
// (arch §9.4, A92/A93): X-Forwarded-For is honoured only when the TCP peer is
// inside the operator-configured TRUSTED_PROXIES list, and the chain is walked
// from the right so a client cannot forge the address by prepending entries.
package clientip

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ParseTrustedProxies parses a comma-separated list of CIDRs or bare IPs.
// Bare IPs become /32 or /128. Blank input yields no prefixes.
func ParseTrustedProxies(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for part := range strings.SplitSeq(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if p, err := netip.ParsePrefix(part); err == nil {
			out = append(out, p)
			continue
		}
		if a, err := netip.ParseAddr(part); err == nil {
			a = a.Unmap()
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		return nil, fmt.Errorf("invalid trusted proxy %q: want a CIDR (10.0.0.0/8) or an IP address", part)
	}
	return out, nil
}

// Resolve returns the client address for r as a string. The result is the
// RemoteAddr host unless that peer is trusted, in which case it is the
// rightmost X-Forwarded-For entry that is not itself a trusted proxy. Any
// unparseable header entry falls back to the peer address: garbage never
// becomes a bucket key or an audit value.
func Resolve(r *http.Request, trusted []netip.Prefix) string {
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		host = h
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	peer = peer.WithZone("").Unmap()
	if len(trusted) == 0 || !contains(trusted, peer) {
		return peer.String()
	}

	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(v, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		a, ok := parseHop(hops[i])
		if !ok {
			return peer.String()
		}
		if !contains(trusted, a) {
			return a.String()
		}
	}
	return peer.String()
}

func parseHop(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if a, err := netip.ParseAddr(s); err == nil {
		return a.WithZone("").Unmap(), true
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().WithZone("").Unmap(), true
	}
	return netip.Addr{}, false
}

func contains(prefixes []netip.Prefix, a netip.Addr) bool {
	for _, p := range prefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}
