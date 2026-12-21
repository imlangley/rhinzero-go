package pel

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
)

func TestAIParityEffectiveTuningSnapshotAndReload(t *testing.T) {
	fc := &config.FileConfig{}
	fc.Cfg.AIConfig.ShortReplyPattern = "^customping$"
	fc.Cfg.AIConfig.MaxToolRounds = 3
	mgr := config.NewManager(filepath.Join(t.TempDir(), "config.json"), fc)
	var requests []ai.ChatRequest
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		requests = append(requests, req)
		return ai.ChatResponse{Text: "jawaban"}, nil
	})
	e := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), testDB(t))
	e.ConfigMgr = mgr
	if _, err := e.RunTurn(context.Background(), TurnRequest{ChatJID: "tuning@lid", SenderJID: "tuning@lid", Text: "customping"}); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 1 || requests[0].Tier != ai.TierFast || len(requests[0].Tools) != 0 {
		t.Fatal("configured short-reply pattern was not consumed")
	}
	if err := mgr.Update(func(fc *config.FileConfig) error {
		fc.Cfg.AIConfig.ShortReplyPattern = "[invalid"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.RunTurn(context.Background(), TurnRequest{ChatJID: "reload@lid", SenderJID: "reload@lid", Text: "oi"}); err != nil {
		t.Fatal(err)
	}
	if requests[1].Tier != ai.TierFast {
		t.Fatal("invalid optional pattern did not safely fall back to default")
	}
}

func TestAIParityInvalidShortReplyPatternWarnedOnce(t *testing.T) {
	fc := &config.FileConfig{}
	fc.Cfg.AIConfig.ShortReplyPattern = "[invalid"
	mgr := config.NewManager(filepath.Join(t.TempDir(), "config.json"), fc)
	p := providerFunc(func(_ context.Context, _ ai.ChatRequest) (ai.ChatResponse, error) {
		return ai.ChatResponse{Text: "jawaban"}, nil
	})
	e := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), testDB(t))
	e.ConfigMgr = mgr
	var log bytes.Buffer
	e.Logger = slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelWarn}))
	for _, chat := range []string{"bad1@lid", "bad2@lid", "bad3@lid"} {
		if _, err := e.RunTurn(context.Background(), TurnRequest{ChatJID: chat, SenderJID: chat, Text: "oi"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Count(log.String(), `"ai_short_reply_pattern_invalid"`); got != 1 {
		t.Fatalf("invalid pattern warnings = %d, want 1; log=%s", got, log.String())
	}
	if err := mgr.Update(func(fc *config.FileConfig) error {
		fc.Cfg.AIConfig.ShortReplyPattern = "^halo$"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a := e.effectiveTuning()
	b := e.effectiveTuning()
	if a.shortReply == nil || a.shortReply != b.shortReply {
		t.Fatal("compiled short-reply pattern was not reused from the cache")
	}
}

func TestAIParityEffectiveRoundLimitDoesNotChangeMidTurn(t *testing.T) {
	fc := &config.FileConfig{}
	fc.Cfg.AIConfig.MaxToolRounds = 3
	mgr := config.NewManager(filepath.Join(t.TempDir(), "config.json"), fc)
	calls := 0
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		if req.Tier == ai.TierMain && len(req.Tools) == 0 {
			return ai.ChatResponse{Text: "jawaban"}, nil
		}
		if calls == 1 {
			if err := mgr.Update(func(fc *config.FileConfig) error {
				fc.Cfg.AIConfig.MaxToolRounds = 8
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		arg, _ := json.Marshal(map[string]string{"query": strings.Repeat("q", calls)})
		return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: "call", Name: "web_search", Arguments: arg}}}, nil
	})
	e := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{SearchBackend: func(context.Context, string) (string, error) { return "evidence", nil }}), testDB(t))
	e.ConfigMgr = mgr
	result, err := e.RunTurn(context.Background(), TurnRequest{ChatJID: "rounds@lid", SenderJID: "rounds@lid", Text: "teliti pertanyaan"})
	if err != nil || result.ToolRounds != 3 || calls != 4 {
		t.Fatalf("rounds=%d calls=%d err=%v", result.ToolRounds, calls, err)
	}
}
