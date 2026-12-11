// Package tools implements the AI tool registry (v1 services/ai/
// aiToolRegistry.js + toolCallDedupe.js + fetchSafety.js): SSRF-safe URL
// fetching, permission/context filtering, and runtime execution guards.
package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media"
)

// ErrPrivateAddress is returned for URLs that are not public (loopback,
// RFC1918, CGNAT, link-local incl. the cloud metadata endpoint, reserved
// ranges), carry userinfo credentials, or otherwise fail the fetch guard.
var ErrPrivateAddress = errors.New("tools: URL blocked (non-public address or credentials)")

// MaxRedirectHops bounds redirect following with re-validation per hop
// (v1 fetchSafety follows redirects too; 5 hops matches the task spec).
const MaxRedirectHops = 5

// reservedCIDRs are non-global-unicast ranges the stdlib does not name
// directly: this-network, IETF protocol assignments, documentation
// (TEST-NET), CGNAT, benchmark, and future-use space.
var reservedCIDRs = func() []*net.IPNet {
	var out []*net.IPNet
	for _, s := range []string{
		"0.0.0.0/8",       // "this network" (RFC 1122)
		"100.64.0.0/10",   // CGNAT (RFC 6598)
		"192.0.0.0/24",    // IETF protocol assignments
		"192.0.2.0/24",    // TEST-NET-1
		"198.18.0.0/15",   // benchmark (RFC 2544)
		"198.51.100.0/24", // TEST-NET-2
		"203.0.113.0/24",  // TEST-NET-3
		"240.0.0.0/4",     // reserved / future use
		"2001:db8::/32",   // documentation
	} {
		if _, n, err := net.ParseCIDR(s); err == nil {
			out = append(out, n)
		}
	}
	return out
}()

// BlockedIP reports whether ip is not a globally reachable unicast address:
// loopback, unspecified, link-local (incl. 169.254.169.254), multicast,
// broadcast, RFC1918/ULA, IPv4-mapped IPv6 versions of any of those, plus the
// reserved ranges above.
func BlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	// stdlib covers loopback, unspecified, link-local, multicast, broadcast
	// (255.255.255.255) and IPv4-mapped forms via To4 above.
	if !ip.IsGlobalUnicast() {
		return true
	}
	if ip.IsPrivate() { // RFC1918 / unique-local fc00::/7
		return true
	}
	for _, n := range reservedCIDRs {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// LookupFunc resolves a provider host into addresses for the SSRF guards. A
// nil LookupFunc means the system resolver. An injected lookup only changes how
// a host is resolved: every returned address still goes through BlockedIP, and
// both the initial URL and each redirect hop are validated with it.
type LookupFunc func(context.Context, string) ([]net.IP, error)

// resolveLookup returns lookup, or the system resolver when nil.
func resolveLookup(lookup LookupFunc) func(context.Context, string) ([]net.IP, error) {
	if lookup != nil {
		return lookup
	}
	return defaultLookup
}

// defaultLookup resolves a hostname through the system resolver; tests inject
// their own resolver instead.
func defaultLookup(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]net.IP, len(addrs))
	for i := range addrs {
		out[i] = addrs[i].IP
	}
	return out, nil
}

// SanitizeURLError strips a *url.Error's URL, which carries the query string
// (and any key/token in it), while keeping the wrapped cause so errors.Is
// still matches context and ErrPrivateAddress sentinels.
func SanitizeURLError(err error) error {
	for {
		var ue *url.Error
		if !errors.As(err, &ue) {
			return err
		}
		err = ue.Err
	}
}

// ValidatePublicURL parses rawURL, enforces case-insensitive http/https,
// rejects embedded credentials and out-of-range ports, and resolves the host,
// blocking if ANY returned address is non-public (literal IPs are checked
// directly; hostnames go through lookupIP — nil falls back to the system
// resolver). It returns the cleaned URL. Error messages never echo the raw
// URL, so query strings and keys are not leaked.
func ValidatePublicURL(ctx context.Context, rawURL string, lookupIP func(context.Context, string) ([]net.IP, error)) (*url.URL, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		// A parse error's message (and any wrapped *url.Error.Err) can echo the
		// raw URL including query/credentials; report generically.
		return nil, errors.New("tools: invalid URL")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("tools: scheme %q blocked (http/https only): %w", u.Scheme, ErrPrivateAddress)
	}
	if u.User != nil {
		return nil, fmt.Errorf("tools: URL credentials not allowed: %w", ErrPrivateAddress)
	}
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("tools: URL has no host: %w", ErrPrivateAddress)
	}
	if p := u.Port(); p != "" {
		if n, perr := strconv.Atoi(p); perr != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("tools: URL port %q invalid: %w", p, ErrPrivateAddress)
		}
	}
	// Hostnames that always resolve locally.
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return nil, fmt.Errorf("tools: %q blocked: %w", host, ErrPrivateAddress)
	}
	if ip := net.ParseIP(host); ip != nil {
		if BlockedIP(ip) {
			return nil, fmt.Errorf("tools: %q blocked: %w", host, ErrPrivateAddress)
		}
		return u, nil
	}
	if lookupIP == nil {
		lookupIP = defaultLookup
	}
	ips, err := lookupIP(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("tools: resolve %q: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("tools: resolve %q: no addresses: %w", host, ErrPrivateAddress)
	}
	for _, ip := range ips {
		if BlockedIP(ip) {
			return nil, fmt.Errorf("tools: %q resolves to blocked address: %w", host, ErrPrivateAddress)
		}
	}
	return u, nil
}

