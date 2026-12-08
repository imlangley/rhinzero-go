// settings_ai_tuning_test.go — W6 regressions for the owner-only live AI
// tuning controls. Every value ID is taken from the emitted native list and fed
// back through ingest + the real Dispatcher; only then is the stored config and
// the next PEL turn checked. No provider, WhatsApp or network is involved.
package commands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

type setTuningHarness struct {
	h    *harness
	d    *dispatch.Dispatcher
	sent []*waE2E.Message
}

func newSetTuningHarness(t *testing.T) *setTuningHarness {
	t.Helper()
	h := newHarness(t)
	sh := &setTuningHarness{h: h}
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sh.sent = append(sh.sent, msg)
		return nil
	})
	sh.d = &dispatch.Dispatcher{
		Router: h.router, Credits: h.deps.Credits, DB: h.db,
		Deduper:       ingest.NewDeduper(0, 0, 0),
		Reply:         h.msgr,
		Owner:         func(jid, _ string) bool { return jid == ownerJID },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	return sh
}

func (sh *setTuningHarness) command(t *testing.T, msgID, sender, cmd string, args ...string) dispatch.Result {
	t.Helper()
	env := uxEnvelope(cmd, args...)
	env.MessageID, env.SenderJID, env.Prefix = msgID, sender, "."
	return sh.d.Dispatch(context.Background(), env, time.Now())
}

// tap routes a captured outbound ID back through the real inbound parser, the
// same path a phone tap takes.
func (sh *setTuningHarness) tap(t *testing.T, msgID, id, sender string) dispatch.Result {
	t.Helper()
	env, decision, reason := ingest.Normalize(personalListTapEventFrom(msgID, id, sender, false), ingest.NormalizeOptions{})
	if decision != ingest.DecisionNext {
		t.Fatalf("tap %q: decision=%v reason=%q", id, decision, reason)
	}
	return sh.d.Dispatch(context.Background(), env, time.Now())
}

func (sh *setTuningHarness) lastRowIDs(t *testing.T) []string {
	t.Helper()
	if len(sh.sent) == 0 {
		t.Fatal("no outbound native list")
	}
	return nativeListRowIDs(t, sh.sent[len(sh.sent)-1])
}

func (sh *setTuningHarness) lastReply(t *testing.T) string {
	t.Helper()
	if len(sh.h.msgr.replies) == 0 {
		t.Fatal("no reply")
	}
	return sh.h.msgr.replies[len(sh.h.msgr.replies)-1]
}

// rowID finds one emitted row by its command suffix, never by a guessed prefix.
func rowID(t *testing.T, rows []string, suffix string) string {
	t.Helper()
	for _, id := range rows {
		if strings.HasSuffix(id, suffix) {
			return id
		}
	}
	t.Fatalf("no row ending in %q among %v", suffix, rows)
	return ""
}

func aiTuningSnapshot(cfg *config.RuntimeCfg, key string) int {
	a := cfg.AIConfig
	switch key {
	case "max_tool_rounds":
		return a.MaxToolRounds
	case "compaction_token_threshold":
		return a.CompactionTokenThreshold
	case "max_history_tokens":
		return a.MaxHistoryTokens
	case "recent_messages_after_compact":
		return a.RecentMessagesAfterCompact
	}
	return -1
}

