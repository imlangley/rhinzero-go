package commands

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// fullInventoryHarness uses the boot-equivalent registration (RegisterAll plus
// the runtime's owner/search/pack/moderation additions from internal/app/runtime.go)
// instead of the builtin-only harness, so the full-menu decisions see the real
// command inventory.
func fullInventoryHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	reg := dispatch.NewRegistry()
	if err := RegisterAll(reg, h.deps); err != nil {
		t.Fatal(err)
	}
	ownerCheck := func(string, string) bool { return false }
	if err := RegisterOwnerCommands(reg, h.deps, ownerCheck); err != nil {
		t.Fatal(err)
	}
	searchClient := search.NewClient(search.ClientOptions{})
	t.Cleanup(func() { searchClient.Close() })
	if err := RegisterSearchCommands(reg, h.deps, searchClient); err != nil {
		t.Fatal(err)
	}
	store, err := pack.Open(filepath.Join(t.TempDir(), "pack"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := RegisterPackCommands(reg, &PackDeps{Store: store}); err != nil {
		t.Fatal(err)
	}
	if err := RegisterModerationCommands(reg, h.deps, ownerCheck); err != nil {
		t.Fatal(err)
	}
	// .colong/.cp are registered by the runtime before Freeze; .cp must stay
	// hidden from the catalog (v1 listmenu:false).
	if err := NewPayloadRelay().Register(reg); err != nil {
		t.Fatal(err)
	}
	// Token-only AI actions are registered by the runtime before Freeze; include
	// them so .allmenu sees the real inventory (and must hide them).
	outputs := NewAIOutputs(h.deps)
	if err := outputs.Register(reg); err != nil {
		t.Fatal(err)
	}
	confirms := NewConfirms(h.deps)
	h.deps.Confirms = confirms
	if err := confirms.Register(reg); err != nil {
		t.Fatal(err)
	}
	h.router = reg.Freeze()
	h.deps.Router = h.router
	h.deps.Env = &config.Env{AuthDir: t.TempDir()}
	return h
}

func fullMenuAliases() []ingest.Envelope {
	return []ingest.Envelope{
		uxEnvelope("allmenu"),
		uxEnvelope("menuall"),
		uxEnvelope("menu", "all"),
	}
}

func TestFullMenuAliasesWithoutMediaSendOneTextBubble(t *testing.T) {
	for _, env := range fullMenuAliases() {
		h := fullInventoryHarness(t)
		if err := invokeUX(t, h, env, true); err != nil {
			t.Fatal(err)
		}
		if len(h.msgr.replies) != 1 {
			t.Fatalf("%s %v: text bubbles=%d, want 1", env.Command, env.Args, len(h.msgr.replies))
		}
		if got := utf8.RuneCountInString(h.msgr.replies[0]); got > menuTextChunkRunes {
			t.Fatalf("full menu is %d runes, over the one-bubble application bound %d", got, menuTextChunkRunes)
		}
	}
}

// TestFullMenuAliasesOneCaptionBubbleImageAndVideo pins the operator's
// one-deliverable rule: for BOTH media kinds every alias sends the stored media
// exactly once with the complete registered menu as its caption and no second
// text bubble, at the full boot-equivalent inventory size.
func TestFullMenuAliasesOneCaptionBubbleImageAndVideo(t *testing.T) {
	cases := []struct {
		name  string
		media []byte
		mime  string
		want  func(*menuMediaTestMessenger) []string
	}{
		{"image", tinyMenuPNG(t), "image/png", func(m *menuMediaTestMessenger) []string { return m.images }},
		{"video", tinyMP4(), "video/mp4", func(m *menuMediaTestMessenger) []string { return m.videos }},
	}
	for _, tc := range cases {
		for _, env := range fullMenuAliases() {
			name := tc.name + "/" + env.Command
			if len(env.Args) > 0 {
				name += " " + strings.Join(env.Args, " ")
			}
			t.Run(name, func(t *testing.T) {
				h := fullInventoryHarness(t)
				h.deps.DownloadMedia = mediaDownload(tc.media, tc.mime)
				if err := invokeUX(t, h, uxEnvelope("setthumb"), true); err != nil {
					t.Fatal(err)
				}
				h.msgr.replies = nil
				media := &menuMediaTestMessenger{}
				h.deps.Media = media
				if err := invokeUX(t, h, env, true); err != nil {
					t.Fatal(err)
				}
				sent := tc.want(media)
				if len(sent) != 1 || len(h.msgr.replies) != 0 {
					t.Fatalf("outbound: media=%d text=%d, want exactly one caption bubble", len(sent), len(h.msgr.replies))
				}
				caption := sent[0]
				for _, cat := range visibleMenuCategories(h.router, true, false) {
					for _, cmd := range cat.Commands {
						if !strings.Contains(caption, uiCommand("!"+cmd.Name)) {
							t.Fatalf("caption lost command %q", cmd.Name)
						}
					}
				}
				if env.Command == "menu" && !strings.Contains(caption, "allmenu") {
					t.Fatalf(".menu all lost the route notice:\n%.200q", caption)
				}
			})
		}
	}
}

// TestFullMenuInteractiveAliasesDoNotDuplicateText covers the small-menu
// harness case too: every alias shares menuAllBody and stays exactly one bubble.
func TestFullMenuInteractiveAliasesDoNotDuplicateText(t *testing.T) {
	// All three aliases share menuAllBody; this is the small-menu case where the
	// entire full menu fits the caption and becomes exactly one media message.
	for _, env := range fullMenuAliases() {
		h := newMediaHarness(t)
		h.deps.DownloadMedia = mediaDownload(tinyMenuPNG(t), "image/png")
		if err := invokeUX(t, h, uxEnvelope("setthumb"), true); err != nil {
			t.Fatal(err)
		}
		h.msgr.replies = nil
		media := &menuMediaTestMessenger{}
		h.deps.Media = media
		if err := invokeUX(t, h, env, true); err != nil {
			t.Fatal(err)
		}
		if len(media.images) != 1 || len(h.msgr.replies) != 0 {
			t.Fatalf("%s %v: media=%d text=%d, want one caption-media bubble", env.Command, env.Args, len(media.images), len(h.msgr.replies))
		}
	}
}

// TestMenuInteractiveSendErrorHasNoFallbackReplay covers the ambiguous-send
// rule for the live default picker, including stored media preparation.
func TestMenuInteractiveSendErrorHasNoFallbackReplay(t *testing.T) {
	h := newMediaHarness(t)
	h.deps.DownloadMedia = mediaDownload(tinyMenuPNG(t), "image/png")
	if err := invokeUX(t, h, uxEnvelope("setthumb"), true); err != nil {
		t.Fatal(err)
	}
	h.msgr.replies = nil
	media := &headerSeamMessenger{}
	h.deps.Media = media
	var attempts int
	h.deps.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
		attempts++
		return context.DeadlineExceeded
	})
	if err := invokeUX(t, h, uxEnvelope("menu"), true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("menu send error = %v, want deadline", err)
	}
	if attempts != 1 || len(media.images) != 0 || len(h.msgr.replies) != 0 {
		t.Fatalf("ambiguous menu send replayed: attempts=%d media=%d text=%v", attempts, len(media.images), h.msgr.replies)
	}
}

