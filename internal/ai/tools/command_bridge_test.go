package tools

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
)

func newActionCatalog(t *testing.T, backend func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error)) *Catalog {
	t.Helper()
	return NewCatalog(NewCommandTools(backend), CatalogOptions{})
}

func availableNames(c *Catalog, tc ai.ToolContext) map[string]bool {
	out := map[string]bool{}
	for _, spec := range c.AvailableTools(tc) {
		out[spec.Name] = true
	}
	return out
}

func TestAIParityCommandBridgeNilBackendOffersNothing(t *testing.T) {
	if got := NewCommandTools(nil); got != nil {
		t.Fatalf("NewCommandTools(nil) = %d tools, want nil", len(got))
	}
}

func TestAIParityCommandBridgeManifestTools(t *testing.T) {
	tools := NewCommandTools(func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
		return ai.ToolResult{Content: "ok"}, nil
	})
	// 73 source actions (76 minus the removed Vimeo/Dailymotion/Twitch URL
	// rules) minus native memory_save and 8 inventory-only rows; pinsticker is
	// offered now (v1 command promoted to a model tool).
	if len(tools) != 64 {
		t.Fatalf("tools = %d, want 64", len(tools))
	}
	seen := map[string]bool{}
	for _, tool := range tools {
		spec := tool.Spec()
		if !strings.HasPrefix(spec.Name, "action_") {
			t.Errorf("tool %q lacks action_ prefix", spec.Name)
		}
		if seen[spec.Name] {
			t.Errorf("duplicate tool %q", spec.Name)
		}
		seen[spec.Name] = true
		wantMax := 1
		if slices.Contains([]string{"action_googleimage", "action_pinterest", "action_pinterestvideo", "action_safebooru", "action_danbooru", "action_waifu", "action_neko", "action_openimg", "action_pixiv_safe", "action_pixiv_nsfw", "action_sticker", "action_smeme", "action_pinsticker"}, spec.Name) {
			wantMax = 2
		}
		if spec.MaxSuccessPerTurn != wantMax {
			t.Errorf("%s MaxSuccessPerTurn = %d, want %d", spec.Name, spec.MaxSuccessPerTurn, wantMax)
		}
		if !json.Valid(spec.Parameters) {
			t.Errorf("%s parameters invalid", spec.Name)
		}
	}
	for _, absent := range []string{
		"action_memory_save",
		"action_getchid", "action_hextorgba", "action_rgbatohex",
		"action_profile", "action_stats", "action_reactionmenu", "action_infogc", "action_afk",
	} {
		if seen[absent] {
			t.Errorf("%s must not be a wrapper tool", absent)
		}
	}
	for _, present := range []string{"action_setdesc", "action_setname", "action_voice", "action_voice_limit"} {
		if !seen[present] {
			t.Errorf("%s must be a wrapper tool", present)
		}
	}
	for _, forbidden := range []string{"rhin", "autoai", "aichat", "resetaichat"} {
		if seen[forbidden] {
			t.Errorf("recursive tool %q exposed", forbidden)
		}
	}
}

