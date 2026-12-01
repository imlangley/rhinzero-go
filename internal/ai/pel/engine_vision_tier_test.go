package pel

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

// imageParts counts user-image attachments in one request and returns the
// bytes of the first one so a test can prove the exact payload survived.
func imageParts(req ai.ChatRequest) (n int, first []byte) {
	for _, m := range req.Messages {
		if m.Role != ai.RoleUser {
			continue
		}
		for _, part := range m.ImageInputs {
			if n == 0 {
				first = part.Data
			}
			n++
		}
	}
	return n, first
}

// TestImageTurnTierMatrix proves an image turn selects TierVision on the direct
// path and on every PEL request that carries the picture (planning, one
// structured tool round, the leaked-syntax recovery, and synthesis), with the
// exact media bytes unchanged.
func TestImageTurnTierMatrix(t *testing.T) {
	pic := []ai.MediaPart{{MimeType: "image/jpeg", Data: []byte("exact-image-bytes")}}
	chat := "628130000001@s.whatsapp.net"

	t.Run("direct image uses vision", func(t *testing.T) {
		db := testDB(t)
		var got ai.ChatRequest
		calls := 0
		p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
			calls++
			got = req
			return ai.ChatResponse{Text: "oke, gambarnya bagus"}, nil
		})
		engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
		engine.Config.PELEnabled = false
		if _, err := engine.RunTurn(context.Background(), TurnRequest{
			ChatJID: chat, SenderJID: chat, Text: "jelasin gambar ini",
			Images: pic, ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat, HasMedia: true},
		}); err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if calls != 1 || got.Tier != ai.TierVision || len(got.Tools) != 0 {
			t.Fatalf("direct image request calls=%d tier=%v tools=%d, want 1 vision tool-free", calls, got.Tier, len(got.Tools))
		}
		if n, first := imageParts(got); n != 1 || string(first) != "exact-image-bytes" {
			t.Fatalf("direct image payload = %d parts %q, want the exact bytes", n, first)
		}
	})

	t.Run("offline image uses vision", func(t *testing.T) {
		db := testDB(t)
		var got ai.ChatRequest
		calls := 0
		p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
			calls++
			got = req
			return ai.ChatResponse{Text: "offline, tapi gambar kelihatan"}, nil
		})
		engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
		result, err := engine.RunTurn(context.Background(), TurnRequest{
			ChatJID: chat, SenderJID: chat, Text: "ini gambar apa", Offline: true,
			Images: pic, ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat, HasMedia: true},
		})
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if result.Path != ai.PathDirectOffline {
			t.Fatalf("path = %v, want direct offline", result.Path)
		}
		if calls != 1 || got.Tier != ai.TierVision || len(got.Tools) != 0 {
			t.Fatalf("offline image request calls=%d tier=%v tools=%d, want 1 vision tool-free", calls, got.Tier, len(got.Tools))
		}
		if n, first := imageParts(got); n != 1 || string(first) != "exact-image-bytes" {
			t.Fatalf("offline image payload = %d parts %q, want the exact bytes", n, first)
		}
	})

	t.Run("pel planning recovery synthesis stay vision", func(t *testing.T) {
		db := testDB(t)
		step := 0
		var reqs []ai.ChatRequest
		p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
			step++
			reqs = append(reqs, req)
			switch step {
			case 1: // leaked tool syntax instead of a structured call
				return ai.ChatResponse{Text: `{"tool_calls":[{"name":"web_search","arguments":{"query":"x"}}]}`}, nil
			case 2: // recovery nudge accepted: real structured tool call
				return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: "s1", Name: "web_search", Arguments: json.RawMessage(`{"query":"x"}`)}}, FinishReason: "tool_calls"}, nil
			case 3:
				return ai.ChatResponse{Text: "no more tools"}, nil
			default:
				return ai.ChatResponse{Text: "final dari gambar"}, nil
			}
		})
		catalog := tools.NewCatalog(nil, tools.CatalogOptions{
			SearchBackend: func(context.Context, string) (string, error) { return "synthetic result", nil },
		})
		engine := testEngine(t, p, catalog, db)
		if _, err := engine.RunTurn(context.Background(), TurnRequest{
			ChatJID: chat, SenderJID: chat, Text: "jelasin gambar ini secara mendetail panjang lebar",
			Images: pic, ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat, HasMedia: true},
		}); err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if len(reqs) != 4 {
			t.Fatalf("provider calls = %d, want 4 (planning, recovery, tool round, synthesis)", len(reqs))
		}
		for i, req := range reqs {
			if req.Tier != ai.TierVision {
				t.Errorf("request %d tier = %v, want vision", i, req.Tier)
			}
			if n, first := imageParts(req); n != 1 || string(first) != "exact-image-bytes" {
				t.Errorf("request %d image payload = %d parts %q, want 1 exact copy", i, n, first)
			}
		}
		if len(reqs[3].Tools) != 0 {
			t.Errorf("synthesis offered %d tools, want tool-free", len(reqs[3].Tools))
		}
	})

	t.Run("image synthesis failure keeps cause", func(t *testing.T) {
		db := testDB(t)
		boom := errors.New("synthetic vision provider down")
		step := 0
		var synthTier ai.ModelTier
		p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
			step++
			switch step {
			case 1:
				return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: "s1", Name: "web_search", Arguments: json.RawMessage(`{"query":"x"}`)}}, FinishReason: "tool_calls"}, nil
			case 2:
				return ai.ChatResponse{Text: "done"}, nil
			default:
				synthTier = req.Tier
				return ai.ChatResponse{}, boom
			}
		})
		catalog := tools.NewCatalog(nil, tools.CatalogOptions{
			SearchBackend: func(context.Context, string) (string, error) { return "synthetic result", nil },
		})
		engine := testEngine(t, p, catalog, db)
		result, err := engine.RunTurn(context.Background(), TurnRequest{
			ChatJID: chat, SenderJID: chat, Text: "jelasin gambar ini secara mendetail panjang lebar",
			Images: pic, ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat, HasMedia: true},
		})
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want the provider cause", err)
		}
		if result.Text != "" {
			t.Fatalf("failed turn produced output %q", result.Text)
		}
		if synthTier != ai.TierVision {
			t.Fatalf("synthesis tier = %v, want vision", synthTier)
		}
		rows, rerr := db.ListAIMessages(context.Background(), chat, 0)
		if rerr != nil || len(rows) != 1 || rows[0].Role != string(ai.RoleUser) {
			t.Fatalf("history = %+v err=%v, want only the retained user row", rows, rerr)
		}
	})
}

