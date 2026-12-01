package pel

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/compaction"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/store"
)

func isCompactionRequest(req ai.ChatRequest) bool {
	return len(req.Messages) > 0 && req.Messages[0].Role == ai.RoleSystem &&
		strings.Contains(req.Messages[0].Text, "Summarize this conversation")
}

func historyTestEngine(t *testing.T, p ai.Provider, db *store.DB, threshold, maxHistory, recent int) *Engine {
	t.Helper()
	e := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
	e.Config.PELEnabled = false
	fc := &config.FileConfig{}
	fc.Cfg.AIConfig.CompactionTokenThreshold = threshold
	fc.Cfg.AIConfig.MaxHistoryTokens = maxHistory
	fc.Cfg.AIConfig.RecentMessagesAfterCompact = recent
	e.ConfigMgr = config.NewManager(filepath.Join(t.TempDir(), "config.json"), fc)
	return e
}

func seedParityHistory(t *testing.T, db *store.DB, chat string, n int) {
	t.Helper()
	seed := make([]store.AIMessage, n)
	for i := range seed {
		seed[i] = store.AIMessage{
			SenderJID: []string{"a@lid", "b@lid"}[i%2],
			Role:      "user", Content: "synthetic history", CreatedAt: int64(100 + i),
		}
	}
	if err := db.ReplaceCompactedHistory(context.Background(), chat, "prior durable summary", seed); err != nil {
		t.Fatalf("seed history: %v", err)
	}
}

func TestAIParityHistoryRequestProjection(t *testing.T) {
	summary := "prior summary"
	history := []ai.Message{
		{Role: ai.RoleUser, Text: "old-one " + strings.Repeat("x", 4000)},
		{Role: ai.RoleAssistant, Text: "old-two " + strings.Repeat("y", 4000)},
		{Role: ai.RoleUser, Text: "newest question", ImageInputs: []ai.MediaPart{{URL: "https://image.example/current.png"}}},
	}
	got := projectHistoryForRequest(summary, history, 50)
	if len(got) != 3 || got[0].Text != historyTruncationMarker || got[1].Text != summary ||
		got[2].Text != "newest question" || len(got[2].ImageInputs) != 1 {
		t.Fatalf("projection = %+v, want marker+summary+current image", got)
	}
	if compaction.EstimateHistoryTokens(got) > 50 {
		t.Fatalf("projection over budget: %d tokens", compaction.EstimateHistoryTokens(got))
	}

	huge := projectHistoryForRequest("", []ai.Message{{Role: ai.RoleUser, Text: strings.Repeat("z", 100_000)}}, 100)
	if len(huge) != 1 || !strings.Contains(huge[0].Text, historyTruncationMarker) ||
		compaction.EstimateTokens(huge[0].Text) > 100 {
		t.Fatalf("huge row not bounded explicitly: len=%d tokens=%d", len(huge), compaction.EstimateTokens(huge[0].Text))
	}

	hugeSummary := projectHistoryForRequest(strings.Repeat("s", 10_000),
		[]ai.Message{{Role: ai.RoleUser, Text: "current"}}, 50)
	if len(hugeSummary) != 3 || hugeSummary[0].Text != historyTruncationMarker ||
		hugeSummary[2].Text != "current" {
		t.Fatalf("huge summary projection = %+v", hugeSummary)
	}
	if compaction.EstimateHistoryTokens(hugeSummary) > 50 {
		t.Fatalf("huge summary over budget: %d", compaction.EstimateHistoryTokens(hugeSummary))
	}

	speaker := projectHistoryForRequest("", []ai.Message{
		{Role: ai.RoleUser, Text: `[speaker "a@lid"]` + strings.Repeat("a", 1000)},
		{Role: ai.RoleUser, Text: `[speaker "b@lid"] current`},
	}, 30)
	if len(speaker) != 2 || !strings.Contains(speaker[1].Text, `[speaker "b@lid"]`) {
		t.Fatalf("speaker provenance lost: %+v", speaker)
	}
}

