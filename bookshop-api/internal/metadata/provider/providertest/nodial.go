// Package providertest holds test helpers for metadata provider adapters: a
// dial guard that fails the test on any non-loopback connection (FR-016: no
// live provider is ever dialled in CI) and a replay server for recorded
// fixtures.
package providertest

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"
)

// TB is the subset of testing.TB the helpers need (Errorf is safe from the
// transport's goroutines; Fatal is not).
type TB interface {
	Helper()
	Errorf(format string, args ...any)
	Cleanup(func())
}

var _ TB = (testing.TB)(nil)

// ErrLiveDial is returned for a refused dial.
var ErrLiveDial = fmt.Errorf("providertest: live dial refused")

// DialFunc matches http.Transport.DialContext.
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// IsLoopback reports whether a dial address ("host:port" or a bare host)
// names the local machine: "localhost" or a loopback IP literal. Any other
// name is refused without being resolved.
func IsLoopback(addr string) bool {
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// NoLiveDial returns a dialer that connects only to loopback addresses and
// fails t on any other dial. Pass it as provider.HTTPOptions.DialContext.
func NoLiveDial(t TB) DialFunc {
	var d net.Dialer
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !IsLoopback(addr) {
			t.Errorf("providertest: live dial to %s %q refused (fixtures only)", network, addr)
			return nil, fmt.Errorf("%w: %s", ErrLiveDial, addr)
		}
		return d.DialContext(ctx, network, addr)
	}
}

// Transport returns an *http.Transport that never uses a proxy and dials only
// loopback addresses, failing t otherwise.
func Transport(t TB) *http.Transport {
	return &http.Transport{Proxy: nil, DialContext: NoLiveDial(t)}
}

var defaultMu sync.Mutex

// GuardDefaultTransport replaces http.DefaultTransport with Transport(t) for
// the rest of the test, so code that falls back to the default client cannot
// reach the network either. Tests using it must not run in parallel with
// other tests that touch http.DefaultTransport.
func GuardDefaultTransport(t TB) {
	t.Helper()
	defaultMu.Lock()
	prev := http.DefaultTransport
	http.DefaultTransport = Transport(t)
	defaultMu.Unlock()
	t.Cleanup(func() {
		defaultMu.Lock()
		http.DefaultTransport = prev
		defaultMu.Unlock()
	})
}
