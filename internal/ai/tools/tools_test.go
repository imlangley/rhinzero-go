package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// ── SSRF tests ─────────────────────────────────────────────────────────────

func TestValidatePublicURLBlocksPrivate(t *testing.T) {
	ctx := context.Background()
	for _, raw := range []string{
		"http://127.0.0.1/x",
		"http://127.3.4.5/x",
		"http://10.0.0.1/x",
		"http://172.16.5.4/x",
		"http://192.168.1.1/x",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.64.0.1/x", // CGNAT
		"http://[::1]/x",      // IPv6 loopback
		"http://[fe80::1]/x",  // IPv6 link-local
		"http://localhost/x",
		"file:///etc/passwd",
		"ftp://example.com/x",
	} {
		if _, err := ValidatePublicURL(ctx, raw, nil); !errors.Is(err, ErrPrivateAddress) {
			t.Errorf("ValidatePublicURL(%q) err=%v, want ErrPrivateAddress", raw, err)
		}
	}
	// Public literal + resolvable public host pass.
	if _, err := ValidatePublicURL(ctx, "https://example.com/page", func(ctx context.Context, _ string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}); err != nil {
		t.Fatalf("public URL rejected: %v", err)
	}
	// DNS resolving into a private range must be blocked.
	if _, err := ValidatePublicURL(ctx, "http://evil.example.com/x", func(ctx context.Context, _ string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("192.168.0.9")}, nil
	}); !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("DNS to private IP not blocked: %v", err)
	}
}

func TestSafeFetchRedirectToLoopbackBlocked(t *testing.T) {
	// hop2 is loopback: the redirect must be re-validated and blocked.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1/steal", http.StatusFound)
	}))
	defer srv.Close()

	_, _, err := SafeFetch(context.Background(), srv.Client(), srv.URL, 4096)
	if !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("redirect to loopback not blocked: %v", err)
	}
}

func TestSafeFetchHappyPath(t *testing.T) {
	// Injected transport: no network. SafeFetch gets a valid public URL and
	// returns stripped HTML.
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 200, Header: make(http.Header),
			Body: respBody("<html><body><h1>halo</h1><script>alert(1)</script></body></html>"),
		}, nil
	})}
	body, _, err := SafeFetch(context.Background(), client, "https://example.com/page", 4096)
	if err != nil {
		t.Fatalf("safe fetch: %v", err)
	}
	got := extractHTMLText(string(body))
	if !strings.Contains(got, "halo") || strings.Contains(got, "alert") {
		t.Fatalf("extract = %q", got)
	}
}

// ── fake tools for registry tests ──────────────────────────────────────────

type fakeTool struct {
	spec ai.ToolSpec
	exec func(ctx context.Context, tc ai.ToolContext, rawArgs json.RawMessage) (ai.ToolResult, error)
}

func (f fakeTool) Spec() ai.ToolSpec { return f.spec }
func (f fakeTool) Execute(ctx context.Context, tc ai.ToolContext, rawArgs json.RawMessage) (ai.ToolResult, error) {
	return f.exec(ctx, tc, rawArgs)
}

func newTestCatalog(t *testing.T, extra []ai.Tool, opts CatalogOptions) *Catalog {
	t.Helper()
	return NewCatalog(extra, opts)
}

