package commands

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// chidLister hosts the newsletter seam on the GroupLister field, exactly like
// the production adapter.
type chidLister struct {
	fakeNative
	info NewsletterInfo
	err  error
	code string
}

func (c *chidLister) NewsletterInfoByInvite(_ context.Context, code string) (NewsletterInfo, error) {
	c.code = code
	return c.info, c.err
}

func (c *chidLister) NewsletterReact(context.Context, string, int, string) error { return nil }

func channelChID(t *testing.T, h *harness) config.MenuChID {
	t.Helper()
	return h.cfg.Snapshot().Cfg.Menu.ChID
}

func TestSetChIDFromLinkPersistsProviderIdentity(t *testing.T) {
	h := newHarness(t)
	lister := &chidLister{info: NewsletterInfo{JID: "120363000000000001@newsletter", Name: "Saluran Uji", InviteCode: "AbC_-9"}}
	h.deps.GroupLister = lister

	const link = "https://whatsapp.com/channel/AbC_-9"
	if err := invokeUX(t, h, uxEnvelope("set", "chid", link), true); err != nil {
		t.Fatal(err)
	}
	if lister.code != "AbC_-9" {
		t.Fatalf("invite code = %q", lister.code)
	}
	ch := channelChID(t, h)
	if ch.NewsletterJID != "120363000000000001@newsletter" || ch.NewsletterName != "Saluran Uji" || ch.ChannelURL != link {
		t.Fatalf("chId = %+v", ch)
	}
	loaded, _, err := config.LoadFileWithRecovery(filepath.Join(h.cfgDir, "config.json"))
	if err != nil || loaded.Cfg.Menu.ChID.ChannelURL != link {
		t.Fatalf("persisted chId = %+v, err=%v", loaded.Cfg.Menu.ChID, err)
	}
}

