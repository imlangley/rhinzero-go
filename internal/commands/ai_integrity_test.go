package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/ai/vision"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// ── fixtures ────────────────────────────────────────────────────────────────

func realPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{R: uint8(x % 256), G: uint8(y % 256), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	return buf.Bytes()
}

// aiIntegrityHarness wires a Deps with a recording provider and image-edit
// provider, a media capture, and configurable download behavior. Everything is
// offline; nothing touches the network.
type aiIntegrityHarness struct {
	*harness
	provider *fakeAIProvider
	edits    *recordingEditor
	media    *fakeMedia
	download DownloadMediaFunc
}

// recordingEditor captures the exact request of every image-edit call.
type recordingEditor struct {
	mu     sync.Mutex
	calls  []ai.ImageEditRequest
	reply  ai.ImageEditResponse
	err    error
	called int
}

func (e *recordingEditor) EditImage(_ context.Context, req ai.ImageEditRequest) (ai.ImageEditResponse, error) {
	e.mu.Lock()
	e.calls = append(e.calls, req)
	e.called++
	e.mu.Unlock()
	return e.reply, e.err
}

func newAIIntegrityHarness(t *testing.T) *aiIntegrityHarness {
	t.Helper()
	h := newHarness(t)
	db, err := store.Open(context.Background(), store.Options{AppDataPath: t.TempDir() + "/ai-integrity.sqlite"})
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
	media := &fakeMedia{}
	ih := &aiIntegrityHarness{harness: h, provider: provider, edits: &recordingEditor{}, media: media}
	ih.download = func(_ context.Context, _ ingest.Envelope) ([]byte, string, error) {
		return realPNG(t, 24, 24), "image/png", nil
	}

	h.deps.AI = engine
	h.deps.DB = db
	h.deps.Credits = credits.NewService(db)
	h.deps.Media = media
	h.deps.DownloadMedia = func(ctx context.Context, env ingest.Envelope) ([]byte, string, error) {
		return ih.download(ctx, env)
	}
	h.deps.ImageEditP = ih.edits

	reg := dispatch.NewRegistry()
	if err := Register(reg, h.deps); err != nil {
		t.Fatalf("register builtins: %v", err)
	}
	if err := registerAICommands(reg, h.deps); err != nil {
		t.Fatalf("register ai: %v", err)
	}
	h.reg = reg
	h.router = reg.Freeze()
	h.deps.Router = h.router
	return ih
}

// invoke runs one AI handler directly (no dispatcher) and returns its error.
func (ih *aiIntegrityHarness) invoke(t *testing.T, cmd, args string, env ingest.Envelope) error {
	t.Helper()
	route, ok := ih.router.Lookup(cmd)
	if !ok {
		t.Fatalf("command %q not registered", cmd)
	}
	env.MessageID = "ai-" + cmd + "-" + args
	env.ChatJID = userJID
	env.SenderJID = userJID
	env.Timestamp = time.Now()
	env.Kind = ingest.KindMessage
	env.Command = cmd
	env.RawArgs = args
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming(cmd, observability.ChatDM),
		Reply:    ih.msgr,
	}
	return route.Spec.Handler(context.Background(), cc)
}

func requireUsage(t *testing.T, err error) *dispatch.UsageError {
	t.Helper()
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("want *dispatch.UsageError, got %v", err)
	}
	return usage
}

// requireNotUsage asserts err is a real (non-usage) failure. No return: the
// caller only cares that the assertion held (t.Fatal fires on mismatch).
func requireNotUsage(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("want a non-nil error")
	}
	var usage *dispatch.UsageError
	if errors.As(err, &usage) {
		t.Fatalf("got a usage error %q, want a real failure", usage.Message)
	}
}

// ── 1. no-work → UsageError, zero provider calls, no self-reply ─────────────

