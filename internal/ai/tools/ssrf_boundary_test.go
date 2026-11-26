package tools

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// ── deterministic DNS + dial seams (no real sockets / resolver) ────────────

func fixedLookup(ips ...string) func(context.Context, string) ([]net.IP, error) {
	out := make([]net.IP, 0, len(ips))
	for _, s := range ips {
		out = append(out, net.ParseIP(s))
	}
	return func(context.Context, string) ([]net.IP, error) { return out, nil }
}

type fakeDialer struct {
	calls []string
	conn  net.Conn
	err   error
}

func (f *fakeDialer) DialContext(_ context.Context, _, addr string) (net.Conn, error) {
	f.calls = append(f.calls, addr)
	return f.conn, f.err
}

func mustPipe(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	return a, b
}

// A hostname that validated to a public IP must not connect to a different
// (private) IP if DNS rebinds between ValidatePublicURL and the TCP dial.
func TestPinnedDialBlocksRebindAndDialsIP(t *testing.T) {
	const name = "evil.example.com"
	if _, err := ValidatePublicURL(context.Background(), "http://"+name+"/", fixedLookup("93.184.216.34")); err != nil {
		t.Fatalf("public resolution rejected: %v", err)
	}

	// Same name, second resolution now private: the dial must be refused
	// without ever opening a connection.
	d := &fakeDialer{}
	_, err := pinnedDialContext(d, fixedLookup("192.168.1.10"))(context.Background(), "tcp", name+":80")
	if !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("rebound dial err = %v, want ErrPrivateAddress", err)
	}
	if len(d.calls) != 0 {
		t.Fatalf("dialed after private rebind: %v", d.calls)
	}

	// Public name: connect to the validated IP, not the hostname (TLS SNI
	// still uses the original host because net/http dials by URL host).
	conn, peer := mustPipe(t)
	d2 := &fakeDialer{conn: conn}
	got, err := pinnedDialContext(d2, fixedLookup("93.184.216.34"))(context.Background(), "tcp", name+":443")
	if err != nil || got == nil {
		t.Fatalf("public dial: %v", err)
	}
	if len(d2.calls) != 1 || d2.calls[0] != "93.184.216.34:443" {
		t.Fatalf("dial target = %v, want [93.184.216.34:443]", d2.calls)
	}
	peer.Close()

	// Literal private IP is refused at the dial boundary too.
	d3 := &fakeDialer{}
	if _, err := pinnedDialContext(d3, fixedLookup())(context.Background(), "tcp", "10.0.0.5:80"); !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("literal LAN dial err = %v", err)
	}
	if len(d3.calls) != 0 {
		t.Fatalf("dialed literal LAN: %v", d3.calls)
	}
}

