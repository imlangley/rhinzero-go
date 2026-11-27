package interactive

import (
	"encoding/json"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/binary"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// TestBuildListNativeFlow pins the v1 native-select wire shape: a view-once
// wrapper around an interactiveMessage whose oneof is a nativeFlowMessage with
// one single_select button carrying the sections as buttonParamsJSON and the
// bottom_sheet as messageParamsJSON.
//
// v2 mandates no description key on a selectable row (ADDENDUM 1/3): the row
// struct has no such field and none may appear in the serialized JSON. Titles
// stay the only label, and escaping must still round-trip exactly.
func TestBuildListNativeFlow(t *testing.T) {
	title := `Pilih "satu" & <dua> - hati-hati`
	msg, err := BuildListMessage("Rhinzero", "Pilih perintah:", "Menu", "Footer teks", []ListSection{{
		Title: "UMUM",
		Rows: []ListRow{
			{Title: title, RowID: ".menu"},
			{Title: ".about", RowID: ".about"},
		},
	}, {
		Title: "OWNER",
		Rows:  []ListRow{{Title: ".set", RowID: ".set"}},
	}})
	if err != nil {
		t.Fatalf("BuildListMessage: %v", err)
	}

	if msg.GetListMessage() != nil {
		t.Fatal("expected no legacy ListMessage envelope")
	}
	if msg.GetViewOnceMessage().GetMessage() == nil {
		t.Fatalf("missing viewOnceMessage.message wrapper: %+v", msg)
	}
	im := msg.GetViewOnceMessage().GetMessage().GetInteractiveMessage()
	if im == nil {
		t.Fatal("view-once leaf is not an interactiveMessage")
	}

	h := im.GetHeader()
	if h.GetTitle() != "Rhinzero" {
		t.Fatalf("header title = %q, want Rhinzero", h.GetTitle())
	}
	if h.HasMediaAttachment == nil || h.GetHasMediaAttachment() {
		t.Fatalf("header hasMediaAttachment must be explicitly false, got %v", h.HasMediaAttachment)
	}
	if got := im.GetBody().GetText(); got != "Pilih perintah:" {
		t.Fatalf("body text = %q", got)
	}
	if got := im.GetFooter().GetText(); got != "Footer teks" {
		t.Fatalf("footer text = %q, want caller text", got)
	}

	nf := im.GetNativeFlowMessage()
	if nf == nil {
		t.Fatal("interactiveMessage has no nativeFlowMessage")
	}
	if len(nf.GetButtons()) != 1 {
		t.Fatalf("buttons = %d, want 1", len(nf.GetButtons()))
	}
	btn := nf.GetButtons()[0]
	if btn.GetName() != "single_select" {
		t.Fatalf("button name = %q, want single_select", btn.GetName())
	}

	var bp struct {
		Title    string `json:"title"`
		Sections []struct {
			Title string `json:"title"`
			Rows  []struct {
				Title string `json:"title"`
				ID    string `json:"id"`
			} `json:"rows"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(btn.GetButtonParamsJSON()), &bp); err != nil {
		t.Fatalf("decode buttonParamsJSON: %v", err)
	}
	if strings.Contains(btn.GetButtonParamsJSON(), `"description"`) {
		t.Fatalf("selectable row serialized a description: %s", btn.GetButtonParamsJSON())
	}
	if bp.Title != "Menu" {
		t.Fatalf("buttonParamsJSON title = %q, want Menu", bp.Title)
	}
	if len(bp.Sections) != 2 {
		t.Fatalf("buttonParamsJSON sections = %d, want 2", len(bp.Sections))
	}
	if bp.Sections[0].Title != "UMUM" || bp.Sections[1].Title != "OWNER" {
		t.Fatalf("section titles = %q/%q", bp.Sections[0].Title, bp.Sections[1].Title)
	}
	r0 := bp.Sections[0].Rows
	if len(r0) != 2 {
		t.Fatalf("UMUM rows = %d, want 2", len(r0))
	}
	if r0[0].ID != ".menu" || r0[0].Title != title {
		t.Fatalf("row0 id/title = %q/%q, want exact title %q (escape roundtrip)", r0[0].ID, r0[0].Title, title)
	}
	if r0[1].ID != ".about" || r0[1].Title != ".about" {
		t.Fatalf("row1 = %+v, want id/title .about", r0[1])
	}
	if got := bp.Sections[1].Rows[0]; got.ID != ".set" || got.Title != ".set" {
		t.Fatalf("OWNER row = %+v", got)
	}

	var mp struct {
		BottomSheet struct {
			InThreadButtonsLimit int    `json:"in_thread_buttons_limit"`
			DividerIndices       []int  `json:"divider_indices"`
			ListTitle            string `json:"list_title"`
			ButtonTitle          string `json:"button_title"`
		} `json:"bottom_sheet"`
	}
	if err := json.Unmarshal([]byte(nf.GetMessageParamsJSON()), &mp); err != nil {
		t.Fatalf("decode messageParamsJSON: %v", err)
	}
	if mp.BottomSheet.InThreadButtonsLimit != 2 {
		t.Fatalf("in_thread_buttons_limit = %d, want 2", mp.BottomSheet.InThreadButtonsLimit)
	}
	if got := mp.BottomSheet.DividerIndices; len(got) != 4 || got[0] != 1 || got[1] != 2 || got[2] != 3 || got[3] != 999 {
		t.Fatalf("divider_indices = %v, want [1 2 3 999]", got)
	}
	if mp.BottomSheet.ListTitle != "Menu" || mp.BottomSheet.ButtonTitle != "Menu" {
		t.Fatalf("bottom_sheet titles = %q/%q", mp.BottomSheet.ListTitle, mp.BottomSheet.ButtonTitle)
	}

	// The whole envelope must survive a protobuf marshal/unmarshal roundtrip.
	raw, err := proto.Marshal(msg)
	if err != nil {
		t.Fatalf("proto.Marshal: %v", err)
	}
	var got waE2E.Message
	if err := proto.Unmarshal(raw, &got); err != nil {
		t.Fatalf("proto.Unmarshal: %v", err)
	}
	gotBtn := got.GetViewOnceMessage().GetMessage().GetInteractiveMessage().GetNativeFlowMessage().GetButtons()
	if len(gotBtn) != 1 || gotBtn[0].GetName() != "single_select" {
		t.Fatalf("roundtrip lost native-flow button: %+v", gotBtn)
	}
}

// TestAdditionalNodesNativeFlow: whatsmeow does not attach a <biz> node for
// interactiveMessage (checked at send.go's getButtonTypeFromMessage), so the
// builder carries it explicitly. No bot node in either chat type.
func TestAdditionalNodesNativeFlow(t *testing.T) {
	msg, err := BuildListMessage("Menu", "Pilih", "Menu", "", []ListSection{{
		Title: "S", Rows: []ListRow{{Title: "R", RowID: "r"}},
	}})
	if err != nil {
		t.Fatalf("BuildListMessage: %v", err)
	}
	dm := types.NewJID("6281234567890", types.DefaultUserServer)
	nodes := InteractiveAdditionalNodes(dm, msg, nil)
	if len(nodes) != 1 || nodes[0].Tag != "biz" {
		t.Fatalf("DM nodes = %d (%+v), want biz only", len(nodes), tags(nodes))
	}
	content, ok := nodes[0].Content.([]binary.Node)
	if !ok || len(content) != 1 || content[0].Tag != "interactive" ||
		content[0].Attrs["type"] != "native_flow" {
		t.Fatalf("biz node shape = %+v", nodes[0])
	}

	grp := types.NewJID("123456789", types.GroupServer)
	gnodes := InteractiveAdditionalNodes(grp, msg, nil)
	if len(gnodes) != 1 || gnodes[0].Tag != "biz" {
		t.Fatalf("group nodes = %v, want biz only", tags(gnodes))
	}

	extra := SendRequestExtraOf(dm, msg)
	if extra.AdditionalNodes == nil || len(*extra.AdditionalNodes) != 1 ||
		(*extra.AdditionalNodes)[0].Tag != "biz" {
		t.Fatalf("SendRequestExtraOf DM nodes = %+v, want biz only", extra.AdditionalNodes)
	}
	if forwarded := InteractiveAdditionalNodes(dm, msg, nodes); len(forwarded) != 1 ||
		forwarded[0].Tag != "biz" {
		t.Fatalf("forwarded native-flow nodes = %v, want no duplicate biz", tags(forwarded))
	}
}

// TestPrivateChatExtraBizWithoutBot pins the fix: a 1:1 interactive send rides
// only the biz node; the v1 bot node suppressed rendering on this account.
func TestPrivateChatExtraBizWithoutBot(t *testing.T) {
	msg, err := BuildListMessage("Menu", "Pilih", "Menu", "", []ListSection{{
		Title: "S", Rows: []ListRow{{Title: "R", RowID: "r"}},
	}})
	if err != nil {
		t.Fatalf("BuildListMessage: %v", err)
	}
	extra := SendRequestExtraOf(dmJID, msg)
	if extra.AdditionalNodes == nil {
		t.Fatal("private-chat extra has no nodes, want biz")
	}
	nodes := *extra.AdditionalNodes
	if len(nodes) != 1 || nodes[0].Tag != "biz" {
		t.Fatalf("private-chat extra nodes = %v, want [biz]", tagsOf(nodes))
	}
	if hasNodeOfTag(nodes, "bot") {
		t.Fatal("private-chat extra still carries a bot node")
	}

	// Legacy listMessage: whatsmeow attaches biz, so a DM gets no manual node.
	if got := SendRequestExtraOf(dmJID, legacyListMessage()).AdditionalNodes; got != nil {
		t.Fatalf("legacy list DM nodes = %v, want none", tagsOf(*got))
	}
}

// TestListRowsCarryNoDescription parses every selectable row as a map and
// asserts the only keys are title and id: no "desc" and no "description", not
// even empty. The sheet heading stays separate from the button label.
func TestListRowsCarryNoDescription(t *testing.T) {
	msg, err := BuildListMessageWithActions("Bot", "Pilih kategori.", "Menu", "Bot", []ListSection{{
		Title:          "Menu",
		HighlightLabel: "2 KATEGORI",
		Rows: []ListRow{
			{Title: "AI & gambar · 12", RowID: ".menu ai"},
			{Title: "Unduhan · 4", RowID: ".menu download"},
		},
	}}, []QuickReply{{Title: "Kontak owner", ID: ".owner"}}, nil, "Pilih kategori")
	if err != nil {
		t.Fatalf("BuildListMessageWithActions: %v", err)
	}
	var owner *waE2E.InteractiveMessage_NativeFlowMessage
	leaf := msg.GetViewOnceMessage().GetMessage().GetInteractiveMessage()
	if leaf != nil {
		owner = leaf.GetNativeFlowMessage()
	}
	if owner == nil {
		t.Fatal("wrapped message has no native flow")
	}
	var found bool
	for _, btn := range owner.GetButtons() {
		if btn.GetName() != "single_select" {
			continue
		}
		var params map[string]any
		if err := json.Unmarshal([]byte(btn.GetButtonParamsJSON()), &params); err != nil {
			t.Fatalf("decode button params: %v", err)
		}
		sections, _ := params["sections"].([]any)
		if len(sections) == 0 {
			continue
		}
		found = true
		if params["title"] != "Pilih kategori" {
			t.Fatalf("sheet title = %v, want Pilih kategori", params["title"])
		}
		for _, section := range sections {
			sec, _ := section.(map[string]any)
			if sec["title"] != "Menu" {
				t.Fatalf("section title = %v, want Menu", sec["title"])
			}
			if hl, ok := sec["highlight_label"]; ok {
				s, _ := hl.(string)
				if s == "" || s != strings.ToUpper(s) {
					t.Fatalf("highlight_label = %q, want short ASCII uppercase", s)
				}
				for _, r := range s {
					if r > 0x7F {
						t.Fatalf("highlight_label %q is not ASCII", s)
					}
				}
			}
			rows, _ := sec["rows"].([]any)
			for _, row := range rows {
				m, _ := row.(map[string]any)
				for key := range m {
					if key != "title" && key != "id" {
						t.Fatalf("row carries unexpected key %q: %v", key, m)
					}
				}
			}
		}
	}
	if !found {
		t.Fatal("no single_select section payload found")
	}
	raw := owner.GetButtons()[len(owner.GetButtons())-1].GetButtonParamsJSON()
	if strings.Contains(raw, `"desc"`) || strings.Contains(raw, `"description"`) {
		t.Fatalf("selectable payload mentions a description: %s", raw)
	}
}

func TestListHighlightLabelOmittedWhenEmpty(t *testing.T) {
	msg, err := BuildListMessage("Bot", "body", "Menu", "", []ListSection{{
		Title: "S",
		Rows:  []ListRow{{Title: "R", RowID: "id"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	leaf := msg.GetViewOnceMessage().GetMessage().GetInteractiveMessage()
	for _, btn := range leaf.GetNativeFlowMessage().GetButtons() {
		if btn.GetName() != "single_select" {
			continue
		}
		for _, needle := range []string{`"highlight_label"`, `"desc"`, `"description"`} {
			if strings.Contains(btn.GetButtonParamsJSON(), needle) {
				t.Fatalf("empty optional field leaked: %s in %s", needle, btn.GetButtonParamsJSON())
			}
		}
	}
}

func TestListDefaultsAndCallerPreserved(t *testing.T) {
	sections := []ListSection{{Title: "S", Rows: []ListRow{{Title: "R"}}}}
	msg, err := BuildListMessage("Menu", "Pilih", "", "", sections)
	if err != nil {
		t.Fatal(err)
	}
	im := msg.GetViewOnceMessage().GetMessage().GetInteractiveMessage()
	if im.GetFooter() != nil {
		t.Fatal("empty optional footer must remain omitted")
	}
	var params nativeListButtonParams
	if err := json.Unmarshal([]byte(im.GetNativeFlowMessage().GetButtons()[0].GetButtonParamsJSON()), &params); err != nil {
		t.Fatal(err)
	}
	if params.Title != "Menu" || len(params.Sections) != 1 || len(params.Sections[0].Rows) != 1 ||
		params.Sections[0].Rows[0].RowID != "row_0_0" {
		t.Fatalf("list defaults = %+v", params)
	}
	if sections[0].Rows[0].RowID != "" {
		t.Fatal("builder mutated caller row ID")
	}
}

// TestAdditionalNodesLegacyList keeps the manual legacy ListMessage path
// correct: whatsmeow attaches the biz node itself for listMessage, so nothing
// rides along in a DM or a group.
func TestAdditionalNodesLegacyList(t *testing.T) {
	msg := legacyListMessage()
	dm := types.NewJID("6281234567890", types.DefaultUserServer)
	nodes := InteractiveAdditionalNodes(dm, msg, nil)
	if len(nodes) != 0 {
		t.Fatalf("DM legacy list nodes = %v, want none", tags(nodes))
	}

	grp := types.NewJID("123456789", types.GroupServer)
	if gnodes := InteractiveAdditionalNodes(grp, msg, nil); len(gnodes) != 0 {
		t.Fatalf("group legacy list nodes = %v, want none", tags(gnodes))
	}
}

// TestCallerBizDroppedLegacyList preserves the caller-supplied biz de-dup: a
// legacy listMessage already gets whatsmeow's biz node, so the caller's is
// dropped too.
func TestCallerBizDroppedLegacyList(t *testing.T) {
	msg := legacyListMessage()
	dm := types.NewJID("6281234567890", types.DefaultUserServer)
	caller := []binary.Node{BIZ_INTERACTIVE_NODE}
	nodes := InteractiveAdditionalNodes(dm, msg, caller)
	if len(nodes) != 0 {
		t.Fatalf("nodes after legacy dedup = %v, want none", tags(nodes))
	}
}

// TestEmptyListErrors asserts the empty-input guards survive the wire change.
func TestEmptyListErrors(t *testing.T) {
	if _, err := BuildListMessage("", "", "", "", nil); err == nil {
		t.Fatal("expected error for empty sections")
	}
	if _, err := BuildListMessage("", "", "", "", []ListSection{{
		Title: "S",
	}}); err == nil {
		t.Fatal("expected error for a section without rows")
	}
}

// legacyListMessage is the pre-native-flow wire shape, built by hand so the
// node-dedup tests keep covering the legacy caller contract.
func legacyListMessage() *waE2E.Message {
	return &waE2E.Message{ListMessage: &waE2E.ListMessage{
		ListType: waE2E.ListMessage_SINGLE_SELECT.Enum(),
		Sections: []*waE2E.ListMessage_Section{{
			Title: proto.String("S"),
			Rows:  []*waE2E.ListMessage_Row{{RowID: proto.String("r"), Title: proto.String("R")}},
		}},
	}}
}

func tags(nodes []binary.Node) []string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = n.Tag
	}
	return out
}

// ── native-flow builder ───────────────────────────────────────────────────
func TestBuildNativeFlowMenu(t *testing.T) {
	msg, err := BuildNativeFlowMenu("✦ Bot ✦", "Pilih:", "Rhin", []ListSection{
		{
			Title: "UMUM",
			Rows: []ListRow{
				{Title: ".menu", RowID: ".menu"},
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

			// DM and group: our biz node only, never a bot node.
			dm := InteractiveAdditionalNodes(dmJID, msg, nil)
			if got := tagsOf(dm); len(got) != 1 || got[0] != "biz" {
				t.Fatalf("%s DM nodes = %v, want [biz]", name, got)
			}
			grp := InteractiveAdditionalNodes(groupJID, msg, nil)
			if got := tagsOf(grp); len(got) != 1 || got[0] != "biz" {
				t.Fatalf("%s group nodes = %v, want [biz]", name, got)
			}
		})
	}
}

// TestEmptySectionsError asserts the builder's empty-input guard.
func TestEmptySectionsError(t *testing.T) {
	if _, err := BuildNativeFlowMenu("", "", "", nil); err == nil {
		t.Fatal("expected error for empty native-flow sections")
	}
	if _, err := BuildNativeFlowMenu("", "", "", []ListSection{{Title: "S"}}); err == nil {
		t.Fatal("expected error for a section without rows")
	}
}

// TestWrappedListStillLibraryHandled guards the other direction: a listMessage
// keeps relying on whatsmeow's own biz node (getButtonTypeFromMessage recurses
// into view-once and returns "list"), so we must not inject a duplicate. The
// list proto is built inline — BuildListMessage was removed as callerless.
func TestWrappedListStillLibraryHandled(t *testing.T) {
	list := &waE2E.Message{ListMessage: &waE2E.ListMessage{
		Title:       proto.String("Menu"),
		ButtonText:  proto.String("Open"),
		ListType:    waE2E.ListMessage_SINGLE_SELECT.Enum(),
		Description: proto.String(""),
	}}
	for name, msg := range map[string]*waE2E.Message{
		"bare":      list,
		"view_once": wrapViewOnce(list),
		"ephemeral": wrapEphemeral(list),
	} {
		if !zapoAttachesBizNode(msg) {
			t.Fatalf("%s: zapoAttachesBizNode = false, want true for list", name)
		}
		if nodes := InteractiveAdditionalNodes(dmJID, msg, nil); len(nodes) != 0 {
			t.Fatalf("%s: nodes = %v, want none (library owns biz)", name, tagsOf(nodes))
		}
	}
}

// TestCallerBizDroppedWhenLibraryHandles asserts a caller-supplied biz node is
// dropped for a list send (whatsmeow attaches its own), leaving nothing at all
// in a DM or a group.
func TestCallerBizDroppedWhenLibraryHandles(t *testing.T) {
	list := &waE2E.Message{ListMessage: &waE2E.ListMessage{
		Title:      proto.String("Menu"),
		ButtonText: proto.String("Open"),
		ListType:   waE2E.ListMessage_SINGLE_SELECT.Enum(),
	}}
	caller := []binary.Node{BIZ_INTERACTIVE_NODE}
	nodes := InteractiveAdditionalNodes(dmJID, list, caller)
	if got := tagsOf(nodes); len(got) != 0 {
		t.Fatalf("DM nodes = %v, want none after biz dedup", got)
	}
	if got := tagsOf(InteractiveAdditionalNodes(groupJID, list, caller)); len(got) != 0 {
		t.Fatalf("group nodes = %v, want none", got)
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
