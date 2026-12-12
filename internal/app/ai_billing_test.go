package app

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func passivePNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatalf("png: %v", err)
	}
	return buf.Bytes()
}

func passiveEvent(id, chat, sender string, msg *waE2E.Message) *events.Message {
	chatJID, _ := types.ParseJID(chat)
	senderJID, _ := types.ParseJID(sender)
	return &events.Message{Info: types.MessageInfo{
		MessageSource: types.MessageSource{Chat: chatJID, Sender: senderJID},
		ID:            id, PushName: "tester", Timestamp: time.Unix(1700000000, 0),
	}, Message: msg}
}

func passiveImage(caption string) *waE2E.Message {
	return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Mimetype: proto.String("image/jpeg"), Caption: proto.String(caption),
	}}
}

func passiveSticker() *waE2E.Message {
	return &waE2E.Message{StickerMessage: &waE2E.StickerMessage{Mimetype: proto.String("image/webp")}}
}

func passiveDocument(mime, name, caption string) *waE2E.Message {
	return &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
		Mimetype: proto.String(mime), FileName: proto.String(name), Caption: proto.String(caption),
	}}
}

func passiveQuoted(text string, quoted *waE2E.Message) *waE2E.Message {
	return &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String(text),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID: proto.String("quoted-1"), Participant: proto.String("628777@s.whatsapp.net"),
			QuotedMessage: quoted,
		},
	}}
}

func passiveVideo(caption string) *waE2E.Message {
	return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
		Mimetype: proto.String("video/mp4"), Caption: proto.String(caption),
	}}
}

func passiveAudio() *waE2E.Message {
	return &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
		Mimetype: proto.String("audio/ogg; codecs=opus"), PTT: proto.Bool(true),
		Seconds: proto.Uint32(2), FileLength: proto.Uint64(16),
	}}
}

type passiveLedgerRow struct {
	Command  string
	Cost     int64
	Refunded int64
	Status   string
}

func passiveLedger(t *testing.T, a *App) []passiveLedgerRow {
	t.Helper()
	rows, err := a.Store.Query(`SELECT command, cost, refunded, status FROM credit_transactions ORDER BY rowid`)
	if err != nil {
		t.Fatalf("ledger: %v", err)
	}
	defer rows.Close()
	var out []passiveLedgerRow
	for rows.Next() {
		var r passiveLedgerRow
		if err := rows.Scan(&r.Command, &r.Cost, &r.Refunded, &r.Status); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func passiveCommandCount(t *testing.T, a *App, sender string) int64 {
	t.Helper()
	p, err := a.Store.GetProfile(context.Background(), credits.CanonicalUserJID(sender))
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	return p.CommandCount
}

// wirePassive turns on private auto-AI and a hermetic provider. With media=true
// DownloadMedia returns valid PNG bytes; with media=false it stays nil (the
// shared usage path must refund).
func wirePassive(t *testing.T, a *App, reply string, media bool) *offlineCaptureProvider {
	t.Helper()
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Cfg.AIInteractive.Private = true
		return nil
	}); err != nil {
		t.Fatalf("auto-AI config: %v", err)
	}
	p := &offlineCaptureProvider{reply: reply}
	wireOfflineProvider(t, a, p)
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	if media {
		data := passivePNG(t)
		deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
			return data, "image/png", nil
		}
	}
	if _, err := a.Store.GetOrCreateProfile(context.Background(), passiveUser, "tester"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := a.Store.AddCredits(context.Background(), passiveUser, 100); err != nil {
		t.Fatalf("credits: %v", err)
	}
	return p
}

const (
	passiveChat   = "6281111111111@s.whatsapp.net"
	passiveUser   = "6281111111111@s.whatsapp.net"
	passiveOwner  = "628999999999@s.whatsapp.net"
	passiveGroup  = "120363000000000055@g.us"
	passiveTestID = "passive-1"
)

