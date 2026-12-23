package commands

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/ai/provider"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// fakeAIProvider captures the request; it never opens a network connection.
type fakeAIProvider struct {
	called int
	req    ai.ChatRequest
	reply  string
}

func (f *fakeAIProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	f.called++
	f.req = req
	return ai.ChatResponse{Text: f.reply, Model: "fake"}, nil
}

// testComposeInput builds a persona-backed base prompt for the engine.
func testComposeInput(t *testing.T) composer.ComposeInput {
	t.Helper()
	cache, err := composer.NewPersonaCache(filepath.Join("..", "..", "persona"))
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	return composer.ComposeInput{Cache: cache, BotFullName: "Rhinzero"}
}

// rhinHarness builds a Deps wired to a real pel.Engine over a fake provider.
// newHarness freezes the registry, so this rebuilds a fresh registry with both
// the builtins and the AI command family registered before freezing once.
func rhinHarness(t *testing.T) (*harness, *fakeAIProvider) {
	t.Helper()
	h := newHarness(t)
	db, err := store.Open(context.Background(), store.Options{AppDataPath: t.TempDir() + "/ai.sqlite"})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	provider := &fakeAIProvider{reply: "hai juga"}
	engine := &pel.Engine{
		Provider: provider,
		Tools:    tools.NewCatalog(nil, tools.CatalogOptions{DB: db}),
		DB:       db,
		Config:   config.Env{PELEnabled: false, MaxTokens: 512},
		Prompt:   testComposeInput(t),
	}
	h.deps.AI = engine
	h.deps.DB = db
	h.deps.Credits = credits.NewService(db)

	// Rebuild the router with builtins + AI family before the single Freeze.
	reg := dispatch.NewRegistry()
	if err := Register(reg, h.deps); err != nil {
		t.Fatalf("register builtins: %v", err)
	}
	if err := registerAICommands(reg, h.deps); err != nil {
		t.Fatalf("register ai commands: %v", err)
	}
	h.reg = reg
	h.router = reg.Freeze()
	h.deps.Router = h.router
	return h, provider
}

// resultRefMessenger records the result references declared on each reply send,
// then delegates to the shared capture messenger.
type resultRefMessenger struct {
	captureMessenger
	refs [][]dispatch.ResultRef
}

func (m *resultRefMessenger) ReplyText(ctx context.Context, chat, msgID, sender, text string) error {
	refs, _ := dispatch.ResultRefs(ctx)
	m.refs = append(m.refs, refs)
	return m.captureMessenger.ReplyText(ctx, chat, msgID, sender, text)
}

// TestRhinDeclaresAnalysisResultRefOnlyForMediaTurns: a media turn's own
// produced answer becomes the bounded reference (no extra provider call, no
// bytes); a plain text turn declares nothing.
func TestRhinDeclaresAnalysisResultRefOnlyForMediaTurns(t *testing.T) {
	h, provider := rhinHarness(t)
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return realPNG(t, 24, 24), "image/png", nil
	}
	msgr := &resultRefMessenger{}
	route, _ := h.router.Lookup("rhin")
	env := ingest.Envelope{
		MessageID: "rhin-vision", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: ".", Command: "rhin",
		RawArgs: "ini gambar apa", Args: []string{"ini", "gambar", "apa"},
		Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"},
	}
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming("rhin", observability.ChatDM),
		Reply:    msgr,
	}
	if err := route.Spec.Handler(context.Background(), cc); err != nil {
		t.Fatalf("vision turn: %v", err)
	}
	if provider.called != 1 {
		t.Fatalf("provider called %d times, want exactly 1", provider.called)
	}
	if len(msgr.refs) != 1 || len(msgr.refs[0]) != 1 {
		t.Fatalf("declared refs = %+v, want one on the reply", msgr.refs)
	}
	ref := msgr.refs[0][0]
	if ref.Kind != "vision_analysis" || ref.ItemOrdinal != 1 || ref.Summary != provider.reply || ref.SourceURL != "" {
		t.Fatalf("ref = %+v, want the model's own answer as the summary", ref)
	}

	plain := &resultRefMessenger{}
	env2 := ingest.Envelope{
		MessageID: "rhin-plain", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: ".", Command: "rhin",
		RawArgs: "halo bot", Args: []string{"halo", "bot"},
	}
	cc2 := &dispatch.CommandContext{
		Envelope: env2,
		Timer:    observability.StartTiming("rhin", observability.ChatDM),
		Reply:    plain,
	}
	if err := route.Spec.Handler(context.Background(), cc2); err != nil {
		t.Fatalf("plain turn: %v", err)
	}
	if len(plain.refs) != 1 || len(plain.refs[0]) != 0 {
		t.Fatalf("plain text turn declared refs: %+v", plain.refs)
	}
}