func TestSecuredTransportClonesPinsAndPreserves(t *testing.T) {
	base := &http.Transport{
		Proxy:              http.ProxyFromEnvironment,
		MaxIdleConns:       7,
		TLSClientConfig:    &tls.Config{MinVersion: tls.VersionTLS12},
		DisableCompression: true,
		DialTLSContext:     func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("custom") },
		DialTLS:            func(string, string) (net.Conn, error) { return nil, errors.New("custom") }, //nolint:staticcheck // SA1019: boundary test sets the legacy field to prove the transport clears both
	}
	client := &http.Client{Transport: base, Timeout: 5 * time.Second}

	rt := securedTransport(client, fixedLookup("93.184.216.34"))
	tr, ok := rt.(*http.Transport)
	if !ok {
		t.Fatalf("secured transport type = %T, want *http.Transport", rt)
	}
	if tr == base {
		t.Fatal("shared *http.Transport was returned un-cloned")
	}
	if tr.Proxy != nil {
		t.Fatal("proxy not disabled on secured transport (env proxy fallback)")
	}
	if tr.DialContext == nil {
		t.Fatal("DialContext not pinned on secured transport")
	}
	// A custom TLS dial would open the socket itself and bypass the IP pin; the
	// clone must clear it and keep the TLS config/SNI verification instead.
	if tr.DialTLS != nil || tr.DialTLSContext != nil { //nolint:staticcheck // SA1019: asserts the legacy DialTLS is cleared, not just DialTLSContext
		t.Fatalf("custom TLS dial not cleared: DialTLS=%v DialTLSContext=%v", tr.DialTLS != nil, tr.DialTLSContext != nil) //nolint:staticcheck // SA1019: reads the legacy field as part of the cleared-fields contract
	}
	// User transport settings survive the clone (Clone deep-copies the TLS
	// config, so compare the value, not the pointer).
	if tr.MaxIdleConns != 7 || !tr.DisableCompression || tr.TLSClientConfig == nil || tr.TLSClientConfig.MinVersion != tls.VersionTLS12 {
		t.Fatalf("clone dropped user settings")
	}
	// The caller's transport is never mutated.
	if base.Proxy == nil || base.DialContext != nil || base.DialTLS == nil || base.DialTLSContext == nil { //nolint:staticcheck // SA1019: proves the caller's legacy DialTLS is left intact
		t.Fatalf("caller transport mutated: proxy-nil=%v dialctx-set=%v dialtls-nil=%v dialtlsctx-nil=%v",
			base.Proxy == nil, base.DialContext != nil, base.DialTLS == nil, base.DialTLSContext == nil) //nolint:staticcheck // SA1019: reads the legacy field as part of the no-mutation contract
	}
	// Client timeouts are untouched.
	if client.Timeout != 5*time.Second {
		t.Fatalf("client timeout changed to %v", client.Timeout)
	}
	// Closing the owned clone must not touch the shared transport, and a custom
	// RoundTripper is not owned, so cleanup is a no-op for it.
	closeOwnedTransport(tr)
	closeOwnedTransport(http.DefaultTransport)
	closeOwnedTransport(roundTripperFunc(func(*http.Request) (*http.Response, error) { return nil, nil }))

	// Injected non-*http.Transport (offline fake) passes through untouched.
	fake := roundTripperFunc(func(*http.Request) (*http.Response, error) { return nil, nil })
	got := securedTransport(&http.Client{Transport: fake}, fixedLookup())
	if _, ok := got.(roundTripperFunc); !ok {
		t.Fatalf("custom RoundTripper not preserved: %T", got)
	}
}

func TestBlockedIPReservedAndMapped(t *testing.T) {
	blocked := []string{
		"0.0.0.0", "0.1.2.3", // this-network
		"127.0.0.1", "169.254.169.254", "10.0.0.1", "172.16.0.1", "192.168.0.1",
		"100.64.0.1", "198.18.0.1", "240.0.0.1", "255.255.255.255",
		"192.0.0.1", "192.0.2.1", "198.51.100.1", "203.0.113.1",
		"::1", "fe80::1", "fc00::1", "2001:db8::1",
		"::ffff:10.0.0.1", "::ffff:127.0.0.1", // IPv4-mapped
	}
	for _, s := range blocked {
		if !BlockedIP(net.ParseIP(s)) {
			t.Errorf("BlockedIP(%s) = false, want true", s)
		}
	}
	for _, s := range []string{"93.184.216.34", "8.8.8.8", "2606:4700:4700::1111"} {
		if BlockedIP(net.ParseIP(s)) {
			t.Errorf("BlockedIP(%s) = true, want false", s)
		}
	}
	if !BlockedIP(nil) {
		t.Error("BlockedIP(nil) = false, want true")
	}
}

