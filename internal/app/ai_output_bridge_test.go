package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

type captureInteractive struct{ sent []*waE2E.Message }

func (c *captureInteractive) SendInteractive(_ context.Context, _ string, msg *waE2E.Message) error {
	c.sent = append(c.sent, msg)
	return nil
}

// TestAIParityOutputBridgeTerminal proves a model output action reaches the
// real interactive sender once, owns the turn, and is never followed by a
// second text bubble or synthesis call.
func TestAIParityOutputBridgeTerminal(t *testing.T) {
	a, replies := e2eApp(t)
	wirePassive(t, a, "unused", false)
	interactive := &captureInteractive{}
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	deps.InteractiveSender = interactive
	p := &scriptedMemoryProvider{call: &ai.ToolCall{ID: "btn-1", Name: "action_send_button",
		Arguments: json.RawMessage(`{"msg":"mau yang mana?","footer":"pilih","buttons":[{"displayText":"Iya","id":"yes"},{"displayText":"Enggak","id":"no"}]}`)}}
	wireMemoryProvider(t, a, p)
	if got := a.HandleInboundMessage(context.Background(), dmEvent("out-btn-1", passiveUser, passiveUser, "tanya gua iya atau enggak")); got != dispatch.ResultOK {
		t.Fatalf("dispatch=%v", got)
	}
	if len(p.reqs) != 1 || len(interactive.sent) != 1 || len(replies.texts) != 0 {
		t.Fatalf("provider=%d interactive=%d text=%d, want one terminal interactive", len(p.reqs), len(interactive.sent), len(replies.texts))
	}
	if len(passiveLedger(t, a)) != 1 {
		t.Fatal("output action must not add a second lease")
	}
	// The stored choices are opaque and clickable through the registered route.
	route, ok := a.Router.Lookup("ai_choice")
	if !ok {
		t.Fatal("ai_choice route missing")
	}
	if route.Spec.Handler == nil {
		t.Fatal("ai_choice has no handler")
	}
	if strings.Contains(replies.texts2(), "mau yang mana?") {
		t.Fatal("body was duplicated as plain text")
	}
}

// texts2 is a small guard helper for the assertion above (keeps the test
// readable when replies are empty).
func (c *captureReply) texts2() string { return strings.Join(c.texts, "\n") }

func TestAIParityOutputRealButtonRoundTrip(t *testing.T) {
	a, replies := e2eApp(t)
	wirePassive(t, a, "unused", false)
	sender := &captureInteractive{}
	a.pending.cmdDeps.InteractiveSender = sender
	p := &scriptedMemoryProvider{call: &ai.ToolCall{ID: "btn-roundtrip", Name: "action_send_button",
		Arguments: json.RawMessage(`{"msg":"pilih","buttons":[{"displayText":"Lanjut","id":"next"}]}`)}, text: "lanjut sekali"}
	wireMemoryProvider(t, a, p)
	if got := a.HandleInboundMessage(context.Background(), dmEvent("out-roundtrip", passiveUser, passiveUser, "beri pilihan")); got != dispatch.ResultOK {
		t.Fatal(got)
	}
	leaf, _ := ingest.UnwrapMessage(sender.sent[0])
	var button struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(leaf.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()[0].GetButtonParamsJSON()), &button); err != nil {
		t.Fatal(err)
	}
	click := dmEvent("out-click", passiveUser, passiveUser, "")
	click.Message = &waE2E.Message{ButtonsResponseMessage: &waE2E.ButtonsResponseMessage{SelectedButtonID: proto.String(button.ID)}}
	if got := a.HandleInboundMessage(context.Background(), click); got != dispatch.ResultOK {
		t.Fatalf("native click dispatch=%v id=%q", got, button.ID)
	}
	if len(p.reqs) != 2 || len(replies.texts) != 1 || replies.texts[0] != "lanjut sekali" {
		t.Fatalf("provider=%d replies=%v", len(p.reqs), replies.texts)
	}
}