func TestAIParityPassiveBillingMatrix(t *testing.T) {
	cases := []struct {
		name     string
		msg      *waE2E.Message
		chat     string
		sender   string
		media    bool
		wantCost int64
		wantStat string
		wantRef  int64
		wantProv int
	}{
		{name: "auto text", msg: &waE2E.Message{Conversation: proto.String("halo bot")}, wantCost: 1, wantStat: "committed", wantProv: 1},
		{name: "auto image", msg: passiveImage("apa ini"), media: true, wantCost: 5, wantStat: "committed", wantProv: 1},
		{name: "auto quoted sticker", msg: passiveQuoted("apa ini", passiveSticker()), media: true, wantCost: 5, wantStat: "committed", wantProv: 1},
		{name: "auto image document", msg: passiveDocument("image/png", "x.png", "apa ini"), media: true, wantCost: 5, wantStat: "committed", wantProv: 1},
		{name: "auto quoted image", msg: passiveQuoted("apa ini", passiveImage("")), media: true, wantCost: 5, wantStat: "committed", wantProv: 1},
		{name: "auto current audio", msg: passiveAudio(), wantCost: 5, wantStat: "refunded", wantRef: 5, wantProv: 0},
		{name: "auto quoted audio", msg: passiveQuoted("apa ini", passiveAudio()), wantCost: 1, wantStat: "refunded", wantRef: 1, wantProv: 0},
		{name: "auto pdf", msg: passiveDocument("application/pdf", "x.pdf", "ringkas"), media: true, wantCost: 1, wantStat: "refunded", wantRef: 1, wantProv: 0},
		{name: "auto video", msg: passiveVideo("apa ini"), media: true, wantCost: 1, wantStat: "committed", wantProv: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := e2eApp(t)
			p := wirePassive(t, a, "oke", tc.media)
			if got := a.HandleInboundMessage(context.Background(), passiveEvent(passiveTestID, passiveChat, passiveUser, tc.msg)); got != dispatch.ResultOK {
				t.Fatalf("dispatch = %v", got)
			}
			rows := passiveLedger(t, a)
			if len(rows) != 1 {
				t.Fatalf("ledger = %+v, want one row", rows)
			}
			r := rows[0]
			if r.Command != "rhin" || r.Cost != tc.wantCost || r.Status != tc.wantStat || r.Refunded != tc.wantRef {
				t.Fatalf("ledger = %+v, want cost=%d status=%s refunded=%d", r, tc.wantCost, tc.wantStat, tc.wantRef)
			}
			if len(p.reqs) != tc.wantProv {
				t.Fatalf("provider calls = %d, want %d", len(p.reqs), tc.wantProv)
			}
		})
	}
}

// TestAIParityPassiveBillingExplicitAndOwner keeps explicit .rhin at 1, owner
// at zero, and proves no historical row is rewritten.
func TestAIParityPassiveBillingExplicitAndOwner(t *testing.T) {
	t.Run("explicit rhin image stays 1", func(t *testing.T) {
		a, _ := e2eApp(t)
		p := wirePassive(t, a, "oke", true)
		event := passiveEvent("explicit-1", passiveChat, passiveUser, passiveImage("apa ini"))
		event.Message.ImageMessage.Caption = proto.String(".rhin apa ini")
		if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultOK {
			t.Fatalf("dispatch = %v", got)
		}
		rows := passiveLedger(t, a)
		if len(rows) != 1 || rows[0].Cost != 1 || rows[0].Status != "committed" || len(p.reqs) != 1 {
			t.Fatalf("explicit ledger = %+v provider=%d", rows, len(p.reqs))
		}
	})

	t.Run("owner bypass", func(t *testing.T) {
		a, _ := e2eApp(t)
		p := wirePassive(t, a, "oke", true)
		a.Env.BotOwnerNumbers = []string{passiveOwner}
		if got := a.HandleInboundMessage(context.Background(), passiveEvent("owner-1", passiveOwner, passiveOwner, passiveImage("apa ini"))); got != dispatch.ResultOK {
			t.Fatalf("dispatch = %v", got)
		}
		if rows := passiveLedger(t, a); len(rows) != 0 || len(p.reqs) != 1 {
			t.Fatalf("owner ledger = %+v provider=%d", rows, len(p.reqs))
		}
	})

	t.Run("no retroactive rewrite", func(t *testing.T) {
		a, _ := e2eApp(t)
		wirePassive(t, a, "oke", true)
		if got := a.HandleInboundMessage(context.Background(), passiveEvent("retro-1", passiveChat, passiveUser, passiveImage("apa ini"))); got != dispatch.ResultOK {
			t.Fatalf("image dispatch = %v", got)
		}
		event := passiveEvent("retro-2", passiveChat, passiveUser, &waE2E.Message{Conversation: proto.String(".rhin halo")})
		if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultOK {
			t.Fatalf("explicit dispatch = %v", got)
		}
		rows := passiveLedger(t, a)
		if len(rows) != 2 || rows[0].Cost != 5 || rows[0].Status != "committed" || rows[1].Cost != 1 {
			t.Fatalf("retroactive ledger = %+v", rows)
		}
	})
}

