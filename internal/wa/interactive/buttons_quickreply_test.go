package interactive

import (
	"encoding/json"
	"testing"
)

func TestBuildNativeFlowQuickReplies(t *testing.T) {
	msg, err := BuildNativeFlowQuickReplies("Pengaturan", "Pilih aksi", "Rhin", []QuickReply{
		{Title: "Aktifkan", ID: "!set public on"},
		{Title: "Kembali", ID: "!set"},
	})
	if err != nil {
		t.Fatal(err)
	}
	buttons := msg.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()
	if len(buttons) != 2 {
		t.Fatalf("buttons=%d, want 2", len(buttons))
	}
	for i, button := range buttons {
		if button.GetName() != "quick_reply" {
			t.Fatalf("button %d name=%q", i, button.GetName())
		}
		var got map[string]string
		if err := json.Unmarshal([]byte(button.GetButtonParamsJSON()), &got); err != nil {
			t.Fatal(err)
		}
		if got["id"] == "" || got["display_text"] == "" {
			t.Fatalf("button %d payload=%v", i, got)
		}
	}
}

func TestBuildNativeFlowQuickRepliesRejectsEmpty(t *testing.T) {
	if _, err := BuildNativeFlowQuickReplies("", "", "", nil); err == nil {
		t.Fatal("expected empty buttons to fail")
	}
	if _, err := BuildNativeFlowQuickReplies("", "", "", []QuickReply{{Title: "On"}}); err == nil {
		t.Fatal("expected missing command id to fail")
	}
}