func TestAIParityOutputImageChooserExecutesSelectedSource(t *testing.T) {
	a, _, media := bridgeApp(t)
	sender := &captureInteractive{}
	a.pending.cmdDeps.InteractiveSender = sender
	png := bridgePNG(t)
	a.pending.search.Fetch = func(_ context.Context, req search.Request) ([]byte, error) {
		if strings.Contains(req.URL, "/api/search/pinterest-image") {
			return []byte(`{"data":["https://example.com/pin.png"]}`), nil
		}
		return png, nil
	}
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_image_source_chooser", `{"msg":"pilih source","query":"sakura"}`))
	bridgeDispatch(t, a, dmEvent("chooser-source", passiveUser, passiveUser, "cari gambar sakura"))
	if len(sender.sent) != 1 {
		t.Fatalf("chooser sent %d messages", len(sender.sent))
	}
	leaf, _ := ingest.UnwrapMessage(sender.sent[0])
	var params struct {
		Sections []struct {
			Rows []struct {
				ID string `json:"id"`
			} `json:"rows"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(leaf.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()[0].GetButtonParamsJSON()), &params); err != nil {
		t.Fatal(err)
	}
	if len(params.Sections) == 0 || len(params.Sections[0].Rows) == 0 {
		t.Fatal("chooser omitted rows")
	}
	click := dmEvent("chooser-click", passiveUser, passiveUser, "")
	click.Message = &waE2E.Message{ListResponseMessage: &waE2E.ListResponseMessage{
		SingleSelectReply: &waE2E.ListResponseMessage_SingleSelectReply{SelectedRowID: proto.String(params.Sections[0].Rows[0].ID)},
	}}
	bridgeDispatch(t, a, click)
	if len(p.reqs) != 1 || media.count(func(m *bridgeMedia) int { return m.images }) != 1 {
		t.Fatalf("chooser reran the model instead of selected source: provider=%d images=%d", len(p.reqs), media.images)
	}
	if got := a.HandleInboundMessage(context.Background(), click); got != dispatch.ResultDuplicate {
		t.Fatalf("click replay=%v", got)
	}
}

func TestAIParityOutputSemanticCannotToggleAI(t *testing.T) {
	a, replies := e2eApp(t)
	wirePassive(t, a, "unused", false)
	sender := &captureInteractive{}
	a.pending.cmdDeps.InteractiveSender = sender
	p := &scriptedMemoryProvider{call: bridgeActionCall(t, "action_send_button", `{"msg":"pilih","buttons":[{"displayText":"off","id":"off"}]}`), text: "pilihan off dibahas"}
	wireMemoryProvider(t, a, p)
	bridgeDispatch(t, a, dmEvent("semantic-off-offer", passiveUser, passiveUser, "beri pilihan"))
	leaf, _ := ingest.UnwrapMessage(sender.sent[0])
	var params struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(leaf.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()[0].GetButtonParamsJSON()), &params); err != nil {
		t.Fatal(err)
	}
	click := dmEvent("semantic-off-click", passiveUser, passiveUser, "")
	click.Message = &waE2E.Message{ButtonsResponseMessage: &waE2E.ButtonsResponseMessage{SelectedButtonID: proto.String(params.ID)}}
	bridgeDispatch(t, a, click)
	if _, set, err := a.Store.GetAIInteractiveOverride(context.Background(), passiveUser); err != nil || set {
		t.Fatalf("semantic choice changed AI config: set=%v err=%v", set, err)
	}
	if len(p.reqs) != 2 || len(replies.texts) != 1 || replies.texts[0] != p.text {
		t.Fatalf("provider=%d replies=%v", len(p.reqs), replies.texts)
	}
	ledger := passiveLedger(t, a)
	if len(ledger) != 2 || ledger[1].Command != "ai_continue" || ledger[1].Cost != 1 || ledger[1].Status != "committed" {
		t.Fatalf("semantic lease=%+v", ledger)
	}
}

func TestAIParityOutputPlatformNextURLUsesDownloader(t *testing.T) {
	a, _ := e2eApp(t)
	wirePassive(t, a, "unused", false)
	sender := &captureInteractive{}
	a.pending.cmdDeps.InteractiveSender = sender
	p := &scriptedMemoryProvider{call: bridgeActionCall(t, "action_download_platform_list", `{"msg":"pilih platform","buttonText":"Platform","sections":[{"title":"Video","rows":[{"title":"YouTube","id":"platform_youtube"}]}]}`), text: "must not rerun AI"}
	wireMemoryProvider(t, a, p)
	bridgeDispatch(t, a, dmEvent("platform-offer", passiveUser, passiveUser, "pilih platform download"))
	if len(sender.sent) != 1 {
		t.Fatalf("platform offers=%d", len(sender.sent))
	}
	leaf, _ := ingest.UnwrapMessage(sender.sent[0])
	var params struct {
		Sections []struct {
			Rows []struct {
				ID string `json:"id"`
			} `json:"rows"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(leaf.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()[0].GetButtonParamsJSON()), &params); err != nil {
		t.Fatal(err)
	}
	click := dmEvent("platform-click", passiveUser, passiveUser, "")
	click.Message = &waE2E.Message{ListResponseMessage: &waE2E.ListResponseMessage{
		SingleSelectReply: &waE2E.ListResponseMessage_SingleSelectReply{SelectedRowID: proto.String(params.Sections[0].Rows[0].ID)},
	}}
	bridgeDispatch(t, a, click)
	if len(passiveLedger(t, a)) != 1 || len(p.reqs) != 1 {
		t.Fatal("platform click should be free and never call the model")
	}
	const link = "https://www.youtube.com/watch?v=fixture"
	probe := ingest.Envelope{ChatJID: passiveUser, SenderJID: passiveUser, URLs: []string{link}}
	if _, ok := a.pending.aiOutputs.PreparePlatformDownload(probe); !ok {
		t.Fatal("platform selection was not retained")
	}
	if got := a.HandleInboundMessage(context.Background(), click); got != dispatch.ResultDuplicate {
		t.Fatalf("click replay=%v", got)
	}
	if _, ok := a.pending.aiOutputs.PreparePlatformDownload(probe); !ok {
		t.Fatal("duplicate consumed waiting-link state")
	}
	// The real registered downloader is intentionally unavailable here: prove
	// its usage/refund outcome, not a native download or fake successful send.
	a.pending.cmdDeps.Queue = nil
	event := dmEvent("platform-link", passiveUser, passiveUser, link)
	bridgeDispatch(t, a, event)
	ledger := passiveLedger(t, a)
	if len(p.reqs) != 1 || len(ledger) != 2 || ledger[1].Command != "youtube" || ledger[1].Status != "refunded" {
		t.Fatalf("provider=%d downloader ledger=%+v", len(p.reqs), ledger)
	}
	if _, ok := a.pending.aiOutputs.PreparePlatformDownload(probe); ok {
		t.Fatal("dispatched link left stale platform state")
	}
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
		t.Fatalf("link replay=%v", got)
	}
}