// TestAIParityPassiveBillingInvalidImage proves the classifier-5 frame whose
// selected image cannot be prepared is a shared usage outcome: full refund 5,
// no provider, no command count.
func TestAIParityPassiveBillingInvalidImage(t *testing.T) {
	a, _ := e2eApp(t)
	p := wirePassive(t, a, "must not run", false)
	if got := a.HandleInboundMessage(context.Background(), passiveEvent("invalid-1", passiveChat, passiveUser, passiveImage("apa ini"))); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v", got)
	}
	rows := passiveLedger(t, a)
	if len(rows) != 1 || rows[0].Cost != 5 || rows[0].Status != "refunded" || rows[0].Refunded != 5 {
		t.Fatalf("invalid image ledger = %+v", rows)
	}
	if len(p.reqs) != 0 || passiveCommandCount(t, a, passiveUser) != 0 {
		t.Fatalf("invalid image provider=%d count=%d", len(p.reqs), passiveCommandCount(t, a, passiveUser))
	}
}

// TestAIParityPassiveBillingOfflineAndReaction preserves offline at the normal
// cost and proves a reaction never becomes a passive 5 turn.
func TestAIParityPassiveBillingOfflineAndReaction(t *testing.T) {
	t.Run("offline image stays 1", func(t *testing.T) {
		a, _ := e2eApp(t)
		wirePassive(t, a, "oke", true)
		seedOffline(t, a, 10)
		if got := a.HandleInboundMessage(context.Background(), passiveEvent("offline-bill-1", passiveChat, passiveUser, passiveImage("apa ini"))); got != dispatch.ResultOK {
			t.Fatalf("dispatch = %v", got)
		}
		rows := passiveLedger(t, a)
		if len(rows) != 1 || rows[0].Cost != 1 || rows[0].Status != "committed" {
			t.Fatalf("offline ledger = %+v", rows)
		}
	})

	t.Run("reaction is not passive", func(t *testing.T) {
		a, _ := e2eApp(t)
		p := wirePassive(t, a, "oke", false)
		if got := a.HandleInboundMessage(context.Background(), passiveEvent("react-target", passiveChat, passiveUser, &waE2E.Message{Conversation: proto.String(".menu")})); got != dispatch.ResultOK {
			t.Fatalf("target dispatch = %v", got)
		}
		before := len(passiveLedger(t, a))
		if got := a.HandleInboundMessage(context.Background(), reactionEvent("react-1", passiveChat, passiveUser, "react-target", "👍")); got != dispatch.ResultOK {
			t.Fatalf("reaction dispatch = %v", got)
		}
		if rows := passiveLedger(t, a); len(rows) != before || len(p.reqs) != 0 {
			t.Fatalf("reaction ledger = %+v provider=%d", rows, len(p.reqs))
		}
	})
}