func TestAIParityCommandBridgeEligibilityAvailableAndExecute(t *testing.T) {
	calls := 0
	var got actions.Request
	c := newActionCatalog(t, func(_ context.Context, _ ai.ToolContext, req actions.Request) (ai.ToolResult, error) {
		calls++
		got = req
		return ai.ToolResult{Content: "done"}, nil
	})

	base := ai.ToolContext{ChatJID: "6281@s.whatsapp.net", SenderJID: "6281@s.whatsapp.net"}
	names := availableNames(c, base)
	if !names["action_imageedit"] {
		t.Error("imageedit must be visible for planning before its media is prepared")
	}
	if !names["action_text2img"] || !names["action_menu"] {
		t.Error("general actions missing from offer")
	}
	if !names["action_voice"] || names["action_voice_limit"] {
		t.Error("voice/voice_limit must be mutually exclusive without a limit")
	}
	if names["action_profile"] {
		t.Error("inventory-only declarations must not be offered")
	}
	if !names["action_pinsticker"] {
		t.Error("pinsticker must be offered: it is the one-call Pinterest search->sticker tool")
	}
	voiceLimit := base
	voiceLimit.VoiceLimitHit = true
	names = availableNames(c, voiceLimit)
	if names["action_voice"] || !names["action_voice_limit"] {
		t.Error("voice/voice_limit must flip when the trusted limit is hit")
	}
	imageTC := base
	imageTC.MediaKind = "image"
	names = availableNames(c, imageTC)
	if !names["action_imageedit"] || !names["action_sticker"] {
		t.Error("image actions missing for image context")
	}
	videoTC := base
	videoTC.MediaKind = "video"
	names = availableNames(c, videoTC)
	if !names["action_videoenhance"] || !names["action_soundsticker"] {
		t.Error("video actions missing for video context")
	}
	if !names["action_docask"] {
		t.Error("docask must be visible for planning before its PDF is prepared")
	}
	pdfTC := base
	pdfTC.MediaKind = "pdf"
	if !availableNames(c, pdfTC)["action_docask"] {
		t.Error("docask missing for PDF context")
	}
	urlTC := base
	urlTC.HasURL = true
	if !availableNames(c, urlTC)["action_ytdlp"] {
		t.Error("ytdlp missing for URL context")
	}
	groupAdmin := base
	groupAdmin.IsGroup, groupAdmin.IsBotAdmin, groupAdmin.IsAdmin = true, true, true
	if !availableNames(c, groupAdmin)["action_kick"] {
		t.Error("kick missing for admin+botadmin")
	}
	if availableNames(c, base)["action_kick"] {
		t.Error("kick offered outside group admin")
	}
	// A role revoked between offer and execution must fail the recheck.
	if _, err := c.ExecuteCall(context.Background(), base, NewTurnState(), ai.ToolCall{
		Name: "action_kick", Arguments: json.RawMessage(`{"target":"628111111111"}`),
	}); !errors.Is(err, ErrToolNotAllowed) {
		t.Fatalf("revoked-role execute err = %v, want ErrToolNotAllowed", err)
	}
	if calls != 0 {
		t.Fatalf("backend called %d times for revoked role", calls)
	}

	// Execution rechecks the same eligibility, not just the offer list.
	state := NewTurnState()
	_, err := c.ExecuteCall(context.Background(), videoTC, state, ai.ToolCall{
		Name: "action_imageedit", Arguments: json.RawMessage(`{"prompt":"x"}`),
	})
	if !errors.Is(err, ErrToolNotAllowed) {
		t.Fatalf("ineligible execute err = %v, want ErrToolNotAllowed", err)
	}
	if calls != 0 {
		t.Fatalf("backend called %d times for ineligible action", calls)
	}

	result, err := c.ExecuteCall(context.Background(), imageTC, state, ai.ToolCall{
		Name: "action_imageedit", Arguments: json.RawMessage(`{"prompt":"make anime","confidence":0.8}`),
	})
	if err != nil || result.IsError {
		t.Fatalf("eligible execute = %+v, %v", result, err)
	}
	if calls != 1 || got.Command != "imageedit" || got.RawArgs != "make anime" {
		t.Fatalf("backend got calls=%d req=%+v", calls, got)
	}
	if !result.Terminal {
		t.Error("successful action result must be terminal")
	}
}

func TestAIParityCommandBridgeStrictArgs(t *testing.T) {
	calls := 0
	c := newActionCatalog(t, func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
		calls++
		return ai.ToolResult{Content: "ok"}, nil
	})
	tc := ai.ToolContext{ChatJID: "6281@s.whatsapp.net", SenderJID: "6281@s.whatsapp.net"}
	result, err := c.ExecuteCall(context.Background(), tc, NewTurnState(), ai.ToolCall{
		Name: "action_pinterest", Arguments: json.RawMessage(`{"query":"x","jid":"6281@s.whatsapp.net"}`),
	})
	if err != nil {
		t.Fatalf("invalid args must return nil error, got %v", err)
	}
	// Malformed args are a recoverable, NON-terminal schema error so PEL can
	// offer one corrected call. NoWork marks the case; it is only refunded on a
	// Terminal result.
	if !result.IsError || result.Terminal || !result.NoWork {
		t.Fatalf("unknown field result = %+v", result)
	}
	if calls != 0 {
		t.Fatalf("backend called for invalid args")
	}
	if result.Content != invalidActionHint {
		t.Errorf("content = %q, want safe hint", result.Content)
	}
	for _, leaked := range []string{"unknown field", "jid", "6281", "query"} {
		if strings.Contains(result.Content, leaked) {
			t.Errorf("content leaked %q: %q", leaked, result.Content)
		}
	}
}

func TestAIParityCommandBridgeCorrectedArgsNotDeduped(t *testing.T) {
	calls := 0
	c := newActionCatalog(t, func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
		calls++
		return ai.ToolResult{Content: "ok"}, nil
	})
	tc := ai.ToolContext{ChatJID: "6281@s.whatsapp.net", SenderJID: "6281@s.whatsapp.net"}
	state := NewTurnState()

	// Malformed args (unknown field) must not be cached as a successful call and
	// must not reach the backend.
	bad, err := c.ExecuteCall(context.Background(), tc, state, ai.ToolCall{
		Name: "action_pinterest", Arguments: json.RawMessage(`{"query":"x","jid":"6281@s.whatsapp.net"}`),
	})
	if err != nil || !bad.IsError || bad.Terminal {
		t.Fatalf("malformed = %+v, %v", bad, err)
	}
	if calls != 0 {
		t.Fatalf("backend called %d times for malformed args", calls)
	}

	// The corrected call with the SAME tool and query but valid fields must be
	// allowed (dedupe key differs, malformed never marked seen).
	good, err := c.ExecuteCall(context.Background(), tc, state, ai.ToolCall{
		Name: "action_pinterest", Arguments: json.RawMessage(`{"query":"x"}`),
	})
	if err != nil || good.IsError {
		t.Fatalf("corrected = %+v, %v", good, err)
	}
	if calls != 1 {
		t.Fatalf("backend calls = %d, want 1", calls)
	}
}