func TestPermissionFilteringAndRuntimeRejection(t *testing.T) {
	ownerTool := fakeTool{spec: ai.ToolSpec{Name: "owner_tool", OwnerOnly: true}, exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
		return ai.ToolResult{Content: "owner data"}, nil
	}}
	mediaTool := fakeTool{spec: ai.ToolSpec{Name: "media_tool", RequiresMedia: true}, exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
		return ai.ToolResult{Content: "media done"}, nil
	}}
	c := newTestCatalog(t, []ai.Tool{ownerTool, mediaTool}, CatalogOptions{})

	user := ai.ToolContext{ChatJID: "chat", SenderJID: "u"}
	got := c.AvailableTools(user)
	for _, s := range got {
		if s.Name == "owner_tool" {
			t.Fatal("owner tool leaked to non-owner")
		}
		if s.Name == "media_tool" {
			t.Fatal("media tool leaked without media")
		}
	}
	ownerMedia := ai.ToolContext{IsOwner: true, HasMedia: true}
	byName := map[string]bool{}
	for _, s := range c.AvailableTools(ownerMedia) {
		byName[s.Name] = true
	}
	if !byName["owner_tool"] || !byName["media_tool"] {
		t.Fatalf("owner+media filter missing tools: %v", byName)
	}

	// Runtime rejection: LLM hallucinates a call to a filtered tool.
	state := NewTurnState()
	if _, err := c.ExecuteCall(context.Background(), user, state, ai.ToolCall{Name: "owner_tool"}); !errors.Is(err, ErrToolNotAllowed) {
		t.Fatalf("runtime permission not enforced: %v", err)
	}
	if _, err := c.ExecuteCall(context.Background(), user, state, ai.ToolCall{Name: "media_tool"}); !errors.Is(err, ErrToolNotAllowed) {
		t.Fatalf("runtime media gate not enforced: %v", err)
	}
	// Unknown tool.
	if _, err := c.ExecuteCall(context.Background(), user, state, ai.ToolCall{Name: "nope"}); !errors.Is(err, ErrUnknownTool) {
		t.Fatalf("unknown tool not flagged: %v", err)
	}
}

func TestDuplicateToolCallBlocked(t *testing.T) {
	calls := 0
	c := newTestCatalog(t, []ai.Tool{fakeTool{
		spec: ai.ToolSpec{Name: "search_thing"},
		exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
			calls++
			return ai.ToolResult{Content: "results"}, nil
		},
	}}, CatalogOptions{})

	state := NewTurnState()
	ctx := context.Background()
	call := ai.ToolCall{Name: "search_thing", Arguments: json.RawMessage(`{"query":"go vs rust"}`)}
	if _, err := c.ExecuteCall(ctx, ai.ToolContext{}, state, call); err != nil {
		t.Fatalf("first call: %v", err)
	}
	// Same args, different whitespace/key order → still a duplicate.
	dup := ai.ToolCall{Name: "search_thing", Arguments: json.RawMessage(`{"query":"  go   vs rust "}`)}
	if _, err := c.ExecuteCall(ctx, ai.ToolContext{}, state, dup); !errors.Is(err, ErrDuplicateToolCall) {
		t.Fatalf("duplicate not blocked: %v", err)
	}
	if calls != 1 {
		t.Fatalf("executions = %d, want 1", calls)
	}
	// Different args pass.
	fresh := ai.ToolCall{Name: "search_thing", Arguments: json.RawMessage(`{"query":"other topic"}`)}
	if _, err := c.ExecuteCall(ctx, ai.ToolContext{}, state, fresh); err != nil {
		t.Fatalf("distinct args blocked: %v", err)
	}
	if calls != 2 {
		t.Fatalf("executions = %d, want 2", calls)
	}
	// Failed call must NOT lock dedupe (retry same args allowed).
	failTool := fakeTool{spec: ai.ToolSpec{Name: "flaky"}, exec: func(_ context.Context, _ ai.ToolContext, raw json.RawMessage) (ai.ToolResult, error) {
		if calls < 4 {
			calls++
			return ai.ToolResult{Content: "boom", IsError: true}, nil
		}
		calls++
		return ai.ToolResult{Content: "ok"}, nil
	}}
	c2 := newTestCatalog(t, []ai.Tool{failTool}, CatalogOptions{})
	state2 := NewTurnState()
	flaky := ai.ToolCall{Name: "flaky", Arguments: json.RawMessage(`{"q":"1"}`)}
	if _, err := c2.ExecuteCall(ctx, ai.ToolContext{}, state2, flaky); err != nil {
		t.Fatalf("failed call should not error out: %v", err)
	}
	if _, err := c2.ExecuteCall(ctx, ai.ToolContext{}, state2, flaky); err != nil {
		t.Fatalf("retry after failure blocked: %v", err)
	}
}

