package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/png"
	"log/slog"
	"math"
	"math/big"
	"strings"
	"testing"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/ai/vision"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/store"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func jid(user string) types.JID {
	return types.NewJID(user, types.DefaultUserServer)
}

// TestNoticeForGateOff proves a disabled welcome gates its notice via the pure
// gate helper (v1 Data.preferences[groupId].welcome, stubTypeMsg.js:63).
func TestNoticeForGateOff(t *testing.T) {
	if shouldSendNotice(store.GroupSettings{WelcomeEnabled: false}, store.GroupFeatures{}, false) {
		t.Fatal("disabled welcome must not produce a notice")
	}
	// Leave with no explicit leave key falls back to welcome.
	if shouldSendNotice(store.GroupSettings{WelcomeEnabled: false}, store.GroupFeatures{}, true) {
		t.Fatal("leave must inherit a disabled welcome when leave is unset")
	}
}

// TestLeaveGateIndependent proves the leave notice uses its own flag, not the
// welcome scalar (v1 stubTypeMsg.js:148).
func TestLeaveGateIndependent(t *testing.T) {
	on, off := true, false
	if !shouldSendNotice(store.GroupSettings{WelcomeEnabled: false}, store.GroupFeatures{Leave: &on}, true) {
		t.Fatal("explicit leave on must send even when welcome is off")
	}
	if shouldSendNotice(store.GroupSettings{WelcomeEnabled: true}, store.GroupFeatures{Leave: &off}, true) {
		t.Fatal("explicit leave off must suppress the leave notice")
	}
	if !shouldSendNotice(store.GroupSettings{WelcomeEnabled: true}, store.GroupFeatures{}, true) {
		t.Fatal("unset leave must inherit an enabled welcome")
	}
}

// TestNoticeTypeDefaultIsLinkPreview locks v1's fallback: unset wtype/ltype
// never becomes a Go text notice (stubTypeMsg.js:124,150).
func TestNoticeTypeDefaultIsLinkPreview(t *testing.T) {
	if got := noticeType(store.GroupFeatures{}, false); got != "linkpreview" {
		t.Fatalf("welcome default type = %q, want linkpreview", got)
	}
	if got := noticeType(store.GroupFeatures{}, true); got != "linkpreview" {
		t.Fatalf("leave default type = %q, want linkpreview", got)
	}
	if n, ok := noticeFor(store.GroupSettings{WelcomeEnabled: true}, store.GroupFeatures{}, false,
		[]types.JID{jid("628111")}, "Grup", ""); ok {
		t.Fatalf("unset welcome type emitted a notice: %+v", n)
	}
	if n, ok := noticeFor(store.GroupSettings{WelcomeEnabled: true}, store.GroupFeatures{}, true,
		[]types.JID{jid("628111")}, "Grup", ""); ok {
		t.Fatalf("unset leave type emitted a notice: %+v", n)
	}
}

// TestNoticeForDefaultText asserts the exact v1 text template with the
// <members>/<subject>/<desc> substitutions (stubTypeMsg.js:54-56).
func TestNoticeForDefaultText(t *testing.T) {
	feats := store.GroupFeatures{WelcomeType: "text"}
	n, ok := noticeFor(
		store.GroupSettings{WelcomeEnabled: true}, feats,
		false,
		[]types.JID{jid("628111"), jid("628222")},
		"Grup Keren", "Salam kenal",
	)
	if !ok {
		t.Fatal("expected a welcome notice")
	}
	for _, want := range []string{"[ WELCOME ]", "Hai @628111, @628222", "> _*Grup Keren*_", "Salam kenal"} {
		if !strings.Contains(n.Text, want) {
			t.Errorf("welcome text missing %q:\n%s", want, n.Text)
		}
	}
	if len(n.Mentions) != 2 || n.Mentions[0] != "628111@s.whatsapp.net" {
		t.Fatalf("mentions = %v, want both JIDs", n.Mentions)
	}
	if !strings.Contains(n.Text, readMore) {
		t.Error("welcome with a description must carry the readMore pad")
	}
}

// TestNoticeForLeaveText asserts the exact v1 goodbye template.
func TestNoticeForLeaveText(t *testing.T) {
	feats := store.GroupFeatures{LeaveType: "text"}
	n, ok := noticeFor(
		store.GroupSettings{WelcomeEnabled: true}, feats,
		true,
		[]types.JID{jid("628333")},
		"Grup", "",
	)
	if !ok {
		t.Fatal("expected a leave notice")
	}
	if !strings.Contains(n.Text, "[ GOOD BYE ]") || !strings.Contains(n.Text, "Selamat tinggal @628333") {
		t.Fatalf("leave text = %q", n.Text)
	}
	if strings.Contains(n.Text, readMore) {
		t.Error("leave with no description must not carry the readMore pad")
	}
}

// TestNoticeForCustomText proves stored WelcomeText/LeaveText override the
// defaults (v1 chatDb.wtxt/ltxt, stubTypeMsg.js:52-53).
func TestNoticeForCustomText(t *testing.T) {
	feats := store.GroupFeatures{WelcomeType: "text", LeaveType: "text"}
	n, ok := noticeFor(
		store.GroupSettings{WelcomeEnabled: true, WelcomeText: "hi <members> di <subject>"}, feats,
		false,
		[]types.JID{jid("628111")},
		"Grup", "",
	)
	if !ok || n.Text != "hi @628111 di Grup" {
		t.Fatalf("custom welcome = %q (ok=%v)", n.Text, ok)
	}
	n, ok = noticeFor(
		store.GroupSettings{WelcomeEnabled: true, LeaveText: "bye <members>"}, feats,
		true,
		[]types.JID{jid("628111")},
		"Grup", "",
	)
	if !ok || n.Text != "bye @628111" {
		t.Fatalf("custom leave = %q (ok=%v)", n.Text, ok)
	}
}

// TestRichNoticeTypesNeverRender proves no unsupported v1 type silently
// degrades into a text notice, for either event.
func TestRichNoticeTypesNeverRender(t *testing.T) {
	for _, typ := range []string{"image", "linkpreview", "order", "product"} {
		for _, isLeave := range []bool{false, true} {
			feats := store.GroupFeatures{WelcomeType: typ, LeaveType: typ}
			if n, ok := noticeFor(store.GroupSettings{
				WelcomeEnabled: true, WelcomeText: "hi <members>", LeaveText: "bye <members>",
			}, feats, isLeave, []types.JID{jid("628111")}, "Grup", ""); ok {
				t.Fatalf("type %q leave=%v emitted a text notice: %+v", typ, isLeave, n)
			}
		}
	}
}

