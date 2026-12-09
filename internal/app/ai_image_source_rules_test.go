package app

// ai_image_source_rules_test.go — operator 2026-12-09 image-sourcing rules at
// the real runtime boundary: AI picks the source itself, AI search defaults to
// one image, and NSFW is private-only (no group consent and no provider call).
// These drive HandleInboundMessage with the lowest WA/interactive fakes.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// chooserRowTitles reads the visible row titles a chooser list actually carried.
func chooserRowTitles(t *testing.T, msg *waE2E.Message) []string {
	t.Helper()
	leaf, _ := ingest.UnwrapMessage(msg)
	var params struct {
		Sections []struct {
			Rows []struct {
				Title string `json:"title"`
			} `json:"rows"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(leaf.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()[0].GetButtonParamsJSON()), &params); err != nil {
		t.Fatalf("chooser params: %v", err)
	}
	var titles []string
	for _, sec := range params.Sections {
		for _, row := range sec.Rows {
			titles = append(titles, row.Title)
		}
	}
	return titles
}

func groupListClick(id, rowID string) *events.Message {
	ev := groupEvent(id, passiveGroup, passiveUser, "")
	ev.Message = &waE2E.Message{ListResponseMessage: &waE2E.ListResponseMessage{
		SingleSelectReply: &waE2E.ListResponseMessage_SingleSelectReply{SelectedRowID: proto.String(rowID)},
	}}
	return ev
}

// A group chooser must not offer the NSFW-only row; safe art rows stay.
func TestAIImageChooserGroupOmitsNSFWRows(t *testing.T) {
	a, _, _ := bridgeApp(t)
	interactive := &captureInteractive{}
	a.pending.cmdDeps.InteractiveSender = interactive
	bridgeWireAction(t, a, bridgeActionCall(t, "action_image_source_chooser", `{"msg":"pilih source","query":"sakura"}`))
	bridgeDispatch(t, a, groupEvent("chooser-group-rows", passiveGroup, passiveUser, ".rhin pilih source gambar sakura"))
	if len(interactive.sent) != 1 {
		t.Fatalf("chooser sent=%d", len(interactive.sent))
	}
	titles := strings.Join(chooserRowTitles(t, interactive.sent[0]), "|")
	if strings.Contains(titles, "Pixiv NSFW") {
		t.Fatalf("group chooser offered an NSFW-only row: %v", titles)
	}
	for _, want := range []string{"Pixiv Safe", "Danbooru", "Neko", "Google Image"} {
		if !strings.Contains(titles, want) {
			t.Fatalf("group chooser dropped %q: %v", want, titles)
		}
	}
}

// A private chooser still offers the NSFW row (consent still gates it).
func TestAIImageChooserPrivateKeepsNSFWRows(t *testing.T) {
	a, _, _ := bridgeApp(t)
	interactive := &captureInteractive{}
	a.pending.cmdDeps.InteractiveSender = interactive
	bridgeWireAction(t, a, bridgeActionCall(t, "action_image_source_chooser", `{"msg":"pilih source","query":"sakura"}`))
	bridgeDispatch(t, a, dmEvent("chooser-private-rows", passiveUser, passiveUser, "cari gambar sakura"))
	if len(interactive.sent) != 1 {
		t.Fatalf("chooser sent=%d", len(interactive.sent))
	}
	if titles := strings.Join(chooserRowTitles(t, interactive.sent[0]), "|"); !strings.Contains(titles, "Pixiv NSFW") {
		t.Fatalf("private chooser dropped the NSFW row: %v", titles)
	}
}

// Picking an NSFW source in a group is denied before consent: no second offer,
// no provider call.
func TestAIImageChooserGroupNSFWPickDenied(t *testing.T) {
	a, replies, media := bridgeApp(t)
	interactive := &captureInteractive{}
	a.pending.cmdDeps.InteractiveSender = interactive
	tr := newSearchTransport(t)
	a.pending.search.Fetch = tr.fetch
	bridgeWireAction(t, a, bridgeActionCall(t, "action_image_source_chooser",
		`{"msg":"pilih source","query":"sakura --nsfw","amount":10}`))
	bridgeDispatch(t, a, groupEvent("chooser-group-nsfw-src", passiveGroup, passiveUser, ".rhin cari danbooru nsfw sakura"))
	if len(interactive.sent) != 1 {
		t.Fatalf("chooser sent=%d", len(interactive.sent))
	}
	row := chooserRowID(t, interactive.sent[0], "Danbooru")
	bridgeDispatch(t, a, groupListClick("chooser-group-nsfw-pick", row))
	if len(interactive.sent) != 1 {
		t.Fatal("group NSFW pick offered a consent prompt")
	}
	if tr.total() != 0 || media.count(func(m *bridgeMedia) int { return m.images }) != 0 {
		t.Fatal("group NSFW pick reached the provider")
	}
	if len(replies.texts) == 0 || !strings.Contains(replies.texts[len(replies.texts)-1], "private") {
		t.Fatalf("group NSFW pick hint=%q, want one private-only correction", replies.texts)
	}
}
