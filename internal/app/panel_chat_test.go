package app

import (
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/panel"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func TestPanelChatHidesWhatMustNotLeaveTheBot(t *testing.T) {
	secret := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("rahasia")}}
	if m := heardMessage(ingest.Envelope{IsViewOnce: true, RawText: "rahasia"}, secret); m.Kind != "view_once" || m.Text != "" || m.Media != nil {
		t.Fatalf("view once = %+v", m)
	}
	typed := &waE2E.Message{Conversation: proto.String(".set apikey rahasia")}
	if m := heardMessage(ingest.Envelope{Command: "set", RawArgs: "apikey rahasia", RawText: ".set apikey rahasia"}, typed); m.Kind != "hidden" || m.Text != "" {
		t.Fatalf("credential = %+v", m)
	}
	if m := heardMessage(ingest.Envelope{IsGroup: true, SenderJID: "1@s.whatsapp.net", SenderAddress: "2@lid"}, &waE2E.Message{Conversation: proto.String("halo")}); m.Text != "halo" || m.Sender != "2@lid" {
		t.Fatalf("text = %+v", m)
	}
	if m := heardMessage(ingest.Envelope{Quoted: &ingest.QuotedMessage{StanzaID: "Q1", Text: "rahasia"}}, &waE2E.Message{Conversation: proto.String("ya")}); m.Quote != "Q1" || m.Text != "ya" {
		t.Fatalf("answer = %+v", m)
	}
	var chrome panel.ChatMessage
	if panelContent(&waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("x")}}, &chrome); chrome.Kind != "" {
		t.Fatalf("a reaction became %q", chrome.Kind)
	}
}

func TestPanelChatKeepsTheWayToAFile(t *testing.T) {
	at := time.UnixMilli(1_700_000_000_000)
	photo := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("lihat"), DirectPath: proto.String("/v/a"), MediaKey: []byte{7}, JPEGThumbnail: make([]byte, 20_000),
		ContextInfo: &waE2E.ContextInfo{Expiration: proto.Uint32(3600)}}}
	m := heardMessage(ingest.Envelope{Timestamp: at}, photo)
	var kept waE2E.Message
	if err := proto.Unmarshal(m.Media, &kept); err != nil || m.Text != "lihat" || kept.GetImageMessage().GetDirectPath() != "/v/a" || len(kept.GetImageMessage().GetMediaKey()) != 1 || kept.GetImageMessage().JPEGThumbnail != nil {
		t.Fatalf("photo = %+v, %v", m, err)
	}
	if !m.Expires.Equal(at.Add(time.Hour)) || photo.ImageMessage.JPEGThumbnail == nil {
		t.Fatalf("expires %v, or the live message was changed", m.Expires)
	}
	wrapped := &waE2E.Message{ViewOnceMessage: &waE2E.FutureProofMessage{Message: photo}}
	if m := heardMessage(ingest.Envelope{Timestamp: at}, wrapped); m.Media != nil || m.Text != "" {
		t.Fatalf("a view-once photo was kept: %+v", m)
	}
}

func TestOlderMessagesHideWhatNewOnesHide(t *testing.T) {
	chat := types.NewJID("6281200000001", types.DefaultUserServer)
	entry := func(id string, at uint64, mine bool, msg *waE2E.Message) *waHistorySync.HistorySyncMsg {
		return &waHistorySync.HistorySyncMsg{Message: &waWeb.WebMessageInfo{MessageTimestamp: &at, Message: msg,
			Key: &waCommon.MessageKey{ID: &id, FromMe: &mine, RemoteJID: proto.String(chat.String())}}}
	}
	words := func(s string) *waE2E.Message { return &waE2E.Message{Conversation: proto.String(s)} }
	photo := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("rahasia"), DirectPath: proto.String("/v/a"), ViewOnce: proto.Bool(true)}}
	list := olderMessages(fakeClientWithOwnIDs("6281200000009@s.whatsapp.net", "99@lid"), chat, []*waHistorySync.HistorySyncMsg{
		entry("a", 100, false, words("halo")),
		entry("d", 400, true, words("hai")),
		entry("b", 200, false, words(".cekapikey abc")),
		entry("c", 300, false, &waE2E.Message{ViewOnceMessage: &waE2E.FutureProofMessage{Message: photo}}),
		entry("e", 500, false, nil),
	}, ingest.NormalizeOptions{Prefixes: []string{"."}, AllowFromMeCommands: true})
	if len(list) != 4 || list[0].ID != "d" || !list[0].Mine || list[0].Name != "Bot" || list[3].Text != "halo" {
		t.Fatalf("list = %+v", list)
	}
	if once, key := list[1], list[2]; once.Kind != "view_once" || once.Text != "" || once.Media != nil || key.Kind != "hidden" || key.Text != "" {
		t.Fatalf("shown: %+v %+v", once, key)
	}
}

func TestOlderRequestSendsTheTimeInMilliseconds(t *testing.T) {
	chat := types.NewJID("1203630000001", types.GroupServer)
	msg := olderRequest(fakeClientWithOwnIDs("6281200000009@s.whatsapp.net", "99@lid"), chat, panel.ChatMessage{ID: "A1", Mine: true, At: time.UnixMilli(1_700_000_000_000)})
	req := msg.GetProtocolMessage().GetPeerDataOperationRequestMessage().GetHistorySyncOnDemandRequest()
	if req.GetOldestMsgTimestampMS() != 1_700_000_000_000 || req.GetOldestMsgID() != "A1" || !req.GetOldestMsgFromMe() || req.GetChatJID() != chat.String() || req.GetOnDemandMsgCount() != olderCount {
		t.Fatalf("request = %+v", req)
	}
}