// TestNoticeProtoExactTextPayload pins the outbound leaf: text plus mention
// JIDs only, with no rich contextInfo or media fields.
func TestNoticeProtoExactTextPayload(t *testing.T) {
	msg := noticeProto(welcomeNotice{
		Text:     "hi @628111",
		Mentions: []string{"628111@s.whatsapp.net"},
	})
	ext := msg.GetExtendedTextMessage()
	if ext == nil || ext.GetText() != "hi @628111" {
		t.Fatalf("extended text = %+v", ext)
	}
	ci := ext.GetContextInfo()
	if ci == nil || len(ci.GetMentionedJID()) != 1 || ci.GetMentionedJID()[0] != "628111@s.whatsapp.net" {
		t.Fatalf("mentions = %+v", ci)
	}
	if ci.GetExternalAdReply() != nil || ci.GetForwardedNewsletterMessageInfo() != nil {
		t.Fatal("text payload carried rich context fields")
	}
	if msg.GetImageMessage() != nil || msg.GetOrderMessage() != nil || msg.GetProductMessage() != nil {
		t.Fatal("text payload carried a media/product leaf")
	}
}

// TestNoticeImageUsesSharedCaption proves the image leaf reuses the same v1
// template as text, including the padded description and normalized mentions.
func TestNoticeImageUsesSharedCaption(t *testing.T) {
	n, ok := noticeText(store.GroupSettings{WelcomeEnabled: true}, false,
		[]types.JID{jid("628111")}, "Grup", "Salam kenal")
	if !ok {
		t.Fatal("expected an image caption notice")
	}
	for _, want := range []string{"[ WELCOME ]", "Hai @628111", "> _*Grup*_", "Salam kenal"} {
		if !strings.Contains(n.Text, want) {
			t.Errorf("caption missing %q:\n%s", want, n.Text)
		}
	}
	if !strings.Contains(n.Text, readMore) || len(n.Mentions) != 1 ||
		n.Mentions[0] != "628111@s.whatsapp.net" {
		t.Fatalf("caption/mentions = %q / %v", n.Text, n.Mentions)
	}
}

func noticeTestLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

func noticeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 255, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// TestImageNoticeExactProto pins the real outbound image leaf: uploaded media
// keys, caption, and mentions in contextInfo, with no text/rich extra leaves.
func TestImageNoticeExactProto(t *testing.T) {
	photo := noticeTestPNG(t)
	secret := []byte{0xaa, 0xbb, 0xcc, 0xdd}
	group := types.NewJID("1203630", types.GroupServer)
	var preparedPhoto, preparedMIME, preparedCaption string
	var sentTo []types.JID
	var sent []*waE2E.Message
	w := &welcomer{
		logger: noticeTestLogger(),
		prepareFn: func(_ context.Context, data []byte, mimeType, caption string) (*waE2E.Message, error) {
			preparedPhoto, preparedMIME, preparedCaption = string(data), mimeType, caption
			return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
				URL:           proto.String("https://mmg.example.invalid/upload"),
				MediaKey:      append([]byte(nil), secret...),
				FileEncSHA256: []byte{1, 2},
				FileSHA256:    []byte{3, 4},
				FileLength:    proto.Uint64(uint64(len(data))),
				Mimetype:      proto.String(mimeType),
				Caption:       proto.String(caption),
			}}, nil
		},
		sendFn: func(_ context.Context, to types.JID, msg *waE2E.Message) error {
			sentTo = append(sentTo, to)
			sent = append(sent, msg)
			return nil
		},
	}
	w.send(context.Background(), welcomeNotice{
		ChatJID: group.String(), Type: noticeTypeImage, Text: "hai @628111",
		Mentions: []string{"628111@s.whatsapp.net"}, Photo: photo, PhotoMIME: "image/png",
	})
	if preparedPhoto != string(photo) || preparedMIME != "image/png" || preparedCaption != "hai @628111" {
		t.Fatalf("prepare args = %d bytes / %q / %q", len(preparedPhoto), preparedMIME, preparedCaption)
	}
	if len(sent) != 1 || len(sentTo) != 1 || sentTo[0] != group {
		t.Fatalf("sends = %d, targets = %v", len(sent), sentTo)
	}
	img := sent[0].GetImageMessage()
	if img == nil || img.GetCaption() != "hai @628111" || !bytes.Equal(img.GetMediaKey(), secret) {
		t.Fatalf("image leaf = %+v", img)
	}
	ci := img.GetContextInfo()
	if ci == nil || len(ci.GetMentionedJID()) != 1 || ci.GetMentionedJID()[0] != "628111@s.whatsapp.net" {
		t.Fatalf("image mentions = %+v", ci)
	}
	if ci.GetExternalAdReply() != nil || ci.GetForwardedNewsletterMessageInfo() != nil {
		t.Fatal("image notice carried link-preview context")
	}
	if sent[0].GetExtendedTextMessage() != nil || sent[0].GetOrderMessage() != nil || sent[0].GetProductMessage() != nil {
		t.Fatal("image notice carried a second leaf")
	}
}

func seedNoticeGroup(t *testing.T, typ string) (*store.DB, string) {
	t.Helper()
	db := openTestAppDB(t)
	gid := types.NewJID("1203630", types.GroupServer).String()
	if err := db.UpsertGroupSettings(context.Background(), store.GroupSettings{
		GroupJID: gid, WelcomeEnabled: true, AntilinkMode: "off",
	}); err != nil {
		t.Fatalf("upsert settings: %v", err)
	}
	if err := db.SetGroupFeature(context.Background(), gid, func(f *store.GroupFeatures) {
		f.Welcome = true
		f.WelcomeType = typ
	}); err != nil {
		t.Fatalf("set feature: %v", err)
	}
	return db, gid
}

