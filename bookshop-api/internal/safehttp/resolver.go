package safehttp

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
)

// Resolver resolves a host name to IP addresses. *net.Resolver satisfies it.
// Tests inject a stub; the client validates EVERY returned address and dials
// the validated IP literal, never the name.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// guardedDialer is the http.Transport.DialContext: resolve once, validate
// every answer, dial the validated literal.
type guardedDialer struct {
	resolver Resolver
	dial     DialFunc
}

// lookupNetwork maps a dial network to the matching LookupNetIP network.
func lookupNetwork(network string) string {
	switch network {
	case "tcp4":
		return "ip4"
	case "tcp6":
		return "ip6"
	default:
		return "ip"
	}
}

// resolve returns the validated destination addresses for host. A denied
// address anywhere in the answer set poisons the whole set (ErrForbidden);
// resolution failures and empty answers are ErrFetchFailed.
func (g *guardedDialer) resolve(ctx context.Context, network, host string) ([]netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		if IsDeniedAddr(ip) {
			return nil, fmt.Errorf("%w: denied destination address", ErrForbidden)
		}
		return []netip.Addr{ip.Unmap()}, nil
	}
	ips, err := g.resolver.LookupNetIP(ctx, lookupNetwork(network), host)
	if err != nil {
		return nil, fmt.Errorf("%w: dns lookup failed", ErrFetchFailed)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("%w: dns lookup returned no addresses", ErrFetchFailed)
	}
	out := make([]netip.Addr, 0, len(ips))
	for _, ip := range ips {
		if IsDeniedAddr(ip) {
			return nil, fmt.Errorf("%w: host resolves to a denied address", ErrForbidden)
		}
		out = append(out, ip.Unmap())
	}
	return out, nil
}

// DialContext resolves addr's host, validates every answer and dials the
// validated "ip:port" literals in order until one connects. The host name is
// never handed to the base dialer, so no second (rebindable) lookup happens.
func (g *guardedDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid dial address", ErrForbidden)
	}
	port, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid port", ErrForbidden)
	}
	ips, err := g.resolve(ctx, network, host)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, ip := range ips {
		conn, err := g.dial(ctx, network, netip.AddrPortFrom(ip, uint16(port)).String())
		if err == nil {
			return conn, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
	}
	return nil, lastErr
}
