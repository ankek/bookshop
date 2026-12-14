package safehttp

import (
	"errors"
	"net/netip"
	"testing"
)

type addrCase struct {
	name string // range family, for readable failures
	addr string
}

// deniedCases is shared with resolver_test.go (resolved-address matrix).
var deniedCases = []addrCase{
	{"loopback", "127.0.0.1"}, {"loopback", "127.0.0.0"}, {"loopback", "127.255.255.255"}, {"loopback6", "::1"},
	{"unspecified", "0.0.0.0"}, {"unspecified", "0.1.2.3"}, {"unspecified", "0.255.255.255"}, {"unspecified6", "::"},
	{"rfc1918", "10.0.0.0"}, {"rfc1918", "10.255.255.255"}, {"rfc1918", "172.16.0.1"},
	{"rfc1918", "172.31.255.255"}, {"rfc1918", "192.168.0.1"}, {"rfc1918", "192.168.255.255"},
	{"linklocal", "169.254.0.1"}, {"metadata", "169.254.169.254"}, {"linklocal", "169.254.255.255"},
	{"linklocal6", "fe80::1"}, {"linklocal6", "febf::1"}, {"linklocal6", "fe80::a9fe:a9fe"},
	{"cgnat", "100.64.0.1"}, {"cgnat", "100.127.255.255"},
	{"multicast", "224.0.0.1"}, {"multicast", "239.255.255.255"},
	{"multicast6", "ff00::1"}, {"multicast6", "ff02::1"}, {"multicast6", "ff0e::1"},
	{"broadcast", "255.255.255.255"},
	{"ula", "fc00::1"}, {"ula", "fd00::1"}, {"ula", "fdff:ffff::1"},
	{"v4mapped", "::ffff:127.0.0.1"}, {"v4mapped", "::ffff:10.0.0.1"}, {"v4mapped", "::ffff:169.254.169.254"},
	{"v4mapped", "::ffff:7f00:1"}, {"v4mapped-long", "0:0:0:0:0:ffff:c0a8:1"},
	{"v4compat", "::7f00:1"}, {"v4compat", "::a00:1"}, {"v4compat", "::a9fe:a9fe"},
	{"nat64", "64:ff9b::7f00:1"}, {"nat64", "64:ff9b::a9fe:a9fe"}, {"nat64", "64:ff9b::a00:1"},
	{"benchmarking", "198.18.0.1"}, {"benchmarking", "198.19.255.255"},
	{"doc-testnet1", "192.0.2.1"}, {"doc-testnet2", "198.51.100.1"}, {"doc-testnet3", "203.0.113.1"},
	{"reserved", "240.0.0.1"}, {"reserved", "250.1.2.3"}, {"reserved", "254.255.255.254"},
}

// allowedCases: public addresses and the boundary neighbours of every range.
var allowedCases = []string{
	"8.8.8.8", "1.1.1.1", "93.184.216.34", "11.0.0.1",
	"172.15.255.255", "172.32.0.1", "192.167.255.255", "192.169.0.1",
	"100.63.255.255", "100.128.0.1", "169.253.255.255", "169.255.0.1",
	"198.17.255.255", "198.20.0.1", "192.0.3.1", "203.0.114.1", "223.255.255.255",
	"2606:4700:4700::1111", "2001:4860:4860::8888", "fe7f::1", "fbff::1",
	"::ffff:8.8.8.8", "64:ff9b::808:808",
}

func TestIsDeniedAddr_Denied(t *testing.T) {
	for _, tc := range deniedCases {
		t.Run(tc.name+"/"+tc.addr, func(t *testing.T) {
			ip := netip.MustParseAddr(tc.addr)
			if !IsDeniedAddr(ip) {
				t.Fatalf("IsDeniedAddr(%s) = false, want true", tc.addr)
			}
		})
	}
}

func TestIsDeniedAddr_Allowed(t *testing.T) {
	for _, a := range allowedCases {
		t.Run(a, func(t *testing.T) {
			if IsDeniedAddr(netip.MustParseAddr(a)) {
				t.Fatalf("IsDeniedAddr(%s) = true, want false (public)", a)
			}
		})
	}
}

func TestIsDeniedAddr_ZoneAndZero(t *testing.T) {
	if !IsDeniedAddr(netip.MustParseAddr("fe80::1%eth0")) {
		t.Error("link-local with zone id must be denied")
	}
	if !IsDeniedAddr(netip.Addr{}) {
		t.Error("the zero Addr must be denied (fail closed)")
	}
}

// GuardControl is the net.Dialer.Control hook: it re-validates the actual
// socket address at connect time (defence in depth against rebinding).
func TestGuardControl(t *testing.T) {
	denied := []string{
		"127.0.0.1:80", "10.0.0.5:6379", "169.254.169.254:80", "[::1]:443",
		"[fe80::1]:80", "[::ffff:10.0.0.1]:8080", "[64:ff9b::7f00:1]:80", "100.64.0.1:22",
		"not-an-address", "",
	}
	for _, addr := range denied {
		t.Run("denied/"+addr, func(t *testing.T) {
			err := GuardControl("tcp", addr, nil)
			if !errors.Is(err, ErrForbidden) {
				t.Fatalf("GuardControl(%q) = %v, want ErrForbidden", addr, err)
			}
		})
	}
	for _, addr := range []string{"93.184.216.34:80", "8.8.8.8:6379", "[2606:4700:4700::1111]:443"} {
		t.Run("allowed/"+addr, func(t *testing.T) {
			if err := GuardControl("tcp", addr, nil); err != nil {
				t.Fatalf("GuardControl(%q) = %v, want nil", addr, err)
			}
		})
	}
}