func TestImageNoticeFlowsFromStoredTypeToSend(t *testing.T) {
	db, gid := seedNoticeGroup(t, noticeTypeImage)
	photo := noticeTestPNG(t)
	var photoJID types.JID
	var sent []*waE2E.Message
	w := &welcomer{
		db: db, logger: noticeTestLogger(),
		groupInfoFn: func(_ context.Context, _ types.JID) (*types.GroupInfo, error) {
			return &types.GroupInfo{Name: "Grup", Topic: "Salam"}, nil
		},
		photoFn: func(_ context.Context, jid types.JID) ([]byte, string, error) {
			photoJID = jid
			return photo, "image/png", nil
		},
		prepareFn: func(_ context.Context, _ []byte, mimeType, _ string) (*waE2E.Message, error) {
			return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
				MediaKey: []byte{9}, Mimetype: proto.String(mimeType),
			}}, nil
		},
		sendFn: func(_ context.Context, _ types.JID, msg *waE2E.Message) error {
			sent = append(sent, msg)
			return nil
		},
	}
	w.handle(context.Background(), &events.GroupInfo{
		JID: parseJID(gid), Join: []types.JID{jid("628111")},
	})
	if photoJID != jid("628111") {
		t.Fatalf("photo JID = %s, want first joiner", photoJID)
	}
	if len(sent) != 1 || sent[0].GetImageMessage() == nil {
		t.Fatalf("image notice was not sent: %d sends", len(sent))
	}
	if got := sent[0].GetImageMessage().GetContextInfo().GetMentionedJID(); len(got) != 1 || got[0] != "628111@s.whatsapp.net" {
		t.Fatalf("mentions = %v", got)
	}
}

func TestUnsupportedNoticeTypesNeverSend(t *testing.T) {
	for _, typ := range []string{defaultNoticeType, "video"} {
		t.Run(typ, func(t *testing.T) {
			db, gid := seedNoticeGroup(t, typ)
			var sends int
			w := &welcomer{
				db: db, logger: noticeTestLogger(),
				sendFn: func(context.Context, types.JID, *waE2E.Message) error {
					sends++
					return nil
				},
			}
			w.handle(context.Background(), &events.GroupInfo{
				JID: parseJID(gid), Join: []types.JID{jid("628111")},
			})
			if sends != 0 {
				t.Fatalf("type %q sent %d notices", typ, sends)
			}
		})
	}
}

func TestOrderNoticeExactTypedPayload(t *testing.T) {
	db, gid := seedNoticeGroup(t, noticeTypeOrder)
	photo := noticeTestPNG(t)
	const owner = "628999@s.whatsapp.net"
	const token = "welcome-order-token"
	var sends []*waE2E.Message
	var prepares int
	w := &welcomer{
		db: db, logger: noticeTestLogger(), ownerContactJID: owner,
		orderTokenFn: func() string { return token },
		groupInfoFn: func(context.Context, types.JID) (*types.GroupInfo, error) {
			return &types.GroupInfo{Name: "Grup", Topic: "Salam"}, nil
		},
		photoFn: func(context.Context, types.JID) ([]byte, string, error) { return photo, "image/png", nil },
		prepareFn: func(context.Context, []byte, string, string) (*waE2E.Message, error) {
			prepares++
			return nil, errors.New("order must not use the media upload seam")
		},
		sendFn: func(_ context.Context, _ types.JID, msg *waE2E.Message) error {
			sends = append(sends, msg)
			return nil
		},
	}
	w.handle(context.Background(), &events.GroupInfo{
		JID: parseJID(gid), Join: []types.JID{jid("628111")},
	})
	if prepares != 0 || len(sends) != 1 {
		t.Fatalf("order notice: prepares=%d sends=%d", prepares, len(sends))
	}
	order := sends[0].GetOrderMessage()
	if order == nil {
		t.Fatalf("order leaf missing: %+v", sends[0])
	}
	if order.GetOrderID() != noticeOrderID || order.GetItemCount() != 0 ||
		order.GetStatus() != waE2E.OrderMessage_INQUIRY || order.GetSurface() != waE2E.OrderMessage_CATALOG {
		t.Fatalf("order identity = %q/%d/%v/%v", order.GetOrderID(), order.GetItemCount(), order.GetStatus(), order.GetSurface())
	}
	if order.GetMessage() != "Hai 628111" || order.GetTotalCurrencyCode() != "Selamat datang di grup Grup" {
		t.Fatalf("order text = %q / %q", order.GetMessage(), order.GetTotalCurrencyCode())
	}
	if order.GetSellerJID() != owner || order.GetToken() != token {
		t.Fatalf("order identity fields = %q / %q", order.GetSellerJID(), order.GetToken())
	}
	if !bytes.Equal(order.GetThumbnail(), photo) {
		t.Fatalf("order thumbnail = %d bytes, want %d", len(order.GetThumbnail()), len(photo))
	}
	if order.GetContextInfo() != nil || sends[0].GetExtendedTextMessage() != nil ||
		sends[0].GetProductMessage() != nil || sends[0].GetImageMessage() != nil {
		t.Fatal("order notice carried text/context/other leaves")
	}
}

func TestLeaveOrderUsesByeGreetingAndSubject(t *testing.T) {
	db, gid := seedNoticeGroup(t, noticeTypeOrder)
	on := true
	if err := db.SetGroupFeature(context.Background(), gid, func(f *store.GroupFeatures) {
		f.LeaveType = noticeTypeOrder
		f.Leave = &on
	}); err != nil {
		t.Fatalf("set leave feature: %v", err)
	}
	var sends []*waE2E.Message
	w := &welcomer{
		db: db, logger: noticeTestLogger(), ownerContactJID: "628999@s.whatsapp.net",
		orderTokenFn: func() string { return "leave-token" },
		groupInfoFn: func(context.Context, types.JID) (*types.GroupInfo, error) {
			return &types.GroupInfo{Name: "Grup", Topic: "Salam"}, nil
		},
		photoFn: func(context.Context, types.JID) ([]byte, string, error) { return noticeTestPNG(t), "image/png", nil },
		sendFn: func(_ context.Context, _ types.JID, msg *waE2E.Message) error {
			sends = append(sends, msg)
			return nil
		},
	}
	w.handle(context.Background(), &events.GroupInfo{
		JID: parseJID(gid), Leave: []types.JID{jid("628111")},
	})
	if len(sends) != 1 || sends[0].GetOrderMessage() == nil {
		t.Fatalf("leave order notice not sent: %d sends", len(sends))
	}
	order := sends[0].GetOrderMessage()
	if order.GetMessage() != "Byee 628111" || order.GetTotalCurrencyCode() != "Selamat tinggal dari grup Grup" {
		t.Fatalf("leave order text = %q / %q", order.GetMessage(), order.GetTotalCurrencyCode())
	}
}