func TestAIIntegrityNoWorkReturnsUsageNoProvider(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
		args string
		env  ingest.Envelope
	}{
		// Bare `.rhin` is the v1 noarg info card now (ai.js:157), not an empty
		// turn; TestRhinEmptyTurnSkipsProvider pins that card instead.
		{"txt2img no prompt", "txt2img", "", ingest.Envelope{}},
		{"imageedit no media", "imageedit", "", ingest.Envelope{}},
		{"aipreset unknown", "aipreset", "nope-not-a-preset", ingest.Envelope{}},
		{"aiedit unknown", "aiedit", "nope-not-an-edit", ingest.Envelope{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ih := newAIIntegrityHarness(t)
			err := ih.invoke(t, tc.cmd, tc.args, tc.env)
			if usage := requireUsage(t, err); usage.Message == "" {
				t.Error("usage error carries no message")
			}
			if ih.provider.called != 0 {
				t.Errorf("provider called %d times, want 0", ih.provider.called)
			}
			if ih.edits.called != 0 {
				t.Errorf("editor called %d times, want 0", ih.edits.called)
			}
			// The handler must never self-reply on the usage path; the
			// dispatcher owns the single message.
			if len(ih.msgr.replies) != 0 {
				t.Errorf("handler self-replied: %v", ih.msgr.replies)
			}
			if len(ih.media.images) != 0 {
				t.Errorf("handler sent %d images on a usage path", len(ih.media.images))
			}
		})
	}
}

// Catalog-listing commands are informational: full refund, one message, no
// provider, and the message is the actual catalog text.
func TestAIIntegrityCatalogListIsUsage(t *testing.T) {
	for _, cmd := range []string{"aipreset", "aiedit"} {
		t.Run(cmd, func(t *testing.T) {
			ih := newAIIntegrityHarness(t)
			usage := requireUsage(t, ih.invoke(t, cmd, "", ingest.Envelope{}))
			if !strings.Contains(usage.Message, " Gambar*\n") {
				t.Errorf("%s list message = %q", cmd, usage.Message)
			}
			if ih.provider.called != 0 || ih.edits.called != 0 {
				t.Errorf("%s list called a backend", cmd)
			}
		})
	}
}

// ── 2. unconfigured provider / missing adapter → UsageError ─────────────────

func TestAIIntegrityUnconfiguredProviderIsUsage(t *testing.T) {
	ih := newAIIntegrityHarness(t)
	ih.deps.AI = nil // .rhin with no engine
	if usage := requireUsage(t, ih.invoke(t, "rhin", "halo", ingest.Envelope{})); usage.Message == "" {
		t.Error("unconfigured .rhin usage error carries no message")
	}

	ih2 := newAIIntegrityHarness(t)
	ih2.deps.ImageEditP = nil // .txt2img with no editor
	if usage := requireUsage(t, ih2.invoke(t, "txt2img", "kucing oren", ingest.Envelope{})); usage.Message == "" {
		t.Error("unconfigured .txt2img usage error carries no message")
	}
}

func TestAIIntegrityMissingMediaAdapterIsUsage(t *testing.T) {
	ih := newAIIntegrityHarness(t)
	ih.deps.Media = nil
	if usage := requireUsage(t, ih.invoke(t, "imageedit", "bikin anime", ingest.Envelope{
		Media: ingest.MediaInfo{Kind: ingest.MediaImage},
	})); usage.Message == "" {
		t.Error("missing media adapter usage error carries no message")
	}
}

// ── 3. invalid media → UsageError; real download failure → normal error ─────

func TestAIIntegrityInvalidInputImageIsUsage(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		mime string
	}{
		{"corrupt bytes", []byte("not an image at all"), "image/png"},
		{"header-only stub", realPNG(t, 8, 8)[:20], "image/png"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ih := newAIIntegrityHarness(t)
			ih.download = func(context.Context, ingest.Envelope) ([]byte, string, error) {
				return tc.data, tc.mime, nil
			}
			usage := requireUsage(t, ih.invoke(t, "imageedit", "bikin anime", ingest.Envelope{
				Media: ingest.MediaInfo{Kind: ingest.MediaImage},
			}))
			if usage.Message == "" {
				t.Error("usage message empty")
			}
			if ih.edits.called != 0 {
				t.Errorf("editor called %d times on invalid input, want 0", ih.edits.called)
			}
		})
	}
}

// A real download error is an actual failure (media refund ratio), never a
// usage error.
func TestAIIntegrityDownloadFailureIsRealError(t *testing.T) {
	ih := newAIIntegrityHarness(t)
	ih.download = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return nil, "", errors.New("network down")
	}
	err := ih.invoke(t, "imageedit", "bikin anime", ingest.Envelope{
		Media: ingest.MediaInfo{Kind: ingest.MediaImage},
	})
	requireNotUsage(t, err)
	if ih.edits.called != 0 {
		t.Errorf("editor called %d times after a download failure, want 0", ih.edits.called)
	}
}