// seedConfigExtras writes unknown root/cfg keys into the live config file and
// reloads the manager, so a later .set must carry them through its atomic save.
func seedConfigExtras(t *testing.T, sh *setTuningHarness) {
	t.Helper()
	path := filepath.Join(sh.h.cfgDir, "config.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc["future_root"] = json.RawMessage(`"keep-root"`)
	var cfgObj map[string]json.RawMessage
	if err := json.Unmarshal(doc["cfg"], &cfgObj); err != nil {
		t.Fatal(err)
	}
	cfgObj["future_cfg"] = json.RawMessage(`{"keep":true}`)
	cfgRaw, err := json.Marshal(cfgObj)
	if err != nil {
		t.Fatal(err)
	}
	doc["cfg"] = cfgRaw
	out, err := json.MarshalIndent(doc, "", "    ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, _, err := config.LoadFileWithRecovery(path)
	if err != nil {
		t.Fatal(err)
	}
	sh.h.cfg = config.NewManager(path, loaded)
	sh.h.deps.Config = sh.h.cfg
}

func assertExtrasSurvived(t *testing.T, sh *setTuningHarness) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(sh.h.cfgDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if string(doc["future_root"]) != `"keep-root"` {
		t.Fatalf("unknown root key lost: %s", doc["future_root"])
	}
	var cfgObj map[string]json.RawMessage
	if err := json.Unmarshal(doc["cfg"], &cfgObj); err != nil {
		t.Fatal(err)
	}
	var extra struct {
		Keep bool `json:"keep"`
	}
	if err := json.Unmarshal(cfgObj["future_cfg"], &extra); err != nil || !extra.Keep {
		t.Fatalf("unknown cfg key lost: %s", cfgObj["future_cfg"])
	}
}

func TestSetAITuningTapsPersistAcrossSnapshotAndFile(t *testing.T) {
	cases := []struct {
		key, value string
		want       int
	}{
		{"max_tool_rounds", "8", 8},
		{"compaction_token_threshold", "16000", 16000},
		{"max_history_tokens", "5000", 5000},
		{"recent_messages_after_compact", "10", 10},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			sh := newSetTuningHarness(t)
			seedConfigExtras(t, sh)

			if got := sh.command(t, "tune-cat-"+tc.key, ownerJID, "set", "ai"); got != dispatch.ResultOK {
				t.Fatalf(".set ai = %v", got)
			}
			if len(sh.sent) != 1 || len(sh.h.msgr.replies) != 0 {
				t.Fatalf("category delivery interactive=%d text=%d", len(sh.sent), len(sh.h.msgr.replies))
			}
			if body := nativeBody(t, sh.sent[0]); !strings.Contains(body, "giliran AI berikutnya") || !strings.Contains(body, "environment tidak berubah") {
				t.Fatalf("category body hid the restart boundary: %q", body)
			}
			entry := rowID(t, sh.lastRowIDs(t), "set "+tc.key)

			if got := sh.tap(t, "tune-pick-"+tc.key, entry, ownerJID); got != dispatch.ResultOK {
				t.Fatalf("category tap = %v", got)
			}
			if len(sh.sent) != 2 || len(sh.h.msgr.replies) != 0 {
				t.Fatalf("picker delivery interactive=%d text=%d", len(sh.sent), len(sh.h.msgr.replies))
			}
			rows := sh.lastRowIDs(t)
			valueRow := rowID(t, rows, "set "+tc.key+" "+tc.value)
			rowID(t, rows, "set "+tc.key+" 0") // explicit default reset
			rowID(t, rows, "set ai")           // cancel back to the category
			if body := nativeBody(t, sh.sent[1]); !strings.Contains(body, "0 = default") {
				t.Fatalf("picker body hid the reset contract: %q", body)
			}

			if got := sh.tap(t, "tune-apply-"+tc.key, valueRow, ownerJID); got != dispatch.ResultOK {
				t.Fatalf("value tap = %v", got)
			}
			if len(sh.sent) != 2 {
				t.Fatalf("value tap sent %d extra interactive messages", len(sh.sent)-2)
			}
			if reply := sh.lastReply(t); !strings.Contains(reply, tc.value) {
				t.Fatalf("saved value reply = %q", reply)
			}
			if got := aiTuningSnapshot(&sh.h.cfg.Snapshot().Cfg, tc.key); got != tc.want {
				t.Fatalf("live %s = %d, want %d", tc.key, got, tc.want)
			}
			loaded, _, err := config.LoadFileWithRecovery(filepath.Join(sh.h.cfgDir, "config.json"))
			if err != nil {
				t.Fatal(err)
			}
			if got := aiTuningSnapshot(&loaded.Cfg, tc.key); got != tc.want {
				t.Fatalf("persisted %s = %d, want %d", tc.key, got, tc.want)
			}
			assertExtrasSurvived(t, sh)
		})
	}
}

