package pel

// Local-only PEL benchmarks. The direct and tool-round paths use a deterministic
// in-process fake provider and a bounded in-memory store; no model endpoint,
// dispatcher, sender or production session is touched.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/store"
)

type localBenchProvider struct {
	fn func(context.Context, ai.ChatRequest) (ai.ChatResponse, error)
}

func (p localBenchProvider) Complete(ctx context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	return p.fn(ctx, req)
}

type localBenchPELTool struct{}

func (localBenchPELTool) Spec() ai.ToolSpec {
	return ai.ToolSpec{Name: "local_bench_tool", Description: "local benchmark tool", SafeBroadly: true}
}

func (localBenchPELTool) Execute(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
	return ai.ToolResult{Content: "synthetic tool evidence"}, nil
}

func localBenchPELDB(tb testing.TB) *store.DB {
	tb.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: ":memory:"})
	if err != nil {
		tb.Fatalf("store: %v", err)
	}
	tb.Cleanup(func() { _ = db.Close() })
	return db
}

func localBenchEngine(provider ai.Provider, db *store.DB, catalog *tools.Catalog, pelEnabled bool) *Engine {
	return &Engine{
		Provider: provider,
		Tools:    catalog,
		DB:       db,
		Config: config.Env{
			MaxTokens: 128, PELEnabled: pelEnabled, MaxToolRounds: 3,
			PELMaxSearch: 2, PELMaxFetch: 2, FetchURLsMax: 2,
		},
		Now: func() time.Time { return time.Date(2026, 12, 3, 10, 30, 0, 0, time.UTC) },
	}
}

// TestLocalPELBenchmarkFixture is the standalone contract check for the local
// PEL benchmarks. It uses the same fake-provider + in-memory-store shape as the
// timed paths, with no repo-relative persona read.
func TestLocalPELBenchmarkFixture(t *testing.T) {
	const chatJID = "628111111111@s.whatsapp.net"

	t.Run("direct", func(t *testing.T) {
		db := localBenchPELDB(t)
		calls := 0
		provider := localBenchProvider{fn: func(context.Context, ai.ChatRequest) (ai.ChatResponse, error) {
			calls++
			return ai.ChatResponse{Text: "halo sintetis", Model: "fake-main"}, nil
		}}
		e := localBenchEngine(provider, db, tools.NewCatalog(nil, tools.CatalogOptions{}), false)
		req := TurnRequest{
			ChatJID: chatJID, SenderJID: chatJID, Text: "halo", ForceDirect: true,
			ToolContext: ai.ToolContext{ChatJID: chatJID, SenderJID: chatJID},
		}
		res, err := e.RunTurn(context.Background(), req)
		if err != nil {
			t.Fatalf("direct RunTurn: %v", err)
		}
		if res.Text != "halo sintetis" || res.Path != ai.PathDirectDefault ||
			res.ToolsInvoked != 0 || res.ToolRounds != 0 || res.NoWork || calls != 1 {
			t.Fatalf("unexpected direct result: %+v provider_calls=%d", res, calls)
		}
	})

	t.Run("tool_round", func(t *testing.T) {
		db := localBenchPELDB(t)
		calls := 0
		provider := localBenchProvider{fn: func(context.Context, ai.ChatRequest) (ai.ChatResponse, error) {
			calls++
			if calls == 1 {
				return ai.ChatResponse{
					FinishReason: "tool_calls", Model: "fake-main",
					ToolCalls: []ai.ToolCall{{ID: "bench_1", Name: "local_bench_tool", Arguments: json.RawMessage(`{"query":"synthetic"}`)}},
				}, nil
			}
			return ai.ChatResponse{Text: "jawaban final sintetis", FinishReason: "stop", Model: "fake-main"}, nil
		}}
		e := localBenchEngine(provider, db, tools.NewCatalog([]ai.Tool{localBenchPELTool{}}, tools.CatalogOptions{}), true)
		req := TurnRequest{
			ChatJID: chatJID, SenderJID: chatJID,
			Text: "tolong telusuri topik sintetis ini secara mendetail", ForcePEL: true,
			ToolContext: ai.ToolContext{ChatJID: chatJID, SenderJID: chatJID},
		}
		res, err := e.RunTurn(context.Background(), req)
		if err != nil {
			t.Fatalf("tool-round RunTurn: %v", err)
		}
		if res.Text != "jawaban final sintetis" || res.Path != ai.PathFinalSynthesis ||
			res.ToolsInvoked != 1 || res.ToolRounds != 1 || res.NoWork || calls != 3 {
			t.Fatalf("unexpected tool-round result: %+v provider_calls=%d", res, calls)
		}
	})

	t.Run("turn_context_overlay", func(t *testing.T) {
		db := localBenchPELDB(t)
		var got ai.ChatRequest
		provider := localBenchProvider{fn: func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
			got = req
			return ai.ChatResponse{Text: "halo sintetis", Model: "fake-main"}, nil
		}}
		e := localBenchEngine(provider, db, tools.NewCatalog(nil, tools.CatalogOptions{}), false)
		e.Prompt = composer.ComposeInput{}
		req := TurnRequest{
			ChatJID: chatJID, SenderJID: chatJID, Text: "halo bot", ForceDirect: true,
			ToolContext: ai.ToolContext{ChatJID: chatJID, SenderJID: chatJID},
			Turn: TurnContext{
				Profile:  &composer.ProfileBlockInput{PushName: "Budi", Plan: "pro", IsGroup: false},
				Affinity: &composer.AffinityBlockInput{Tier: "homie", Label: "Homie"},
				Quoted:   &QuotedContext{SenderName: "Siti", SenderTag: "628222", Text: "pesan lama", MediaType: "text"},
			},
		}
		if _, err := e.RunTurn(context.Background(), req); err != nil {
			t.Fatalf("overlay RunTurn: %v", err)
		}
		if len(got.Messages) == 0 {
			t.Fatal("provider received no messages")
		}
		sys := got.Messages[0].Text
		for _, want := range []string{"[SELF PROFILE]", "Budi", "[REPLY CONTEXT]", "Siti", "pesan lama"} {
			if !strings.Contains(sys, want) {
				t.Fatalf("system prompt missing %q", want)
			}
		}
		if e.Prompt.Profile != nil || e.Prompt.Affinity != nil || e.Prompt.Reply != nil {
			t.Fatal("shared base prompt was mutated by turn overlay")
		}
	})
}