func TestAIParityHistoryLoadCapKeepsSQL(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	const chat = "cap@lid"
	seed := make([]store.AIMessage, historyLoadLimit+1)
	for i := range seed {
		seed[i] = store.AIMessage{SenderJID: "a@lid", Role: "user",
			Content: fmt.Sprintf("row-%03d", i), CreatedAt: int64(i)}
	}
	if err := db.ReplaceCompactedHistory(ctx, chat, "", seed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	e := &Engine{DB: db}
	rows, capped, err := e.loadBoundedHistory(ctx, chat)
	if err != nil || !capped || len(rows) != historyLoadLimit {
		t.Fatalf("capped load = len=%d capped=%v err=%v", len(rows), capped, err)
	}
	if rows[0].Content != "row-001" || rows[len(rows)-1].Content != "row-500" {
		t.Fatalf("capped slice wrong: first=%q last=%q", rows[0].Content, rows[len(rows)-1].Content)
	}

	if err := db.ReplaceCompactedHistory(ctx, chat, "", seed[1:]); err != nil {
		t.Fatalf("reseed: %v", err)
	}
	rows, capped, err = e.loadBoundedHistory(ctx, chat)
	if err != nil || capped || len(rows) != historyLoadLimit {
		t.Fatalf("exact load = len=%d capped=%v err=%v", len(rows), capped, err)
	}
}

func TestAIParityCompactionCappedPrefixCompacts(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	const chat = "capcompact@lid"
	seed := make([]store.AIMessage, historyLoadLimit+1)
	for i := range seed {
		seed[i] = store.AIMessage{SenderJID: "a@lid", Role: "user",
			Content: fmt.Sprintf("row-%03d", i), CreatedAt: int64(i)}
	}
	if err := db.ReplaceCompactedHistory(ctx, chat, "prior durable summary", seed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	calls := 0
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		if isCompactionRequest(req) {
			return ai.ChatResponse{Text: "new durable summary"}, nil
		}
		return ai.ChatResponse{Text: "jawaban"}, nil
	})
	e := historyTestEngine(t, p, db, 1, 1000, 25)
	if _, err := e.RunTurn(ctx, TurnRequest{ChatJID: chat, SenderJID: "c@lid", Text: "follow up"}); err != nil {
		t.Fatalf("run: %v", err)
	}
	rows, err := db.ListAIMessages(ctx, chat, 0)
	if err != nil || len(rows) != 25 || calls != 2 {
		t.Fatalf("rows=%d calls=%d err=%v, want recent 25 and direct+summary", len(rows), calls, err)
	}
	if rows[0].Content != "row-478" || rows[22].Content != "row-500" ||
		rows[23].Content != "follow up" || rows[24].Content != "jawaban" {
		t.Fatalf("prefix boundary wrong: first=%q 22=%q 23=%q last=%q",
			rows[0].Content, rows[22].Content, rows[23].Content, rows[24].Content)
	}
	summary, _, err := db.GetAIChatState(ctx, chat)
	if err != nil || !strings.Contains(summary, "new durable summary") {
		t.Fatalf("summary = %q err=%v", summary, err)
	}
}

func TestAIParityCompactionCappedPrefixFailurePreservesAll(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	const chat = "capfail@lid"
	seed := make([]store.AIMessage, historyLoadLimit+1)
	for i := range seed {
		seed[i] = store.AIMessage{SenderJID: "a@lid", Role: "user",
			Content: fmt.Sprintf("row-%03d", i), CreatedAt: int64(i)}
	}
	if err := db.ReplaceCompactedHistory(ctx, chat, "prior durable summary", seed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	calls := 0
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		if isCompactionRequest(req) {
			return ai.ChatResponse{}, errors.New("synthetic summarizer failure")
		}
		return ai.ChatResponse{Text: "jawaban"}, nil
	})
	e := historyTestEngine(t, p, db, 1, 1000, 25)
	if _, err := e.RunTurn(ctx, TurnRequest{ChatJID: chat, SenderJID: "c@lid", Text: "follow up"}); err != nil {
		t.Fatalf("run: %v", err)
	}
	rows, err := db.ListAIMessages(ctx, chat, 0)
	if err != nil || len(rows) != len(seed)+2 || calls != 4 {
		t.Fatalf("failed prefix compaction rows=%d calls=%d err=%v", len(rows), calls, err)
	}
	summary, _, err := db.GetAIChatState(ctx, chat)
	if err != nil || summary != "prior durable summary" {
		t.Fatalf("failed prefix compaction changed summary: %q err=%v", summary, err)
	}
}