// dialContext is satisfied by *net.Dialer; tests inject a fake.
type dialContext interface {
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
}

// pinnedDialContext resolves host at connect time, refuses it if ANY address
// is non-public, and dials the validated IP rather than the hostname. That
// closes the DNS-rebinding gap between ValidatePublicURL's check and the
// actual TCP connect. Literal-IP dials are re-checked and passed through.
// net/http performs the TLS handshake after this returns, so SNI/verification
// still use the original URL host.
func pinnedDialContext(d dialContext, lookup func(context.Context, string) ([]net.IP, error)) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			// net/http always passes host:port, but fall back to a host-only
			// dial so a custom caller cannot skip the literal-IP guard.
			host = addr
			if ip := net.ParseIP(host); ip != nil {
				if BlockedIP(ip) {
					return nil, fmt.Errorf("tools: %q blocked: %w", host, ErrPrivateAddress)
				}
				return d.DialContext(ctx, network, addr)
			}
			return nil, err
		}
		if ip := net.ParseIP(host); ip != nil {
			if BlockedIP(ip) {
				return nil, fmt.Errorf("tools: %q blocked: %w", host, ErrPrivateAddress)
			}
			return d.DialContext(ctx, network, addr)
		}
		ips, err := lookup(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("tools: %q: no addresses: %w", host, ErrPrivateAddress)
		}
		for _, ip := range ips {
			if BlockedIP(ip) {
				return nil, fmt.Errorf("tools: %q resolves to blocked address: %w", host, ErrPrivateAddress)
			}
		}
		var lastErr error
		for _, ip := range ips {
			conn, derr := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		return nil, lastErr
	}
}

// securedTransport returns the RoundTripper to use for an untrusted fetch:
// a clone of the caller's *http.Transport with the environment proxy disabled
// and DialContext pinned to validated public IPs. An injected non-*http.Transport
// (offline unit fake, integration stub) is returned untouched.
func securedTransport(client *http.Client, lookup LookupFunc) http.RoundTripper {
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	tr, ok := base.(*http.Transport)
	if !ok {
		// Trusted-injection seam: a custom RoundTripper bypasses the dial-time
		// IP pin (and TLS/SNI handling). Only pass transports that open no real
		// sockets, or that enforce the same public-IP policy themselves.
		return base
	}
	c := tr.Clone() // clone before wrapping: never mutate the shared client
	c.Proxy = nil   // an env proxy hop would bypass the IP pin on the final leg
	// A caller's custom TLS dial (DialTLS/DialTLSContext) would open the socket
	// itself and bypass the public-IP pin; net/http then falls back to
	// DialContext + its own TLS handshake, keeping TLSClientConfig and SNI.
	c.DialTLS = nil //nolint:staticcheck // SA1019: must clear the legacy field too; DialTLSContext alone is not enough when a caller sets only DialTLS
	c.DialTLSContext = nil
	d := &net.Dialer{Timeout: 30 * time.Second}
	c.DialContext = pinnedDialContext(d, resolveLookup(lookup))
	return c
}

// closeOwnedTransport closes the idle pool of a transport clone SafeFetch
// created for one call, so repeated fetches do not accumulate connections. A
// custom/shared RoundTripper is not owned and is left alone.
func closeOwnedTransport(rt http.RoundTripper) {
	if tr, ok := rt.(*http.Transport); ok {
		tr.CloseIdleConnections()
	}
}

// publicRedirectPolicyFor re-validates each redirect hop against the same
// public-IP guard as the initial URL and caps the chain, so a redirect to a
// private host is refused before the next request is issued. nil lookup keeps
// the system resolver.
func publicRedirectPolicyFor(lookup LookupFunc) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) > MaxRedirectHops {
			return fmt.Errorf("tools: redirect chain exceeded %d hops", MaxRedirectHops)
		}
		_, err := ValidatePublicURL(req.Context(), req.URL.String(), lookup)
		return err
	}
}