func TestAIParityCommandBridgeBackendErrorPreservesTerminal(t *testing.T) {
	sentinel := errors.New("send failed")
	c := newActionCatalog(t, func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
		return ai.ToolResult{Content: "ambiguous send", IsError: true, NoWork: true}, sentinel
	})
	tc := ai.ToolContext{ChatJID: "6281@s.whatsapp.net", SenderJID: "6281@s.whatsapp.net"}
	result, err := c.ExecuteCall(context.Background(), tc, NewTurnState(), ai.ToolCall{
		Name: "action_menu", Arguments: json.RawMessage(`{}`),
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
	if !result.Terminal || !result.NoWork || !result.IsError {
		t.Fatalf("result = %+v, want terminal/no-work/error preserved", result)
	}
	if result.Content != "ambiguous send" {
		t.Errorf("content = %q", result.Content)
	}
}

func TestAIParityCommandBridgeOutputCallback(t *testing.T) {
	var got actions.Request
	c := newActionCatalog(t, func(_ context.Context, _ ai.ToolContext, req actions.Request) (ai.ToolResult, error) {
		got = req
		return ai.ToolResult{Content: "sent"}, nil
	})
	tc := ai.ToolContext{ChatJID: "6281@s.whatsapp.net", SenderJID: "6281@s.whatsapp.net"}
	result, err := c.ExecuteCall(context.Background(), tc, NewTurnState(), ai.ToolCall{
		Name:      "action_download_choice",
		Arguments: json.RawMessage(`{"msg":"mau yang mana?","buttons":[{"displayText":"MP4","id":"download_mp4"}]}`),
	})
	if err != nil || result.IsError {
		t.Fatalf("output action = %+v, %v", result, err)
	}
	if !got.Output || got.OutputCommand != "send_button" || got.Command != "" {
		t.Fatalf("output request = %+v", got)
	}
	if !strings.Contains(string(got.Config), "download_mp4") {
		t.Errorf("config = %s", got.Config)
	}
	if !result.Terminal {
		t.Error("output action must be terminal")
	}
}

func TestAIParityCommandBridgeMaxSuccessPerTurn(t *testing.T) {
	calls := 0
	c := newActionCatalog(t, func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
		calls++
		return ai.ToolResult{Content: "ok"}, nil
	})
	tc := ai.ToolContext{ChatJID: "6281@s.whatsapp.net", SenderJID: "6281@s.whatsapp.net"}
	state := NewTurnState()
	if _, err := c.ExecuteCall(context.Background(), tc, state, ai.ToolCall{
		Name: "action_download_choice", Arguments: json.RawMessage(`{"msg":"a","buttons":[{"displayText":"A","id":"a"}]}`),
	}); err != nil {
		t.Fatal(err)
	}
	result, err := c.ExecuteCall(context.Background(), tc, state, ai.ToolCall{
		Name: "action_download_choice", Arguments: json.RawMessage(`{"msg":"b","buttons":[{"displayText":"B","id":"b"}]}`),
	})
	if err != nil {
		t.Fatalf("cap err = %v", err)
	}
	if !result.IsError || !strings.Contains(result.Content, "capped") {
		t.Fatalf("cap result = %+v", result)
	}
	if calls != 1 {
		t.Fatalf("backend calls = %d, want 1", calls)
	}
}

// TestW5CommandBridgePreservesArtifacts: the wrapper keeps the terminal action
// contract but must pass through the in-turn artifact signal the app bridge sets,
// so the engine can continue a compatible batched chain.
func TestW5CommandBridgePreservesArtifacts(t *testing.T) {
	c := newActionCatalog(t, func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
		return ai.ToolResult{Content: "ok", Artifacts: []ai.ArtifactRef{{ID: "a1"}}}, nil
	})
	tc := ai.ToolContext{ChatJID: "6281@s.whatsapp.net", SenderJID: "6281@s.whatsapp.net", HasURL: true}
	result, err := c.ExecuteCall(context.Background(), tc, NewTurnState(), ai.ToolCall{
		Name: "action_yt", Arguments: json.RawMessage(`{"url":"https://youtu.be/x"}`),
	})
	if err != nil || result.IsError || !result.Terminal {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	if len(result.Artifacts) != 1 || result.Artifacts[0].ID != "a1" {
		t.Fatalf("artifacts = %+v, want one a1 handle", result.Artifacts)
	}
}
