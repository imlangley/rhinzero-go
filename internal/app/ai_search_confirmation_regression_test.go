package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// NSFW AI search: the model may express the intent, but no provider call may
// happen before the requesting user taps Ya. The inserted --confirm is trusted
// runtime state, never model input.

type nsfwFixture struct {
	a           *App
	replies     *captureReply
	interactive *captureInteractive
	media       *bridgeMedia
	tr          *searchTransport
	provider    *scriptedMemoryProvider
}

func nsfwSetup(t *testing.T, source, args string) nsfwFixture {
	t.Helper()
	a, replies, media := bridgeApp(t)
	interactive := &captureInteractive{}
	a.pending.cmdDeps.InteractiveSender = interactive
	tr := newSearchTransport(t)
	a.pending.search.Fetch = tr.fetch
	p := bridgeWireAction(t, a, bridgeActionCall(t, source, args))
	return nsfwFixture{a: a, replies: replies, interactive: interactive, media: media, tr: tr, provider: p}
}

func (f nsfwFixture) assertOffered(t *testing.T) {
	t.Helper()
	if len(f.provider.reqs) != 1 {
		t.Fatalf("completions=%d", len(f.provider.reqs))
	}
	if len(f.interactive.sent) != 1 {
		t.Fatalf("offers=%d, want one warning", len(f.interactive.sent))
	}
	if f.tr.total() != 0 {
		t.Fatalf("provider called before user tap: %d", f.tr.total())
	}
	if f.media.count(func(m *bridgeMedia) int { return m.images + m.videos }) != 0 {
		t.Fatal("media sent before user tap")
	}
	rows := passiveLedger(t, f.a)
	if len(rows) > 1 {
		t.Fatalf("ledger after offer=%+v", rows)
	}
	for _, row := range rows {
		if row.Status != "committed" {
			t.Fatalf("ledger after offer=%+v", rows)
		}
	}
}

func (f nsfwFixture) click(t *testing.T, id, chat, sender, button string) {
	t.Helper()
	var got dispatch.Result
	if chat == passiveChat {
		got = f.a.HandleInboundMessage(context.Background(), dmEvent(id, chat, sender, button))
	} else {
		got = f.a.HandleInboundMessage(context.Background(), groupEvent(id, chat, sender, button))
	}
	if got != dispatch.ResultOK {
		t.Fatalf("click dispatch=%v", got)
	}
}

func TestAISearchNSFWPrivateOfferNoFetch(t *testing.T) {
	f := nsfwSetup(t, "action_pixiv_nsfw", `{"query":"sakura","amount":10}`)
	bridgeDispatch(t, f.a, dmEvent("nsfw-offer", passiveUser, passiveUser, "cari pixiv nsfw sakura"))
	f.assertOffered(t)
	if len(f.replies.texts) != 0 {
		t.Fatalf("offer sent extra text=%q", f.replies.texts)
	}
}

func TestAISearchNSFWTapRunsProvider(t *testing.T) {
	f := nsfwSetup(t, "action_danbooru", `{"query":"sakura --nsfw","amount":10}`)
	if err := f.a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Owner = []string{passiveUser}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	bridgeDispatch(t, f.a, dmEvent("nsfw-admin-src", passiveUser, passiveUser, "cari danbooru nsfw sakura"))
	f.assertOffered(t)
	confirm, _ := confirmIDsFromMessage(t, f.interactive.sent[0])
	f.click(t, "nsfw-admin-click", passiveChat, passiveUser, confirm)
	if got := f.media.count(func(m *bridgeMedia) int { return m.images }); got != 10 {
		t.Fatalf("images sent=%d, want 10 after user tap (fetch=%d ledger=%+v replies=%q)", got, f.tr.total(), passiveLedger(t, f.a), f.replies.texts)
	}
	fetches := f.tr.total()
	if fetches == 0 {
		t.Fatal("confirmed tap made no provider request")
	}
	if got := f.tr.param("danbooru.donmai.us", "limit"); got != "10" {
		t.Fatalf("confirmed provider limit=%q, want preserved amount 10", got)
	}
	rows := passiveLedger(t, f.a)
	if len(rows) > 2 {
		t.Fatalf("ledger after confirm=%+v", rows)
	}
	for _, row := range rows {
		if row.Status != "committed" {
			t.Fatalf("confirmed tap left a non-committed row: %+v", rows)
		}
	}
	ledgerRows := len(rows)
	// Same token: consumed, never a second search or charge.
	f.click(t, "nsfw-admin-replay", passiveChat, passiveUser, confirm)
	if f.tr.total() != fetches || f.media.count(func(m *bridgeMedia) int { return m.images }) != 10 || len(passiveLedger(t, f.a)) != ledgerRows {
		t.Fatal("replayed confirmation re-ran the search or charged again")
	}
}

