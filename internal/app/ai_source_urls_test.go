package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

const (
	sourceURLA = "http://93.184.216.34/source-a"
	sourceURLB = "http://93.184.216.34/source-b"
)

type sourceURLProvider struct {
	reqs  []ai.ChatRequest
	reply string
}

func (p *sourceURLProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	p.reqs = append(p.reqs, req)
	return ai.ChatResponse{Model: "test", Text: p.reply}, nil
}

type sourceURLRoundTrip func(*http.Request) (*http.Response, error)

func (f sourceURLRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAIParitySourceURLsTrustedList(t *testing.T) {
	env := ingest.Envelope{
		URLs: []string{
			sourceURLA,
			sourceURLA, // duplicate
			"https://user:pass@example.com/secret",
			"ftp://example.com/file",
			"http://" + strings.Repeat("a", maxSourceURLSize),
		},
		Quoted: &ingest.QuotedMessage{Text: "lihat " + sourceURLB + " dan http://93.184.216.34/source-c."},
	}
	got := trustedSourceURLs(env)
	if len(got) != 3 || got[0] != sourceURLA || got[1] != sourceURLB || got[2] != "http://93.184.216.34/source-c" {
		t.Fatalf("trusted URLs = %v", got)
	}

	over := ingest.Envelope{}
	for i := 0; i < maxSourceURLs+2; i++ {
		over.URLs = append(over.URLs, sourceURLA+"?n="+string(rune('a'+i)))
	}
	if got := trustedSourceURLs(over); len(got) != maxSourceURLs {
		t.Fatalf("cap = %d, want %d", len(got), maxSourceURLs)
	}
}

func TestAIParitySourceURLsClearedOnMismatch(t *testing.T) {
	a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{}}}
	req := pel.TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net",
		Turn: pel.TurnContext{SourceURLs: []string{sourceURLA, sourceURLB}},
	}
	env := ingest.Envelope{ChatJID: "62899@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"}
	turn, err := a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), env), req)
	if err != nil {
		t.Fatalf("mismatch context: %v", err)
	}
	if len(turn.SourceURLs) != 0 {
		t.Fatalf("caller-supplied URLs survived mismatch: %v", turn.SourceURLs)
	}

	env.ChatJID = req.ChatJID
	turn, err = a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), env), req)
	if err != nil || len(turn.SourceURLs) != 0 {
		t.Fatalf("empty env sources = %v err %v", turn.SourceURLs, err)
	}
	env.URLs = []string{sourceURLA, sourceURLA, sourceURLB}
	turn, err = a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), env), req)
	if err != nil || len(turn.SourceURLs) != 2 {
		t.Fatalf("trusted env sources = %v err %v", turn.SourceURLs, err)
	}
}

func TestAIParitySourceURLsEngineForcedEndToEnd(t *testing.T) {
	a, replies := e2eApp(t)
	var gatewayBodies []map[string]any
	client := &http.Client{Transport: sourceURLRoundTrip(func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		gatewayBodies = append(gatewayBodies, body)
		var pages []string
		if urls, ok := body["urls"].([]any); ok {
			for _, v := range urls {
				u, _ := v.(string)
				pages = append(pages, `{"title":"Page","url":"`+u+`","markdown":"body for `+u+`"}`)
			}
		} else if u, ok := body["url"].(string); ok {
			pages = append(pages, `{"title":"Page","url":"`+u+`","markdown":"body for `+u+`"}`)
		}
		return &http.Response{
			StatusCode: 200, Header: make(http.Header), Request: r,
			Body: io.NopCloser(strings.NewReader(`{"pages":[` + strings.Join(pages, ",") + `]}`)),
		}, nil
	})}

	p := &sourceURLProvider{reply: "ringkasan dua halaman"}
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	if deps == nil || deps.AI == nil {
		t.Fatal("runtime did not wire AI")
	}
	deps.AI.Provider = p
	cache, err := composer.NewPersonaCache("../../persona")
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	deps.AI.Prompt.Cache = cache
	deps.AI.Config.PELEnabled = true
	deps.AI.Config.PELMaxFetch = 6
	deps.AI.Config.ToolResultBudget = 12000
	deps.AI.Tools = tools.NewCatalog(nil, tools.CatalogOptions{
		APIBaseURL: "http://gw.test", APIKey: "test-key", HTTPClient: client,
	})

	const owner = "6281111111111@s.whatsapp.net"
	if _, err := a.Store.GetOrCreateProfile(context.Background(), owner, "tester"); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.AddCredits(context.Background(), owner, 10); err != nil {
		t.Fatal(err)
	}
	event := dmEvent("source-urls-1", owner, owner, ".rhin bandingkan "+sourceURLA+" dan "+sourceURLB)
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v", got)
	}
	if len(p.reqs) != 2 {
		t.Fatalf("provider calls = %d, want planning + synthesis", len(p.reqs))
	}
	if len(gatewayBodies) != 1 {
		t.Fatalf("gateway calls = %d, want one forced batch", len(gatewayBodies))
	}
	urls, _ := gatewayBodies[0]["urls"].([]any)
	if len(urls) != 2 {
		t.Fatalf("forced urls = %v", gatewayBodies[0]["urls"])
	}
	var rows int
	if err := a.Store.QueryRow(`SELECT COUNT(*) FROM credit_transactions`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("ledger rows = %d err %v", rows, err)
	}
	if len(replies.texts) != 1 {
		t.Fatalf("replies = %v", replies.texts)
	}
}
