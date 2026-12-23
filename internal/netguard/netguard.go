// Package netguard is the one rule for which addresses the bot may reach on
// behalf of a user; the AI fetcher and the downloaders share it.
package netguard

import (
	"net"
	"strings"
)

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

// PrivateHost reports whether a URL host names this machine or a private
// network. Only literal IPs and local names are judged; the dialer checks what a
// hostname resolves to.
func PrivateHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if ip := net.ParseIP(host); ip != nil {
		return BlockedIP(ip)
	}
	return host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal")
}