func TestProductNoticeExactTypedPayload(t *testing.T) {
	db, gid := seedNoticeGroup(t, noticeTypeProduct)
	photo := noticeTestPNG(t)
	const owner = "628999@s.whatsapp.net"
	var sends []*waE2E.Message
	var preparedBytes []byte
	var preparedCaption string
	w := &welcomer{
		db: db, logger: noticeTestLogger(), ownerContactJID: owner,
		groupInfoFn: func(context.Context, types.JID) (*types.GroupInfo, error) {
			return &types.GroupInfo{Name: "Grup", Topic: "Salam"}, nil
		},
		photoFn: func(context.Context, types.JID) ([]byte, string, error) { return photo, "image/png", nil },
		prepareFn: func(_ context.Context, data []byte, mime, caption string) (*waE2E.Message, error) {
			preparedBytes = append([]byte(nil), data...)
			preparedCaption = caption
			return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
				URL: proto.String("https://mmg.example.invalid/upload"), MediaKey: []byte{7},
				Mimetype: proto.String(mime), Caption: proto.String(caption),
			}}, nil
		},
		sendFn: func(_ context.Context, _ types.JID, msg *waE2E.Message) error {
			sends = append(sends, msg)
			return nil
		},
	}
	w.handle(context.Background(), &events.GroupInfo{
		JID: parseJID(gid), Join: []types.JID{jid("628111")},
	})
	if len(sends) != 1 || !bytes.Equal(preparedBytes, photo) || preparedCaption != "" {
		t.Fatalf("product notice: sends=%d prepared=%d bytes caption=%q", len(sends), len(preparedBytes), preparedCaption)
	}
	product := sends[0].GetProductMessage()
	if product == nil {
		t.Fatalf("product leaf missing: %+v", sends[0])
	}
	p := product.GetProduct()
	if p.GetProductID() != noticeProductID || p.GetCurrencyCode() != noticeCurrencyCode ||
		p.GetProductImageCount() != noticeProductImages || p.GetPriceAmount1000() != 0 {
		t.Fatalf("product fields = %q/%q/%d/%d", p.GetProductID(), p.GetCurrencyCode(), p.GetProductImageCount(), p.GetPriceAmount1000())
	}
	if p.GetTitle() != "Hai 628111" || p.GetDescription() != "Hai 628111" {
		t.Fatalf("product text = %q / %q", p.GetTitle(), p.GetDescription())
	}
	if product.GetBusinessOwnerJID() != owner || p.GetProductImage() == nil ||
		len(p.GetProductImage().GetMediaKey()) != 1 || p.GetProductImage().GetMediaKey()[0] != 7 {
		t.Fatalf("product identity/image = %+v", product)
	}
	if product.GetContextInfo() != nil || sends[0].GetOrderMessage() != nil ||
		sends[0].GetExtendedTextMessage() != nil || sends[0].GetImageMessage() != nil {
		t.Fatal("product notice carried text/context/other leaves")
	}
}

func TestLeaveProductUsesByeDescription(t *testing.T) {
	db, gid := seedNoticeGroup(t, noticeTypeProduct)
	on := true
	if err := db.SetGroupFeature(context.Background(), gid, func(f *store.GroupFeatures) {
		f.LeaveType = noticeTypeProduct
		f.Leave = &on
	}); err != nil {
		t.Fatalf("set leave feature: %v", err)
	}
	var sends []*waE2E.Message
	w := &welcomer{
		db: db, logger: noticeTestLogger(), ownerContactJID: "628999@s.whatsapp.net",
		groupInfoFn: func(context.Context, types.JID) (*types.GroupInfo, error) {
			return &types.GroupInfo{Name: "Grup", Topic: "Salam"}, nil
		},
		photoFn: func(context.Context, types.JID) ([]byte, string, error) { return noticeTestPNG(t), "image/png", nil },
		prepareFn: func(_ context.Context, _ []byte, mime, _ string) (*waE2E.Message, error) {
			return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String(mime)}}, nil
		},
		sendFn: func(_ context.Context, _ types.JID, msg *waE2E.Message) error {
			sends = append(sends, msg)
			return nil
		},
	}
	w.handle(context.Background(), &events.GroupInfo{
		JID: parseJID(gid), Leave: []types.JID{jid("628111")},
	})
	if len(sends) != 1 || sends[0].GetProductMessage() == nil {
		t.Fatalf("leave product notice not sent: %d sends", len(sends))
	}
	p := sends[0].GetProductMessage().GetProduct()
	if p.GetTitle() != "Hai 628111" || p.GetDescription() != "Byee 628111" || p.GetPriceAmount1000() != 0 {
		t.Fatalf("leave product = %q / %q / %d", p.GetTitle(), p.GetDescription(), p.GetPriceAmount1000())
	}
}

func TestWelcomeOwnerContactFromConfigIsPNAndFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		owners []string
		want   string
	}{
		{"empty", nil, ""},
		{"pn jid", []string{"628999@s.whatsapp.net"}, "628999@s.whatsapp.net"},
		{"bare number", []string{"+62 8999"}, "628999@s.whatsapp.net"},
		{"device suffix", []string{"628999:53@s.whatsapp.net"}, "628999@s.whatsapp.net"},
		{"short fallback", []string{"0"}, ""},
		{"lid", []string{"301234@lid"}, ""},
		{"group", []string{"120363@g.us"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr := config.NewManager("", &config.FileConfig{Owner: tc.owners})
			if got := welcomeOwnerContactFromManager(mgr); got != tc.want {
				t.Fatalf("owner JID = %q, want %q", got, tc.want)
			}
		})
	}
	if got := welcomeOwnerContactFromManager(nil); got != "" {
		t.Fatalf("nil config manager produced owner JID %q", got)
	}
}

func TestTypedNoticeMissingOwnerOrPhotoIsNoSend(t *testing.T) {
	for _, typ := range []string{noticeTypeOrder, noticeTypeProduct} {
		for _, missing := range []string{"owner", "photo"} {
			t.Run(typ+"/"+missing, func(t *testing.T) {
				db, gid := seedNoticeGroup(t, typ)
				w := &welcomer{
					db: db, logger: noticeTestLogger(),
					ownerContactJID: "628999@s.whatsapp.net",
					photoFn:         func(context.Context, types.JID) ([]byte, string, error) { return noticeTestPNG(t), "image/png", nil },
					prepareFn: func(context.Context, []byte, string, string) (*waE2E.Message, error) {
						t.Fatal("typed notice reached the upload seam")
						return nil, nil
					},
					sendFn: func(context.Context, types.JID, *waE2E.Message) error {
						t.Fatal("typed notice reached the sender")
						return nil
					},
				}
				if missing == "owner" {
					w.ownerContactJID = ""
				} else {
					w.photoFn = func(context.Context, types.JID) ([]byte, string, error) { return nil, "", nil }
				}
				w.handle(context.Background(), &events.GroupInfo{
					JID: parseJID(gid), Join: []types.JID{jid("628111")},
				})
			})
		}
	}
}