func TestValidatePublicURLCredentialsPortAndScheme(t *testing.T) {
	ctx := context.Background()
	pub := fixedLookup("93.184.216.34")

	// Userinfo (credentials) is refused, even for a public host.
	if _, err := ValidatePublicURL(ctx, "http://user:pass@93.184.216.34/x", pub); !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("userinfo not rejected: %v", err)
	}
	// Out-of-range port.
	if _, err := ValidatePublicURL(ctx, "http://93.184.216.34:99999/x", pub); !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("bad port not rejected: %v", err)
	}
	// Scheme is case-insensitive and normalized to lowercase.
	u, err := ValidatePublicURL(ctx, "HTTP://93.184.216.34/x", pub)
	if err != nil {
		t.Fatalf("uppercase scheme rejected: %v", err)
	}
	if u.Scheme != "http" {
		t.Fatalf("scheme = %q, want normalized http", u.Scheme)
	}
	// Any private address in a multi-answer resolution blocks the whole host.
	if _, err := ValidatePublicURL(ctx, "http://mixed.example.com/", func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("93.184.216.34"), net.ParseIP("10.0.0.1")}, nil
	}); !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("mixed public/private resolution not blocked: %v", err)
	}
}

func TestSafeFetchRejectsBeforeFetch(t *testing.T) {
	// maxBytes must be positive, checked before any transport use.
	fake := roundTripperFunc(func(*http.Request) (*http.Response, error) {
		t.Error("transport used despite invalid maxBytes")
		return nil, errors.New("unreachable")
	})
	client := &http.Client{Transport: fake}
	if _, _, err := SafeFetch(context.Background(), client, "https://93.184.216.34/", 0); err == nil {
		t.Fatal("maxBytes=0 not rejected")
	}
	if _, _, err := SafeFetch(context.Background(), client, "https://93.184.216.34/", -1); err == nil {
		t.Fatal("negative maxBytes not rejected")
	}

	// A canceled context is honored and preserved for errors.Is.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := SafeFetch(ctx, client, "https://93.184.216.34/", 1024)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx err = %v, want context.Canceled", err)
	}

	// nil ctx is tolerated (no request is made for a blocked URL).
	if _, _, err := SafeFetch(nil, client, "http://127.0.0.1/", 1024); !errors.Is(err, ErrPrivateAddress) { //nolint:staticcheck // SA1012: deliberate contract test that a nil ctx is tolerated on the blocked-URL path
		t.Fatalf("nil ctx + LAN err = %v", err)
	}
}

func TestSafeFetchNeverLeaksURLQueryOrBody(t *testing.T) {
	const secret = "SECRET-KEY-123"
	raw := "https://93.184.216.34/hook?token=" + secret + "&q=private"
	// Transport failure: net/http wraps it in *url.Error carrying the full URL.
	client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	})}
	_, _, err := SafeFetch(context.Background(), client, raw, 1024)
	if err == nil {
		t.Fatal("expected transport failure")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "token") || strings.Contains(err.Error(), "93.184.216.34") {
		t.Fatalf("error leaked URL/query: %q", err.Error())
	}
	if _, fu, _ := SafeFetch(context.Background(), client, raw, 1024); fu != "" {
		t.Fatalf("finalURL not empty on error: %q", fu)
	}

	// HTTP error status: message carries only the code, never the body.
	bodyClient := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 500, Header: make(http.Header), Body: respBody(secret)}, nil
	})}
	_, _, err = SafeFetch(context.Background(), bodyClient, raw, 1024)
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("HTTP error leaked body: %v", err)
	}
}

func TestSafeFetchMaxBytesOverflow(t *testing.T) {
	client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: respBody(strings.Repeat("a", 11))}, nil
	})}
	// Exactly the cap is accepted.
	if b, _, err := SafeFetch(context.Background(), client, "https://93.184.216.34/", 11); err != nil || len(b) != 11 {
		t.Fatalf("cap-exact fetch: len=%d err=%v", len(b), err)
	}
	// Cap+1 is refused.
	if _, _, err := SafeFetch(context.Background(), client, "https://93.184.216.34/", 10); err == nil {
		t.Fatal("over-cap response accepted")
	}
}