// A provider error (or unusable output) is a real failure, once.
func TestAIIntegrityProviderFailureIsRealErrorOnce(t *testing.T) {
	t.Run("provider error", func(t *testing.T) {
		ih := newAIIntegrityHarness(t)
		ih.edits.err = errors.New("backend 500")
		err := ih.invoke(t, "imageedit", "bikin anime", ingest.Envelope{
			Media: ingest.MediaInfo{Kind: ingest.MediaImage},
		})
		requireNotUsage(t, err)
		if ih.edits.called != 1 {
			t.Errorf("editor called %d times, want exactly 1", ih.edits.called)
		}
		if len(ih.media.images) != 0 {
			t.Error("image sent despite a provider failure")
		}
	})
	t.Run("unusable output", func(t *testing.T) {
		ih := newAIIntegrityHarness(t)
		ih.edits.reply = ai.ImageEditResponse{Data: []byte("garbage"), MimeType: "image/png"}
		err := ih.invoke(t, "imageedit", "bikin anime", ingest.Envelope{
			Media: ingest.MediaInfo{Kind: ingest.MediaImage},
		})
		requireNotUsage(t, err)
		if ih.edits.called != 1 {
			t.Errorf("editor called %d times, want exactly 1", ih.edits.called)
		}
		if len(ih.media.images) != 0 {
			t.Error("unusable provider output reached SendImage")
		}
	})
}

// Happy path: one provider call, one image sent.
func TestAIIntegrityHappyPathSendsOneImage(t *testing.T) {
	ih := newAIIntegrityHarness(t)
	ih.edits.reply = ai.ImageEditResponse{Data: realPNG(t, 16, 16), MimeType: "image/png"}
	if err := ih.invoke(t, "imageedit", "bikin anime", ingest.Envelope{
		Media: ingest.MediaInfo{Kind: ingest.MediaImage},
	}); err != nil {
		t.Fatalf("happy path: %v", err)
	}
	if ih.edits.called != 1 {
		t.Errorf("editor called %d times, want 1", ih.edits.called)
	}
	if len(ih.media.images) != 1 {
		t.Fatalf("sent %d images, want 1", len(ih.media.images))
	}
}

// ── 4. exact alias prompts ──────────────────────────────────────────────────

func TestAIIntegrityAliasExactPrompts(t *testing.T) {
	cases := []struct {
		cmd      string
		args     string
		wantIn   string
		wantArgs string
	}{
		{"naruto", "", "Naruto uzumaki", ""},
		{"ghibli", "", "Studio Ghibli", ""},
		{"ironman", "", "Iron Man suit", ""},
		{"chibi", "tambahin mahkota", "chibi anime style", "tambahin mahkota"},
	}
	for _, tc := range cases {
		t.Run(tc.cmd, func(t *testing.T) {
			ih := newAIIntegrityHarness(t)
			ih.edits.reply = ai.ImageEditResponse{Data: realPNG(t, 16, 16), MimeType: "image/png"}
			env := ingest.Envelope{
				Command: tc.cmd, RawArgs: tc.args,
				Media: ingest.MediaInfo{Kind: ingest.MediaImage},
			}
			if err := ih.invoke(t, tc.cmd, tc.args, env); err != nil {
				t.Fatalf("%s: %v", tc.cmd, err)
			}
			var prompt string
			if len(ih.edits.calls) > 0 {
				prompt = ih.edits.calls[len(ih.edits.calls)-1].Prompt
			}
			if !strings.Contains(prompt, tc.wantIn) {
				t.Errorf("%s prompt = %q, want to contain %q", tc.cmd, prompt, tc.wantIn)
			}
			if tc.wantArgs != "" && !strings.Contains(prompt, tc.wantArgs) {
				t.Errorf("%s prompt = %q, want to contain trailing %q", tc.cmd, prompt, tc.wantArgs)
			}
		})
	}
}

// ghibli must be an EDIT alias (routing to .aiedit), never a preset.
func TestAIIntegrityGhibliRoutesToEdit(t *testing.T) {
	ih := newAIIntegrityHarness(t)
	route, ok := ih.router.Lookup("ghibli")
	if !ok {
		t.Fatal("ghibli alias not registered")
	}
	if route.Spec.Name != "aiedit" {
		t.Fatalf("ghibli routes to %q, want aiedit", route.Spec.Name)
	}
	if _, ok := vision.FindPreset("ghibli"); ok {
		t.Error("ghibli is still a preset")
	}
	if _, ok := vision.FindEdit("ghibli"); !ok {
		t.Error("ghibli is not an edit")
	}
}

// ── 5. quote identity stays in its PN/LID namespace ─────────────────────────