func TestAnimeCapTwoPerTurn(t *testing.T) {
	c := newTestCatalog(t, nil, CatalogOptions{SearchBackend: nil})
	tool, ok := c.Get("anime_search")
	if !ok {
		t.Fatal("anime_search missing")
	}
	if tool.Spec().MaxSuccessPerTurn != 2 {
		t.Fatalf("MaxSuccessPerTurn = %d, want 2", tool.Spec().MaxSuccessPerTurn)
	}

	// Drive ExecuteCall with a stubbed network layer: the two successes go
	// through; the third is capped.
	var hits int
	c.opts.HTTPClient = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		hits++
		return &http.Response{StatusCode: 200, Body: respBody(`{"data":[{"title":"One Piece","type":"TV","year":1999,"score":8.7}]}`), Header: make(http.Header)}, nil
	})}

	state := NewTurnState()
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		call := ai.ToolCall{Name: "anime_search", Arguments: json.RawMessage(fmt.Sprintf(`{"query":"q%d"}`, i))}
		res, err := c.ExecuteCall(ctx, ai.ToolContext{}, state, call)
		if i < 2 {
			if err != nil || res.IsError {
				t.Fatalf("call %d failed: %v (%+v)", i+1, err, res)
			}
		} else if !res.IsError || !strings.Contains(res.Content, "capped at 2") {
			t.Fatalf("third anime call not capped: %+v", res)
		}
	}
	if hits != 2 {
		t.Fatalf("network hits = %d, want 2", hits)
	}
}

func TestToolResultBudgetTruncation(t *testing.T) {
	c := newTestCatalog(t, []ai.Tool{fakeTool{
		spec: ai.ToolSpec{Name: "big"},
		exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
			return ai.ToolResult{Content: strings.Repeat("x", 50000)}, nil
		},
	}}, CatalogOptions{ResultBudget: 100})
	state := NewTurnState()
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, state, ai.ToolCall{Name: "big"})
	if err != nil {
		t.Fatalf("exec: %v", err)
	}
	if len(res.Content) != 100 {
		t.Fatalf("content len = %d, want 100", len(res.Content))
	}
}

func TestShortReplyDetection(t *testing.T) {
	yes := []string{"we", "oi", "p", "ok", "oke", "sip", "ya", "y", "wkwk", "wk", "hm", "anjir", "gatau"}
	for _, s := range yes {
		if !IsShortReply(s) {
			t.Errorf("IsShortReply(%q) = false", s)
		}
	}
	no := []string{"menu", "afk", "halo bang gmna kabar", "cariin gambar kucing", "oke sip mantap gan"}
	for _, s := range no {
		if IsShortReply(s) {
			t.Errorf("IsShortReply(%q) = true, want false", s)
		}
	}
}

func TestUserStatsPrivacyBoundary(t *testing.T) {
	db, err := store.Open(context.Background(), store.Options{AppDataPath: t.TempDir() + "\\app.sqlite"})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	if _, err := db.GetOrCreateProfile(ctx, "62811@s.whatsapp.net", "Rhin"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := db.RecordAITurn(ctx, "62811@s.whatsapp.net", 3); err != nil {
		t.Fatalf("record turn: %v", err)
	}

	builtin := newTestCatalog(t, nil, CatalogOptions{DB: db})
	state := NewTurnState()
	res, err := builtin.ExecuteCall(ctx, ai.ToolContext{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net",
	}, state, ai.ToolCall{Name: "get_user_stats", Arguments: json.RawMessage(`{}`)})
	if err != nil || res.IsError {
		t.Fatalf("dm stats: %v %+v", err, res)
	}
	if !strings.Contains(res.Content, "plan") || !strings.Contains(res.Content, "xp") {
		t.Fatalf("dm stats content: %q", res.Content)
	}

	// Group context: no plan/credits leak.
	resG, _ := builtin.ExecuteCall(ctx, ai.ToolContext{
		ChatJID: "group@g.us", SenderJID: "62811@s.whatsapp.net", IsGroup: true,
	}, state, ai.ToolCall{Name: "get_user_stats", Arguments: json.RawMessage(`{}`)})
	if strings.Contains(resG.Content, "plan") || strings.Contains(resG.Content, "xp") {
		t.Fatalf("privacy leak in group: %q", resG.Content)
	}
}

// ── helpers ────────────────────────────────────────────────────────────────

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func respBody(s string) io.ReadCloser { return io.NopCloser(strings.NewReader(s)) }