func TestAISearchNSFWCancelNoWork(t *testing.T) {
	f := nsfwSetup(t, "action_pixiv_nsfw", `{"query":"sakura","amount":10}`)
	bridgeDispatch(t, f.a, dmEvent("nsfw-cancel-src", passiveUser, passiveUser, "cari pixiv nsfw sakura"))
	f.assertOffered(t)
	_, cancel := confirmIDsFromMessage(t, f.interactive.sent[0])
	f.click(t, "nsfw-cancel-click", passiveChat, passiveUser, cancel)
	if f.tr.total() != 0 || f.media.count(func(m *bridgeMedia) int { return m.images }) != 0 {
		t.Fatal("Batal still searched")
	}
	rows := passiveLedger(t, f.a)
	if len(rows) != 1 || rows[0].Status != "committed" {
		t.Fatalf("Batal ledger=%+v", rows)
	}
	if len(f.replies.texts) != 1 || !strings.Contains(f.replies.texts[0], "batal") {
		t.Fatalf("Batal reply=%q", f.replies.texts)
	}
}

func TestAISearchNSFWForeignTap(t *testing.T) {
	f := nsfwSetup(t, "action_pixiv_nsfw", `{"query":"sakura","amount":10}`)
	bridgeDispatch(t, f.a, dmEvent("nsfw-foreign-src", passiveUser, passiveUser, "cari pixiv nsfw sakura"))
	f.assertOffered(t)
	confirm, _ := confirmIDsFromMessage(t, f.interactive.sent[0])
	if _, err := f.a.Store.GetOrCreateProfile(context.Background(), passiveOwner, "outsider"); err != nil {
		t.Fatal(err)
	}
	f.click(t, "nsfw-foreign-click", passiveChat, passiveOwner, confirm)
	if f.tr.total() != 0 || f.media.count(func(m *bridgeMedia) int { return m.images }) != 0 {
		t.Fatal("foreign actor ran the search")
	}
	if len(passiveLedger(t, f.a)) != 1 {
		t.Fatal("foreign click changed the ledger")
	}
}

// NSFW is private-only in code: a group request is one no-work hint, no consent
// offer and no provider call, regardless of admin status.
func TestAISearchNSFWGroupDeniedBeforeConsent(t *testing.T) {
	cases := []struct {
		name   string
		source string
		args   string
		text   string
	}{
		{"danbooru", "action_danbooru", `{"query":"sakura --nsfw","amount":10}`, ".rhin cari danbooru nsfw sakura"},
		{"pixiv", "action_pixiv_nsfw", `{"query":"sakura","amount":10}`, ".rhin cari pixiv nsfw sakura"},
		{"waifu", "action_waifu", `{"query":"waifu --nsfw","amount":10}`, ".rhin cari waifu nsfw"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := nsfwSetup(t, tc.source, tc.args)
			f.a.pending.dispatcher.Groups = denyGroupAdmin{}
			bridgeDispatch(t, f.a, groupEvent("nsfw-group-"+tc.name, passiveGroup, passiveUser, tc.text))
			if len(f.interactive.sent) != 0 {
				t.Fatal("group NSFW offered a consent prompt")
			}
			if f.tr.total() != 0 || f.media.count(func(m *bridgeMedia) int { return m.images + m.videos }) != 0 {
				t.Fatal("group NSFW reached the provider or sent media")
			}
			if len(f.replies.texts) != 1 || !strings.Contains(f.replies.texts[0], "private") {
				t.Fatalf("group NSFW hint=%q, want one private-only correction", f.replies.texts)
			}
			rows := passiveLedger(t, f.a)
			if len(rows) != 1 || rows[0].Command != "rhin" || rows[0].Status != "refunded" {
				t.Fatalf("group NSFW ledger=%+v, want only the refunded AI lease", rows)
			}
		})
	}
}