func BenchmarkLocalPELDirectTurn(b *testing.B) {
	db := localBenchPELDB(b)
	provider := localBenchProvider{fn: func(context.Context, ai.ChatRequest) (ai.ChatResponse, error) {
		return ai.ChatResponse{Text: "halo sintetis", Model: "fake-main"}, nil
	}}
	e := localBenchEngine(provider, db, tools.NewCatalog(nil, tools.CatalogOptions{}), false)
	ctx := context.Background()
	req := TurnRequest{
		ChatJID: "628111111111@s.whatsapp.net", SenderJID: "628111111111@s.whatsapp.net",
		Text: "halo", ForceDirect: true,
		ToolContext: ai.ToolContext{ChatJID: "628111111111@s.whatsapp.net", SenderJID: "628111111111@s.whatsapp.net"},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		if err := db.ResetAIChat(ctx, req.ChatJID); err != nil {
			b.Fatalf("reset: %v", err)
		}
		b.StartTimer()
		res, err := e.RunTurn(ctx, req)
		if err != nil {
			b.Fatalf("RunTurn: %v", err)
		}
		if res.Text != "halo sintetis" || res.Path != ai.PathDirectDefault ||
			res.ToolsInvoked != 0 || res.ToolRounds != 0 || res.NoWork {
			b.Fatalf("unexpected direct result: %+v", res)
		}
	}
}

