package pel

// multitool_flow_test.go — the multi-tool loop contract.
//
// A terminal stage owns its own delivery, but it must not end the whole turn
// while the model already emitted more calls in the same batch. The turn ends
// when the batch is done, and only then is the next round decided: an explicit
// continue controls the NEXT round, a freshly produced image/video still opens
// one automatic handoff round, and a leftover artifact from an earlier stage
// never does.

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/store"
)

const multiToolChat = "62811@s.whatsapp.net"

// multiToolTurn wires one fake action backend plus a scripted provider and runs
// a single turn. It records the stages that actually ran and every provider
// request, so a test can assert the exact batch/round shape.
type multiToolTurn struct {
	t     *testing.T
	db    *store.DB
	steps []func(ai.ChatRequest) ai.ChatResponse
	ran   []string
	reqs  []ai.ChatRequest
}

func newMultiToolTurn(t *testing.T, steps ...func(ai.ChatRequest) ai.ChatResponse) *multiToolTurn {
	t.Helper()
	return &multiToolTurn{t: t, db: testDB(t), steps: steps}
}

func (m *multiToolTurn) catalog(fn func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error)) *tools.Catalog {
	return tools.NewCatalog(tools.NewCommandTools(func(ctx context.Context, tc ai.ToolContext, req actions.Request) (ai.ToolResult, error) {
		m.ran = append(m.ran, req.Source)
		return fn(ctx, tc, req)
	}), tools.CatalogOptions{})
}

func (m *multiToolTurn) run(catalog *tools.Catalog, text string) (TurnResult, error) {
	m.t.Helper()
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		m.reqs = append(m.reqs, req)
		i := len(m.reqs) - 1
		if i >= len(m.steps) {
			m.t.Fatalf("unexpected provider round %d (want at most %d)", i+1, len(m.steps))
		}
		return m.steps[i](req), nil
	})
	engine := testEngine(m.t, p, catalog, m.db)
	return engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: multiToolChat, SenderJID: multiToolChat, Text: text,
		ToolContext: ai.ToolContext{ChatJID: multiToolChat, SenderJID: multiToolChat},
	})
}

func (m *multiToolTurn) stages() string { return strings.Join(m.ran, ",") }

func (m *multiToolTurn) rows() []store.AIMessage {
	m.t.Helper()
	rows, err := m.db.ListAIMessages(context.Background(), multiToolChat, 0)
	if err != nil {
		m.t.Fatalf("ListAIMessages: %v", err)
	}
	return rows
}

// toolCall builds one model-emitted call with a valid JSON argument object.
func toolCall(id, name, args string) ai.ToolCall {
	return ai.ToolCall{ID: id, Name: name, Arguments: json.RawMessage(args)}
}

var multiToolHandleRe = regexp.MustCompile(`artifact:([A-Za-z0-9_-]+)`)

// lastArtifactHandle returns the newest handle exposed to the model, so a test
// can distinguish the current stage's output from an earlier one.
func lastArtifactHandle(msgs []ai.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if m := multiToolHandleRe.FindStringSubmatch(msgs[i].Text); m != nil {
			return m[1]
		}
	}
	return ""
}