// NewPublicHTTPClient returns a copy of base (http.DefaultClient when nil)
// pinned for untrusted fetches: the transport resolves at dial time, refuses
// any non-public address, and dials the validated IP, and the redirect policy
// re-checks every hop. The caller's client is never mutated; TLS/SNI
// verification, root CAs, and other settings survive a transport clone with
// the environment proxy and any custom TLS dial removed. With no base
// transport the default transport is cloned and pinned, so arbitrary GET/POST
// URLs never fall back to an unpinned dial. The returned client owns the
// transport clone: reuse it, then call CloseIdleConnections. A base client
// carrying a non-*http.Transport (a trusted offline fake) shares that transport
// unchanged, and this package neither mutates nor closes it.
func NewPublicHTTPClient(base *http.Client) *http.Client {
	return NewPublicHTTPClientWithLookup(base, nil)
}

// NewPublicHTTPClientWithLookup is NewPublicHTTPClient with an injected
// resolver: the initial dial pin, the per-hop redirect guard and the block
// decision all use lookup, so a test can answer fixed provider hosts without a
// real DNS query. lookup == nil is exactly NewPublicHTTPClient. An injected
// lookup cannot weaken the guard — every address it returns is still checked by
// BlockedIP.
func NewPublicHTTPClientWithLookup(base *http.Client, lookup LookupFunc) *http.Client {
	if base == nil {
		base = http.DefaultClient
	}
	c := *base // copy: never mutate the shared client
	c.Transport = securedTransport(base, lookup)
	c.CheckRedirect = publicRedirectPolicyFor(lookup)
	return &c
}

// SafeFetch validates the URL (and every redirect hop) then performs a GET
// bounded to maxBytes. It pins the connection to the validated public IP, so
// a hostname cannot rebind to a LAN address between validation and connect.
// The returned string is the final (post-redirect) target; a trusted caller
// must not log it. On error it is empty. Non-2xx statuses are errors.
func SafeFetch(ctx context.Context, client *http.Client, rawURL string, maxBytes int) ([]byte, string, error) {
	return SafeFetchWithLookup(ctx, client, rawURL, maxBytes, nil)
}

// SafeFetchWithLookup is SafeFetch resolved with an injected lookup: the
// initial URL validation, the dial-time pin and every redirect hop use it.
// lookup == nil is exactly SafeFetch; the block decision is unchanged.
func SafeFetchWithLookup(ctx context.Context, client *http.Client, rawURL string, maxBytes int, lookup LookupFunc) ([]byte, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if maxBytes <= 0 {
		return nil, "", fmt.Errorf("tools: maxBytes must be positive, got %d", maxBytes)
	}
	if err := ctx.Err(); err != nil {
		return nil, "", fmt.Errorf("tools: %w", err) // no request after cancel
	}
	cleaned, err := ValidatePublicURL(ctx, rawURL, lookup)
	if err != nil {
		return nil, "", err
	}
	if client == nil {
		client = http.DefaultClient
	}
	// Reuse the shared factory so SafeFetch and NewPublicHTTPClient agree on
	// the dial-time IP pin and the per-hop redirect guard.
	c := NewPublicHTTPClientWithLookup(client, lookup)
	// Close only the cloned transport's idle pool, never the shared client's.
	defer closeOwnedTransport(c.Transport)

	// Reuse the cleaned URL (scheme-lowercased, validated) so an uppercase
	// scheme actually works rather than being re-parsed from rawURL.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cleaned.String(), nil)
	if err != nil {
		// NewRequest wraps parse failures in *url.Error, which can echo the
		// URL; keep this generic (no context error is possible here).
		return nil, "", errors.New("tools: invalid request URL")
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; rhinzero-go)")

	resp, err := c.Do(req)
	if err != nil {
		// *url.Error would echo the full URL (query/key); strip it but keep
		// the cause so errors.Is still matches ctx and ErrPrivateAddress.
		return nil, "", fmt.Errorf("tools: fetch: %w", SanitizeURLError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16)) //nolint:errcheck // drain for connection reuse
		return nil, "", fmt.Errorf("tools: HTTP %d", resp.StatusCode)
	}
	// A zero ContentLength from an in-memory fake (no Content-Length header) is
	// indistinguishable from an absent length, so treat it as unknown; only a
	// positive declared length is trusted for preallocation.
	contentLength := resp.ContentLength
	if contentLength <= 0 {
		contentLength = -1
	}
	body, err := media.ReadPayload(ctx, resp.Body, contentLength, int64(maxBytes))
	if err != nil {
		if errors.Is(err, media.ErrPayloadTooLarge) {
			return nil, "", fmt.Errorf("tools: response exceeded %d bytes: %w", maxBytes, err)
		}
		return nil, "", fmt.Errorf("tools: read: %w", err)
	}
	finalURL := cleaned.String()
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	return body, finalURL, nil
}