// A foreign bubble whose opaque LID user part happens to equal the bot's phone
// digits must NOT be marked as the bot. Only a same-namespace identity matches.
func TestAIIntegrityQuoteIdentityNamespaced(t *testing.T) {
	ih := newAIIntegrityHarness(t)
	ih.deps.BotJID = "628999888777@s.whatsapp.net"

	env := ingest.Envelope{
		MessageID: "q-ns", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Command: "rhin", RawArgs: "itu apaan",
		Quoted: &ingest.QuotedMessage{Participant: "628999888777@lid", Text: "bukan bot"},
	}
	cc := &dispatch.CommandContext{Envelope: env, Reply: ih.msgr}
	tc := ih.deps.buildTurnContext(context.Background(), cc)
	if tc.Quoted == nil {
		t.Fatal("quoted context missing")
	}
	if tc.Quoted.IsBot {
		t.Errorf("digit-only LID spoof marked as bot: %+v", tc.Quoted)
	}

	// The bot's genuine phone-form bubble still matches.
	env.Quoted = &ingest.QuotedMessage{Participant: "628999888777@s.whatsapp.net", Text: "jawaban bot"}
	cc = &dispatch.CommandContext{Envelope: env, Reply: ih.msgr}
	tc = ih.deps.buildTurnContext(context.Background(), cc)
	if tc.Quoted == nil || !tc.Quoted.IsBot {
		t.Errorf("bot's own bubble not marked: %+v", tc.Quoted)
	}
}

// ── 6. group privacy: paid fields redacted, names still present ─────────────

func TestAIIntegrityGroupRedactsPaidFields(t *testing.T) {
	ih := newAIIntegrityHarness(t)
	ctx := context.Background()
	if _, err := ih.deps.DB.GetOrCreateProfile(ctx, userJID, "Budi"); err != nil {
		t.Fatal(err)
	}
	if err := ih.deps.DB.AddCredits(ctx, userJID, 5000); err != nil {
		t.Fatal(err)
	}
	env := ingest.Envelope{IsGroup: true}
	env.ChatJID = "120363000000000000@g.us"
	env.SenderJID = userJID
	env.MessageID = "grp"
	env.Timestamp = time.Now()
	env.Kind = ingest.KindMessage
	env.Command = "rhin"
	env.RawArgs = "halo semua"
	route, _ := ih.router.Lookup("rhin")
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming("rhin", observability.ChatGroup),
		Reply:    ih.msgr,
	}
	if err := route.Spec.Handler(context.Background(), cc); err != nil {
		t.Fatalf("rhin group: %v", err)
	}
	sys := ih.provider.req.Messages[0].Text
	for _, leak := range []string{"- Paket:", "- Kredit:", "Sisa kredit hari ini"} {
		if strings.Contains(sys, leak) {
			t.Errorf("group prompt leaked paid field %q:\n%s", leak, sys)
		}
	}
}

// aiProviderFunc adapts a closure to ai.Provider (local to this test file).
type aiProviderFunc func(context.Context, ai.ChatRequest) (ai.ChatResponse, error)

func (f aiProviderFunc) Complete(ctx context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	return f(ctx, req)
}

func TestRhinChecklistToolPersistsOnlyPersistentIntent(t *testing.T) {
	for _, tc := range []struct {
		name      string
		text      string
		wantSaved bool
	}{
		{name: "persistent", text: "bikin checklist belanja ini buat dicentang nanti", wantSaved: true},
		{name: "display only", text: "bikinin list bahannya biar gua lihat", wantSaved: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ih := newAIIntegrityHarness(t)
			ih.deps.AI.Config.PELEnabled = true
			step := 0
			var toolResult string
			ih.deps.AI.Provider = aiProviderFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
				step++
				switch step {
				case 1:
					var offered bool
					for _, spec := range req.Tools {
						offered = offered || spec.Name == "checklist"
					}
					if !offered {
						t.Fatal("planning request did not offer checklist tool")
					}
					return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: "check-1", Name: "checklist", Arguments: []byte(`{"title":"Belanja","items":["beras","telur"]}`)}}, FinishReason: "tool_calls"}, nil
				case 2:
					for _, msg := range req.Messages {
						if msg.Role == ai.RoleTool && msg.ToolCallID == "check-1" {
							toolResult = msg.Text
						}
					}
					return ai.ChatResponse{Text: "jawab", Model: "fake"}, nil
				default:
					return ai.ChatResponse{Text: "ini daftarnya", Model: "fake"}, nil
				}
			})
			if err := ih.invoke(t, "rhin", tc.text, ingest.Envelope{}); err != nil {
				t.Fatalf(".rhin: %v", err)
			}
			lists, err := ih.deps.DB.ListChecklists(context.Background(), userJID, 10)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(lists) == 1; got != tc.wantSaved {
				t.Fatalf("stored %d checklists, want saved=%v", len(lists), tc.wantSaved)
			}
			if tc.wantSaved && (lists[0].Title != "Belanja" || len(lists[0].Items) != 2) {
				t.Fatalf("saved checklist = %+v", lists[0])
			}
			if tc.wantSaved {
				foreign, err := ih.deps.DB.ListChecklists(context.Background(), "628222222222@s.whatsapp.net", 10)
				if err != nil || len(foreign) != 0 {
					t.Fatalf("checklist visible to other owner: %+v, %v", foreign, err)
				}
			}
			if !tc.wantSaved && !strings.Contains(toolResult, "display-only") {
				t.Fatalf("tool result did not require text response: %q", toolResult)
			}
		})
	}
}

