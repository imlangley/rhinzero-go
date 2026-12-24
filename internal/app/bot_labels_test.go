package app

import (
	"context"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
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

// WhatsApp refuses a tag in a community parent and in its announcement group;
// the ordinary groups of a community still get one.
func TestCommunityParentAndAnnouncementGroupTakeNoTag(t *testing.T) {
	parent, announcement, member := &types.GroupInfo{}, &types.GroupInfo{}, &types.GroupInfo{}
	parent.IsParent, announcement.IsDefaultSubGroup = true, true
	member.LinkedParentJID = types.NewJID("120363000000000001", types.GroupServer)
	w := &waAdapter{joinedGroups: func(context.Context) ([]*types.GroupInfo, error) {
		return []*types.GroupInfo{parent, announcement, member}, nil
	}}
	groups, err := w.ListGroups(context.Background())
	if err != nil || len(groups) != 3 || !groups[0].IsCommunity || !groups[1].IsCommunity || groups[2].IsCommunity {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
}