func TestSetChIDProviderFailureLeavesConfig(t *testing.T) {
	h := newHarness(t)
	if err := h.cfg.Update(func(fc *config.FileConfig) error {
		fc.Cfg.Menu.ChID = config.MenuChID{NewsletterJID: "120363000000000009@newsletter", NewsletterName: "Lama", ChannelURL: "https://whatsapp.com/channel/old"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.deps.GroupLister = &chidLister{err: context.DeadlineExceeded}
	if err := invokeUX(t, h, uxEnvelope("set", "chid", "https://whatsapp.com/channel/new"), true); err != nil {
		t.Fatal(err)
	}
	if out := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(out, "pengaturan lu belum berubah") {
		t.Fatalf("provider failure reply = %q", out)
	}
	if ch := channelChID(t, h); ch.NewsletterJID != "120363000000000009@newsletter" || ch.ChannelURL != "https://whatsapp.com/channel/old" {
		t.Fatalf("provider failure changed chId = %+v", ch)
	}
}

func TestSetChIDFromQuotedChannelKeepsOldURL(t *testing.T) {
	h := newHarness(t)
	if err := h.cfg.Update(func(fc *config.FileConfig) error {
		fc.Cfg.Menu.ChID = config.MenuChID{ChannelURL: "https://whatsapp.com/channel/lama", ServerMessageID: 7}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	raw := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		ContextInfo: &waE2E.ContextInfo{
			ForwardedNewsletterMessageInfo: &waE2E.ContextInfo_ForwardedNewsletterMessageInfo{
				NewsletterJID:   proto.String("120363000000000002@newsletter"),
				NewsletterName:  proto.String("Kanal Quote"),
				ServerMessageID: proto.Int32(99),
			},
		},
	}}
	var cards []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		cards = append(cards, msg)
		return nil
	})
	env := uxEnvelope("set", "chid")
	env.Quoted = &ingest.QuotedMessage{RawQuoted: raw}
	if err := invokeUX(t, h, env, true); err != nil {
		t.Fatal(err)
	}
	ch := channelChID(t, h)
	if ch.NewsletterJID != "120363000000000002@newsletter" || ch.NewsletterName != "Kanal Quote" || ch.ServerMessageID != 99 {
		t.Fatalf("quoted chId = %+v", ch)
	}
	if ch.ChannelURL != "https://whatsapp.com/channel/lama" {
		t.Fatalf("quoted path changed URL to %q", ch.ChannelURL)
	}
	if len(cards) != 1 || len(h.msgr.replies) != 0 {
		t.Fatalf("channel card sends = %d replies = %v, want one card", len(cards), h.msgr.replies)
	}
	body, wire := nativeBody(t, cards[0]), cards[0].String()
	if !strings.Contains(body, "Tautan kanal tidak berubah") || strings.Contains(body, "https://") || !strings.Contains(wire, "Buka Kanal") {
		t.Fatalf("channel card body = %q, want the link only on its button", body)
	}
}

func TestSetChIDResetAndStatus(t *testing.T) {
	h := newHarness(t)
	if err := h.cfg.Update(func(fc *config.FileConfig) error {
		fc.Cfg.Menu.ChID = config.MenuChID{NewsletterJID: "120363000000000003@newsletter", NewsletterName: "N", ChannelURL: "https://whatsapp.com/channel/x"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := invokeUX(t, h, uxEnvelope("set", "chid", "reset"), true); err != nil {
		t.Fatal(err)
	}
	if ch := channelChID(t, h); ch != (config.MenuChID{}) {
		t.Fatalf("reset chId = %+v", ch)
	}
	if err := invokeUX(t, h, uxEnvelope("set", "chid"), true); err != nil {
		t.Fatal(err)
	}
	if out := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(out, "Kanal Menu") || !strings.Contains(out, "set chid") {
		t.Fatalf("status reply = %q", out)
	}
}

// registerHubCommands registers one noop route for every command the hub
// references but the base harness does not register, so the full category map
// can be exercised offline.
func registerHubCommands(t *testing.T, h *harness) *dispatch.Router {
	t.Helper()
	reg := dispatch.NewRegistry()
	if err := Register(reg, h.deps); err != nil {
		t.Fatal(err)
	}
	for _, cat := range setHubCategories {
		for _, item := range cat.items {
			if item.opener {
				continue // opens a category, not a command
			}
			if _, _, ok := h.deps.setHubValue(item.key, &h.deps.Config.Snapshot().Cfg); ok {
				continue
			}
			// Duplicate names already registered by Register are ignored: the
			// real route stays and the hub sees it either way.
			_ = reg.Register(dispatch.RouteSpec{
				Name: item.key, Category: "owner", OwnerOnly: true,
				Handler: func(context.Context, *dispatch.CommandContext) error { return nil },
			})
		}
	}
	router := reg.Freeze()
	h.router = router
	h.deps.Router = router
	return router
}

// TestSetHubCategoriesResolveAndSerializeClean proves the ONE full hub list
// carries every category section and setting row, row targets are real routes,
// every row carries its own description, and no page/navigation rows or
// aggregate badges exist (a highlighted section is one-row).
func TestSetHubCategoriesResolveAndSerializeClean(t *testing.T) {
	h := newHarness(t)
	router := registerHubCommands(t, h)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := invokeUX(t, h, uxEnvelope("set"), true); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want one full hub list", len(sent))
	}
	payload := decodeList(t, sent[0])
	seen := map[string]bool{}
	rows := 0
	for _, section := range payload.Sections {
		if section.Title == "Halaman" || strings.HasPrefix(section.Title, "Halaman") {
			t.Fatalf("hub kept a page-navigation section: %q", section.Title)
		}
		if len(section.Rows) > 1 && section.HighlightLabel != "" {
			t.Fatalf("section %q has aggregate highlight %q on %d rows", section.Title, section.HighlightLabel, len(section.Rows))
		}
		if section.HighlightLabel != "" && len(section.Rows) != 1 {
			t.Fatalf("highlighted section %q must have one row", section.Title)
		}
		for _, row := range section.Rows {
			rows++
			if row.Description == nil || *row.Description == "" {
				t.Fatalf("row %q carries no description", row.ID)
			}
			if strings.HasPrefix(row.Title, "Berikutnya") || strings.HasPrefix(row.Title, "Sebelumnya") {
				t.Fatalf("hub emitted a navigation row: %+v", row)
			}
			if got := utf8.RuneCountInString(row.Title); got > listMaxTitleRunes {
				t.Fatalf("row %q title = %d runes, max %d", row.Title, got, listMaxTitleRunes)
			}
			_, tapID := ingest.ExtractText(&waE2E.Message{InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
				InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
					NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
						ParamsJSON: proto.String(`{"id":"` + row.ID + `"}`),
					},
				},
			}})
			if tapID != row.ID {
				t.Fatalf("hub row tap id = %q, want %q", tapID, row.ID)
			}
			fields := strings.Fields(strings.TrimPrefix(row.ID, "!"))
			if len(fields) == 0 || len(fields) > 2 {
				t.Fatalf("row id %q is not a command target", row.ID)
			}
			if fields[0] == "set" && len(fields) == 2 && strings.HasPrefix(fields[1], "--page=") {
				t.Fatalf("hub emitted a page row: %q", row.ID)
			}
			target := fields[0]
			if _, ok := router.Lookup(target); !ok {
				t.Fatalf("row %q target %q is not registered", row.ID, target)
			}
			if seen[row.ID] {
				t.Fatalf("hub row %q repeated", row.ID)
			}
			seen[row.ID] = true
		}
	}
	if rows <= 10 {
		t.Fatalf("hub rows = %d, want >10 in the full list", rows)
	}
	cfg := &h.deps.Config.Snapshot().Cfg
	expected := map[string]bool{}
	for _, cat := range setHubCategories {
		for _, section := range h.deps.setCategorySections(cat, cfg, "!", true) {
			if section.Title == "Pengaturan "+strings.ToLower(cat.title) {
				t.Fatalf("setting %q has no purpose heading", section.Rows[0].Title)
			}
			expected[section.Rows[0].RowID] = true
		}
	}
	if len(seen) != len(expected) {
		t.Fatalf("hub rows = %d, want %d", len(seen), len(expected))
	}
	for id := range expected {
		if !seen[id] {
			t.Fatalf("hub list never reached %q", id)
		}
	}
	// Old page args are harmless no-ops: the same full list is returned.
	if err := invokeUX(t, h, uxEnvelope("set", "--page=2"), true); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 2 {
		t.Fatalf("page-arg hub sends = %d, want 2", len(sent))
	}
	if a, b := decodeList(t, sent[0]), decodeList(t, sent[1]); len(a.Sections) != len(b.Sections) {
		t.Fatalf("page arg changed hub sections: %d != %d", len(b.Sections), len(a.Sections))
	}
	// Unknown categories are one usage reply that points at the full menu.
	if err := invokeUX(t, h, uxEnvelope("set", "nope"), true); err != nil {
		t.Fatal(err)
	}
	if out := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(out, "`!set`") {
		t.Fatalf("unknown category hint = %q", out)
	}
}

