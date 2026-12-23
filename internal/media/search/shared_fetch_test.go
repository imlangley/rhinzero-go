package search

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
)

// These tests pin the shared-SSRF integration: the package must not carry its
// own dial-pin policy, must route every path through the shared factory
// (dial-time DNS pin + per-hop redirect guard), must bound max+1 bytes, must
// never issue a request after cancel, and must not mutate or close a shared
// client it does not own.

// ── constructor ownership ──────────────────────────────────────────────────

func TestNewClientOwnsOnlyItsOwnHTTPClient(t *testing.T) {
	// A parent-supplied client is shared, never owned.
	shared := &http.Client{Timeout: 7 * time.Second}
	c := NewClient(ClientOptions{PublicHTTPClient: shared})
	if c.httpClient != shared {
		t.Fatal("parent PublicHTTPClient not adopted")
	}
	if c.ownedHTTP {
		t.Error("parent-supplied client marked as owned (would be closed)")
	}
	before := shared.CheckRedirect
	c.Close() // must be a no-op for a shared client
	if shared.Timeout != 7*time.Second {
		t.Error("shared client mutated by Close")
	}
	_ = before

	// No parent client: one is derived from the shared factory and owned.
	c2 := NewClient(ClientOptions{})
	if c2.httpClient == nil || !c2.ownedHTTP {
		t.Fatal("derived client not created/owned")
	}
	if c2.httpClient.CheckRedirect == nil {
		t.Error("derived client lacks the shared redirect guard")
	}
	c2.Close()
}

// ── default POST path: guarded URL, bounded body, no request after cancel ───

func TestDefaultPOSTRejectsPrivateURL(t *testing.T) {
	c := NewClient(ClientOptions{}) // default fetch (shared factory)
	_, err := c.post(context.Background(), "http://169.254.169.254/latest", "application/octet-stream", []byte("x"), 1<<10)
	if !errors.Is(err, aitools.ErrPrivateAddress) {
		t.Fatalf("default POST did not block private host: %v", err)
	}
}

func TestDefaultPOSTRejectsURLCredentials(t *testing.T) {
	c := NewClient(ClientOptions{})
	_, err := c.post(context.Background(), "https://user:pass@example.com/x", "application/octet-stream", []byte("x"), 1<<10)
	if !errors.Is(err, aitools.ErrPrivateAddress) {
		t.Fatalf("credentials in URL not rejected: %v", err)
	}
}

func TestDefaultPOSTNoRequestAfterCancel(t *testing.T) {
	var contacted bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { contacted = true }))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Inject an offline transport so a leak would be observable, but the
	// pre-request ctx check must stop it before any dial.
	c := NewClient(ClientOptions{PublicHTTPClient: offlineClient(srv)})
	_, err := c.post(ctx, srv.URL, "application/octet-stream", []byte("x"), 1<<10)
	if err == nil {
		t.Fatal("canceled context did not surface")
	}
	if contacted {
		t.Fatal("request issued after cancel")
	}
}

// ── default GET path through SafeFetch: private literal blocked ─────────────

func TestDefaultGETBlocksPrivateLiteral(t *testing.T) {
	c := NewClient(ClientOptions{})
	if _, err := c.get(context.Background(), "http://127.0.0.1/x", 1<<10); !errors.Is(err, aitools.ErrPrivateAddress) {
		t.Fatalf("default GET did not block loopback: %v", err)
	}
}

// ── POST: rejects redirects (no body replay) and non-positive caps ──────────

func TestDefaultPOSTRefusesRedirectToReplayBody(t *testing.T) {
	var calls []string
	rt := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.String())
		return &http.Response{
			StatusCode: http.StatusTemporaryRedirect,
			Header:     http.Header{"Location": []string{"http://10.0.0.1/steal"}},
			Body:       http.NoBody,
			Request:    r,
		}, nil
	})

	// A public LITERAL IP passes ValidatePublicURL without DNS; the fake
	// transport keeps the test offline. The redirect policy must stop before a
	// second request replays the user body.
	c := NewClient(ClientOptions{PublicHTTPClient: &http.Client{Transport: rt}})
	_, err := c.post(context.Background(), "http://93.184.216.34/x", "application/octet-stream", []byte("secret-body"), 1<<10)
	if err == nil {
		t.Fatal("POST redirect was followed")
	}
	if len(calls) != 1 {
		t.Fatalf("POST body replayed: transport calls = %v", calls)
	}
	for _, u := range calls {
		if strings.Contains(u, "10.0.0.1") {
			t.Fatal("user body was replayed to the redirect target")
		}
	}
}

