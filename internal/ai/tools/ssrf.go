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
)

// ErrPrivateAddress is returned for URLs resolving to non-public addresses
// (loopback, RFC1918, CGNAT, link-local incl. the cloud metadata endpoint).
var ErrPrivateAddress = errors.New("tools: URL blocked (private/loopback/link-local address)")

// MaxRedirectHops bounds redirect following with re-validation per hop
// (v1 fetchSafety follows redirects too; 5 hops matches the task spec).
const MaxRedirectHops = 5

// BlockedIP reports whether ip is a non-public address the SSRF guard
// blocks: loopback, unspecified, RFC1918, CGNAT 100.64/10, link-local
// (169.254/16 — including the 169.254.169.254 cloud metadata endpoint),
// IPv6 loopback/unique-local/link-local, and IPv4-mapped IPv6 versions.
func BlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
			return true
		}
		// CGNAT 100.64.0.0/10.
		if cidrContains(v4, "100.64.0.0", 10) {
			return true
		}
		// Benchmark 198.18.0.0/15 (RFC 2544) — also non-routable public space.
		if cidrContains(v4, "198.18.0.0", 15) {
			return true
		}
		return false
	}
	// IPv6 (non-v4-mapped — To4 above already handled those).
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	// Unique-local fc00::/7.
	if len(ip) == 16 && ip[0]&0xFE == 0xFC {
		return true
	}
	return false
}

func cidrContains(ip net.IP, base string, bits int) bool {
	_, network, err := net.ParseCIDR(base + "/" + strconv.Itoa(bits))
	if err != nil {
		return false
	}
	return network.Contains(ip)
}

// defaultLookup resolves a hostname; the caller may inject a fake resolver
// in tests. It validates every returned address.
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

// ValidatePublicURL parses rawURL, enforces http/https, and resolves the
// host, blocking any private/loopback/link-local address (literal IPs are
// checked directly; hostnames are resolved through lookupIP — nil falls
// back to the system resolver). It returns the cleaned URL.
func ValidatePublicURL(ctx context.Context, rawURL string, lookupIP func(context.Context, string) ([]net.IP, error)) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("tools: invalid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("tools: scheme %q blocked (http/https only): %w", u.Scheme, ErrPrivateAddress)
	}
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("tools: URL %q has no host: %w", rawURL, ErrPrivateAddress)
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
			return nil, fmt.Errorf("tools: %q resolves to blocked address %q: %w", host, ip.String(), ErrPrivateAddress)
		}
	}
	return u, nil
}

// SafeFetch validates the URL (and every redirect hop) then performs a GET
// bounded to maxBytes. The returned URL is the final (post-redirect)
// target. Non-2xx statuses are errors.
func SafeFetch(ctx context.Context, client *http.Client, rawURL string, maxBytes int) ([]byte, string, error) {
	if _, err := ValidatePublicURL(ctx, rawURL, nil); err != nil {
		return nil, "", err
	}
	if client == nil {
		client = http.DefaultClient
	}
	redirectErr := func(r *http.Request, via []*http.Request) error {
		if len(via) > MaxRedirectHops {
			return fmt.Errorf("tools: redirect chain exceeded %d hops", MaxRedirectHops)
		}
		_, err := ValidatePublicURL(r.Context(), r.URL.String(), nil)
		return err
	}
	// Clone so the shared client never gets a caller's redirect policy.
	c := *client
	c.CheckRedirect = redirectErr

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("tools: request: %w", err)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; rhinzero-go)")

	resp, err := c.Do(req)
	if err != nil {
		if _, perr := ValidatePublicURL(ctx, rawURL, nil); perr != nil {
			return nil, "", perr // redirect target was blocked
		}
		return nil, "", fmt.Errorf("tools: fetch: %w", err)
	}
	defer resp.Body.Close()

	finalURL := rawURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16)) //nolint:errcheck // drain for connection reuse
		return nil, finalURL, fmt.Errorf("tools: HTTP %d from %s", resp.StatusCode, finalURL)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if err != nil {
		return nil, finalURL, fmt.Errorf("tools: read: %w", err)
	}
	if len(body) > maxBytes {
		return nil, finalURL, fmt.Errorf("tools: response exceeded %d bytes", maxBytes)
	}
	return body, finalURL, nil
}
