package interactive

import (
	"encoding/json"
	"fmt"
	"testing"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestFullScrollableListPreservesEveryRowAndBadge(t *testing.T) {
	sections := make([]ListSection, 18)
	for i := range sections {
		sections[i] = ListSection{
			Title:          fmt.Sprintf("Deskripsi kategori %d", i+1),
			HighlightLabel: fmt.Sprintf("%d Fitur", i+1),
			Rows: []ListRow{{
				Title: fmt.Sprintf("Kategori %d", i+1),
				RowID: fmt.Sprintf("menu kategori-%d", i+1),
			}},
		}
	}
	msg, err := BuildListMessage("Menu", "*Info Bot*\nPilih kategori.", "Menu", "", sections, "Semua kategori")
	if err != nil {
		t.Fatal(err)
	}
	wire, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var decoded waE2E.Message
	if err := proto.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	im := decoded.GetViewOnceMessage().GetMessage().GetInteractiveMessage()
	buttons := im.GetNativeFlowMessage().GetButtons()
	if len(buttons) != 1 || buttons[0].GetName() != "single_select" {
		t.Fatalf("native buttons = %v", buttons)
	}
	var params nativeListButtonParams
	if err := json.Unmarshal([]byte(buttons[0].GetButtonParamsJSON()), &params); err != nil {
		t.Fatal(err)
	}
	if len(params.Sections) != len(sections) {
		t.Fatalf("sections = %d, want full %d", len(params.Sections), len(sections))
	}
	for i, got := range params.Sections {
		want := sections[i]
		if got.Title != want.Title || got.HighlightLabel != want.HighlightLabel ||
			len(got.Rows) != 1 || got.Rows[0] != want.Rows[0] {
			t.Errorf("section %d = %#v, want %#v", i, got, want)
		}
	}
	if im.GetBody().GetText() != "*Info Bot*\nPilih kategori." {
		t.Fatalf("native WhatsApp formatting changed: %q", im.GetBody().GetText())
	}
}