// TestMultiToolTwoTerminalTasksRunInOneBatch: two distinct, successful,
// artifact-free terminal tasks emitted together both run in the SAME provider
// round; there is no extra completion, no second round, and the delivered
// outcome is persisted once.
func TestMultiToolTwoTerminalTasksRunInOneBatch(t *testing.T) {
	m := newMultiToolTurn(t,
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", ToolCalls: []ai.ToolCall{
				toolCall("1", "action_menu", `{}`),
				toolCall("2", "action_checklist", `{"action":"add","title":"Belanja","items":["beras"]}`),
			}}
		},
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", Text: "must not open another round"}
		},
	)
	catalog := m.catalog(func(_ context.Context, _ ai.ToolContext, req actions.Request) (ai.ToolResult, error) {
		return ai.ToolResult{Content: req.Source + " delivered"}, nil
	})
	res, err := m.run(catalog, "tampilkan menu terus simpan checklist belanja")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(m.reqs) != 1 {
		t.Fatalf("provider rounds=%d, want 1 (both tasks in one batch)", len(m.reqs))
	}
	if m.stages() != "menu,checklist" {
		t.Fatalf("stages ran=%q, want menu,checklist", m.stages())
	}
	if !res.Terminal || res.NoWork || res.ToolsInvoked != 2 {
		t.Fatalf("result=%+v, want terminal success with 2 tool invocations", res)
	}
	rows := m.rows()
	if len(rows) != 2 || rows[1].Role != "assistant" || strings.TrimSpace(rows[1].Content) == "" {
		t.Fatalf("rows=%d, want the user turn plus exactly one delivered summary: %+v", len(rows), rows)
	}
}

// TestMultiToolRoundTwoSystemRefreshedWithProducedMediaConsumer: when a produced
// image widens the offered set, the NEXT round's planning system prompt is
// re-rendered from the same frozen facts, so it lists the consumers it now
// offers. The refreshed prompt replaces the old system message (one system
// message, instructions intact), it is not appended as a duplicate.
func TestMultiToolRoundTwoSystemRefreshedWithProducedMediaConsumer(t *testing.T) {
	var roundTwo *ai.ChatRequest
	m := newMultiToolTurn(t,
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", ToolCalls: []ai.ToolCall{
				toolCall("1", "action_image_search", `{"source":"google","query":"sakura"}`),
			}}
		},
		func(req ai.ChatRequest) ai.ChatResponse {
			roundTwo = &req
			return ai.ChatResponse{Model: "test", Text: "ini gambarnya"}
		},
	)
	catalog := m.catalog(func(ctx context.Context, _ ai.ToolContext, req actions.Request) (ai.ToolResult, error) {
		reg, ok := ai.ArtifactRegistryFrom(ctx)
		if !ok {
			t.Fatal("backend saw no turn registry")
		}
		id, ok := reg.IssueMedia(ai.ArtifactImage, []byte("png-1"), "image/png", "searched image", time.Now())
		if !ok {
			t.Fatal("producer failed to issue image artifact")
		}
		return ai.ToolResult{Content: "image delivered", Artifacts: []ai.ArtifactRef{{ID: id}}}, nil
	})
	if _, err := m.run(catalog, "cari gambar sakura"); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if roundTwo == nil {
		t.Fatal("producer did not open the handoff round")
	}
	if !offeredTool(*roundTwo, "action_sticker") {
		t.Fatal("handoff round did not offer the media consumer")
	}
	var systems []string
	for _, msg := range roundTwo.Messages {
		if msg.Role == ai.RoleSystem {
			systems = append(systems, msg.Text)
		}
	}
	if len(systems) != 1 {
		t.Fatalf("system messages=%d, want exactly one refreshed prompt", len(systems))
	}
	// The planning prompt lists the offered tool NAMES, so a stale prompt would
	// hide the consumer this round can actually call.
	if !strings.Contains(systems[0], "- action_sticker:") {
		t.Fatalf("planning prompt does not list the newly offered consumer:\n%s", systems[0])
	}
	if strings.Count("\n"+systems[0], "\n[AVAILABLE TOOL CAPABILITIES]") != 1 ||
		strings.Count(systems[0], "[TOOLS YOU HAVE") != 1 || !strings.Contains(systems[0], "[TOOL USAGE]") {
		t.Fatalf("refreshed prompt duplicated or lost its instructions:\n%s", systems[0])
	}
}

