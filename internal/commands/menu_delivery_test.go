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

// TestMenuPickerPagesStayWithinListBounds proves the live category picker
// pages at the WhatsApp row bound: every page stays within 10 rows and 24-rune
// row titles, navigation targets real routes, and every category is reachable.
func TestMenuPickerPagesStayWithinListBounds(t *testing.T) {
	h := fullInventoryHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := invokeUX(t, h, uxEnvelope("menu"), true); err != nil {
		t.Fatal(err)
	}
	categories := visibleMenuCategories(h.router, true, false)
	if len(categories) <= listMaxRows {
		t.Fatalf("menu fixture categories = %d, need >%d to exercise pagination", len(categories), listMaxRows)
	}
	seen := map[string]bool{}
	nextArgs := []string(nil)
	for page := 1; page <= len(categories)+1; page++ {
		if page > 1 {
			env := uxEnvelope("menu")
			env.Args = nextArgs
			env.RawArgs = strings.Join(nextArgs, " ")
			if err := invokeUX(t, h, env, true); err != nil {
				t.Fatal(err)
			}
		}
		if len(sent) != page {
			t.Fatalf("page %d sends = %d", page, len(sent))
		}
		payload := decodeList(t, sent[page-1])
		rows := 0
		nextArgs = nil
		for _, sec := range payload.Sections {
			for _, row := range sec.Rows {
				rows++
				if got := utf8.RuneCountInString(row.Title); got > listMaxTitleRunes {
					t.Fatalf("menu row %q = %d runes, max %d", row.Title, got, listMaxTitleRunes)
				}
				if row.Description != nil {
					t.Fatalf("menu row %q carries a description", row.ID)
				}
				fields := strings.Fields(strings.TrimPrefix(row.ID, "!"))
				if len(fields) == 0 {
					t.Fatalf("menu row id %q is empty", row.ID)
				}
				if _, ok := h.router.Lookup(fields[0]); !ok {
					t.Fatalf("menu row %q target %q is not registered", row.ID, fields[0])
				}
				hasPage := false
				for _, f := range fields[1:] {
					if strings.HasPrefix(f, "--page=") {
						hasPage = true
					}
				}
				if hasPage {
					if strings.HasPrefix(row.Title, "Berikutnya") {
						nextArgs = fields[1:]
					}
					continue
				}
				if seen[row.ID] {
					t.Fatalf("menu row %q repeated across pages", row.ID)
				}
				seen[row.ID] = true
			}
		}
		if rows > listMaxRows {
			t.Fatalf("menu page %d rows = %d, max %d", page, rows, listMaxRows)
		}
		if nextArgs == nil {
			break
		}
	}
	if len(seen) != len(categories) {
		t.Fatalf("menu category rows across pages = %d, want %d", len(seen), len(categories))
	}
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

// TestVisibleMenuCategoriesOwnerGroupMatrix pins owner/group visibility across
// all four combinations and proves filtering never mutates the router catalog.
func TestVisibleMenuCategoriesOwnerGroupMatrix(t *testing.T) {
	noop := func(context.Context, *dispatch.CommandContext) error { return nil }
	reg := dispatch.NewRegistry()
	for _, spec := range []dispatch.RouteSpec{
		{Name: "z-public", Category: "umum", Handler: noop},
		{Name: "a-owner", Category: "owner", OwnerOnly: true, Handler: noop},
		{Name: "b-group", Category: "group", Handler: noop},
		{Name: "c-group-owner", Category: "group", OwnerOnly: true, Handler: noop},
		{Name: "d-hidden", Category: "owner", Hidden: true, Handler: noop},
	} {
		if err := reg.Register(spec); err != nil {
			t.Fatal(err)
		}
	}
	router := reg.Freeze()
	cases := []struct {
		name         string
		owner, group bool
		want         map[string][]string
	}{
		{"owner group", true, true, map[string][]string{"group": {"b-group", "c-group-owner"}, "owner": {"a-owner"}, "umum": {"z-public"}}},
		{"owner private", true, false, map[string][]string{"owner": {"a-owner"}, "umum": {"z-public"}}},
		{"user group", false, true, map[string][]string{"group": {"b-group"}, "umum": {"z-public"}}},
		{"user private", false, false, map[string][]string{"umum": {"z-public"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := visibleMenuCategories(router, tc.owner, tc.group)
			if len(got) != len(tc.want) {
				t.Fatalf("categories = %+v, want %v", got, tc.want)
			}
			for _, cat := range got {
				names, ok := tc.want[cat.Category]
				if !ok {
					t.Fatalf("unexpected category %q", cat.Category)
				}
				if len(cat.Commands) != len(names) {
					t.Fatalf("%s commands = %+v, want %v", cat.Category, cat.Commands, names)
				}
				for i, cmd := range cat.Commands {
					if cmd.Name != names[i] {
						t.Fatalf("%s order = %+v, want %v", cat.Category, cat.Commands, names)
					}
					if !tc.owner && cmd.OwnerOnly {
						t.Fatalf("owner-only command %q leaked to non-owner", cmd.Name)
					}
				}
			}
		})
	}
	// Owner+group reuses the immutable catalog; a category filter in menu()
	// must not overwrite its backing array.
	before := renderMenuList(".", "all", router.Categories())
	got := visibleMenuCategories(router, true, true)
	if &got[0] != &router.Categories()[0] {
		t.Fatal("unfiltered owner+group view must reuse the router catalog")
	}
	cc := &dispatch.CommandContext{
		Envelope: ingest.Envelope{ChatJID: "g@g.us", SenderJID: ownerJID, IsGroup: true, Prefix: ".", Command: "menu", Args: []string{"umum"}},
		IsOwner:  true,
		Reply:    &captureMessenger{},
	}
	if err := (&Deps{Router: router}).menu()(context.Background(), cc); err != nil {
		t.Fatal(err)
	}
	if after := renderMenuList(".", "all", router.Categories()); after != before {
		t.Fatalf("menu category filter mutated router catalog:\nbefore=%s\nafter=%s", before, after)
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
