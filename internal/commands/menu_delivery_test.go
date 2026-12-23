package commands

import (
	"context"
	"errors"
	"fmt"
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
	"google.golang.org/protobuf/proto"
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

// TestMenuPickerFullListWithoutPagination proves the live category picker is
// ONE full scrollable list at the real inventory size (>10 categories): one
// single-row section per category, a row-owned "N Fitur" badge, no page rows
// or navigation copy, and every emitted row id routes to its category view.
func TestMenuPickerFullListWithoutPagination(t *testing.T) {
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
	if len(categories) <= 10 {
		t.Fatalf("menu fixture categories = %d, need >10 to exercise full scroll", len(categories))
	}
	if len(sent) != 1 {
		t.Fatalf("menu sends = %d, want exactly one full list", len(sent))
	}
	payload := decodeList(t, sent[0])
	if len(payload.Sections) != len(categories) {
		t.Fatalf("menu sections = %d, want %d category sections", len(payload.Sections), len(categories))
	}
	seen := map[string]bool{}
	labels := map[string]bool{}
	sectionTitles := map[string]bool{}
	for i, sec := range payload.Sections {
		if len(sec.Rows) != 1 {
			t.Fatalf("section %q rows = %d, want one category row", sec.Title, len(sec.Rows))
		}
		row := sec.Rows[0]
		if got := utf8.RuneCountInString(row.Title); got > listMaxTitleRunes {
			t.Fatalf("menu row %q = %d runes, max %d", row.Title, got, listMaxTitleRunes)
		}
		if row.Description == nil || *row.Description == "" {
			t.Fatalf("menu row %q has no description: %+v", row.ID, row)
		}
		if sec.Title == row.Title || sec.Title != menuCategoryDescription(categories[i].Category) {
			t.Fatalf("menu labels section=%q row=%q want=%q", sec.Title, row.Title, menuCategoryDescription(categories[i].Category))
		}
		if sectionTitles[sec.Title] {
			t.Fatalf("duplicate menu section title %q", sec.Title)
		}
		sectionTitles[sec.Title] = true
		if row.Title != menuCategoryLabel(categories[i].Category) {
			t.Fatalf("menu row title=%q want=%q", row.Title, menuCategoryLabel(categories[i].Category))
		}
		if strings.ContainsAny(row.Title, "0123456789") {
			t.Fatalf("menu row title %q carries a count", row.Title)
		}
		if labels[row.Title] {
			t.Fatalf("duplicate visible menu category %q", row.Title)
		}
		labels[row.Title] = true
		wantHighlight := fmt.Sprintf("✦ %d Fitur", len(categories[i].Commands))
		if sec.HighlightLabel != wantHighlight {
			t.Fatalf("section %q highlight = %q, want row-owned badge %q", sec.Title, sec.HighlightLabel, wantHighlight)
		}
		if strings.Contains(row.ID, "--page=") {
			t.Fatalf("menu emitted a page row: %+v", row)
		}
		fields := strings.Fields(strings.TrimPrefix(row.ID, "!"))
		if len(fields) == 0 || fields[0] != "menu" {
			t.Fatalf("menu row id %q is not a menu category target", row.ID)
		}
		if _, ok := h.router.Lookup(fields[0]); !ok {
			t.Fatalf("menu row %q target %q is not registered", row.ID, fields[0])
		}
		if seen[row.ID] {
			t.Fatalf("menu row %q repeated", row.ID)
		}
		seen[row.ID] = true

		// Tap-to-effect: decode the emitted row id through the real inbound
		// native-flow tap extractor, then run its command target.
		_, tapID := ingest.ExtractText(&waE2E.Message{InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
			InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
				NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
					ParamsJSON: proto.String(`{"id":"` + row.ID + `"}`),
				},
			},
		}})
		if tapID != row.ID {
			t.Fatalf("row tap id = %q, want %q", tapID, row.ID)
		}
		if err := invokeUX(t, h, uxEnvelope(fields[0], fields[1:]...), true); err != nil {
			t.Fatalf("tap %q: %v", row.ID, err)
		}
		if len(categories[i].Commands) == 0 {
			t.Fatalf("category %q has no commands", categories[i].Category)
		}
		helpPayload := decodeList(t, sent[len(sent)-1])
		wantHelpID := "!menu help " + categories[i].Commands[0].Name
		foundHelp := false
		for _, hs := range helpPayload.Sections {
			for _, hr := range hs.Rows {
				if hr.ID == wantHelpID {
					foundHelp = true
				}
			}
		}
		if !foundHelp {
			t.Fatalf("tap %q did not open non-mutating help row %q", row.ID, wantHelpID)
		}
	}
	if len(seen) != len(categories) {
		t.Fatalf("menu category rows = %d, want %d", len(seen), len(categories))
	}
	first := categories[0].Commands[0].Name
	h.msgr.replies = nil
	if err := invokeUX(t, h, uxEnvelope("menu", "help", first), true); err != nil {
		t.Fatalf("help tap for %q: %v", first, err)
	}
	if len(h.msgr.replies) != 1 || !strings.Contains(h.msgr.replies[0], uiCommand("!"+first)) {
		t.Fatalf("help reply for %q = %v", first, h.msgr.replies)
	}
}