// TestAIParityPassiveBillingGroup keeps the same passive decision for a group
// auto-AI trigger.
func TestAIParityPassiveBillingGroup(t *testing.T) {
	a, _ := e2eApp(t)
	p := wirePassive(t, a, "oke", true)
	if err := a.Store.SetGroupFeature(context.Background(), passiveGroup, func(f *store.GroupFeatures) {
		enabled := true
		f.AIInteractive = &enabled
	}); err != nil {
		t.Fatalf("group feature: %v", err)
	}
	a.pending.cmdDeps.BotJID = "628123456789@s.whatsapp.net"
	const groupSender = "628555555555@s.whatsapp.net"
	if _, err := a.Store.GetOrCreateProfile(context.Background(), groupSender, "groupie"); err != nil {
		t.Fatalf("group profile: %v", err)
	}
	if err := a.Store.AddCredits(context.Background(), groupSender, 100); err != nil {
		t.Fatalf("group credits: %v", err)
	}
	event := passiveEvent("group-passive-1", passiveGroup, groupSender, passiveImage("rhin apa ini"))
	event.Info.IsGroup = true
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v", got)
	}
	rows := passiveLedger(t, a)
	if len(rows) != 1 || rows[0].Cost != 5 || rows[0].Status != "committed" || len(p.reqs) != 1 {
		t.Fatalf("group ledger = %+v provider=%d", rows, len(p.reqs))
	}
}

// TestAIParityPassiveBillingClassifier pins the selection order directly.
func TestAIParityPassiveBillingClassifier(t *testing.T) {
	cases := []struct {
		name string
		env  ingest.Envelope
		want int
	}{
		{"current image", ingest.Envelope{Media: ingest.MediaInfo{Kind: ingest.MediaImage}}, 5},
		{"current sticker", ingest.Envelope{Media: ingest.MediaInfo{Kind: ingest.MediaSticker}}, 5},
		{"image doc", ingest.Envelope{Media: ingest.MediaInfo{Kind: ingest.MediaDocument, MimeType: "IMAGE/PNG"}}, 5},
		{"pdf", ingest.Envelope{Media: ingest.MediaInfo{Kind: ingest.MediaDocument, MimeType: "application/pdf"}}, 1},
		{"current audio", ingest.Envelope{Media: ingest.MediaInfo{Kind: ingest.MediaAudio}}, 5},
		{"current voice", ingest.Envelope{Media: ingest.MediaInfo{Kind: ingest.MediaVoiceNote}}, 5},
		{"quoted image", ingest.Envelope{Quoted: &ingest.QuotedMessage{Media: ingest.MediaInfo{Kind: ingest.MediaImage}}}, 5},
		{"quoted audio", ingest.Envelope{Quoted: &ingest.QuotedMessage{Media: ingest.MediaInfo{Kind: ingest.MediaAudio}}}, 1},
		{"video", ingest.Envelope{Media: ingest.MediaInfo{Kind: ingest.MediaVideo}}, 1},
		{"text", ingest.Envelope{}, 1},
	}
	for _, tc := range cases {
		if got := passiveAICost(tc.env); got != tc.want {
			t.Errorf("%s cost = %d, want %d", tc.name, got, tc.want)
		}
	}
	if (&App{}).passiveAIAdmission(ingest.Envelope{Kind: ingest.KindReaction}, true, false) != nil {
		t.Fatal("reaction must not get a passive admission")
	}
	if (&App{}).passiveAIAdmission(ingest.Envelope{}, false, false) != nil {
		t.Fatal("explicit command must not get a passive admission")
	}
	if (&App{}).passiveAIAdmission(ingest.Envelope{}, true, true) != nil {
		t.Fatal("offline must not get a passive admission")
	}
	// The admitted passive frame is the ONLY origin allowed to raise its pending
	// reservation after real vision evidence; explicit/offline/reaction are nil.
	admitted := (&App{}).passiveAIAdmission(ingest.Envelope{}, true, false)
	if admitted == nil || !admitted.AllowCostIncrease {
		t.Fatalf("passive admission = %+v, want AllowCostIncrease", admitted)
	}
}