func TestSetAITuningInvalidCancelDefaultOwnerAndRollback(t *testing.T) {
	sh := newSetTuningHarness(t)
	if got := sh.command(t, "tune-seed", ownerJID, "set", "max_tool_rounds", "8"); got != dispatch.ResultOK {
		t.Fatalf("seed = %v", got)
	}
	before := len(sh.h.msgr.replies)
	if got := sh.command(t, "tune-bad", ownerJID, "set", "max_tool_rounds", "99999"); got != dispatch.ResultOK {
		t.Fatalf("invalid value = %v", got)
	}
	if len(sh.h.msgr.replies) != before+1 {
		t.Fatalf("invalid value sent %d replies, want one hint", len(sh.h.msgr.replies)-before)
	}
	if hint := sh.lastReply(t); !strings.Contains(hint, "3") || !strings.Contains(hint, "40") {
		t.Fatalf("invalid value hint = %q", hint)
	}
	if got := sh.h.cfg.Snapshot().Cfg.AIConfig.MaxToolRounds; got != 8 {
		t.Fatalf("invalid value changed live rounds to %d", got)
	}

	// A cancel tap only navigates: no config write and no text reply.
	if got := sh.command(t, "tune-open", ownerJID, "set", "max_tool_rounds"); got != dispatch.ResultOK {
		t.Fatalf("open picker = %v", got)
	}
	back := rowID(t, sh.lastRowIDs(t), "set ai")
	replies := len(sh.h.msgr.replies)
	sends := len(sh.sent)
	if got := sh.tap(t, "tune-cancel", back, ownerJID); got != dispatch.ResultOK {
		t.Fatalf("cancel tap = %v", got)
	}
	if len(sh.sent) != sends+1 || len(sh.h.msgr.replies) != replies {
		t.Fatalf("cancel delivery interactive=%d text=%d, want one list and no text", len(sh.sent)-sends, len(sh.h.msgr.replies)-replies)
	}
	if got := sh.h.cfg.Snapshot().Cfg.AIConfig.MaxToolRounds; got != 8 {
		t.Fatalf("cancel changed rounds to %d", got)
	}

	// 0 restores the consumer fallback without deleting the JSON key.
	if got := sh.command(t, "tune-zero", ownerJID, "set", "max_tool_rounds", "0"); got != dispatch.ResultOK {
		t.Fatalf("default reset = %v", got)
	}
	if got := sh.h.cfg.Snapshot().Cfg.AIConfig.MaxToolRounds; got != 0 {
		t.Fatalf("default reset left rounds at %d", got)
	}
	if reply := sh.lastReply(t); !strings.Contains(reply, "Default (env)") {
		t.Fatalf("default reset reply = %q", reply)
	}

	// A non-owner tap is rejected by the existing .set guard before the handler.
	replies = len(sh.h.msgr.replies)
	sends = len(sh.sent)
	if got := sh.tap(t, "tune-deny", ".set max_history_tokens 5000", userJID); got != dispatch.ResultGuardRejected {
		t.Fatalf("non-owner tuning = %v", got)
	}
	if len(sh.sent) != sends || len(sh.h.msgr.replies) != replies+1 {
		t.Fatalf("guard delivery interactive=%d text=%d, want no list and one denial", len(sh.sent)-sends, len(sh.h.msgr.replies)-replies)
	}
	if got := sh.h.cfg.Snapshot().Cfg.AIConfig.MaxHistoryTokens; got != 0 {
		t.Fatalf("denied tap changed history tokens to %d", got)
	}
	if !strings.Contains(sh.lastReply(t), "khusus owner") {
		t.Fatalf("denial reply = %q", sh.lastReply(t))
	}

	// A failed atomic save never publishes the candidate snapshot.
	if err := sh.h.cfg.Update(func(fc *config.FileConfig) error {
		fc.Cfg.AIConfig.MaxToolRounds = 8
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	broken := config.NewManager(filepath.Join(sh.h.cfgDir, "missing-dir", "config.json"), sh.h.cfg.Snapshot())
	sh.h.deps.Config = broken
	savedBefore, _, err := config.LoadFileWithRecovery(filepath.Join(sh.h.cfgDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := sh.command(t, "tune-rollback", ownerJID, "set", "max_tool_rounds", "15"); got != dispatch.ResultFailed {
		t.Fatalf("failed save = %v", got)
	}
	if got := sh.h.cfg.Snapshot().Cfg.AIConfig.MaxToolRounds; got != 8 {
		t.Fatalf("failed save published %d", got)
	}
	savedAfter, _, err := config.LoadFileWithRecovery(filepath.Join(sh.h.cfgDir, "config.json"))
	if err != nil || savedAfter.Cfg.AIConfig.MaxToolRounds != savedBefore.Cfg.AIConfig.MaxToolRounds {
		t.Fatalf("failed save rewrote file: %d -> %d, err=%v", savedBefore.Cfg.AIConfig.MaxToolRounds, savedAfter.Cfg.AIConfig.MaxToolRounds, err)
	}
}

type aiTuningProvider struct {
	requests []ai.ChatRequest
}

func (p *aiTuningProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	p.requests = append(p.requests, req)
	if req.Tier == ai.TierMain && len(req.Tools) == 0 {
		return ai.ChatResponse{Text: "jawaban"}, nil
	}
	arg, _ := json.Marshal(map[string]string{"query": "q"})
	return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: "call", Name: "web_search", Arguments: arg}}}, nil
}

// TestSetAITuningDrivesNextTurn proves the published values reach the actual
// PEL consumer on the following turn: tool rounds are limited by the saved
// value and the projected history honors the saved hard cap. Existing pel
// tests cover the threshold/recent fields from the same snapshot; no claim is
// made here about an in-flight turn changing mid-loop.
func TestSetAITuningDrivesNextTurn(t *testing.T) {
	sh := newSetTuningHarness(t)
	const chat = "tune-consumer@lid"
	oldText := strings.Repeat("LAMA", 15_000) // ~15k tokens > the saved 5k cap
	if err := sh.h.db.AppendAIMessage(context.Background(), chat, ownerJID, "user", oldText, 15_000); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ key, value string }{
		{"max_tool_rounds", "3"},
		{"max_history_tokens", "5000"},
	} {
		if got := sh.command(t, "consumer-open-"+tc.key, ownerJID, "set", tc.key); got != dispatch.ResultOK {
			t.Fatalf("open %s = %v", tc.key, got)
		}
		row := rowID(t, sh.lastRowIDs(t), "set "+tc.key+" "+tc.value)
		if got := sh.tap(t, "consumer-apply-"+tc.key, row, ownerJID); got != dispatch.ResultOK {
			t.Fatalf("apply %s = %v", tc.key, got)
		}
	}

	provider := &aiTuningProvider{}
	e := &pel.Engine{
		Provider:  provider,
		Tools:     tools.NewCatalog(nil, tools.CatalogOptions{SearchBackend: func(context.Context, string) (string, error) { return "evidence", nil }}),
		DB:        sh.h.db,
		ConfigMgr: sh.h.cfg,
		Config:    config.Env{PELEnabled: true, MaxTokens: 512, MaxToolRounds: 24},
	}
	result, err := e.RunTurn(context.Background(), pel.TurnRequest{ChatJID: chat, SenderJID: ownerJID, Text: "teliti pertanyaan"})
	if err != nil {
		t.Fatal(err)
	}
	if result.ToolRounds != 3 {
		t.Fatalf("next turn tool rounds = %d, want saved 3", result.ToolRounds)
	}
	if len(provider.requests) == 0 {
		t.Fatal("provider saw no request")
	}
	joined := ""
	for _, m := range provider.requests[0].Messages {
		joined += m.Text + "\n"
	}
	if strings.Contains(joined, oldText[:64]) {
		t.Fatal("saved 5k history cap did not trim the old turn")
	}
	if !strings.Contains(joined, "[...riwayat lama dipotong dari konteks permintaan...]") {
		t.Fatalf("trimmed history carried no explicit marker: %q", joined[:min(len(joined), 400)])
	}
}