// TestRhinEmptyTurnSkipsProvider: a bare `.rhin` (no text, no media) is the
// v1 noarg info card (ai.js:157) — exactly one reply, no provider call, and
// nothing persisted. Mention-only text stays a usage error (see
// TestAIParitySanitizedTurn), so the empty-room turn can still never happen.
func TestRhinEmptyTurnSkipsProvider(t *testing.T) {
	h, provider := rhinHarness(t)
	route, ok := h.router.Lookup("rhin")
	if !ok {
		t.Fatal("rhin not registered")
	}
	env := ingest.Envelope{
		MessageID: "rhin-empty", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Command: "rhin",
	}
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming("rhin", observability.ChatDM),
		Reply:    h.msgr,
	}
	err := route.Spec.Handler(context.Background(), cc)
	if err != nil {
		t.Fatalf("noarg info card returned %v", err)
	}
	// v1 ai.js:157: a bare `.rhin` is the info card — exactly one reply, no
	// provider call, nothing persisted.
	if len(h.msgr.replies) != 1 || !strings.Contains(h.msgr.replies[0], "Rhinzero AI") {
		t.Fatalf("noarg info card = %v", h.msgr.replies)
	}
	if provider.called != 0 {
		t.Fatalf("provider called %d times on the info card, want 0", provider.called)
	}
	// Nothing is persisted on the info path either.
	rows, err2 := h.deps.DB.ListAIMessages(context.Background(), userJID, 0)
	if err2 != nil {
		t.Fatal(err2)
	}
	if len(rows) != 0 {
		t.Fatalf("info card persisted %d ai_messages rows, want 0: %+v", len(rows), rows)
	}
}

func TestAIInfoCardPropagatesCancelledContext(t *testing.T) {
	h, _ := rhinHarness(t)
	ctx := context.Background()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := h.deps.DB.SetAIInteractiveOverride(ctx, ownerJID, true); err != nil {
		t.Fatal(err)
	}
	privateEnv := uxEnvelope("rhin")
	if got := h.deps.aiInfoCard(ctx, privateEnv); !strings.Contains(got, "AI chat ini") || !strings.Contains(got, "(khusus)") {
		t.Fatalf("live private info card = %q", got)
	}
	if got := h.deps.aiInfoCard(cancelled, privateEnv); strings.Contains(got, "AI chat ini") {
		t.Fatalf("cancelled context still read the private override: %q", got)
	}
	const group = "120363021212121298@g.us"
	if err := h.deps.DB.SetGroupFeature(ctx, group, func(f *store.GroupFeatures) { b := true; f.AIInteractive = &b }); err != nil {
		t.Fatal(err)
	}
	groupEnv := uxEnvelope("rhin")
	groupEnv.ChatJID, groupEnv.IsGroup = group, true
	if got := h.deps.aiInfoCard(ctx, groupEnv); !strings.Contains(got, "AI chat ini") {
		t.Fatalf("live group info card = %q", got)
	}
	if got := h.deps.aiInfoCard(cancelled, groupEnv); strings.Contains(got, "AI chat ini") {
		t.Fatalf("cancelled context still read group features: %q", got)
	}
}