func TestAISearchNSFWPixivNotConfiguredHonest(t *testing.T) {
	f := nsfwSetup(t, "action_pixiv_nsfw", `{"query":"sakura","amount":10}`)
	bridgeDispatch(t, f.a, dmEvent("nsfw-pixiv-src", passiveUser, passiveUser, "cari pixiv nsfw sakura"))
	f.assertOffered(t)
	confirm, _ := confirmIDsFromMessage(t, f.interactive.sent[0])
	f.click(t, "nsfw-pixiv-click", passiveChat, passiveUser, confirm)
	if f.tr.total() != 0 || f.media.count(func(m *bridgeMedia) int { return m.images }) != 0 {
		t.Fatal("unconfigured pixiv still fetched or sent")
	}
	rows := passiveLedger(t, f.a)
	for _, row := range rows[1:] {
		if row.Status == "committed" {
			t.Fatalf("unconfigured provider burned child cost: %+v", rows)
		}
	}
	if len(f.replies.texts) != 1 {
		t.Fatalf("not-configured replies=%q, want one honest bubble", f.replies.texts)
	}
}

func TestAISearchNSFWModelConfirmRejected(t *testing.T) {
	if _, err := actionBySource(t, "pixiv_nsfw").Build([]byte(`{"query":"sakura --confirm"}`)); err == nil {
		t.Fatal("model-supplied --confirm was accepted")
	}
	f := nsfwSetup(t, "action_pixiv_nsfw", `{"query":"sakura --confirm","amount":10}`)
	bridgeDispatch(t, f.a, dmEvent("nsfw-model-confirm", passiveUser, passiveUser, "cari pixiv nsfw sakura"))
	if len(f.interactive.sent) != 0 || f.tr.total() != 0 {
		t.Fatal("model --confirm reached the offer or provider")
	}
}

// ── picked-source (chooser) NSFW consent ───────────────────────────────────