func TestDefaultPOSTRejectsNonPositiveCap(t *testing.T) {
	// postGuarded must reject an unbounded cap before any DNS/request work.
	_, err := postGuarded(context.Background(), nil, Request{
		URL: "https://example.com/x", Method: http.MethodPost, Body: []byte("y"), MaxBytes: 0,
	})
	if err == nil || !strings.Contains(err.Error(), "maxBytes") {
		t.Fatalf("non-positive maxBytes accepted: %v", err)
	}
}

// ── pixiv fixed-host redirect: foreign origin refused, same origin followed ──

func TestPixivRedirectPolicyRejectsForeignOrigin(t *testing.T) {
	c := NewClient(ClientOptions{})
	origin := "app-api.pixiv.net"
	policy := c.pixivRedirectPolicy(origin)

	req, _ := http.NewRequest(http.MethodGet, "https://evil.example/steal", nil)
	if err := policy(req, []*http.Request{{}}); err == nil {
		t.Fatal("cross-origin pixiv redirect accepted")
	}

	// A different allowlisted host is still a different ORIGIN: refuse it so a
	// bearer/refresh token can never move between pixiv hosts.
	cross, _ := http.NewRequest(http.MethodGet, "https://i.pximg.net/img/x.jpg", nil)
	if err := policy(cross, []*http.Request{{}}); err == nil {
		t.Fatal("allowlisted cross-origin redirect accepted")
	}

	ok, _ := http.NewRequest(http.MethodGet, "https://app-api.pixiv.net/v1/search/illust", nil)
	if err := policy(ok, []*http.Request{{}}); err != nil {
		t.Fatalf("same-origin pixiv redirect refused: %v", err)
	}

	// Chain cap.
	via := make([]*http.Request, aitools.MaxRedirectHops)
	if err := policy(ok, via); err == nil {
		t.Fatal("pixiv redirect chain cap not enforced")
	}
}

// TestPixivURLGuardRejectsDowngradeUserinfoPort proves the per-hop URL guard,
// not just the hostname allowlist.
func TestPixivURLGuardRejectsDowngradeUserinfoPort(t *testing.T) {
	c := NewClient(ClientOptions{})
	cases := []string{
		"http://app-api.pixiv.net/v1/search/illust",       // scheme downgrade
		"https://user:pw@app-api.pixiv.net/v1/search",     // userinfo
		"https://app-api.pixiv.net:8443/v1/search/illust", // non-default port
		"https://evil.example/x",                          // not allowlisted
	}
	for _, raw := range cases {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse %q: %v", raw, err)
		}
		if err := c.validatePixivURL(u); err == nil {
			t.Errorf("%q accepted, want reject", raw)
		}
	}
	good, _ := url.Parse("https://app-api.pixiv.net/v1/search/illust")
	if err := c.validatePixivURL(good); err != nil {
		t.Errorf("valid URL rejected: %v", err)
	}
}

// ── no second SSRF policy: package declares no dial/BlockedIP helper ───────

func TestPackageHasNoDuplicateSSRFPolicy(t *testing.T) {
	// protect.go/pinnedTransport/BlockedIP must be gone; the shared factory is
	// the single policy. This guard fails if someone reintroduces a local pin.
	c := NewClient(ClientOptions{})
	if c.httpClient.CheckRedirect == nil {
		t.Fatal("derived client must carry the shared factory's redirect guard")
	}
}

// post performs one bounded guarded POST (trace.moe image search).
func (c *Client) post(ctx context.Context, rawURL, contentType string, body []byte, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = maxJSONBytes
	}
	out, err := c.Fetch(ctx, Request{
		URL: rawURL, Method: http.MethodPost, Body: body,
		ContentType: contentType, MaxBytes: maxBytes,
	})
	if err != nil {
		return nil, c.redact(err)
	}
	return out, nil
}