func TestMenuCaptionConstructionFallbackStaysOneMessage(t *testing.T) {
	h := newMediaHarness(t)
	h.deps.DownloadMedia = mediaDownload(tinyMenuPNG(t), "image/png")
	if err := invokeUX(t, h, uxEnvelope("setthumb"), true); err != nil {
		t.Fatal(err)
	}
	h.msgr.replies = nil
	media := &menuMediaTestMessenger{}
	h.deps.Media = media
	// nil InteractiveSender => summary caption media, not text + media + list.
	if err := invokeUX(t, h, uxEnvelope("menu"), true); err != nil {
		t.Fatal(err)
	}
	if len(media.images) != 1 || len(h.msgr.replies) != 0 {
		t.Fatalf("menu fallback media=%d text=%d, want one caption-media bubble", len(media.images), len(h.msgr.replies))
	}
	if got := media.images[0]; !strings.Contains(got, "KATEGORI") {
		t.Fatalf("fallback caption lost the menu summary: %q", got)
	}
}

// TestFullMenuHidesInternalAITokenRoutes ensures opaque-token
// actions stay dispatchable but never appear as public commands in .allmenu.
func TestFullMenuHidesInternalAITokenRoutes(t *testing.T) {
	h := fullInventoryHarness(t)
	internal := []string{"ai_choice", "ai_continue", "ai_confirm", "colongplay", "warn_confirm"}
	for _, cat := range h.router.Categories() {
		for _, cmd := range cat.Commands {
			for _, name := range internal {
				if cmd.Name == name {
					t.Fatalf("internal route %q leaked into the .allmenu catalog", name)
				}
			}
		}
	}
	text := renderMenuList("!", "all", h.router.Categories())
	for _, name := range internal {
		if strings.Contains(text, uiCommand("!"+name)) {
			t.Fatalf("internal route %q leaked into the rendered menu", name)
		}
		if _, ok := h.router.Lookup(name); !ok {
			t.Fatalf("internal route %q is no longer dispatchable", name)
		}
	}
}

func TestFullInventoryMenuChunksToOneTextBubble(t *testing.T) {
	h := fullInventoryHarness(t)
	text := renderMenuList("!", "all", visibleMenuCategories(h.router, true, true))
	chunks := chunkMenuText(text)
	if len(chunks) != 1 {
		t.Fatalf("full registered menu split into %d text bubbles; runes=%d", len(chunks), utf8.RuneCountInString(text))
	}
	for _, cat := range visibleMenuCategories(h.router, true, true) {
		for _, cmd := range cat.Commands {
			if !strings.Contains(chunks[0], uiCommand("!"+cmd.Name)) {
				t.Fatalf("one-bubble menu lost command %q", cmd.Name)
			}
		}
	}
}

// A media-caption-only send does not pass through the tracked text Reply, so
// the handler must mark its own delivery effect or the dispatcher would append
// a generic failure message after the single successful bubble.
func TestFullMenuCaptionOnlyIsDispatcherSuccess(t *testing.T) {
	h := newMediaHarness(t)
	h.deps.DownloadMedia = mediaDownload(tinyMenuPNG(t), "image/png")
	if err := invokeUX(t, h, uxEnvelope("setthumb"), true); err != nil {
		t.Fatal(err)
	}
	h.msgr.replies = nil
	media := &menuMediaTestMessenger{}
	h.deps.Media = media
	d := &dispatch.Dispatcher{
		Router: h.router, Credits: h.deps.Credits, DB: h.db,
		Deduper: ingest.NewDeduper(0, 0, 0), Reply: h.msgr,
		Owner:         func(string, string) bool { return true },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	env := uxEnvelope("allmenu")
	env.MessageID = "menu-caption-effect"
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("caption-only .allmenu dispatch = %v, want ResultOK", got)
	}
	if len(media.images) != 1 || len(h.msgr.replies) != 0 {
		t.Fatalf("caption-only delivery media=%d text=%v", len(media.images), h.msgr.replies)
	}
}