// TestRhinPassesUserTextAndContext: a real text turn sends the actual user
// words to the provider and carries the per-turn profile block.
func TestRhinPassesUserTextAndContext(t *testing.T) {
	h, provider := rhinHarness(t)
	route, _ := h.router.Lookup("rhin")
	env := ingest.Envelope{
		MessageID: "rhin-text", ChatJID: userJID, SenderJID: userJID,
		PushName: "Budi", Timestamp: time.Now(), Kind: ingest.KindMessage,
		Command: "rhin", RawArgs: "jelasin black hole singkat",
	}
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming("rhin", observability.ChatDM),
		Reply:    h.msgr,
	}
	if err := route.Spec.Handler(context.Background(), cc); err != nil {
		t.Fatal(err)
	}
	if provider.called != 1 {
		t.Fatalf("provider called %d times, want 1", provider.called)
	}
	var userText string
	for _, m := range provider.req.Messages {
		if m.Role == ai.RoleUser {
			userText = m.Text
		}
	}
	if userText != "jelasin black hole singkat" {
		t.Errorf("user message = %q, want the exact user words", userText)
	}
	if sys := provider.req.Messages[0].Text; !strings.Contains(sys, "[SELF PROFILE]") || !strings.Contains(sys, "Budi") {
		t.Errorf("system prompt missing per-turn profile:\n%s", sys)
	}
}

// TestRhinStoredProfileFields: the self-profile block carries the STORED name,
// XP and AI-usage count loaded from d.DB.GetProfile — not fabricated zeros and
// not only the pushName.
func TestRhinStoredProfileFields(t *testing.T) {
	h, provider := rhinHarness(t)
	ctx := context.Background()
	// Seed a stored profile: push name + XP + completed AI turns.
	if _, err := h.deps.DB.GetOrCreateProfile(ctx, userJID, "NamaSimpanan"); err != nil {
		t.Fatal(err)
	}
	if err := h.deps.DB.RecordAITurn(ctx, userJID, 137); err != nil {
		t.Fatal(err)
	}

	route, _ := h.router.Lookup("rhin")
	env := ingest.Envelope{
		MessageID: "rhin-prof", ChatJID: userJID, SenderJID: userJID,
		PushName: "PushBudi", Timestamp: time.Now(), Kind: ingest.KindMessage,
		Command: "rhin", RawArgs: "halo bot apa kabar hari ini",
	}
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming("rhin", observability.ChatDM),
		Reply:    h.msgr,
	}
	if err := route.Spec.Handler(ctx, cc); err != nil {
		t.Fatal(err)
	}
	sys := provider.req.Messages[0].Text
	// XP is present and non-zero (proves GetProfile was consulted).
	if !strings.Contains(sys, "- XP: ") {
		t.Errorf("self profile missing stored XP:\n%s", sys)
	}
	if !strings.Contains(sys, "- Total chat AI: ") {
		t.Errorf("self profile missing AI-usage count:\n%s", sys)
	}
	if strings.Contains(sys, "- XP: 0") {
		t.Errorf("XP fabricated as 0:\n%s", sys)
	}
}

// TestPresetAliasResolvesCommandWord: `.naruto` (an alias) must resolve the
// preset from env.Command, not from args[0] — the alias path has no args. With
// no image-edit provider a valid preset resolves to the "editor offline" usage
// error; the key assertion is that it is NOT "preset ga ditemukan".
func TestPresetAliasResolvesCommandWord(t *testing.T) {
	h, _ := rhinHarness(t) // fresh registry already has the AI family frozen
	// The alias must be registered and route to the aipreset handler.
	route, ok := h.router.Lookup("naruto")
	if !ok {
		t.Fatal(".naruto alias not registered")
	}
	if route.Spec.Name != "aipreset" {
		t.Fatalf(".naruto routes to %q, want aipreset", route.Spec.Name)
	}
	// Drive it with NO args: env.Command is the alias itself.
	env := ingest.Envelope{
		MessageID: "preset-alias", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: "naruto",
	}
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming("naruto", observability.ChatDM),
		Reply:    h.msgr,
	}
	err := route.Spec.Handler(context.Background(), cc)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("alias (no provider) returned %v, want *dispatch.UsageError", err)
	}
	if strings.Contains(usage.Message, "preset ga ditemukan") {
		t.Fatalf("alias resolved to no preset (args[0] bug): %q", usage.Message)
	}
	if !strings.Contains(usage.Message, "image editor") {
		t.Fatalf("alias did not reach the preset path: %q", usage.Message)
	}
	// Handler must not self-reply on the usage path.
	if len(h.msgr.replies) != 0 {
		t.Fatalf("handler self-replied: %v", h.msgr.replies)
	}
}