func TestCanceledOrderProductNoticeNeverPreparesOrSends(t *testing.T) {
	for _, typ := range []string{noticeTypeOrder, noticeTypeProduct} {
		t.Run(typ, func(t *testing.T) {
			var prepares, sends int
			w := &welcomer{
				logger: noticeTestLogger(), ownerContactJID: "628999@s.whatsapp.net",
				orderTokenFn: func() string { return "token" },
				prepareFn: func(context.Context, []byte, string, string) (*waE2E.Message, error) {
					prepares++
					return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}, nil
				},
				sendFn: func(context.Context, types.JID, *waE2E.Message) error { sends++; return nil },
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			w.send(ctx, welcomeNotice{
				ChatJID: types.NewJID("1203630", types.GroupServer).String(), Type: typ,
				Subject: "Grup", Photo: noticeTestPNG(t), PhotoMIME: "image/png",
			})
			if prepares != 0 || sends != 0 {
				t.Fatalf("canceled typed notice: prepares=%d sends=%d", prepares, sends)
			}
		})
	}
}

func TestWelcomeOrderTokenIsFreshRandom32ByteBase64(t *testing.T) {
	first, second := newWelcomeOrderToken(), newWelcomeOrderToken()
	if first == second {
		t.Fatal("order token repeated")
	}
	for _, token := range []string{first, second} {
		decoded, err := base64.StdEncoding.DecodeString(token)
		if err != nil || len(decoded) != 32 {
			t.Fatalf("order token %q decoded to %d bytes: %v", token, len(decoded), err)
		}
	}
}

func TestNoticePriceAmount1000CoercesLikeZapoInt64(t *testing.T) {
	if got := noticePriceAmount1000("Selamat datang di grup Grup"); got != 0 {
		t.Fatalf("nonnumeric subject = %d, want 0", got)
	}
	if got := noticePriceAmount1000("12345"); got != 12345 {
		t.Fatalf("numeric subject = %d, want 12345", got)
	}
}

func TestImageNoticeNoPhotoIsNoSend(t *testing.T) {
	db, gid := seedNoticeGroup(t, noticeTypeImage)
	var sends int
	w := &welcomer{
		db: db, logger: noticeTestLogger(),
		photoFn: func(context.Context, types.JID) ([]byte, string, error) { return nil, "", nil },
		sendFn: func(context.Context, types.JID, *waE2E.Message) error {
			sends++
			return nil
		},
	}
	w.handle(context.Background(), &events.GroupInfo{
		JID: parseJID(gid), Join: []types.JID{jid("628111")},
	})
	if sends != 0 {
		t.Fatalf("missing photo sent %d notices", sends)
	}
}