// TestMultiToolAwaitingInputStopsBatchKeepsDelivery: a stage that already sent
// an interactive prompt waits for the user. Nothing after it may run, the prompt
// still counts as delivered work (no refund), and history keeps the earlier
// delivery plus a neutral pending line — never an executed claim.
func TestMultiToolAwaitingInputStopsBatchKeepsDelivery(t *testing.T) {
	m := newMultiToolTurn(t,
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", ToolCalls: []ai.ToolCall{
				toolCall("1", "action_text2img", `{"args":"a cat"}`),
				toolCall("2", "action_send_button", `{"msg":"mau lanjut?","buttons":[{"displayText":"Ya","id":"y"}]}`),
				toolCall("3", "action_menu", `{}`),
			}}
		},
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", Text: "must not open another round"}
		},
	)
	catalog := m.catalog(func(_ context.Context, _ ai.ToolContext, req actions.Request) (ai.ToolResult, error) {
		switch req.Source {
		case "text2img":
			return ai.ToolResult{Content: "image delivered"}, nil
		case "send_button":
			return ai.ToolResult{Content: "Output delivered: send_button", AwaitingInput: true}, nil
		}
		return ai.ToolResult{Content: "unexpected stage"}, nil
	})
	res, err := m.run(catalog, "bikin gambar terus tanya mau lanjut")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(m.reqs) != 1 {
		t.Fatalf("provider rounds=%d, want the single batch", len(m.reqs))
	}
	if m.stages() != "text2img,send_button" {
		t.Fatalf("stages ran=%q, want the delivery then the prompt only", m.stages())
	}
	if !res.Terminal || res.NoWork {
		t.Fatalf("result=%+v, want terminal success (the prompt is real work)", res)
	}
	rows := m.rows()
	if len(rows) != 3 {
		t.Fatalf("rows=%d, want user + delivered summary + pending note: %+v", len(rows), rows)
	}
	if rows[1].Content != "image delivered" {
		t.Fatalf("delivered summary = %q", rows[1].Content)
	}
	if !strings.Contains(rows[2].Content, "menunggu") || !strings.Contains(rows[2].Content, "belum dijalankan") {
		t.Fatalf("pending note = %q, want an explicit awaiting state", rows[2].Content)
	}
}