// chooserRowID returns the opaque one-shot token of the row whose label names
// the source: the emitted id is never the internal imgsrc_* name, so a device
// tap selects by label and this helper must do the same.
func chooserRowID(t *testing.T, msg *waE2E.Message, want string) string {
	t.Helper()
	leaf, _ := ingest.UnwrapMessage(msg)
	var params struct {
		Sections []struct {
			Rows []struct {
				Title string `json:"title"`
				ID    string `json:"id"`
			} `json:"rows"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(leaf.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()[0].GetButtonParamsJSON()), &params); err != nil {
		t.Fatalf("chooser params: %v", err)
	}
	for _, sec := range params.Sections {
		for _, row := range sec.Rows {
			if strings.Contains(row.Title, want) {
				return row.ID
			}
		}
	}
	t.Fatalf("chooser row %q missing", want)
	return ""
}

func chooserListClick(id, rowID string) *events.Message {
	ev := dmEvent(id, passiveUser, passiveUser, "")
	ev.Message = &waE2E.Message{ListResponseMessage: &waE2E.ListResponseMessage{
		SingleSelectReply: &waE2E.ListResponseMessage_SingleSelectReply{SelectedRowID: proto.String(rowID)},
	}}
	return ev
}

// TestAIImageChooserNSFWTapConsent proves a picked NSFW source sends a warning
// first, executes nothing, then one user-owned Ya runs the preserved amount;
// foreign and replayed taps never run it.
func TestAIImageChooserNSFWTapConsent(t *testing.T) {
	a, _, media := bridgeApp(t)
	interactive := &captureInteractive{}
	a.pending.cmdDeps.InteractiveSender = interactive
	tr := newSearchTransport(t)
	a.pending.search.Fetch = tr.fetch
	// danbooru NSFW in private is owner/admin-gated; this user owns the bot.
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Owner = []string{passiveUser}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	bridgeWireAction(t, a, bridgeActionCall(t, "action_image_source_chooser",
		`{"msg":"pilih source dulu","query":"sakura --nsfw","amount":10}`))
	bridgeDispatch(t, a, dmEvent("chooser-nsfw-src", passiveUser, passiveUser, "cari gambar nsfw sakura"))
	if len(interactive.sent) != 1 {
		t.Fatalf("chooser sent=%d", len(interactive.sent))
	}
	row := chooserRowID(t, interactive.sent[0], "Danbooru")
	bridgeDispatch(t, a, chooserListClick("chooser-nsfw-pick", row))
	if tr.total() != 0 || media.count(func(m *bridgeMedia) int { return m.images }) != 0 {
		t.Fatal("picker tap ran the provider before consent")
	}
	if len(interactive.sent) != 2 {
		t.Fatalf("offers=%d, want list + NSFW warning", len(interactive.sent))
	}
	confirm, _ := confirmIDsFromMessage(t, interactive.sent[1])
	if _, err := a.Store.GetOrCreateProfile(context.Background(), passiveOwner, "outsider"); err != nil {
		t.Fatal(err)
	}
	bridgeDispatch(t, a, dmEvent("chooser-nsfw-foreign", passiveUser, passiveOwner, confirm))
	if tr.total() != 0 {
		t.Fatal("foreign tap executed the confirmed search")
	}
	bridgeDispatch(t, a, dmEvent("chooser-nsfw-yes", passiveUser, passiveUser, confirm))
	if got := media.count(func(m *bridgeMedia) int { return m.images }); got != 10 {
		t.Fatalf("images sent=%d, want 10 from the preserved chooser amount", got)
	}
	fetches := tr.total()
	if fetches == 0 {
		t.Fatal("confirmed tap made no provider request")
	}
	if got := tr.param("danbooru.donmai.us", "limit"); got != "10" {
		t.Fatalf("provider limit=%q, want 10", got)
	}
	ledgerRows := len(passiveLedger(t, a))
	bridgeDispatch(t, a, dmEvent("chooser-nsfw-replay", passiveUser, passiveUser, confirm))
	if tr.total() != fetches || media.count(func(m *bridgeMedia) int { return m.images }) != 10 || len(passiveLedger(t, a)) != ledgerRows {
		t.Fatal("replayed Ya re-ran the search or charged again")
	}
}

// TestAIImageChooserNSFWCancel proves Batal runs nothing and leaves the AI
// lease alone (no child provider or child charge).
func TestAIImageChooserNSFWCancel(t *testing.T) {
	a, replies, media := bridgeApp(t)
	interactive := &captureInteractive{}
	a.pending.cmdDeps.InteractiveSender = interactive
	tr := newSearchTransport(t)
	a.pending.search.Fetch = tr.fetch
	bridgeWireAction(t, a, bridgeActionCall(t, "action_image_source_chooser",
		`{"msg":"pilih source dulu","query":"sakura"}`))
	bridgeDispatch(t, a, dmEvent("chooser-nsfw-cancel-src", passiveUser, passiveUser, "cari pixiv nsfw sakura"))
	if len(interactive.sent) != 1 {
		t.Fatalf("chooser sent=%d", len(interactive.sent))
	}
	row := chooserRowID(t, interactive.sent[0], "Pixiv NSFW")
	bridgeDispatch(t, a, chooserListClick("chooser-nsfw-cancel-pick", row))
	if tr.total() != 0 || len(interactive.sent) != 2 {
		t.Fatalf("picker tap fetched or omitted the warning: fetch=%d offers=%d", tr.total(), len(interactive.sent))
	}
	_, cancel := confirmIDsFromMessage(t, interactive.sent[1])
	bridgeDispatch(t, a, dmEvent("chooser-nsfw-cancel", passiveUser, passiveUser, cancel))
	if tr.total() != 0 || media.count(func(m *bridgeMedia) int { return m.images }) != 0 {
		t.Fatal("Batal still searched")
	}
	rows := passiveLedger(t, a)
	if len(rows) != 1 || rows[0].Status != "committed" {
		t.Fatalf("Batal ledger=%+v", rows)
	}
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "batal") {
		t.Fatalf("Batal reply=%q", replies.texts)
	}
}