func TestSafeFetchRedirectToLANBlockedWithoutFollow(t *testing.T) {
	var hits int
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		hits++
		return &http.Response{
			StatusCode: 302,
			Header:     http.Header{"Location": []string{"http://192.168.1.50/steal"}},
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    r,
		}, nil
	})}
	_, _, err := SafeFetch(context.Background(), client, "https://93.184.216.34/start", 1024)
	if !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("redirect to LAN err = %v, want ErrPrivateAddress", err)
	}
	if hits != 1 {
		t.Fatalf("redirect target fetched: transport hits = %d, want 1", hits)
	}
}

// The secured transport's dial hook is wired through net/http and decides on
// the connect itself (here refusing a private target) rather than the caller.
func TestSecuredTransportDialsThroughGuard(t *testing.T) {
	validated := func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("192.168.9.9")}, nil
	}
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment}
	secured, ok := securedTransport(&http.Client{Transport: tr}, validated).(*http.Transport)
	if !ok {
		t.Fatal("not a *http.Transport")
	}
	if _, err := secured.DialContext(context.Background(), "tcp", "rebind.example.com:80"); !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("secured dial err = %v, want ErrPrivateAddress", err)
	}
	if tr.Proxy == nil {
		t.Fatal("base proxy mutated")
	}
}

// ── NewPublicHTTPClient ────────────────────────────────────────────────────

func TestNewPublicHTTPClientCopiesAndPins(t *testing.T) {
	base := &http.Client{
		Timeout:       5 * time.Second,
		Transport:     &http.Transport{Proxy: http.ProxyFromEnvironment, MaxIdleConns: 9},
		CheckRedirect: func(*http.Request, []*http.Request) error { return nil },
	}
	got := NewPublicHTTPClient(base)
	if got == base {
		t.Fatal("returned the caller's client, not a copy")
	}
	if got.Timeout != 5*time.Second {
		t.Fatalf("client settings lost: timeout=%v", got.Timeout)
	}
	if got.CheckRedirect == nil {
		t.Fatal("redirect policy not installed")
	}
	tr, ok := got.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T, want pinned *http.Transport", got.Transport)
	}
	if tr.Proxy != nil || tr.DialContext == nil || tr.MaxIdleConns != 9 {
		t.Fatalf("clone not pinned/preserved: proxy-nil=%v dial=%v idle=%d", tr.Proxy == nil, tr.DialContext != nil, tr.MaxIdleConns)
	}
	// Caller's client and transport are untouched.
	if base.Transport == got.Transport || base.CheckRedirect == nil {
		t.Fatal("caller client mutated")
	}
	if bt, _ := base.Transport.(*http.Transport); bt != nil && (bt.Proxy == nil || bt.DialContext != nil) {
		t.Fatal("caller transport mutated")
	}

	// nil base must still pin a real transport, never fall back to a bare dial.
	def := NewPublicHTTPClient(nil)
	dtr, ok := def.Transport.(*http.Transport)
	if !ok || dtr.DialContext == nil || dtr.Proxy != nil {
		t.Fatalf("nil base not pinned: %T", def.Transport)
	}
	if def == http.DefaultClient {
		t.Fatal("nil base returned the shared DefaultClient")
	}

	// The dial guard refuses a blocked literal without opening a socket.
	if _, err := tr.DialContext(context.Background(), "tcp", "10.0.0.5:80"); !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("pinned dial of LAN literal err = %v, want ErrPrivateAddress", err)
	}
}

func TestNewPublicHTTPClientRedirectGuard(t *testing.T) {
	c := NewPublicHTTPClient(nil)
	// A private redirect target is refused before the next request.
	req, _ := http.NewRequest(http.MethodGet, "http://192.168.1.50/steal", nil)
	if err := c.CheckRedirect(req, []*http.Request{{}}); !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("private redirect err = %v, want ErrPrivateAddress", err)
	}
	// A chain beyond the hop cap is refused.
	reqOK, _ := http.NewRequest(http.MethodGet, "https://93.184.216.34/next", nil)
	via := make([]*http.Request, MaxRedirectHops+1)
	if err := c.CheckRedirect(reqOK, via); err == nil {
		t.Fatal("hop cap not enforced")
	}
}