func BenchmarkLocalPELToolRound(b *testing.B) {
	db := localBenchPELDB(b)
	calls := 0
	provider := localBenchProvider{fn: func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		if calls == 1 {
			return ai.ChatResponse{
				FinishReason: "tool_calls", Model: "fake-main",
				ToolCalls: []ai.ToolCall{{ID: "bench_1", Name: "local_bench_tool", Arguments: json.RawMessage(`{"query":"synthetic"}`)}},
			}, nil
		}
		return ai.ChatResponse{Text: "jawaban final sintetis", FinishReason: "stop", Model: "fake-main"}, nil
	}}
	e := localBenchEngine(provider, db, tools.NewCatalog([]ai.Tool{localBenchPELTool{}}, tools.CatalogOptions{}), true)
	ctx := context.Background()
	req := TurnRequest{
		ChatJID: "628111111111@s.whatsapp.net", SenderJID: "628111111111@s.whatsapp.net",
		Text: "tolong telusuri topik sintetis ini secara mendetail", ForcePEL: true,
		ToolContext: ai.ToolContext{ChatJID: "628111111111@s.whatsapp.net", SenderJID: "628111111111@s.whatsapp.net"},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		calls = 0
		if err := db.ResetAIChat(ctx, req.ChatJID); err != nil {
			b.Fatalf("reset: %v", err)
		}
		b.StartTimer()
		res, err := e.RunTurn(ctx, req)
		if err != nil {
			b.Fatalf("RunTurn: %v", err)
		}
		if res.Text != "jawaban final sintetis" || res.Path != ai.PathFinalSynthesis ||
			res.ToolsInvoked != 1 || res.ToolRounds != 1 || res.NoWork || calls != 3 {
			b.Fatalf("unexpected tool-round result: %+v provider_calls=%d", res, calls)
		}
	}
}

func BenchmarkLocalPELPrunedRoundView(b *testing.B) {
	call := func(id string) ai.Message {
		return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{
			ID: id, Name: "web_search", Arguments: json.RawMessage(`{"query":"synthetic"}`),
		}}}
	}
	messages := []ai.Message{
		{Role: ai.RoleSystem, Text: "system"},
		{Role: ai.RoleUser, Text: "question", ImageInputs: []ai.MediaPart{{URL: "https://example.com/bench.png"}}},
		call("old"), {Role: ai.RoleTool, ToolCallID: "old", Name: "web_search", Text: strings.Repeat("old evidence ", 1000)},
		call("new"), {Role: ai.RoleTool, ToolCallID: "new", Name: "web_search", Text: "new evidence"},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if len(prunedRoundView(messages)) != len(messages) {
			b.Fatal("round view changed length")
		}
	}
}

func BenchmarkLocalPELSynthesisTail(b *testing.B) {
	messages := make([]ai.Message, 0, 40)
	for i := 0; i < 20; i++ {
		messages = append(messages,
			ai.Message{Role: ai.RoleUser, Text: "pertanyaan sintetis"},
			ai.Message{Role: ai.RoleAssistant, Text: "jawaban sintetis"},
		)
	}
	messages = append(messages,
		ai.Message{Role: ai.RoleAssistant, Text: "mengirim", ToolCalls: []ai.ToolCall{{ID: "x", Name: "web_search"}}},
		ai.Message{Role: ai.RoleTool, ToolCallID: "x", Name: "web_search", Text: "evidence"},
	)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if len(synthesisTail(messages)) == 0 {
			b.Fatal("empty synthesis tail")
		}
	}
}

func BenchmarkLocalPELSanitizeFinalReply(b *testing.B) {
	text := "**Judul**\n\n" + strings.Repeat("Kalimat jawaban sintetis.\n\n", 100) +
		"```json\n{\"tool_calls\":[{\"id\":\"x\",\"name\":\"web_search\"}]}\n```\n" +
		"<tool_call>{\"name\":\"web_search\",\"arguments\":{}}</tool_call>"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if SanitizeFinalReply(text) == "" {
			b.Fatal("empty sanitized final")
		}
	}
}

func BenchmarkLocalPELFormatEvidence(b *testing.B) {
	result := ai.ToolResult{Content: strings.Repeat("evidence line ", 500)}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if formatEvidence("web_search", result) == "" {
			b.Fatal("empty evidence")
		}
	}
}

func BenchmarkLocalPELNormalizeStoredRole(b *testing.B) {
	roles := []string{"system", "user", "assistant", "model", "tool", "unknown"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, role := range roles {
			if normalizeStoredRole(role) == "" {
				b.Fatal("empty role")
			}
		}
	}
}