// TestMultiToolSearchEditStickerChainAcrossRounds: search -> imageedit ->
// sticker. The edit stage consumes a media artifact and produces a new image;
// that new image must still open the sticker handoff, and the sticker must
// consume the EDITED bytes, not the earlier search result.
func TestMultiToolSearchEditStickerChainAcrossRounds(t *testing.T) {
	m := newMultiToolTurn(t,
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", ToolCalls: []ai.ToolCall{
				toolCall("1", "action_image_search", `{"source":"google","query":"sakura"}`),
			}}
		},
		func(req ai.ChatRequest) ai.ChatResponse {
			handle := lastArtifactHandle(req.Messages)
			if handle == "" {
				t.Fatal("edit round did not see the searched handle")
			}
			args, _ := json.Marshal(map[string]string{"ref": "artifact:" + handle, "prompt": "anime style"})
			return ai.ChatResponse{Model: "test", ToolCalls: []ai.ToolCall{
				{ID: "2", Name: "action_imageedit", Arguments: args},
			}}
		},
		func(req ai.ChatRequest) ai.ChatResponse {
			if !offeredTool(req, "action_sticker") {
				t.Fatal("sticker consumer was not offered after the edited image")
			}
			handle := lastArtifactHandle(req.Messages)
			if handle == "" {
				t.Fatal("sticker round did not see the edited handle")
			}
			args, _ := json.Marshal(map[string]string{"ref": "artifact:" + handle})
			return ai.ChatResponse{Model: "test", ToolCalls: []ai.ToolCall{
				{ID: "3", Name: "action_sticker", Arguments: args},
			}}
		},
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", Text: "must not open another round"}
		},
	)
	catalog := m.catalog(func(ctx context.Context, _ ai.ToolContext, req actions.Request) (ai.ToolResult, error) {
		reg, ok := ai.ArtifactRegistryFrom(ctx)
		if !ok {
			t.Fatal("backend saw no turn registry")
		}
		switch req.Source {
		case "image_search":
			id, ok := reg.IssueMedia(ai.ArtifactImage, []byte("png-1"), "image/png", "searched image", time.Now())
			if !ok {
				t.Fatal("search stage failed to issue image artifact")
			}
			return ai.ToolResult{Content: "image delivered", Artifacts: []ai.ArtifactRef{{ID: id}}}, nil
		case "imageedit":
			art, ok := reg.Take(strings.TrimPrefix(req.Ref, "artifact:"), multiToolChat, multiToolChat, time.Now())
			if !ok || art.Kind != ai.ArtifactImage || string(art.Bytes) != "png-1" {
				t.Fatalf("edit stage did not consume the searched image: %+v ok=%v", art, ok)
			}
			id, ok := reg.IssueMedia(ai.ArtifactImage, []byte("png-2"), "image/png", "edited image", time.Now())
			if !ok {
				t.Fatal("edit stage failed to issue image artifact")
			}
			return ai.ToolResult{Content: "edited image delivered", Artifacts: []ai.ArtifactRef{{ID: id}}}, nil
		case "sticker":
			art, ok := reg.Take(strings.TrimPrefix(req.Ref, "artifact:"), multiToolChat, multiToolChat, time.Now())
			if !ok || string(art.Bytes) != "png-2" {
				t.Fatalf("sticker consumed %q, want the edited image", art.Bytes)
			}
			return ai.ToolResult{Content: "sticker delivered"}, nil
		}
		return ai.ToolResult{Content: "unexpected stage"}, nil
	})
	res, err := m.run(catalog, "cari gambar sakura lalu edit jadi anime terus jadiin stiker")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(m.reqs) != 3 {
		t.Fatalf("provider rounds=%d, want search, edit and sticker", len(m.reqs))
	}
	if m.stages() != "image_search,imageedit,sticker" {
		t.Fatalf("stages ran=%q, want image_search,imageedit,sticker", m.stages())
	}
	if !res.Terminal || res.NoWork {
		t.Fatalf("result=%+v, want terminal success", res)
	}
}

// TestMultiToolExplicitFalseKeepsSameBatchCalls: continue=false forbids a NEXT
// round after the producer, it does not cancel a consumer the model already
// emitted in the same batch.
func TestMultiToolExplicitFalseKeepsSameBatchCalls(t *testing.T) {
	m := newMultiToolTurn(t,
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", ToolCalls: []ai.ToolCall{
				toolCall("1", "action_text2img", `{"args":"a cat","continue":false}`),
				toolCall("2", "action_sticker", `{"ref":"prev"}`),
			}}
		},
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", Text: "must not open another round"}
		},
	)
	catalog := m.catalog(func(ctx context.Context, _ ai.ToolContext, req actions.Request) (ai.ToolResult, error) {
		reg, ok := ai.ArtifactRegistryFrom(ctx)
		if !ok {
			t.Fatal("backend saw no turn registry")
		}
		switch req.Source {
		case "text2img":
			id, ok := reg.IssueMedia(ai.ArtifactImage, []byte("png-1"), "image/png", "generated image", time.Now())
			if !ok {
				t.Fatal("producer failed to issue image artifact")
			}
			return ai.ToolResult{Content: "image delivered", Artifacts: []ai.ArtifactRef{{ID: id}}}, nil
		case "sticker":
			if _, ok := reg.TakeNewestMatching(multiToolChat, multiToolChat, time.Now(), func(k ai.ArtifactKind) bool {
				return k == ai.ArtifactImage
			}); !ok {
				t.Fatal("same-batch consumer saw no image handle")
			}
			return ai.ToolResult{Content: "sticker delivered"}, nil
		}
		return ai.ToolResult{Content: "unexpected stage"}, nil
	})
	res, err := m.run(catalog, "bikin gambar kucing terus jadiin stiker")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(m.reqs) != 1 {
		t.Fatalf("provider rounds=%d, want the single batch", len(m.reqs))
	}
	if m.stages() != "text2img,sticker" {
		t.Fatalf("stages ran=%q, want text2img,sticker", m.stages())
	}
	if !res.Terminal || res.NoWork {
		t.Fatalf("result=%+v, want terminal success", res)
	}
}

