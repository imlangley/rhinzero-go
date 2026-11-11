package interactive

import (
	"testing"

	"go.mau.fi/whatsmeow/binary"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// TestMarshalButtons asserts the M0.4 spike pattern still serializes.
func TestMarshalButtons(t *testing.T) {
	msg, err := BuildButtonsMessage("Title", "Body", "Footer", []Button{
		{Text: "One", ID: "one"},
		{Text: "Docs", ID: "docs", URL: "https://example.com"},
		{Text: "Copy", ID: "copy", Copy: "RHIN-2026"},
	})
	if err != nil {
		t.Fatalf("BuildButtonsMessage: %v", err)
	}
	if _, err := proto.Marshal(msg); err != nil {
		t.Fatalf("proto.Marshal(buttons): %v", err)
	}
	flow := msg.GetInteractiveMessage().GetNativeFlowMessage()
	if flow == nil {
		t.Fatal("expected NativeFlowMessage oneof")
	}
	if got := len(flow.Buttons); got != 3 {
		t.Fatalf("expected 3 buttons, got %d", got)
	}
	if name := flow.Buttons[0].GetName(); name != "quick_reply" {
		t.Fatalf("button[0] name = %q, want quick_reply", name)
	}
	if name := flow.Buttons[1].GetName(); name != "cta_url" {
		t.Fatalf("button[1] name = %q, want cta_url", name)
	}
	if name := flow.Buttons[2].GetName(); name != "cta_copy" {
		t.Fatalf("button[2] name = %q, want cta_copy", name)
	}
	if msgVersion := flow.GetMessageVersion(); msgVersion != 1 {
		t.Fatalf("messageVersion = %d, want 1", msgVersion)
	}
}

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

// TestMarshalCarousel asserts the carousel oneof wiring.
func TestMarshalCarousel(t *testing.T) {
	msg, err := BuildCarouselMessage("Cards", "Footer", []Card{
		{Title: "Card 1", Body: "Body one", Button: Button{Text: "Open", ID: "c1"}},
		{Title: "Card 2", Body: "Body two", Button: Button{Text: "Open", ID: "c2"}},
	})
	if err != nil {
		t.Fatalf("BuildCarouselMessage: %v", err)
	}
	if _, err := proto.Marshal(msg); err != nil {
		t.Fatalf("proto.Marshal(carousel): %v", err)
	}
	carousel := msg.GetInteractiveMessage().GetCarouselMessage()
	if carousel == nil {
		t.Fatal("expected CarouselMessage oneof")
	}
	if got := len(carousel.GetCards()); got != 2 {
		t.Fatalf("cards = %d, want 2", got)
	}
	if v := carousel.GetMessageVersion(); v != 1 {
		t.Fatalf("messageVersion = %d, want 1", v)
	}
}

// TestAdditionalNodes asserts the exact <biz>/<interactive> tags carried by
// AdditionalNodes for a carousel send in a private chat.
func TestAdditionalNodesCarouselPrivate(t *testing.T) {
	msg, err := BuildCarouselMessage("Cards", "", []Card{
		{Title: "Card", Body: "Body", Button: Button{Text: "Open", ID: "c"}},
	})
	if err != nil {
		t.Fatalf("BuildCarouselMessage: %v", err)
	}
	jid := types.NewJID("6281234567890", types.DefaultUserServer)
	extra := SendRequestExtraOf(jid, msg)
	nodes := *extra.AdditionalNodes

	if len(nodes) != 2 {
		t.Fatalf("expected 2 nodes (biz+bot), got %d: %+v", len(nodes), nodes)
	}
	if nodes[0].Tag != "biz" {
		t.Fatalf("nodes[0].Tag = %q, want biz", nodes[0].Tag)
	}
	interactiveNode := nodes[0].GetChildren()[0]
	if interactiveNode.Tag != "interactive" {
		t.Fatalf("biz child tag = %q, want interactive", interactiveNode.Tag)
	}
	if interactiveNode.Attrs["type"] != "native_flow" || interactiveNode.Attrs["v"] != "1" {
		t.Fatalf("interactive attrs = %v, want type=native_flow v=1", interactiveNode.Attrs)
	}
	nativeFlow := interactiveNode.GetChildren()[0]
	if nativeFlow.Tag != "native_flow" || nativeFlow.Attrs["v"] != "9" || nativeFlow.Attrs["name"] != "mixed" {
		t.Fatalf("native_flow attrs = %v, want v=9 name=mixed", nativeFlow.Attrs)
	}
	if nodes[1].Tag != "bot" || nodes[1].Attrs["biz_bot"] != "1" {
		t.Fatalf("nodes[1] = %+v, want bot biz_bot=1", nodes[1])
	}
}

// TestAdditionalNodesList asserts no duplicate biz node for list sends.
func TestAdditionalNodesList(t *testing.T) {
	msg, err := BuildListMessage("Menu", "", "Open", "", []ListSection{{
		Title: "S", Rows: []ListRow{{Title: "R", RowID: "r"}},
	}})
	if err != nil {
		t.Fatalf("BuildListMessage: %v", err)
	}
	jid := types.NewJID("6281234567890", types.DefaultUserServer)
	nodes := AdditionalNodesOf(jid, msg)
	// whatsmeow handles the biz node for listMessage; only the bot node rides along.
	if len(nodes) != 1 {
		t.Fatalf("expected 1 node (bot), got %d", len(nodes))
	}
	if nodes[0].Tag != "bot" {
		t.Fatalf("nodes[0].Tag = %q, want bot", nodes[0].Tag)
	}
}

// TestAdditionalNodesGroupNoBot asserts the bot node is group-only-excluded.
func TestAdditionalNodesGroupNoBot(t *testing.T) {
	msg, err := BuildCarouselMessage("Cards", "", []Card{
		{Title: "Card", Body: "Body", Button: Button{Text: "Open", ID: "c"}},
	})
	if err != nil {
		t.Fatalf("BuildCarouselMessage: %v", err)
	}
	jid := types.NewJID("123456789", types.GroupServer)
	nodes := AdditionalNodesOf(jid, msg)
	if len(nodes) != 1 {
		t.Fatalf("expected 1 node (biz only), got %d", len(nodes))
	}
	if nodes[0].Tag != "biz" {
		t.Fatalf("nodes[0].Tag = %q, want biz", nodes[0].Tag)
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

// TestTooManyButtons asserts the WhatsApp 3-button cap.
func TestTooManyButtons(t *testing.T) {
	buttons := []Button{{Text: "A"}, {Text: "B"}, {Text: "C"}, {Text: "D"}}
	if _, err := BuildButtonsMessage("", "Body", "", buttons); err == nil {
		t.Fatal("expected error for 4 buttons")
	}
}

// TestEmptyCarouselErrors asserts empty input guards.
func TestEmptyCarouselErrors(t *testing.T) {
	if _, err := BuildCarouselMessage("Body", "", nil); err == nil {
		t.Fatal("expected error for empty cards")
	}
	if _, err := BuildListMessage("", "", "", "", nil); err == nil {
		t.Fatal("expected error for empty sections")
	}
	if _, err := BuildButtonsMessage("", "Body", "", nil); err == nil {
		t.Fatal("expected error for empty buttons")
	}
}

// compile-time import check
var (
	_ = binary.Node{}
	_ = waE2E.ListMessage_SINGLE_SELECT
)