// TestMenuLegacyPageArgIsNoOp keeps `.menu --page=N` harmless: it returns the
// same complete full list, never a page slice or navigation state.
func TestMenuLegacyPageArgIsNoOp(t *testing.T) {
	h := fullInventoryHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := invokeUX(t, h, uxEnvelope("menu"), true); err != nil {
		t.Fatal(err)
	}
	if err := invokeUX(t, h, uxEnvelope("menu", "--page=2"), true); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 2 {
		t.Fatalf("menu sends = %d, want 2", len(sent))
	}
	a, b := decodeList(t, sent[0]), decodeList(t, sent[1])
	if len(a.Sections) != len(b.Sections) {
		t.Fatalf("page arg changed sections: %d != %d", len(b.Sections), len(a.Sections))
	}
	for i := range a.Sections {
		if len(a.Sections[i].Rows) != len(b.Sections[i].Rows) || a.Sections[i].Rows[0].ID != b.Sections[i].Rows[0].ID {
			t.Fatalf("page arg changed section %d: %+v != %+v", i, b.Sections[i], a.Sections[i])
		}
	}
}

// TestMenuGameGamesMergedPresentationAndSelectors proves the duplicated
// game/games catalog categories become ONE Permainan section/row carrying both
// categories' commands, while both selectors still open that same merged view.
func TestMenuGameGamesMergedPresentationAndSelectors(t *testing.T) {
	h := newHarness(t)
	noop := func(context.Context, *dispatch.CommandContext) error { return nil }
	reg := dispatch.NewRegistry()
	for _, spec := range []dispatch.RouteSpec{
		{Name: "menu", Category: "umum", Handler: h.deps.menu()},
		{Name: "game", Aliases: []string{"games"}, Category: "game", Handler: noop},
		{Name: "mlbb", Category: "games", Handler: noop},
		{Name: "kataloggame", Category: "games", Handler: noop},
	} {
		if err := reg.Register(spec); err != nil {
			t.Fatal(err)
		}
	}
	h.router = reg.Freeze()
	h.deps.Router = h.router
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := invokeUX(t, h, uxEnvelope("menu"), true); err != nil {
		t.Fatal(err)
	}
	payload := decodeList(t, sent[0])
	permainan := 0
	wantSection := menuCategoryDescription("game")
	for _, sec := range payload.Sections {
		if sec.Title == wantSection {
			permainan++
			if len(sec.Rows) != 1 || sec.Rows[0].Title != "Permainan" || sec.Rows[0].ID != "!menu game" {
				t.Fatalf("Permainan section = %+v, want one row !menu game", sec.Rows)
			}
			if sec.HighlightLabel != "✦ 3 Fitur" {
				t.Fatalf("Permainan highlight = %q, want merged count ✦ 3 Fitur", sec.HighlightLabel)
			}
		}
	}
	if permainan != 1 {
		t.Fatalf("Permainan sections = %d, want exactly 1 merged category", permainan)
	}
	if _, ok := h.router.Lookup("games"); !ok {
		t.Fatal("game alias games was dropped")
	}
	helpTaps := map[string]string{}
	for _, sel := range []string{"game", "games"} {
		before := len(sent)
		if err := invokeUX(t, h, uxEnvelope("menu", sel), true); err != nil {
			t.Fatal(err)
		}
		if len(sent) != before+1 {
			t.Fatalf(".menu %s sent %d interactive messages, want one native help list", sel, len(sent)-before)
		}
		helpPayload := decodeList(t, sent[len(sent)-1])
		seenRows := map[string]bool{}
		for _, sec := range helpPayload.Sections {
			if len(sec.Rows) != 1 {
				t.Fatalf(".menu %s help section %q rows = %d, want one", sel, sec.Title, len(sec.Rows))
			}
			row := sec.Rows[0]
			if !strings.HasPrefix(row.ID, "!menu help ") {
				t.Fatalf(".menu %s help row %q is not a non-mutating help target", sel, row.ID)
			}
			helpTaps[row.ID] = row.Title
			seenRows[row.Title] = true
		}
		for _, want := range []string{"!game", "!mlbb", "!kataloggame"} {
			if !seenRows[want] {
				t.Fatalf(".menu %s native help lost %q: %v", sel, want, seenRows)
			}
		}
	}
	if len(sent) != 3 {
		t.Fatalf("menu help sheets = %d, want 3 (root + two aliases)", len(sent))
	}
	for id, title := range helpTaps {
		fields := strings.Fields(strings.TrimPrefix(id, "!"))
		if len(fields) != 3 || fields[0] != "menu" || fields[1] != "help" {
			t.Fatalf("emitted help row id = %q, want !menu help <command>", id)
		}
		beforeSent, beforeReplies := len(sent), len(h.msgr.replies)
		if err := invokeUX(t, h, uxEnvelope(fields[0], fields[1:]...), true); err != nil {
			t.Fatalf("help tap %q: %v", id, err)
		}
		if len(sent) != beforeSent {
			t.Fatalf("non-mutating help tap %q emitted another interactive payload", id)
		}
		if len(h.msgr.replies) != beforeReplies+1 || !strings.Contains(h.msgr.replies[len(h.msgr.replies)-1], uiCommand(title)) {
			t.Fatalf("help tap %q reply = %v, want command usage for %s", id, h.msgr.replies[beforeReplies:], title)
		}
	}
}

func fullMenuAliases() []ingest.Envelope {
	return []ingest.Envelope{
		uxEnvelope("allmenu"),
		uxEnvelope("menuall"),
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
				for _, cat := range visibleMenuCategories(h.router, true, true) {
					for _, cmd := range cat.Commands {
						if !strings.Contains(caption, uiCommand("!"+cmd.Name)) {
							t.Fatalf("caption lost command %q", cmd.Name)
						}
					}
				}
			})
		}
	}
}

// TestFullMenuInteractiveAliasesDoNotDuplicateText covers the small-menu
// harness case too: every alias shares menuAllBody and stays exactly one bubble.
func TestFullMenuInteractiveAliasesDoNotDuplicateText(t *testing.T) {
	// Both routes share menuAllBody; this is the small-menu case where the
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
	if got := media.images[0]; !strings.Contains(got, menuCategoryHeading) {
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
	text := renderFullMenu("!", true, h.router.Categories())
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
	text := renderFullMenu("!", true, visibleMenuCategories(h.router, true, true))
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
	before := renderFullMenu(".", true, router.Categories())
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
	if after := renderFullMenu(".", true, router.Categories()); after != before {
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