func TestAIParityCompactionCappedPrefixOversizedPreserved(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	const chat = "capoversized@lid"
	seed := make([]store.AIMessage, historyLoadLimit+1)
	seed[0] = store.AIMessage{SenderJID: "a@lid", Role: "user",
		Content: strings.Repeat("x", 300_000), CreatedAt: 0}
	for i := 1; i < len(seed); i++ {
		seed[i] = store.AIMessage{SenderJID: "a@lid", Role: "user",
			Content: fmt.Sprintf("row-%03d", i), CreatedAt: int64(i)}
	}
	if err := db.ReplaceCompactedHistory(ctx, chat, "prior durable summary", seed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	calls := 0
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		if isCompactionRequest(req) {
			t.Error("oversized oldest row was summarized/deleted")
		}
		return ai.ChatResponse{Text: "jawaban"}, nil
	})
	e := historyTestEngine(t, p, db, 1, 1000, 25)
	if _, err := e.RunTurn(ctx, TurnRequest{ChatJID: chat, SenderJID: "c@lid", Text: "follow up"}); err != nil {
		t.Fatalf("run: %v", err)
	}
	rows, err := db.ListAIMessages(ctx, chat, 0)
	if err != nil || len(rows) != len(seed)+2 || calls != 1 {
		t.Fatalf("oversized prefix rows=%d calls=%d err=%v", len(rows), calls, err)
	}
	summary, _, err := db.GetAIChatState(ctx, chat)
	if err != nil || summary != "prior durable summary" {
		t.Fatalf("oversized prefix changed summary: %q err=%v", summary, err)
	}
}

func TestAIParityCompactionEmptySummaryFallsThrough(t *testing.T) {
	db := testDB(t)
	const chat = "emptysummary@lid"
	seedParityHistory(t, db, chat, 8)
	calls := 0
	var tiers []ai.ModelTier
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		if !isCompactionRequest(req) {
			return ai.ChatResponse{Text: "jawaban", Usage: ai.TokenUsage{TotalTokens: 1}}, nil
		}
		tiers = append(tiers, req.Tier)
		if req.FallbackTiers == nil || len(req.FallbackTiers) != 0 || req.MaxAttempts != 2 || req.Timeout != 60*time.Second {
			t.Errorf("candidate not pinned: %+v", req)
		}
		if req.Tier == ai.TierFast {
			return ai.ChatResponse{Text: "   ", Usage: ai.TokenUsage{InputTokens: 1, OutputTokens: 1, TotalTokens: 2}}, nil
		}
		return ai.ChatResponse{Text: "ringkasan baru", Usage: ai.TokenUsage{InputTokens: 2, OutputTokens: 3, TotalTokens: 5}}, nil
	})
	e := historyTestEngine(t, p, db, 1, 1000, 3)
	result, err := e.RunTurn(context.Background(), TurnRequest{ChatJID: chat, SenderJID: "c@lid", Text: "follow up"})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if calls != 3 || len(tiers) != 2 || tiers[0] != ai.TierFast || tiers[1] != ai.TierMain {
		t.Fatalf("calls=%d tiers=%v, want Fast empty then Main success", calls, tiers)
	}
	wantUsage := ai.TokenUsage{InputTokens: 3, OutputTokens: 4, TotalTokens: 8}
	if result.Usage != wantUsage {
		t.Fatalf("usage = %+v, want %+v (all observable successes)", result.Usage, wantUsage)
	}
	rows, err := db.ListAIMessages(context.Background(), chat, 0)
	if err != nil || len(rows) != 3 {
		t.Fatalf("compacted rows=%d err=%v, want recent 3", len(rows), err)
	}
	summary, _, err := db.GetAIChatState(context.Background(), chat)
	if err != nil || !strings.Contains(summary, "ringkasan baru") {
		t.Fatalf("summary = %q err=%v", summary, err)
	}
}

