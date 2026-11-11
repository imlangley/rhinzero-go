package interactive

import (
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
}

// compile-time import check
var (
	_ = binary.Node{}
	_ = waE2E.ListMessage_SINGLE_SELECT
)
