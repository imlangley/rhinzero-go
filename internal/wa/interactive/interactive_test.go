package interactive

import (
	"encoding/json"
	"testing"

	"go.mau.fi/whatsmeow/binary"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// TestMarshalList asserts ListMessage_SINGLE_SELECT serialization.
func TestMarshalList(t *testing.T) {
	msg, err := BuildListMessage("Menu", "Choose one", "Open", "Footer", []ListSection{{
		Title: "Section",
		Rows: []ListRow{
			{Title: "First", Description: "First row", RowID: "first"},
			{Title: "Second", Description: "Second row", RowID: "second"},
		},
	}})
	if err != nil {
		t.Fatalf("BuildListMessage: %v", err)
	}
	if _, err := proto.Marshal(msg); err != nil {
		t.Fatalf("proto.Marshal(list): %v", err)
	}
	list := msg.GetListMessage()
	if list == nil {
		t.Fatal("expected ListMessage")
	}
	if list.GetListType() != waE2E.ListMessage_SINGLE_SELECT {
		t.Fatalf("listType = %v, want SINGLE_SELECT", list.GetListType())
	}
	if got := len(list.GetSections()); got != 1 {
		t.Fatalf("sections = %d, want 1", got)
	}
	if got := len(list.GetSections()[0].GetRows()); got != 2 {
		t.Fatalf("rows = %d, want 2", got)
	}
}

// TestAdditionalNodesList asserts the exact extra nodes of a list send: no
// duplicate biz node (whatsmeow attaches its own for listMessage), the bot
// node only in private chats.
func TestAdditionalNodesList(t *testing.T) {
	msg, err := BuildListMessage("Menu", "", "Open", "", []ListSection{{
		Title: "S", Rows: []ListRow{{Title: "R", RowID: "r"}},
	}})
	if err != nil {
		t.Fatalf("BuildListMessage: %v", err)
	}
	jid := types.NewJID("6281234567890", types.DefaultUserServer)
	extra := SendRequestExtraOf(jid, msg)
	nodes := *extra.AdditionalNodes
	// whatsmeow handles the biz node for listMessage; only the bot node rides along.
	if len(nodes) != 1 {
		t.Fatalf("expected 1 node (bot), got %d", len(nodes))
	}
	if nodes[0].Tag != "bot" {
		t.Fatalf("nodes[0].Tag = %q, want bot", nodes[0].Tag)
	}
	if nodes[0].Attrs["biz_bot"] != "1" {
		t.Fatalf("bot attrs = %v, want biz_bot=1", nodes[0].Attrs)
	}

	// In a group the bot node is dropped too: no extra nodes at all.
	gj := types.NewJID("123456789", types.GroupServer)
	gextra := SendRequestExtraOf(gj, msg)
	if gextra.AdditionalNodes != nil && len(*gextra.AdditionalNodes) != 0 {
		t.Fatalf("group list send should carry no extra nodes, got %+v", *gextra.AdditionalNodes)
	}
}

// TestCallerBizDroppedWhenLibraryHandles asserts caller biz nodes are
// de-duplicated when whatsmeow attaches its own.
func TestCallerBizDroppedWhenLibraryHandles(t *testing.T) {
	msg, err := BuildListMessage("Menu", "", "Open", "", []ListSection{{
		Title: "S", Rows: []ListRow{{Title: "R", RowID: "r"}},
	}})
	if err != nil {
		t.Fatalf("BuildListMessage: %v", err)
	}
	jid := types.NewJID("6281234567890", types.DefaultUserServer)
	caller := []binary.Node{BIZ_INTERACTIVE_NODE}
	nodes := InteractiveAdditionalNodes(jid, msg, caller)
	if len(nodes) != 1 {
		t.Fatalf("expected 1 node after dedup, got %d", len(nodes))
	}
	if nodes[0].Tag != "bot" {
		t.Fatalf("nodes[0].Tag = %q, want bot", nodes[0].Tag)
	}
}

// TestEmptyListErrors asserts the empty-input guard.
func TestEmptyListErrors(t *testing.T) {
	if _, err := BuildListMessage("", "", "", "", nil); err == nil {
		t.Fatal("expected error for empty sections")
	}
	if _, err := BuildListMessage("", "", "", "", []ListSection{{
		Title: "S",
	}}); err == nil {
		t.Fatal("expected error for a section without rows")
	}
	if _, err := BuildNativeFlowMenu("", "", "", nil); err == nil {
		t.Fatal("expected error for empty native-flow sections")
	}
}

// TestBuildNativeFlowMenu asserts the v1 single_select native-flow shape
// (others.js:441-449) that .menu now sends (v1 default menuOption).
func TestBuildNativeFlowMenu(t *testing.T) {
	msg, err := BuildNativeFlowMenu("✦ Bot ✦", "Pilih:", "Rhin", []ListSection{
		{
			Title: "UMUM",
			Rows: []ListRow{
				{Title: ".menu", Description: "Daftar perintah", RowID: ".menu"},
				{Title: ".about", RowID: ".about"},
			},
		},
		{Title: "MAKER", Rows: []ListRow{{Title: ".sticker", RowID: ".sticker"}}},
	})
	if err != nil {
		t.Fatalf("BuildNativeFlowMenu: %v", err)
	}
	if _, err := proto.Marshal(msg); err != nil {
		t.Fatalf("proto.Marshal(native flow): %v", err)
	}
	im := msg.GetInteractiveMessage()
	if im == nil {
		t.Fatal("expected InteractiveMessage")
	}
	nf := im.GetNativeFlowMessage()
	if nf == nil {
		t.Fatal("expected NativeFlowMessage")
	}
	if len(nf.GetButtons()) != 1 {
		t.Fatalf("buttons = %d, want 1", len(nf.GetButtons()))
	}
	btn := nf.GetButtons()[0]
	if btn.GetName() != "single_select" {
		t.Fatalf("button name = %q, want single_select", btn.GetName())
	}
	if nf.GetMessageVersion() != 1 {
		t.Fatalf("messageVersion = %d, want 1", nf.GetMessageVersion())
	}
	var params struct {
		Title    string `json:"title"`
		Sections []struct {
			Title string `json:"title"`
			Rows  []struct {
				Title string `json:"title"`
				ID    string `json:"id"`
			} `json:"rows"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(btn.GetButtonParamsJSON()), &params); err != nil {
		t.Fatalf("buttonParamsJSON: %v", err)
	}
	if params.Title != "All Menu" {
		t.Fatalf("params title = %q, want All Menu", params.Title)
	}
	if len(params.Sections) != 2 || len(params.Sections[0].Rows) != 2 || len(params.Sections[1].Rows) != 1 {
		t.Fatalf("params sections = %+v", params)
	}
	if params.Sections[0].Rows[0].ID != ".menu" || params.Sections[1].Rows[0].ID != ".sticker" {
		t.Fatalf("row ids = %+v", params.Sections)
	}
}

// ── node classification: bare vs wrapped (menu-review regression) ──────────
//
// whatsmeow's send.go getButtonTypeFromMessage recurses through
// ViewOnceMessage/ViewOnceMessageV2/EphemeralMessage but has no
// interactiveMessage case, so a wrapped interactive must be unwrapped before
// classification or it silently ships with no biz/bot nodes.

// nativeFlowWithButtons builds a native_flow message carrying the given
// (name, paramsJSON) buttons — enough for node classification, no rendering.
func nativeFlowWithButtons(buttons ...[2]string) *waE2E.Message {
	pb := make([]*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton, 0, len(buttons))
	for _, b := range buttons {
		pb = append(pb, &waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{
			Name:             proto.String(b[0]),
			ButtonParamsJSON: proto.String(b[1]),
		})
	}
	return &waE2E.Message{InteractiveMessage: &waE2E.InteractiveMessage{
		InteractiveMessage: &waE2E.InteractiveMessage_NativeFlowMessage_{
			NativeFlowMessage: &waE2E.InteractiveMessage_NativeFlowMessage{
				Buttons: pb, MessageVersion: proto.Int32(1),
			},
		},
	}}
}

func wrapViewOnce(m *waE2E.Message) *waE2E.Message {
	return &waE2E.Message{ViewOnceMessage: &waE2E.FutureProofMessage{Message: m}}
}

func wrapViewOnceV2(m *waE2E.Message) *waE2E.Message {
	return &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: m}}
}

func wrapEphemeral(m *waE2E.Message) *waE2E.Message {
	return &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: m}}
}

func tagsOf(nodes []binary.Node) []string {
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n.Tag)
	}
	return out
}

var (
	dmJID    = types.NewJID("6281234567890", types.DefaultUserServer)
	groupJID = types.NewJID("120363293124640691", types.GroupServer)
)

// TestNativeFlowNodesBareVsWrapped is the explicit matrix the menu review asked
// for: bare and every wrapper variant, for single_select and quick_reply, in a
// DM and a group. A wrapped interactive must classify exactly like a bare one.
func TestNativeFlowNodesBareVsWrapped(t *testing.T) {
	singleSelect := [2]string{"single_select", `{"title":"All Menu","sections":[]}`}
	quickReply := [2]string{"quick_reply", `{"display_text":"Owner","id":".ownercontact"}`}

	base := map[string]*waE2E.Message{
		"bare":             nativeFlowWithButtons(singleSelect),
		"view_once":        wrapViewOnce(nativeFlowWithButtons(singleSelect)),
		"view_once_v2":     wrapViewOnceV2(nativeFlowWithButtons(singleSelect)),
		"ephemeral":        wrapEphemeral(nativeFlowWithButtons(singleSelect)),
		"nested_double":    wrapEphemeral(wrapViewOnceV2(nativeFlowWithButtons(singleSelect))),
		"quick_reply_bare": nativeFlowWithButtons(quickReply),
		"quick_reply_wrapped": wrapViewOnceV2(nativeFlowWithButtons(
			singleSelect, quickReply,
		)),
	}

	for name, msg := range base {
		t.Run(name, func(t *testing.T) {
			// Classification must see through the wrapper.
			if !needsBizNode(msg) {
				t.Fatalf("%s: needsBizNode = false, want true (wrapper hid the interactive)", name)
			}
			// whatsmeow does NOT attach a biz node for interactive, so we must.
			if zapoAttachesBizNode(msg) {
				t.Fatalf("%s: zapoAttachesBizNode = true, want false for interactive", name)
			}

			// DM: our biz node + the bot node.
			dm := InteractiveAdditionalNodes(dmJID, msg, nil)
			if got := tagsOf(dm); len(got) != 2 || got[0] != "biz" || got[1] != "bot" {
				t.Fatalf("%s DM nodes = %v, want [biz bot]", name, got)
			}
			// Group: biz node only, never the bot node.
			grp := InteractiveAdditionalNodes(groupJID, msg, nil)
			if got := tagsOf(grp); len(got) != 1 || got[0] != "biz" {
				t.Fatalf("%s group nodes = %v, want [biz]", name, got)
			}
		})
	}
}

// TestWrappedListStillLibraryHandled guards the other direction: a wrapped
// listMessage keeps relying on whatsmeow's own biz node (it recurses into
// view-once), so we must not inject a duplicate.
func TestWrappedListStillLibraryHandled(t *testing.T) {
	list, err := BuildListMessage("Menu", "", "Open", "", []ListSection{{
		Title: "S", Rows: []ListRow{{Title: "R", RowID: "r"}},
	}})
	if err != nil {
		t.Fatalf("BuildListMessage: %v", err)
	}
	for name, msg := range map[string]*waE2E.Message{
		"bare":      list,
		"view_once": wrapViewOnce(list),
		"ephemeral": wrapEphemeral(list),
	} {
		if !zapoAttachesBizNode(msg) {
			t.Fatalf("%s: zapoAttachesBizNode = false, want true for list", name)
		}
		if nodes := InteractiveAdditionalNodes(dmJID, msg, nil); len(nodes) != 1 || nodes[0].Tag != "bot" {
			t.Fatalf("%s: nodes = %v, want [bot] only (library owns biz)", name, tagsOf(nodes))
		}
	}
}

// TestNilAndEmptyNodesAreSafe pins the nil-message guard.
func TestNilAndEmptyNodesAreSafe(t *testing.T) {
	if needsBizNode(nil) || zapoAttachesBizNode(nil) {
		t.Fatal("nil message must classify false")
	}
	if nodes := InteractiveAdditionalNodes(dmJID, nil, nil); len(nodes) != 0 {
		t.Fatalf("nil message nodes = %v, want none", tagsOf(nodes))
	}
}

// compile-time import check
var (
	_ = binary.Node{}
	_ = waE2E.ListMessage_SINGLE_SELECT
)