// ── 7. concurrent turn privacy ──────────────────────────────────────────────

// Two turns for different senders must never leak each other's identity/profile
// into the other's prompt. The overlay is immutable per turn.
func TestAIIntegrityConcurrentTurnPrivacy(t *testing.T) {
	ih := newAIIntegrityHarness(t)
	// A slow provider that captures per-sender while many turns run together.
	var mu sync.Mutex
	seen := map[string]string{} // sender tag -> captured system prompt
	provider := aiProviderFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		// Tag by the last user message text (the sender name we inject).
		var tag string
		for _, m := range req.Messages {
			if m.Role == ai.RoleUser {
				tag = m.Text
			}
		}
		var sys string
		for _, m := range req.Messages {
			if m.Role == ai.RoleSystem {
				sys = m.Text
			}
		}
		mu.Lock()
		seen[tag] = sys
		mu.Unlock()
		return ai.ChatResponse{Text: "ok " + tag, Model: "fake"}, nil
	})
	ih.deps.AI.Provider = provider

	var wg sync.WaitGroup
	const n = 12
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tag := fmt.Sprintf("sender-%02d", i)
			env := ingest.Envelope{
				MessageID: "conc-" + tag, ChatJID: userJID, SenderJID: userJID,
				PushName: tag, Timestamp: time.Now(), Kind: ingest.KindMessage,
				Command: "rhin", RawArgs: tag,
			}
			route, _ := ih.router.Lookup("rhin")
			cc := &dispatch.CommandContext{
				Envelope: env,
				Timer:    observability.StartTiming("rhin", observability.ChatDM),
				Reply:    ih.msgr,
			}
			_ = route.Spec.Handler(context.Background(), cc)
		}(i)
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != n {
		t.Fatalf("captured %d turns, want %d", len(seen), n)
	}
	for tag, sys := range seen {
		if !strings.Contains(sys, tag) {
			t.Errorf("turn %s prompt missing its own pushName:\n%s", tag, sys)
		}
		// No OTHER sender's tag may appear in this turn's prompt.
		for other := range seen {
			if other != tag && strings.Contains(sys, other) {
				t.Errorf("turn %s prompt leaked %s:\n%s", tag, other, sys)
			}
		}
	}
}

// An edit refuses an oversized picture on its declared size, before download.
func TestImageEditRefusesOversizeBeforeDownload(t *testing.T) {
	ih := newAIIntegrityHarness(t)
	downloads := 0
	ih.download = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		downloads++
		return realPNG(t, 24, 24), "image/png", nil
	}
	ih.edits.reply = ai.ImageEditResponse{Data: realPNG(t, 8, 8)}
	quoted := func(size uint64) ingest.Envelope {
		return ingest.Envelope{Quoted: &ingest.QuotedMessage{Media: ingest.MediaInfo{Kind: ingest.MediaImage, Size: size}}}
	}
	_ = requireUsage(t, ih.invoke(t, "imageedit", "biru", quoted(vision.MaxEditBytes+1)))
	if downloads != 0 || ih.edits.called != 0 {
		t.Fatalf("oversize did work: downloads=%d edits=%d", downloads, ih.edits.called)
	}
	if err := ih.invoke(t, "imageedit", "biru", quoted(vision.MaxEditBytes)); err != nil || ih.edits.called != 1 {
		t.Fatalf("picture at the cap: err=%v edits=%d", err, ih.edits.called)
	}
}