// A trusted offline fake (non-*http.Transport) is shared via the copy, not
// mutated or closed by the package.
func TestNewPublicHTTPClientKeepsTrustedFake(t *testing.T) {
	fake := roundTripperFunc(func(*http.Request) (*http.Response, error) { return nil, nil })
	got := NewPublicHTTPClient(&http.Client{Transport: fake})
	if _, ok := got.Transport.(roundTripperFunc); !ok {
		t.Fatalf("trusted fake replaced: %T", got.Transport)
	}
	// The shared helper SafeFetch uses to release an owned pool is a no-op for
	// a non-transport, so the trusted fake is never closed.
	closeOwnedTransport(got.Transport)
}

// DNS rebinding and mixed resolutions are refused through the SAME seam the
// factory builds with: no address is ever dialed when any is non-public.
func TestPublicTransportSeamBlocksMixedAndRebound(t *testing.T) {
	d := &fakeDialer{conn: nil, err: errors.New("must not dial")}
	// Mixed public+private resolution: refuse, never connect.
	_, err := pinnedDialContext(d, fixedLookup("93.184.216.34", "10.0.0.1"))(context.Background(), "tcp", "mixed.example.com:80")
	if !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("mixed resolution err = %v, want ErrPrivateAddress", err)
	}
	if len(d.calls) != 0 {
		t.Fatalf("dialed despite mixed resolution: %v", d.calls)
	}
	// Rebound to a private address only: same refusal, no connect.
	_, err = pinnedDialContext(d, fixedLookup("192.168.1.10"))(context.Background(), "tcp", "rebind.example.com:443")
	if !errors.Is(err, ErrPrivateAddress) || len(d.calls) != 0 {
		t.Fatalf("rebound err=%v calls=%v", err, d.calls)
	}
}

// ValidatePublicURL lowercases the scheme, so SafeFetch must use the cleaned
// URL for the actual request or an uppercase scheme fails as "unsupported".
func TestSafeFetchUppercaseSchemeSucceeds(t *testing.T) {
	var seen *http.Request
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		seen = r
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: respBody("ok"), Request: r}, nil
	})}
	body, finalURL, err := SafeFetch(context.Background(), client, "HTTPS://93.184.216.34/Path?q=1", 1024)
	if err != nil {
		t.Fatalf("uppercase scheme fetch failed: %v", err)
	}
	if string(body) != "ok" {
		t.Fatalf("body = %q", body)
	}
	if seen == nil || seen.URL.Scheme != "https" || seen.URL.Host != "93.184.216.34" {
		t.Fatalf("request URL = %v, want https://93.184.216.34", seen)
	}
	if !strings.HasPrefix(finalURL, "https://93.184.216.34/Path") {
		t.Fatalf("finalURL = %q", finalURL)
	}
}

// A malformed URL parse error can embed the raw query/secret in its message
// (and in any wrapped *url.Error.Err); SafeFetch must report generically.
func TestSafeFetchParseErrorNotLeaked(t *testing.T) {
	const secret = "SECRET-KEY-123"
	ctx := context.Background()
	// Invalid host bracket: url.Parse wraps the full raw string (secret
	// included) in *url.Error, which echoes it via Error().
	raw := "https://[bad-host?token=" + secret
	_, _, err := SafeFetch(ctx, nil, raw, 1024)
	if err == nil {
		t.Fatal("malformed URL accepted")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "token") {
		t.Fatalf("parse error leaked URL: %q", err.Error())
	}
	_, verr := ValidatePublicURL(ctx, raw, nil)
	if verr == nil || strings.Contains(verr.Error(), secret) {
		t.Fatalf("ValidatePublicURL leaked: %v", verr)
	}
}
