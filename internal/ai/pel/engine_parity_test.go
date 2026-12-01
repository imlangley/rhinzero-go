package pel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/store"
)

func TestAIParityUsageIncludesSynthesis(t *testing.T) {
	var log bytes.Buffer
	calls := 0
	p := providerFunc(func(context.Context, ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		resp := ai.ChatResponse{Text: "jawaban", Usage: ai.TokenUsage{InputTokens: calls, OutputTokens: calls * 2, TotalTokens: calls * 3}}
		if calls == 1 {
			resp.ToolCalls = []ai.ToolCall{{ID: "one", Name: "web_search", Arguments: json.RawMessage(`{"query":"synthetic"}`)}}
		}
		return resp, nil
	})
	catalog := tools.NewCatalog(nil, tools.CatalogOptions{SearchBackend: func(context.Context, string) (string, error) {
		return "synthetic evidence", nil
	}})
	e := testEngine(t, p, catalog, testDB(t))
	e.Logger = slog.New(slog.NewJSONHandler(&log, nil))
	result, err := e.RunTurn(context.Background(), TurnRequest{ChatJID: "usage@lid", SenderJID: "usage@lid", Text: "teliti topik ini"})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 3 || result.Usage != (ai.TokenUsage{InputTokens: 6, OutputTokens: 12, TotalTokens: 18}) {
		t.Fatalf("calls=%d usage=%+v, want all three completions counted once", calls, result.Usage)
	}
	if !strings.Contains(log.String(), `"total_tokens":18`) || strings.Contains(log.String(), "usage@lid") || strings.Contains(log.String(), "teliti") || strings.Contains(log.String(), "synthetic evidence") {
		t.Fatal("numeric usage event absent or leaked request/evidence/identity")
	}
}

func TestAIParityPrunedRoundViewKeepsProtocolAndEvidence(t *testing.T) {
	call := func(id string) ai.Message {
		return ai.Message{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: id, Name: "web_search", Arguments: json.RawMessage(`{"query":"synthetic"}`)}}}
	}
	messages := []ai.Message{
		{Role: ai.RoleSystem, Text: "system"},
		{Role: ai.RoleUser, Text: "question", ImageInputs: []ai.MediaPart{{URL: "https://image.example/synthetic.png"}}},
		call("old"), {Role: ai.RoleTool, ToolCallID: "old", Name: "web_search", Text: strings.Repeat("old evidence ", 1000)},
		call("new"), {Role: ai.RoleTool, ToolCallID: "new", Name: "web_search", Text: "new evidence"},
	}
	before, _ := json.Marshal(messages)
	got := prunedRoundView(messages)
	after, _ := json.Marshal(messages)
	if string(before) != string(after) {
		t.Fatal("pruning mutated canonical evidence")
	}
	if len(got) != len(messages) || !reflect.DeepEqual(got[:2], messages[:2]) || !reflect.DeepEqual(got[4:], messages[4:]) {
		t.Fatal("pruning changed system/user/image or latest tool protocol")
	}
	if got[2].Role != ai.RoleAssistant || len(got[2].ToolCalls) != 0 || got[3].Role != ai.RoleUser || !strings.Contains(got[3].Text, "PRIOR TOOL RESULT") || len(got[3].Text) > 500 {
		t.Fatalf("older tool pair not compacted safely: %+v", got[2:4])
	}
	broken := []ai.Message{call("missing"), {Role: ai.RoleTool, ToolCallID: "other", Text: "unpaired"}}
	if !reflect.DeepEqual(prunedRoundView(broken), broken) {
		t.Fatal("unpaired protocol was rewritten")
	}
}