// TestRhinQuotedAttribution pins v1 buildReplyContext semantics for the quoted
// bubble: tag is the user half of the JID (not the whole JID), the phone-form
// alternate wins over an opaque LID participant, and the bot's own bubble is
// marked as YOU.
func TestRhinQuotedAttribution(t *testing.T) {
	h, provider := rhinHarness(t)
	h.deps.BotJID = "628999888777@s.whatsapp.net"
	route, _ := h.router.Lookup("rhin")

	cases := []struct {
		name      string
		quoted    *ingest.QuotedMessage
		alt       string
		wantTag   string
		wantIsBot bool
	}{
		{
			name:      "phone participant splits server",
			quoted:    &ingest.QuotedMessage{Participant: "628111222333@s.whatsapp.net", Text: "halo"},
			wantTag:   "628111222333",
			wantIsBot: false,
		},
		{
			name:      "LID participant uses resolved phone alt",
			quoted:    &ingest.QuotedMessage{Participant: "30168034869324@lid", Text: "halo"},
			alt:       "628111222333@s.whatsapp.net",
			wantTag:   "628111222333",
			wantIsBot: false,
		},
		{
			name:      "bot's own bubble is YOU",
			quoted:    &ingest.QuotedMessage{Participant: "628999888777@s.whatsapp.net", Text: "jawaban bot"},
			wantTag:   "628999888777",
			wantIsBot: true,
		},
	}
	for i, tc := range cases {
		env := ingest.Envelope{
			MessageID: "rhin-q-" + string(rune('a'+i)), ChatJID: userJID, SenderJID: userJID,
			Timestamp: time.Now(), Kind: ingest.KindMessage,
			Command: "rhin", RawArgs: "itu apaan", Quoted: tc.quoted,
			QuotedParticipantAlt: tc.alt,
		}
		cc := &dispatch.CommandContext{
			Envelope: env,
			Timer:    observability.StartTiming("rhin", observability.ChatDM),
			Reply:    h.msgr,
		}
		if err := route.Spec.Handler(context.Background(), cc); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		sys := provider.req.Messages[0].Text
		if !strings.Contains(sys, "[REPLY CONTEXT]") {
			t.Fatalf("%s: missing reply block:\n%s", tc.name, sys)
		}
		if tc.wantIsBot {
			if !strings.Contains(sys, "Quoted speaker: this bot (YOU)") {
				t.Errorf("%s: bot speaker not labeled YOU, got:\n%s", tc.name, sys)
			}
		} else if !strings.Contains(sys, "Quoted speaker: "+tc.wantTag+" (@"+tc.wantTag+")") {
			t.Errorf("%s: want speaker %q, got:\n%s", tc.name, tc.wantTag, sys)
		}
		wantOwner := "Quoted bubble owner: OTHER USER"
		if tc.wantIsBot {
			wantOwner = "Quoted bubble owner: BOT/YOU"
		}
		if !strings.Contains(sys, wantOwner) {
			t.Errorf("%s: want %q, got:\n%s", tc.name, wantOwner, sys)
		}
	}
}

// TestAIConfigErrorHidesImplementationNames proves the unavailable hint names
// the feature status and the owner next step, never an env var or pipeline
// detail, while staying a full-refund UsageError.
func TestAIConfigErrorHidesImplementationNames(t *testing.T) {
	err := aiConfigError(provider.ErrAPINotConfigured)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("aiConfigError must stay a UsageError, got %T", err)
	}
	for _, leak := range []string{"RHIN_", "BASE_URL", "_KEY"} {
		if strings.Contains(usage.Message, leak) {
			t.Fatalf("hint leaks implementation detail %q: %q", leak, usage.Message)
		}
	}
	if !strings.Contains(usage.Message, "owner") {
		t.Fatalf("hint should point the user at the owner: %q", usage.Message)
	}
}
