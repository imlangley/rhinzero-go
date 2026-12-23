package download

// dial.go — connect-time SSRF guard. validateHopURL checks the addresses a
// hostname resolves to BEFORE the request, but net/http resolves again when it
// dials; a DNS answer that changes in between would reach a private address.
// pinnedDial resolves at connect time, refuses any non-public answer and dials
// the validated IP, so the check and the connect see the same address.

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/imlangley/rhinzero-go/internal/netguard"
)

// pinnedDial returns a DialContext that validates the host at connect time and
// dials a validated public IP. A nil lookup uses the system resolver.
func pinnedDial(lookup func(context.Context, string) ([]net.IP, error)) func(context.Context, string, string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			// net/http always passes host:port; a host-only fallback still
			// re-checks a literal IP so a custom caller cannot skip the guard.
			host = addr
			if ip := net.ParseIP(host); ip != nil {
				if netguard.PrivateHost(host) {
					return nil, fmt.Errorf("download: %q blocked: private address", host)
				}
				return dialer.DialContext(ctx, network, addr)
			}
			return nil, err
		}
		if ip := net.ParseIP(host); ip != nil {
			if netguard.PrivateHost(host) {
				return nil, fmt.Errorf("download: %q blocked: private address", host)
			}
			return dialer.DialContext(ctx, network, addr)
		}
		if lookup == nil {
			lookup = lookupPublicIP
		}
		ips, err := lookup(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("download: %q: no addresses", host)
		}
		for _, ip := range ips {
			if netguard.BlockedIP(ip) {
				return nil, fmt.Errorf("download: %q resolves to a private address", host)
			}
		}
		var lastErr error
		for _, ip := range ips {
			conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		return nil, lastErr
	}
}

// pinnedTransport clones base (the default transport when nil) with the
// environment proxy disabled and the pinned dial installed. A non-*http.Transport
// (an offline test fake) is returned untouched: it opens no real socket.
func pinnedTransport(base http.RoundTripper, lookup func(context.Context, string) ([]net.IP, error)) http.RoundTripper {
	tr, ok := base.(*http.Transport)
	if base != nil && !ok {
		return base
	}
	if tr == nil {
		tr = http.DefaultTransport.(*http.Transport)
	}
	clone := tr.Clone()
	clone.Proxy = nil // an env proxy would bypass the IP pin on the final leg
	clone.DialContext = pinnedDial(lookup)
	return clone
}
