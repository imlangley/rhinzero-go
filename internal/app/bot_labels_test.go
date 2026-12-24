package app

import (
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
)

func TestMemberTagMessageShape(t *testing.T) {
	msg, extra := memberTagMessage("aku bot, ketik .menu", time.Unix(1_700_000_000, 0))
	pm := msg.GetProtocolMessage()
	if pm.GetType() != waE2E.ProtocolMessage_GROUP_MEMBER_LABEL_CHANGE || pm.GetMemberLabel().GetLabel() != "aku bot, ketik .menu" || pm.GetMemberLabel().GetLabelTimestamp() != 1_700_000_000 {
		t.Fatalf("message = %v", msg)
	}
	node := (*extra.AdditionalNodes)[0]
	if node.Tag != "meta" || node.Attrs["appdata"] != "member_tag" || node.Attrs["tag_reason"] != "user_update" {
		t.Fatalf("node = %+v", node)
	}
	cleared, _ := memberTagMessage("", time.Now())
	if cleared.GetProtocolMessage().MemberLabel.Label == nil {
		t.Fatal("clearing must send an explicit empty label")
	}
}