func TestAIParityOutputPlatformRoutingScope(t *testing.T) {
	o := commands.NewAIOutputs(nil)
	env := ingest.Envelope{ChatJID: "group@g.us", SenderJID: "123@lid", URLs: []string{"https://www.youtube.com/watch?v=fixture"}}
	if err := o.RememberDownloadPlatform(env, "youtube"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, chat, sender, command, url string }{
		{"other chat", "other@g.us", env.SenderJID, "", env.URLs[0]},
		{"equal digits PN not LID", env.ChatJID, "123@s.whatsapp.net", "", env.URLs[0]},
		{"wrong platform", env.ChatJID, env.SenderJID, "", "https://www.tiktok.com/video/1"},
		{"explicit command", env.ChatJID, env.SenderJID, "menu", env.URLs[0]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := env
			probe.ChatJID, probe.SenderJID, probe.Command, probe.URLs = tc.chat, tc.sender, tc.command, []string{tc.url}
			if _, ok := o.PreparePlatformDownload(probe); ok {
				t.Fatal("platform waiting state crossed its scope")
			}
		})
	}
	if routed, ok := o.PreparePlatformDownload(env); !ok || routed.Command != "youtube" || routed.RawArgs != env.URLs[0] {
		t.Fatalf("trusted URL route=%+v ok=%v", routed, ok)
	}
}
