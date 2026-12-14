package clientip

import (
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestResolve(t *testing.T) {
	trusted, err := ParseTrustedProxies("10.0.0.0/8, 2001:db8::/32")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, remote, xff string
		trusted           []netip.Prefix
		want              string
	}{
		{"no trust ignores xff", "192.0.2.1:99", "1.2.3.4", nil, "192.0.2.1"},
		{"untrusted peer ignores xff", "192.0.2.1:99", "1.2.3.4", trusted, "192.0.2.1"},
		{"trusted single", "10.0.0.1:99", "1.2.3.4", trusted, "1.2.3.4"},
		{"rightmost untrusted wins over forged left", "10.0.0.1:99", "6.6.6.6, 1.2.3.4, 10.0.0.2", trusted, "1.2.3.4"},
		{"all trusted falls back to peer", "10.0.0.1:99", "10.0.0.5, 10.0.0.2", trusted, "10.0.0.1"},
		{"garbage entry falls back to peer", "10.0.0.1:99", "1.2.3.4, nonsense", trusted, "10.0.0.1"},
		{"no xff from trusted peer", "10.0.0.1:99", "", trusted, "10.0.0.1"},
		{"ipv6 peer", "[2001:db8::1]:443", "198.51.100.9", trusted, "198.51.100.9"},
		{"ipv6 untrusted peer", "[2001:4860::1]:443", "198.51.100.9", trusted, "2001:4860::1"},
		{"ipv6 hop with port", "10.0.0.1:99", "[2001:4860::2]:5555", trusted, "2001:4860::2"},
		{"v4-mapped peer", "[::ffff:10.0.0.1]:99", "1.2.3.4", trusted, "1.2.3.4"},
		{"bare remote addr", "192.0.2.7", "", nil, "192.0.2.7"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = tt.remote
			if tt.xff != "" {
				r.Header.Set("X-Forwarded-For", tt.xff)
			}
			if got := Resolve(r, tt.trusted); got != tt.want {
				t.Errorf("Resolve = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseTrustedProxiesInvalid(t *testing.T) {
	for _, s := range []string{"nope", "10.0.0.0/33", "10.0.0.1,bad"} {
		if _, err := ParseTrustedProxies(s); err == nil {
			t.Errorf("%q: want error", s)
		}
	}
}