// TestMultiToolPlainTextAfterHandoffPersisted: a plain answer that follows an
// auto-opened handoff round is the final reply; it must be persisted as the
// assistant turn instead of being returned and dropped from history.
func TestMultiToolPlainTextAfterHandoffPersisted(t *testing.T) {
	m := newMultiToolTurn(t,
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", ToolCalls: []ai.ToolCall{
				toolCall("1", "action_text2img", `{"args":"a cat"}`),
			}}
		},
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", Text: "nih gambarnya"}
		},
	)
	catalog := m.catalog(func(ctx context.Context, _ ai.ToolContext, _ actions.Request) (ai.ToolResult, error) {
		reg, ok := ai.ArtifactRegistryFrom(ctx)
		if !ok {
			t.Fatal("backend saw no turn registry")
		}
		id, ok := reg.IssueMedia(ai.ArtifactImage, []byte("png-1"), "image/png", "generated image", time.Now())
		if !ok {
			t.Fatal("producer failed to issue image artifact")
		}
		return ai.ToolResult{Content: "image delivered", Artifacts: []ai.ArtifactRef{{ID: id}}}, nil
	})
	res, err := m.run(catalog, "bikin gambar kucing")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if res.Text != "nih gambarnya" {
		t.Fatalf("final text=%q", res.Text)
	}
	rows := m.rows()
	if len(rows) != 2 || rows[1].Role != "assistant" || rows[1].Content != "nih gambarnya" {
		t.Fatalf("rows=%+v, want the final plain answer persisted once", rows)
	}
}

// TestMultiToolFailureAfterSuccessSkipsTail: an earlier stage already delivered,
// so a failing tail must not be replayed, must not refund the committed turn as
// a no-work outcome, and the calls after it must not run.
func TestMultiToolFailureAfterSuccessSkipsTail(t *testing.T) {
	m := newMultiToolTurn(t,
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", ToolCalls: []ai.ToolCall{
				toolCall("1", "action_text2img", `{"args":"a cat"}`),
				toolCall("2", "action_checklist", `{"action":"add","title":"Belanja","items":["beras"]}`),
				toolCall("3", "action_menu", `{}`),
			}}
		},
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", Text: "must not open another round"}
		},
	)
	catalog := m.catalog(func(ctx context.Context, _ ai.ToolContext, req actions.Request) (ai.ToolResult, error) {
		switch req.Source {
		case "text2img":
			reg, _ := ai.ArtifactRegistryFrom(ctx)
			id, ok := reg.IssueMedia(ai.ArtifactImage, []byte("png-1"), "image/png", "generated image", time.Now())
			if !ok {
				t.Fatal("producer failed to issue image artifact")
			}
			return ai.ToolResult{Content: "image delivered", Artifacts: []ai.ArtifactRef{{ID: id}}}, nil
		case "checklist":
			return ai.ToolResult{Content: "checklist store unavailable"}, errors.New("child failed")
		}
		return ai.ToolResult{Content: "unexpected stage"}, nil
	})
	res, err := m.run(catalog, "bikin gambar lalu simpan checklist lalu tampilkan menu")
	if err == nil {
		t.Fatal("a real child failure must keep its cause")
	}
	if m.stages() != "text2img,checklist" {
		t.Fatalf("stages ran=%q, want the delivered stage then the failing tail only", m.stages())
	}
	if len(m.reqs) != 1 {
		t.Fatalf("provider rounds=%d, want 1 (no replay, no recovery round)", len(m.reqs))
	}
	if !res.Terminal || res.NoWork {
		t.Fatalf("result=%+v, want a terminal outcome that keeps the earlier delivery", res)
	}
}