// TestTextTurnTierMatrix pins the tiers that must NOT move: text-only direct
// stays Main, short stays Fast, PEL initial planning Main/post-tool Fast, and
// HasMedia metadata alone never selects Vision.
func TestTextTurnTierMatrix(t *testing.T) {
	chat := "628130000002@s.whatsapp.net"

	t.Run("direct long text main", func(t *testing.T) {
		db := testDB(t)
		var got ai.ChatRequest
		p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
			got = req
			return ai.ChatResponse{Text: "oke"}, nil
		})
		engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
		engine.Config.PELEnabled = false
		if _, err := engine.RunTurn(context.Background(), TurnRequest{
			ChatJID: chat, SenderJID: chat, Text: "jelasin black hole secara mendetail panjang lebar",
			ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat, HasMedia: true},
		}); err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if got.Tier != ai.TierMain {
			t.Fatalf("direct text tier = %v, want main (HasMedia metadata must not pick vision)", got.Tier)
		}
	})

	t.Run("short text fast", func(t *testing.T) {
		db := testDB(t)
		var got ai.ChatRequest
		p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
			got = req
			return ai.ChatResponse{Text: "oi juga"}, nil
		})
		engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
		if _, err := engine.RunTurn(context.Background(), TurnRequest{
			ChatJID: chat, SenderJID: chat, Text: "oi",
			ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat},
		}); err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if got.Tier != ai.TierFast {
			t.Fatalf("short text tier = %v, want fast", got.Tier)
		}
	})

	t.Run("offline text fast tool-free", func(t *testing.T) {
		db := testDB(t)
		var got ai.ChatRequest
		p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
			got = req
			return ai.ChatResponse{Text: "oke"}, nil
		})
		engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
		result, err := engine.RunTurn(context.Background(), TurnRequest{
			ChatJID: chat, SenderJID: chat, Text: "halo bot apa kabar", Offline: true,
			ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat},
		})
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if result.Path != ai.PathDirectOffline || got.Tier != ai.TierFast || len(got.Tools) != 0 {
			t.Fatalf("offline text path=%v tier=%v tools=%d, want direct offline fast tool-free", result.Path, got.Tier, len(got.Tools))
		}
	})

	t.Run("pel initial main handoff fast synthesis main", func(t *testing.T) {
		db := testDB(t)
		step := 0
		var tiers []ai.ModelTier
		p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
			step++
			tiers = append(tiers, req.Tier)
			switch step {
			case 1:
				return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: "s1", Name: "web_search", Arguments: json.RawMessage(`{"query":"x"}`)}}, FinishReason: "tool_calls"}, nil
			case 2:
				return ai.ChatResponse{Text: "done"}, nil
			default:
				return ai.ChatResponse{Text: "final"}, nil
			}
		})
		catalog := tools.NewCatalog(nil, tools.CatalogOptions{
			SearchBackend: func(context.Context, string) (string, error) { return "synthetic result", nil },
		})
		engine := testEngine(t, p, catalog, db)
		if _, err := engine.RunTurn(context.Background(), TurnRequest{
			ChatJID: chat, SenderJID: chat, Text: "jelasin black hole secara mendetail panjang lebar",
			ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat, HasMedia: true},
		}); err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		want := []ai.ModelTier{ai.TierMain, ai.TierFast, ai.TierMain}
		if len(tiers) != len(want) {
			t.Fatalf("tiers = %v, want %v", tiers, want)
		}
		for i := range want {
			if tiers[i] != want[i] {
				t.Fatalf("tiers = %v, want %v", tiers, want)
			}
		}
	})
}