func TestAIParityPruningWiredToPlanningOnly(t *testing.T) {
	step, effects := 0, 0
	oldEvidence := strings.Repeat("OLD synthetic evidence ", 200)
	newEvidence := strings.Repeat("NEW synthetic evidence ", 8)
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		switch step {
		case 1, 2:
			args, _ := json.Marshal(map[string]string{"query": []string{"old", "new"}[step-1]})
			return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: []string{"old", "new"}[step-1], Name: "web_search", Arguments: args}}}, nil
		case 3:
			var text strings.Builder
			for _, m := range req.Messages {
				text.WriteString(m.Text)
			}
			if strings.Contains(text.String(), "OLD synthetic evidence") || !strings.Contains(text.String(), "NEW synthetic evidence") || !strings.Contains(text.String(), "PRIOR TOOL RESULT") {
				t.Error("planning did not clear only the prior tool result")
			}
		default:
			var text strings.Builder
			for _, m := range req.Messages {
				text.WriteString(m.Text)
			}
			if !strings.Contains(text.String(), "OLD synthetic evidence") || !strings.Contains(text.String(), "NEW synthetic evidence") || len(req.Tools) != 0 {
				t.Error("synthesis lost canonical evidence or exposed tools")
			}
		}
		return ai.ChatResponse{Text: "jawaban"}, nil
	})
	catalog := tools.NewCatalog(nil, tools.CatalogOptions{SearchBackend: func(_ context.Context, query string) (string, error) {
		effects++
		if query == "old" {
			return oldEvidence, nil
		}
		return newEvidence, nil
	}})
	e := testEngine(t, p, catalog, testDB(t))
	_, err := e.RunTurn(context.Background(), TurnRequest{ChatJID: "prune@lid", SenderJID: "prune@lid", Text: "teliti topik ini"})
	if err != nil || effects != 2 || step != 4 {
		t.Fatalf("effects=%d completions=%d err=%v", effects, step, err)
	}
}

func TestAIParityGroupHistorySummaryAndCompactionProvenance(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(map[bool]string{false: "successful", true: "failed preserves rows"}[failed], func(t *testing.T) {
			db := testDB(t)
			const chat = "group-synthetic@g.us"
			var seed []store.AIMessage
			for i := 0; i < 8; i++ {
				seed = append(seed, store.AIMessage{SenderJID: []string{"a@lid", "b@lid"}[i%2], Role: "user", Content: "synthetic history", CreatedAt: int64(100 + i)})
			}
			if err := db.ReplaceCompactedHistory(context.Background(), chat, "prior durable summary", seed); err != nil {
				t.Fatal(err)
			}
			calls := 0
			p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
				calls++
				var content strings.Builder
				for _, m := range req.Messages {
					content.WriteString(m.Text)
				}
				if !strings.Contains(content.String(), "prior durable summary") || !strings.Contains(content.String(), `speaker "a@lid"`) || !strings.Contains(content.String(), `speaker "b@lid"`) {
					t.Error("summary or speaker attribution absent from provider context")
				}
				if calls == 1 {
					return ai.ChatResponse{Text: "jawaban"}, nil
				}
				if failed {
					return ai.ChatResponse{}, errors.New("synthetic summarizer failure")
				}
				return ai.ChatResponse{Text: "new durable summary", Usage: ai.TokenUsage{InputTokens: 8, OutputTokens: 2, TotalTokens: 10}}, nil
			})
			e := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
			e.Config.PELEnabled = false
			fc := &config.FileConfig{}
			fc.Cfg.AIConfig.CompactionTokenThreshold = 1
			fc.Cfg.AIConfig.MaxHistoryTokens = 1000
			fc.Cfg.AIConfig.RecentMessagesAfterCompact = 3
			e.ConfigMgr = config.NewManager(filepath.Join(t.TempDir(), "config.json"), fc)
			result, err := e.RunTurn(context.Background(), TurnRequest{ChatJID: chat, SenderJID: "c@lid", Text: "follow up", ToolContext: ai.ToolContext{IsGroup: true}})
			if err != nil {
				t.Fatal(err)
			}
			rows, err := db.ListAIMessages(context.Background(), chat, 0)
			if err != nil {
				t.Fatal(err)
			}
			summary, _, err := db.GetAIChatState(context.Background(), chat)
			wantCalls := 2
			if failed {
				wantCalls = 1 + len(e.compactionCandidateTiers())
			}
			if err != nil || calls != wantCalls {
				t.Fatalf("calls=%d want=%d err=%v", calls, wantCalls, err)
			}
			switch {
			case failed:
				if len(rows) != 10 || summary != "prior durable summary" || rows[0].SenderJID != "a@lid" {
					t.Fatal("failed compaction erased history, summary or attribution")
				}
			case len(rows) != 3 || rows[0].SenderJID != "b@lid" || rows[0].CreatedAt != 107 || !strings.Contains(summary, "new durable summary"):
				t.Fatal("successful compaction did not preserve retained sender/timestamp")
			case result.Usage.TotalTokens != 10:
				t.Fatal("compaction usage missing from turn total")
			}
		})
	}
}