// TestMultiToolAutoContinueOnlyNewStageArtifact: the automatic handoff looks at
// the artifact the CURRENT stage produced. An unused image left over from an
// earlier stage must not open one more round for an unrelated document stage.
func TestMultiToolAutoContinueOnlyNewStageArtifact(t *testing.T) {
	m := newMultiToolTurn(t,
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", ToolCalls: []ai.ToolCall{
				toolCall("1", "action_text2img", `{"args":"a cat","continue":true}`),
			}}
		},
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", ToolCalls: []ai.ToolCall{
				toolCall("2", "action_textdoc", `{"args":"isi dokumen"}`),
			}}
		},
	)
	catalog := m.catalog(func(ctx context.Context, _ ai.ToolContext, req actions.Request) (ai.ToolResult, error) {
		reg, ok := ai.ArtifactRegistryFrom(ctx)
		if !ok {
			t.Fatal("backend saw no turn registry")
		}
		switch req.Source {
		case "text2img":
			id, ok := reg.IssueMedia(ai.ArtifactImage, []byte("png-1"), "image/png", "generated image", time.Now())
			if !ok {
				t.Fatal("producer failed to issue image artifact")
			}
			return ai.ToolResult{Content: "image delivered", Artifacts: []ai.ArtifactRef{{ID: id}}}, nil
		case "textdoc":
			id, ok := reg.IssueMedia(ai.ArtifactDocument, []byte("%PDF-1.4"), "application/pdf", "document", time.Now())
			if !ok {
				t.Fatal("document stage failed to issue its artifact")
			}
			return ai.ToolResult{Content: "document delivered", Artifacts: []ai.ArtifactRef{{ID: id}}}, nil
		}
		return ai.ToolResult{Content: "unexpected stage"}, nil
	})
	res, err := m.run(catalog, "bikin gambar kucing terus bikin dokumen")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(m.reqs) != 2 {
		t.Fatalf("provider rounds=%d, want 2 (no round from the leftover image)", len(m.reqs))
	}
	if m.stages() != "text2img,textdoc" {
		t.Fatalf("stages ran=%q, want text2img,textdoc", m.stages())
	}
	if !res.Terminal || res.NoWork {
		t.Fatalf("result=%+v, want terminal success", res)
	}
}

// TestMultiToolDuplicateTerminalActionNotReExecuted: a duplicate of an accepted
// terminal call is neither executed again nor turned into a redundant provider
// round just to say it was already sent.
func TestMultiToolDuplicateTerminalActionNotReExecuted(t *testing.T) {
	m := newMultiToolTurn(t,
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", ToolCalls: []ai.ToolCall{
				toolCall("1", "action_text2img", `{"args":"a cat"}`),
				toolCall("2", "action_text2img", `{"args":"a cat"}`),
			}}
		},
		func(ai.ChatRequest) ai.ChatResponse {
			return ai.ChatResponse{Model: "test", Text: "must not open another round"}
		},
	)
	catalog := m.catalog(func(_ context.Context, _ ai.ToolContext, _ actions.Request) (ai.ToolResult, error) {
		return ai.ToolResult{Content: "image delivered"}, nil
	})
	res, err := m.run(catalog, "bikin gambar kucing")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(m.reqs) != 1 || len(m.ran) != 1 {
		t.Fatalf("provider rounds=%d stages=%d, want one accepted call and no extra round", len(m.reqs), len(m.ran))
	}
	if !res.Terminal || res.NoWork {
		t.Fatalf("result=%+v, want terminal success", res)
	}
	rows := m.rows()
	if len(rows) != 2 {
		t.Fatalf("rows=%d, want the user turn plus one delivered summary", len(rows))
	}
}