// TestSetCategoryFiltersToItsItems proves `.set <kategori>` sends only that
// category and drops routes the build does not have.
func TestSetCategoryFiltersToItsItems(t *testing.T) {
	h := newHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := invokeUX(t, h, uxEnvelope("set", "tampilan"), true); err != nil {
		t.Fatal(err)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("tampilan category sent a redundant text bubble: %v", h.msgr.replies)
	}
	var rowTitles []string
	for _, section := range decodeList(t, sent[0]).Sections {
		if len(section.Rows) != 1 {
			t.Fatalf("settings section %q has %d rows, want one", section.Title, len(section.Rows))
		}
		rowTitles = append(rowTitles, section.Rows[0].Title)
	}
	joined := strings.Join(rowTitles, "\n")
	for _, want := range []string{"Tipe menu", "Prefix", "Kanal menu"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("tampilan rows missing %q: %q", want, joined)
		}
	}
	if strings.Contains(joined, "Indikator mengetik") || strings.Contains(joined, "Atur paket") {
		t.Fatalf("tampilan rows leaked other categories: %q", joined)
	}
	// A command with no route in this build stays out of its category.
	if err := invokeUX(t, h, uxEnvelope("set", "lanjutan"), true); err != nil {
		t.Fatal(err)
	}
	out := h.msgr.replies[len(h.msgr.replies)-1]
	if strings.Contains(out, "Atur paket") {
		t.Fatalf("unregistered command advertised: %q", out)
	}
	if !strings.Contains(out, "belum punya pengaturan") {
		t.Fatalf("empty category reply = %q", out)
	}
}

// TestSetMediaMenuRowOpensCategory pins the live device regression: the hub row
// titled "Media menu" must open the media category (what `.set media` shows),
// never `.setthumb` — a command that can only succeed with attached media, so a
// picker tap always dead-ended in "reply atau kirim gambarnya dulu ya".
func TestSetMediaMenuRowOpensCategory(t *testing.T) {
	h := newHarness(t)
	registerHubCommands(t, h)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := invokeUX(t, h, uxEnvelope("set"), true); err != nil {
		t.Fatal(err)
	}
	var rowID, section string
	for _, sec := range decodeList(t, sent[0]).Sections {
		for _, row := range sec.Rows {
			if strings.Contains(row.ID, "setthumb") {
				t.Fatalf("hub advertises the media-upload command as a row: %q", row.ID)
			}
			if row.Title == "Media menu" {
				rowID, section = row.ID, sec.Title
			}
		}
	}
	if rowID != "!set media" || section == "" || section == "Media menu" {
		t.Fatalf("Media menu row = %q in section %q, want !set media in a descriptive section", rowID, section)
	}

	// The category it opens is the `.set media` view: the batch value plus the
	// setthumb instruction, and no dead-end upload row.
	sent = nil
	if err := invokeUX(t, h, uxEnvelope("set", "media"), true); err != nil {
		t.Fatal(err)
	}
	payload := decodeList(t, sent[0])
	var ids []string
	for _, row := range payload.Sections[0].Rows {
		ids = append(ids, row.ID)
		if strings.Contains(row.ID, "setthumb") {
			t.Fatalf("media category still offers the upload command as a row: %q", row.ID)
		}
	}
	if strings.Join(ids, ",") != "!set batch" {
		t.Fatalf("media category rows = %v, want the batch setting", ids)
	}
	if body := menuInteractive(sent[0]).GetBody().GetText(); !strings.Contains(body, "setthumb") {
		t.Fatalf("media category dropped the setthumb instruction: %q", body)
	}
}

// TestSetHubJSONCarriesDescription keeps the raw payload contract explicit.
func TestSetHubJSONCarriesDescription(t *testing.T) {
	h := newHarness(t)
	registerHubCommands(t, h)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := invokeUX(t, h, uxEnvelope("set", "tampilan"), true); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatal("no interactive category list")
	}
	raw := menuSectionsButton(t, sent[0]).GetButtonParamsJSON()
	if !strings.Contains(raw, `"description"`) {
		t.Fatal("category payload carries no description field")
	}
}