func TestCanceledNoticeNeverPreparesOrSends(t *testing.T) {
	var prepares, sends int
	w := &welcomer{
		logger: noticeTestLogger(),
		prepareFn: func(context.Context, []byte, string, string) (*waE2E.Message, error) {
			prepares++
			return &waE2E.Message{}, nil
		},
		sendFn: func(context.Context, types.JID, *waE2E.Message) error {
			sends++
			return nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w.send(ctx, welcomeNotice{
		ChatJID: types.NewJID("1203630", types.GroupServer).String(),
		Type:    noticeTypeImage, Photo: noticeTestPNG(t), PhotoMIME: "image/png",
	})
	if prepares != 0 || sends != 0 {
		t.Fatalf("canceled notice: prepares=%d sends=%d", prepares, sends)
	}
}

func TestFetchWelcomeProfilePhotoBoundedAndSafe(t *testing.T) {
	prevInfo, prevFetch := welcomeProfileInfoFn, profilePhotoFetch
	t.Cleanup(func() { welcomeProfileInfoFn, profilePhotoFetch = prevInfo, prevFetch })
	withInfo := func(rawURL string, calls *int) {
		welcomeProfileInfoFn = func(_ context.Context, _ *whatsmeow.Client, _ types.JID) (*types.ProfilePictureInfo, error) {
			*calls++
			return &types.ProfilePictureInfo{URL: rawURL}, nil
		}
	}

	t.Run("public photo uses the bounded shared fetch", func(t *testing.T) {
		want := noticeTestPNG(t)
		var infoCalls int
		withInfo("https://cdn.example.invalid/photo?sig=x", &infoCalls)
		var gotURL string
		var gotMax int
		profilePhotoFetch = func(_ context.Context, rawURL string, maxBytes int) ([]byte, error) {
			gotURL, gotMax = rawURL, maxBytes
			return want, nil
		}
		data, mime, err := fetchWelcomeProfilePhoto(context.Background(), &whatsmeow.Client{}, jid("628111"))
		if err != nil || !bytes.Equal(data, want) || mime != "image/png" {
			t.Fatalf("photo = %d bytes / %q / %v", len(data), mime, err)
		}
		if infoCalls != 1 || gotURL != "https://cdn.example.invalid/photo?sig=x" || gotMax != vision.MaxImageBytes {
			t.Fatalf("info=%d url=%q max=%d", infoCalls, gotURL, gotMax)
		}
	})

	t.Run("private URL rejected before the fetch seam", func(t *testing.T) {
		var infoCalls int
		withInfo("http://127.0.0.1/secret", &infoCalls)
		profilePhotoFetch = prevFetch // real SSRF guard; no socket for a literal private URL
		_, _, err := fetchWelcomeProfilePhoto(context.Background(), &whatsmeow.Client{}, jid("628111"))
		if !errors.Is(err, aitools.ErrPrivateAddress) {
			t.Fatalf("unsafe URL error = %v", err)
		}
		if infoCalls != 1 {
			t.Fatalf("photo IQ calls = %d", infoCalls)
		}
	})

	for name, body := range map[string][]byte{
		"over cap":  make([]byte, vision.MaxImageBytes+1),
		"truncated": noticeTestPNG(t)[:20],
	} {
		t.Run(name, func(t *testing.T) {
			var infoCalls int
			withInfo("https://cdn.example.invalid/photo", &infoCalls)
			profilePhotoFetch = func(context.Context, string, int) ([]byte, error) { return body, nil }
			if _, _, err := fetchWelcomeProfilePhoto(context.Background(), &whatsmeow.Client{}, jid("628111")); err == nil {
				t.Fatal("invalid photo accepted")
			}
		})
	}

	t.Run("canceled before the photo IQ", func(t *testing.T) {
		var infoCalls int
		withInfo("https://cdn.example.invalid/photo", &infoCalls)
		profilePhotoFetch = func(context.Context, string, int) ([]byte, error) {
			t.Fatal("canceled fetch reached the seam")
			return nil, nil
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, _, err := fetchWelcomeProfilePhoto(ctx, &whatsmeow.Client{}, jid("628111"))
		if !errors.Is(err, context.Canceled) || infoCalls != 0 {
			t.Fatalf("cancel error = %v, info calls = %d", err, infoCalls)
		}
	})
}

// TestRenderNoticeUnknownTagIntact proves unknown tags survive (v1
// tagReplacer only substitutes known keys).
func TestRenderNoticeUnknownTagIntact(t *testing.T) {
	if got := renderNotice("a <bogus> b", "m", "s", "d"); got != "a <bogus> b" {
		t.Fatalf("unknown tag rewritten: %q", got)
	}
}

// TestNoticeForNoMembers skips a notice when nothing is mentionable (an empty
// join/leave list would otherwise send a dangling "@").
func TestNoticeForNoMembers(t *testing.T) {
	feats := store.GroupFeatures{WelcomeType: "text"}
	if _, ok := noticeFor(store.GroupSettings{WelcomeEnabled: true}, feats, false, nil, "G", ""); ok {
		t.Fatal("no participants must not produce a notice")
	}
}

func noticeTestConfig(owner, jid, name string, serverID int, linkPreview bool) *config.FileConfig {
	c := &config.FileConfig{Owner: []string{owner}}
	c.Cfg.LinkPreview = linkPreview
	c.Cfg.Menu.ChID = config.MenuChID{
		NewsletterJID: jid, NewsletterName: name, ServerMessageID: serverID,
	}
	return c
}

// TestWelcomeLinkPreviewExactProto pins v1 stubTypeMsg.js:64-85. The card uses
// WA/config-owned values only: no fetch bytes, no invented newsletter or owner.
func TestWelcomeLinkPreviewExactProto(t *testing.T) {
	db, gid := seedNoticeGroup(t, noticeTypeLinkPreview)
	ctx := context.Background()
	if _, err := db.GetOrCreateProfile(ctx, "628111@s.whatsapp.net", "Budi"); err != nil {
		t.Fatalf("seed display name: %v", err)
	}
	cfg := noticeTestConfig("628999@s.whatsapp.net", "1203630@newsletter", "Saluran Uji", 127, true)
	var sends []*waE2E.Message
	var infoCalls int
	w := &welcomer{
		db: db, logger: noticeTestLogger(), configMgr: config.NewManager("", cfg),
		ownerContactJID: "628999@s.whatsapp.net", linkSuffixFn: func() string { return "12345" },
		groupInfoFn: func(context.Context, types.JID) (*types.GroupInfo, error) {
			return &types.GroupInfo{Name: "Grup"}, nil
		},
		photoURLFn: func(context.Context, types.JID) (string, error) {
			infoCalls++
			return "https://cdn.example.invalid/photo?sig=x", nil
		},
		prepareFn: func(context.Context, []byte, string, string) (*waE2E.Message, error) {
			t.Fatal("linkpreview reached the upload seam")
			return nil, nil
		},
		sendFn: func(_ context.Context, _ types.JID, msg *waE2E.Message) error {
			sends = append(sends, msg)
			return nil
		},
	}
	w.handle(ctx, &events.GroupInfo{JID: parseJID(gid), Join: []types.JID{jid("628111")}})
	if len(sends) != 1 || infoCalls != 1 {
		t.Fatalf("linkpreview: sends=%d photo-IQ calls=%d", len(sends), infoCalls)
	}
	ext := sends[0].GetExtendedTextMessage()
	if ext == nil {
		t.Fatalf("no extended-text leaf: %+v", sends[0])
	}
	wantText := strings.ReplaceAll(strings.ReplaceAll(defaultWelcomeText, "<members>", "@628111"), "<subject>", "Grup")
	wantText = strings.ReplaceAll(wantText, "<desc>", "")
	if ext.GetText() != wantText {
		t.Fatalf("text = %q, want %q", ext.GetText(), wantText)
	}
	ci := ext.GetContextInfo()
	if ci == nil || len(ci.GetMentionedJID()) != 1 || ci.GetMentionedJID()[0] != "628111@s.whatsapp.net" {
		t.Fatalf("mentions = %+v", ci)
	}
	if ci.GetForwardingScore() != noticeForwardingScore || !ci.GetIsForwarded() {
		t.Fatalf("forwarding = %d/%v", ci.GetForwardingScore(), ci.GetIsForwarded())
	}
	news := ci.GetForwardedNewsletterMessageInfo()
	if news == nil || news.GetNewsletterJID() != "1203630@newsletter" ||
		news.GetNewsletterName() != "Saluran Uji" || news.GetServerMessageID() != 127 {
		t.Fatalf("newsletter info = %+v", news)
	}
	ad := ci.GetExternalAdReply()
	if ad == nil {
		t.Fatal("externalAdReply missing")
	}
	if ad.GetTitle() != "Hai Budi" || ad.GetBody() != "Selamat datang di grup Grup" {
		t.Fatalf("ad title/body = %q / %q", ad.GetTitle(), ad.GetBody())
	}
	if ad.GetThumbnailURL() != "https://cdn.example.invalid/photo?sig=x" ||
		ad.GetSourceURL() != noticeLinkSourceURL ||
		ad.GetMediaURL() != "http://ẉa.me/628999/12345" {
		t.Fatalf("ad URLs = %q / %q / %q", ad.GetThumbnailURL(), ad.GetSourceURL(), ad.GetMediaURL())
	}
	if ad.GetMediaType() != waE2E.ContextInfo_ExternalAdReplyInfo_IMAGE ||
		!ad.GetRenderLargerThumbnail() || !ad.GetShowAdAttribution() || len(ad.GetThumbnail()) != 0 {
		t.Fatalf("ad flags = %v/%v/%v/%d bytes", ad.GetMediaType(), ad.GetRenderLargerThumbnail(), ad.GetShowAdAttribution(), len(ad.GetThumbnail()))
	}
	if sends[0].GetImageMessage() != nil || sends[0].GetOrderMessage() != nil || sends[0].GetProductMessage() != nil {
		t.Fatal("linkpreview carried a second leaf")
	}
}

// TestLeaveLinkPreviewExactStrings pins v1's bye title/body (stubTypeMsg.js:155-156).
func TestLeaveLinkPreviewExactStrings(t *testing.T) {
	db, gid := seedNoticeGroup(t, noticeTypeLinkPreview)
	on := true
	if err := db.SetGroupFeature(context.Background(), gid, func(f *store.GroupFeatures) {
		f.LeaveType = noticeTypeLinkPreview
		f.Leave = &on
	}); err != nil {
		t.Fatalf("set leave feature: %v", err)
	}
	cfg := noticeTestConfig("628999@s.whatsapp.net", "1203630@newsletter", "Saluran Uji", 127, true)
	var sends []*waE2E.Message
	w := &welcomer{
		db: db, logger: noticeTestLogger(), configMgr: config.NewManager("", cfg),
		ownerContactJID: "628999@s.whatsapp.net", linkSuffixFn: func() string { return "7" },
		groupInfoFn: func(context.Context, types.JID) (*types.GroupInfo, error) {
			return &types.GroupInfo{Name: "Grup"}, nil
		},
		photoURLFn: func(context.Context, types.JID) (string, error) { return "https://cdn.example.invalid/p", nil },
		sendFn: func(_ context.Context, _ types.JID, msg *waE2E.Message) error {
			sends = append(sends, msg)
			return nil
		},
	}
	w.handle(context.Background(), &events.GroupInfo{JID: parseJID(gid), Leave: []types.JID{jid("628111")}})
	if len(sends) != 1 {
		t.Fatalf("leave linkpreview sends = %d", len(sends))
	}
	ext := sends[0].GetExtendedTextMessage()
	if ext == nil || !strings.Contains(ext.GetText(), "Selamat tinggal @628111") {
		t.Fatalf("leave text = %q", ext.GetText())
	}
	ad := ext.GetContextInfo().GetExternalAdReply()
	if ad == nil || ad.GetTitle() != "Byee 628111" ||
		ad.GetBody() != "Selamat tinggal dari grup Grup" {
		t.Fatalf("leave ad = %+v", ad)
	}
}

// TestLinkPreviewMissingTrustedFieldIsNoSend proves every absent trusted input
// is named and stops the send instead of degrading into text or fake identity.
func TestLinkPreviewMissingTrustedFieldIsNoSend(t *testing.T) {
	cases := []struct {
		name    string
		missing string
		mutate  func(*welcomer)
	}{
		{"owner", "ownerContactJID", func(w *welcomer) { w.ownerContactJID = "" }},
		{"photo", "thumbnailURL", func(w *welcomer) {
			w.photoURLFn = func(context.Context, types.JID) (string, error) { return "", nil }
		}},
		{"newsletter JID", "newsletterJID", func(w *welcomer) {
			w.configMgr = config.NewManager("", noticeTestConfig("628999@s.whatsapp.net", "123@s.whatsapp.net", "Saluran Uji", 127, true))
		}},
		{"newsletter name", "newsletterName", func(w *welcomer) {
			w.configMgr = config.NewManager("", noticeTestConfig("628999@s.whatsapp.net", "1203630@newsletter", "", 127, true))
		}},
		{"server ID", "serverMessageId", func(w *welcomer) {
			w.configMgr = config.NewManager("", noticeTestConfig("628999@s.whatsapp.net", "1203630@newsletter", "Saluran Uji", int(math.MaxInt32)+1, true))
		}},
		{"config", "config", func(w *welcomer) { w.configMgr = nil }},
		{"link suffix", "ownerContactJID/linkSuffix", func(w *welcomer) {
			w.linkSuffixFn = func() string { return "" }
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, gid := seedNoticeGroup(t, noticeTypeLinkPreview)
			cfg := noticeTestConfig("628999@s.whatsapp.net", "1203630@newsletter", "Saluran Uji", 127, true)
			var logBuf bytes.Buffer
			w := &welcomer{
				db: db, logger: slog.New(slog.NewTextHandler(&logBuf, nil)),
				configMgr: config.NewManager("", cfg), ownerContactJID: "628999@s.whatsapp.net",
				linkSuffixFn: func() string { return "12345" },
				groupInfoFn: func(context.Context, types.JID) (*types.GroupInfo, error) {
					return &types.GroupInfo{Name: "Grup"}, nil
				},
				photoURLFn: func(context.Context, types.JID) (string, error) { return "https://cdn.example.invalid/p", nil },
				sendFn: func(context.Context, types.JID, *waE2E.Message) error {
					t.Fatal("missing trusted field still sent")
					return nil
				},
			}
			tc.mutate(w)
			w.handle(context.Background(), &events.GroupInfo{JID: parseJID(gid), Join: []types.JID{jid("628111")}})
			logged := logBuf.String()
			if !strings.Contains(logged, "group_notice_linkpreview_missing_source") ||
				!strings.Contains(logged, "missing="+tc.missing) {
				t.Fatalf("log = %q, want missing=%q", logged, tc.missing)
			}
		})
	}
}

// TestLinkPreviewDisabledStripsAdReplyOnly mirrors v1 initialize.js:150-152:
// the global flag removes externalAdReply, not the whole forwarded notice.
func TestLinkPreviewDisabledStripsAdReplyOnly(t *testing.T) {
	db, gid := seedNoticeGroup(t, noticeTypeLinkPreview)
	cfg := noticeTestConfig("628999@s.whatsapp.net", "1203630@newsletter", "Saluran Uji", 127, false)
	var sends []*waE2E.Message
	w := &welcomer{
		db: db, logger: noticeTestLogger(), configMgr: config.NewManager("", cfg),
		groupInfoFn: func(context.Context, types.JID) (*types.GroupInfo, error) {
			return &types.GroupInfo{Name: "Grup"}, nil
		},
		photoURLFn: func(context.Context, types.JID) (string, error) {
			t.Fatal("disabled linkpreview must not resolve a photo")
			return "", nil
		},
		sendFn: func(_ context.Context, _ types.JID, msg *waE2E.Message) error {
			sends = append(sends, msg)
			return nil
		},
	}
	w.handle(context.Background(), &events.GroupInfo{JID: parseJID(gid), Join: []types.JID{jid("628111")}})
	if len(sends) != 1 {
		t.Fatalf("disabled linkpreview sends = %d", len(sends))
	}
	ci := sends[0].GetExtendedTextMessage().GetContextInfo()
	if ci == nil || ci.GetExternalAdReply() != nil || ci.GetForwardedNewsletterMessageInfo() == nil {
		t.Fatalf("disabled context = %+v", ci)
	}
}

func TestFetchWelcomeProfileURLUsesPhotoIQWithoutFetch(t *testing.T) {
	prevInfo, prevFetch := welcomeProfileInfoFn, profilePhotoFetch
	t.Cleanup(func() { welcomeProfileInfoFn, profilePhotoFetch = prevInfo, prevFetch })
	profilePhotoFetch = func(context.Context, string, int) ([]byte, error) {
		t.Fatal("link-preview URL must not trigger a public fetch")
		return nil, nil
	}
	welcomeProfileInfoFn = func(context.Context, *whatsmeow.Client, types.JID) (*types.ProfilePictureInfo, error) {
		return &types.ProfilePictureInfo{URL: "https://cdn.example.invalid/photo?sig=x"}, nil
	}
	url, err := fetchWelcomeProfileURL(context.Background(), &whatsmeow.Client{}, jid("628111"))
	if err != nil || url != "https://cdn.example.invalid/photo?sig=x" {
		t.Fatalf("photo URL = %q / %v", url, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := fetchWelcomeProfileURL(ctx, &whatsmeow.Client{}, jid("628111")); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled URL error = %v", err)
	}
}

func TestWelcomeLinkSuffixIsFreshBoundedDecimal(t *testing.T) {
	first, second := newWelcomeLinkSuffix(), newWelcomeLinkSuffix()
	if first == second {
		t.Fatal("link suffix repeated")
	}
	limit := big.NewInt(100000000000000000)
	for _, suffix := range []string{first, second} {
		n, ok := new(big.Int).SetString(suffix, 10)
		if !ok || len(suffix) > 17 || n.Sign() < 0 || n.Cmp(limit) >= 0 {
			t.Fatalf("suffix %q outside v1 range", suffix)
		}
	}
}

// ---------- shared mention standard ----------

// TestWelcomeTemplateWithoutMembersAddsNoMention proves a template that never
// shows a token cannot leave a hidden MentionedJID behind, for either event.
func TestWelcomeTemplateWithoutMembersAddsNoMention(t *testing.T) {
	for _, isLeave := range []bool{false, true} {
		gs := store.GroupSettings{
			WelcomeEnabled: true,
			WelcomeText:    "Hai semua",
			LeaveText:      "Sampai jumpa",
		}
		feats := store.GroupFeatures{WelcomeType: "text", LeaveType: "text"}
		n, ok := noticeFor(gs, feats, isLeave, []types.JID{jid("628111")}, "Grup", "")
		if !ok {
			t.Fatalf("leave=%v: no notice rendered", isLeave)
		}
		if len(n.Mentions) != 0 {
			t.Fatalf("leave=%v hidden mention: %v", isLeave, n.Mentions)
		}
		if strings.Contains(n.Text, "@628111") {
			t.Fatalf("leave=%v token without a tag: %q", isLeave, n.Text)
		}
	}
}

// TestWelcomeDuplicateParticipantsMentionOnce proves the participant list is
// canonicalized and de-duplicated, including a device-suffixed duplicate.
func TestWelcomeDuplicateParticipantsMentionOnce(t *testing.T) {
	device := types.JID{User: "628111", Server: types.DefaultUserServer, Device: 4}
	n, ok := noticeText(store.GroupSettings{WelcomeEnabled: true}, false,
		[]types.JID{jid("628111"), device, jid("628111")}, "Grup", "")
	if !ok {
		t.Fatal("expected a notice")
	}
	if len(n.Mentions) != 1 || n.Mentions[0] != "628111@s.whatsapp.net" {
		t.Fatalf("mentions = %v, want one canonical member", n.Mentions)
	}
	if strings.Count(n.Text, "@628111") != 1 {
		t.Fatalf("duplicate token in body: %q", n.Text)
	}
}

// TestWelcomeLeaveDuplicateParticipantsMentionOnce covers the leave template.
func TestWelcomeLeaveDuplicateParticipantsMentionOnce(t *testing.T) {
	n, ok := noticeText(store.GroupSettings{WelcomeEnabled: true}, true,
		[]types.JID{jid("628333"), jid("628333")}, "Grup", "")
	if !ok {
		t.Fatal("expected a leave notice")
	}
	if len(n.Mentions) != 1 || n.Mentions[0] != "628333@s.whatsapp.net" {
		t.Fatalf("leave mentions = %v", n.Mentions)
	}
	if strings.Count(n.Text, "@628333") != 1 {
		t.Fatalf("duplicate leave token: %q", n.Text)
	}
}

// TestWelcomeImageCaptionKeepsNativeMention proves an image caption (a bubble
// with a mention ContextInfo) keeps the native @token + MentionedJID, while a
// card greeting has neither a token nor LID digits.
func TestWelcomeImageCaptionKeepsNativeMention(t *testing.T) {
	lid := types.NewJID("301234", types.HiddenUserServer)
	n, ok := noticeText(store.GroupSettings{WelcomeEnabled: true}, false, []types.JID{lid}, "Grup", "")
	if !ok {
		t.Fatal("expected a notice")
	}
	if !strings.Contains(n.Text, "@301234") || len(n.Mentions) != 1 || n.Mentions[0] != "301234@lid" {
		t.Fatalf("caption lost its native mention: %q %v", n.Text, n.Mentions)
	}
	if strings.Contains(n.CardMembers, "301234") || strings.Contains(n.CardMembers, "@") {
		t.Fatalf("card list rendered a token/LID: %q", n.CardMembers)
	}
	if strings.Contains(noticeGreeting(n), "301234") || strings.Contains(noticeGreeting(n), "@") {
		t.Fatalf("card greeting rendered a token/LID: %q", noticeGreeting(n))
	}
}

// TestWelcomeForeignDigitsInMetadataBecomeLabels proves an admin-typed subject
// or description carrying @digits cannot ping an outsider through a welcome.
func TestWelcomeForeignDigitsInMetadataBecomeLabels(t *testing.T) {
	n, ok := noticeText(store.GroupSettings{WelcomeEnabled: true}, false,
		[]types.JID{jid("628111")}, "Grup @628777777777", "hubungi @628888888888")
	if !ok {
		t.Fatal("expected a notice")
	}
	if len(n.Mentions) != 1 || n.Mentions[0] != "628111@s.whatsapp.net" {
		t.Fatalf("metadata granted a mention: %v", n.Mentions)
	}
	if strings.Contains(n.Text, "hubungi @628888888888") {
		t.Fatalf("description token survived: %q", n.Text)
	}
	if !strings.Contains(n.Text, "anggota") {
		t.Fatalf("description token not neutralized: %q", n.Text)
	}
}

// noticeFor is the text-only gate; no other v1 type may degrade into a text
// notice. noticeText is the shared caption renderer for text and image leaves.
func noticeFor(gs store.GroupSettings, feats store.GroupFeatures, isLeave bool, participants []types.JID, subject, desc string) (welcomeNotice, bool) {
	if noticeType(feats, isLeave) != noticeTypeText {
		return welcomeNotice{}, false
	}
	n, ok := noticeText(gs, isLeave, participants, subject, desc)
	if ok {
		n.Type = noticeTypeText
	}
	return n, ok
}