func TestAIParityCompactionCandidateAliasDedup(t *testing.T) {
	cases := []struct {
		name string
		env  config.Env
		want []ai.ModelTier
	}{
		{"distinct", config.Env{FastModel: "fast", Model: "main", FallbackModel: "fallback"},
			[]ai.ModelTier{ai.TierFast, ai.TierMain, ai.TierFallback}},
		{"same alias", config.Env{FastModel: "same", Model: "same", FallbackModel: "same"},
			[]ai.ModelTier{ai.TierFast}},
		{"main only", config.Env{Model: "main"},
			[]ai.ModelTier{ai.TierMain}},
		{"fallback only", config.Env{FallbackModel: "fallback"},
			[]ai.ModelTier{ai.TierFast}},
		{"empty test config", config.Env{},
			[]ai.ModelTier{ai.TierFast, ai.TierMain, ai.TierFallback}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := &Engine{Config: tc.env}
			got := e.compactionCandidateTiers()
			if len(got) != len(tc.want) {
				t.Fatalf("tiers = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("tiers = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestAIParityCompactionCooldownNoTimer(t *testing.T) {
	db := testDB(t)
	const chat = "cooldown@lid"
	seedParityHistory(t, db, chat, 8)
	fakeNow := time.Unix(1_700_000_000, 0)
	calls := 0
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		if isCompactionRequest(req) {
			return ai.ChatResponse{}, errors.New("synthetic summarizer failure")
		}
		return ai.ChatResponse{Text: "jawaban"}, nil
	})
	e := historyTestEngine(t, p, db, 1, 1000, 3)
	e.Now = func() time.Time { return fakeNow }
	run := func() {
		t.Helper()
		if _, err := e.RunTurn(context.Background(), TurnRequest{ChatJID: chat, SenderJID: "c@lid", Text: "follow up"}); err != nil {
			t.Fatalf("run: %v", err)
		}
	}
	run()
	first := calls // direct + three failed candidates
	if first != 4 {
		t.Fatalf("first compaction calls=%d, want 4", first)
	}
	run()
	if calls != first+1 {
		t.Fatalf("cooldown did not skip summarizer: calls=%d", calls)
	}
	afterSecond := calls
	fakeNow = fakeNow.Add(compactionCooldown + time.Second)
	run()
	if calls != afterSecond+4 {
		t.Fatalf("cooldown did not expire: calls=%d", calls)
	}
}

func TestAIParityCompactionCooldownBound(t *testing.T) {
	e := &Engine{}
	now := time.Unix(1_700_000_000, 0)
	for i := 0; i < maxCompactionCooldowns+25; i++ {
		if !e.beginCompactionAttempt(fmt.Sprintf("chat-%d", i), now) {
			t.Fatalf("first attempt rejected at %d", i)
		}
	}
	if len(e.compactionCooldown) != maxCompactionCooldowns {
		t.Fatalf("cooldown map = %d, want cap %d", len(e.compactionCooldown), maxCompactionCooldowns)
	}
}

func TestAIParityCompactionCanceledLeavesRows(t *testing.T) {
	db := testDB(t)
	const chat = "cancelcompact@lid"
	seedParityHistory(t, db, chat, 8)
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		if isCompactionRequest(req) {
			cancel()
			return ai.ChatResponse{}, context.Canceled
		}
		return ai.ChatResponse{Text: "jawaban"}, nil
	})
	e := historyTestEngine(t, p, db, 1, 1000, 3)
	if _, err := e.RunTurn(ctx, TurnRequest{ChatJID: chat, SenderJID: "c@lid", Text: "follow up"}); err != nil {
		t.Fatalf("run: %v", err)
	}
	rows, err := db.ListAIMessages(context.Background(), chat, 0)
	if err != nil || len(rows) != 10 || calls != 2 {
		t.Fatalf("canceled compaction rows=%d calls=%d err=%v, want 10/2", len(rows), calls, err)
	}
	summary, _, err := db.GetAIChatState(context.Background(), chat)
	if err != nil || summary != "prior durable summary" {
		t.Fatalf("canceled compaction changed summary: %q err=%v", summary, err)
	}
}