func TestAIParitySanitizerKeepsCodeAndDropsThinking(t *testing.T) {
	const code = "```json\n{\"name\":\"example\",\"arguments\":{\"query\":\"literal **code**\"}}\n```"
	input := "<think>private deliberation</think>\n# Hasil\n**jawaban** &amp; fakta\n\n" + code
	got := SanitizeFinalReply(input)
	if strings.Contains(got, "private deliberation") || !strings.Contains(got, code) || !strings.Contains(got, "*jawaban* & fakta") || strings.Contains(got, "# Hasil") {
		t.Fatalf("sanitized prose/code mismatch: %q", got)
	}
	if got := SanitizeFinalReply("```json\n{\"name\":\"web_search\",\"arguments\":{\"query\":\"synthetic\"}}\n```"); got != "" {
		t.Fatalf("fenced tool handoff escaped sanitizer: %q", got)
	}
	if got := SanitizeFinalReply("Nilai `a ** b` dan **tebal**"); got != "Nilai `a ** b` dan *tebal*" {
		t.Fatalf("inline code changed: %q", got)
	}
}

func TestAIParitySanitizerThinkingAcrossCodeAndToolProtocols(t *testing.T) {
	for _, envelope := range [][2]string{{"<think>", "</think>"}, {"<|analysis|>", "<|end|>"}} {
		input := envelope[0] + "private before\n```text\nprivate inside code\n```\nprivate after" + envelope[1] + "\nJawaban publik."
		if got := SanitizeFinalReply(input); got != "Jawaban publik." {
			t.Fatalf("thinking envelope leaked: %q", got)
		}
	}
	for _, input := range []string{
		"```json\n{\"tool_calls\":[{\"name\":\"checklist\",\"arguments\":{\"action\":\"add\"}}]}\n```",
		"```JSON\n{\"tool_calls\":[{\"name\":\"future_tool\",\"arguments\":{}}]}\n```",
		"```json\n{\"name\":\"get_user_stats\",\"arguments\":{}}\n```",
	} {
		if got := SanitizeFinalReply(input); got != "" {
			t.Fatalf("structured tool protocol leaked: %q", got)
		}
	}
}

func TestAIParityGroupSpeakersReachEveryProviderPhaseWithoutSQLRewrite(t *testing.T) {
	const chat = "speakers-synthetic@g.us"
	for _, pelEnabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "planning and synthesis"}[pelEnabled], func(t *testing.T) {
			db := testDB(t)
			ctx := context.Background()
			for _, sender := range []string{"a@lid", "b@lid"} {
				if err := db.AppendAIMessage(ctx, chat, sender, "user", "same text", 3); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
				calls++
				var text strings.Builder
				for _, message := range req.Messages {
					text.WriteString(message.Text)
				}
				for _, sender := range []string{"a@lid", "b@lid", "c@lid"} {
					if !strings.Contains(text.String(), `speaker "`+sender+`"`) {
						t.Errorf("phase %d missing %s", calls, sender)
					}
				}
				if !strings.Contains(text.String(), `[display name "Cora"]`) {
					t.Errorf("phase %d missing current group name", calls)
				}
				if pelEnabled && calls == 1 {
					return ai.ChatResponse{Model: "fake", ToolCalls: []ai.ToolCall{{ID: "search", Name: "web_search", Arguments: json.RawMessage(`{"query":"synthetic"}`)}}}, nil
				}
				return ai.ChatResponse{Model: "fake", Text: "jawaban"}, nil
			})
			e := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{SearchBackend: func(context.Context, string) (string, error) {
				return "synthetic evidence", nil
			}}), db)
			e.Config.PELEnabled = pelEnabled
			if _, err := e.RunTurn(ctx, TurnRequest{ChatJID: chat, SenderJID: "c@lid", Text: "teliti topik ini", ToolContext: ai.ToolContext{IsGroup: true}, Turn: TurnContext{Profile: &composer.ProfileBlockInput{PushName: "Cora"}}}); err != nil {
				t.Fatal(err)
			}
			rows, err := db.ListAIMessages(ctx, chat, 0)
			if err != nil || len(rows) != 4 || rows[0].Content != "same text" || rows[1].Content != "same text" || rows[2].Content != "teliti topik ini" {
				t.Fatalf("provider attribution rewrote SQL rows: count=%d err=%v", len(rows), err)
			}
		})
	}
}
