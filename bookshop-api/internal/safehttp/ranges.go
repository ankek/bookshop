// Package safehttp provides an SSRF-guarded HTTP client for cover fetch-by-URL.
//
// The guard has three layers (research R-8, contracts/covers.md):
//
//  1. URL checks: http/https only, no userinfo, re-applied on every redirect.
//  2. Dial-time resolution: the host is resolved once, EVERY answer is checked
//     against the denylist below, and the validated IP literal is dialled.
//  3. net.Dialer.Control (GuardControl) re-validates the real socket address
//     immediately before connect, as defence in depth.
package safehttp

import (
	"fmt"
	"net/netip"
	"syscall"
)

// deniedV4 lists the IPv4 ranges that must never be dialled.
var deniedV4 = mustPrefixes(
	"0.0.0.0/8",       // "this network", unspecified
	"10.0.0.0/8",      // RFC 1918
	"100.64.0.0/10",   // CGNAT, RFC 6598
	"127.0.0.0/8",     // loopback
	"169.254.0.0/16",  // link-local, cloud metadata
	"172.16.0.0/12",   // RFC 1918
	"192.0.2.0/24",    // TEST-NET-1
	"192.168.0.0/16",  // RFC 1918
	"198.18.0.0/15",   // benchmarking, RFC 2544
	"198.51.100.0/24", // TEST-NET-2
	"203.0.113.0/24",  // TEST-NET-3
	"224.0.0.0/4",     // multicast
	"240.0.0.0/4",     // reserved, includes 255.255.255.255 broadcast
)

// deniedV6 lists the native IPv6 ranges that must never be dialled. Ranges
// that embed an IPv4 address are unwrapped instead (see embeddedV4).
var deniedV6 = mustPrefixes(
	"::/128",    // unspecified
	"::1/128",   // loopback
	"fe80::/10", // link-local
	"fc00::/7",  // unique local
	"ff00::/8",  // multicast
)

// nat64 is the well-known NAT64 prefix (RFC 6052); its low 32 bits are an
// IPv4 address that a NAT64 gateway would reach.
var nat64 = netip.MustParsePrefix("64:ff9b::/96")

func mustPrefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// embeddedV4 returns the IPv4 address carried by an IPv4-mapped
// (::ffff:a.b.c.d), IPv4-compatible (::a.b.c.d) or NAT64 (64:ff9b::a.b.c.d)
// IPv6 address.
func embeddedV4(ip netip.Addr) (netip.Addr, bool) {
	if ip.Is4In6() {
		return ip.Unmap(), true
	}
	b := ip.As16()
	if nat64.Contains(ip) {
		return netip.AddrFrom4([4]byte(b[12:16])), true
	}
	for _, x := range b[:12] {
		if x != 0 {
			return netip.Addr{}, false
		}
	}
	// ::/96 IPv4-compatible. "::" and "::1" land in 0.0.0.0/8 and are denied
	// either way.
	return netip.AddrFrom4([4]byte(b[12:16])), true
}

// IsDeniedAddr reports whether ip must never be dialled: loopback,
// unspecified, RFC 1918, link-local (incl. cloud metadata), CGNAT, multicast,
// broadcast, ULA, benchmarking, documentation and reserved ranges. IPv4-mapped,
// IPv4-compatible and NAT64 (64:ff9b::/96) addresses are unwrapped and checked
// as the embedded IPv4. The zero Addr is denied (fail closed), and so is any
// address carrying a zone id (zones only exist for link-scoped addresses).
func IsDeniedAddr(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return true
	}
	if ip.Is6() {
		if v4, ok := embeddedV4(ip); ok {
			ip = v4
		} else {
			return inAny(ip, deniedV6)
		}
	}
	return inAny(ip, deniedV4)
}

func inAny(ip netip.Addr, ps []netip.Prefix) bool {
	for _, p := range ps {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// GuardControl has the signature of net.Dialer.Control. It re-validates the
// actual socket address ("ip:port") right before connect, which defeats DNS
// rebinding. It returns an error wrapping ErrForbidden for a denied address.
func GuardControl(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: unparseable socket address", ErrForbidden)
	}
	if IsDeniedAddr(ap.Addr()) {
		return fmt.Errorf("%w: denied destination address", ErrForbidden)
	}
	return nil
}
