package search

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
)

// This file mirrors the dial-time DNS pin the hardened ai/tools.SafeFetch uses,
// for the two non-GET/fixed-host paths that cannot go through SafeFetch:
// trace.moe's image POST and pixiv's header-bearing JSON/HTTP client. It
// reuses the SAME tools.BlockedIP verdict (no second SSRF policy), so a
// hostname cannot rebind to a loopback/LAN address between URL validation and
// connection, and an env proxy cannot bypass the pin on the final leg.

// pinnedTransport returns an *http.Transport whose DialContext resolves the
// host and refuses any blocked address before connecting. The returned
// transport is caller-owned and must be closed when done.
func pinnedTransport(timeout time.Duration) *http.Transport {
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = nil // an env proxy hop would bypass the IP pin on the final leg
	base.DialTLS = nil
	base.DialTLSContext = nil
	dialer := &net.Dialer{Timeout: timeout}
	base.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		// Literal IP: check directly, then dial.
		if ip := net.ParseIP(host); ip != nil {
			if aitools.BlockedIP(ip) {
				return nil, fmt.Errorf("%w: %s", errBlockedHost, host)
			}
			return dialer.DialContext(ctx, network, addr)
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("%w: %s", errBlockedHost, host)
		}
		for _, ip := range ips {
			if aitools.BlockedIP(ip.IP) {
				return nil, fmt.Errorf("%w: %s", errBlockedHost, host)
			}
		}
		var lastErr error
		for _, ip := range ips {
			conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		return nil, lastErr
	}
	return base
}

// errBlockedHost reports a connection refused by the dial-time pin.
var errBlockedHost = fmt.Errorf("search: %w", aitools.ErrPrivateAddress)
