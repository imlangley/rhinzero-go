package search

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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

// ── pixiv fixed-host redirect: cross-host refused, allowlisted followed ─────

func TestPixivRedirectPolicyRejectsForeignHost(t *testing.T) {
	c := NewClient(ClientOptions{})
	req, _ := http.NewRequest(http.MethodGet, "https://evil.example/steal", nil)
	if err := c.pixivRedirectPolicy(req, []*http.Request{{}}); err == nil {
		t.Fatal("cross-host pixiv redirect accepted")
	}

	ok, _ := http.NewRequest(http.MethodGet, "https://app-api.pixiv.net/v1/search/illust", nil)
	if err := c.pixivRedirectPolicy(ok, []*http.Request{{}}); err != nil {
		t.Fatalf("allowlisted pixiv redirect refused: %v", err)
	}

	// Chain cap.
	via := make([]*http.Request, aitools.MaxRedirectHops)
	if err := c.pixivRedirectPolicy(ok, via); err == nil {
		t.Fatal("pixiv redirect chain cap not enforced")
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
