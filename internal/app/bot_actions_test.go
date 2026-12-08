// bot_actions_test.go — focused capture contract for bot-produced sends.
package app

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"github.com/imlangley/rhinzero-go/internal/store"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

const (
	botActionChat      = "120363000000000021@g.us"
	botActionRequester = "628333@s.whatsapp.net"
)

func newBotActionStore(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{
		AppDataPath: filepath.Join(t.TempDir(), "app-data.sqlite"),
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func botActionContext(t *testing.T, base context.Context) context.Context {
	t.Helper()
	env := ingest.Envelope{
		ChatJID:   botActionChat,
		MessageID: "in-1",
		SenderJID: botActionRequester,
		Command:   "sticker",
	}
	var captured context.Context
	reg := dispatch.NewRegistry()
	if err := reg.Register(dispatch.RouteSpec{
		Name: "sticker",
		Handler: func(hctx context.Context, cc *dispatch.CommandContext) error {
			captured = hctx
			cc.MarkEffect()
			return nil
		},
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	db := newBotActionStore(t)
	d := &dispatch.Dispatcher{
		Router:  reg.Freeze(),
		Credits: credits.NewService(db),
		DB:      db,
		Deduper: ingest.NewDeduper(0, 0, 0),
		Reply:   noopReply{},
		Config:  func() bool { return true },
		Logger:  slog.New(slog.DiscardHandler),
	}
	if got := d.Dispatch(base, env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
	if captured == nil {
		t.Fatal("handler ctx not captured")
	}
	return captured
}

func passiveBotActionContext(marked bool) context.Context {
	ctx := dispatch.WithReplyEnvelope(context.Background(), ingest.Envelope{
		ChatJID:   botActionChat,
		MessageID: "passive-in",
		SenderJID: botActionRequester,
	})
	if marked {
		ctx = dispatch.BotActionContext(ctx, "sticker_reply")
	}
	return ctx
}

func protoSender(id string, err error) func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
	return func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
		return wapkg.SendResult{ID: types.MessageID(id)}, err
	}
}

func mediaSender(id string, err error) func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
	return func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
		return wapkg.SendResult{ID: types.MessageID(id)}, err
	}
}

func TestBotActionMetadataOnlyCapture(t *testing.T) {
	ctx := botActionContext(t, context.Background())
	db := newBotActionStore(t)
	w := &waAdapter{db: db, sendProto: protoSender("wamid.text", nil)}

	if err := w.ReplyText(ctx, botActionChat, "", "",
		"balance 123 https://example.invalid/secret\nsecret line"); err != nil {
		t.Fatalf("reply: %v", err)
	}
	got, ok, err := db.GetBotAction(context.Background(), botActionChat, "wamid.text")
	if err != nil || !ok {
		t.Fatalf("get text action: ok=%v err=%v", ok, err)
	}
	if got.RequesterJID != botActionRequester || got.Command != "sticker" || got.Kind != "text" {
		t.Fatalf("text action = %+v", got)
	}
	if got.Detail != "" {
		t.Fatalf("text body persisted: %q", got.Detail)
	}

	w.sendMedia = mediaSender("wamid.image", nil)
	if err := w.SendImage(ctx, botActionChat, "", "caption https://x.invalid/a", pngPayload); err != nil {
		t.Fatalf("send image: %v", err)
	}
	img, ok, err := db.GetBotAction(context.Background(), botActionChat, "wamid.image")
	if err != nil || !ok {
		t.Fatalf("get image action: ok=%v err=%v", ok, err)
	}
	if img.Kind != "image" || img.Detail != "" {
		t.Fatalf("image action = %+v, want metadata-only", img)
	}
}

func TestBotActionUnwrapsTransportWrapper(t *testing.T) {
	ctx := botActionContext(t, context.Background())
	db := newBotActionStore(t)
	w := &waAdapter{db: db, sendProto: protoSender("wamid.menu", nil)}

	wrapped := &waE2E.Message{ViewOnceMessage: &waE2E.FutureProofMessage{
		Message: &waE2E.Message{InteractiveMessage: &waE2E.InteractiveMessage{}},
	}}
	if _, err := w.sendProtoEffect(ctx, parseJID(botActionChat), wrapped, nil); err != nil {
		t.Fatalf("send wrapped menu: %v", err)
	}
	got, ok, err := db.GetBotAction(context.Background(), botActionChat, "wamid.menu")
	if err != nil || !ok {
		t.Fatalf("wrapped menu not captured: ok=%v err=%v", ok, err)
	}
	if got.Kind != "interactive" || got.Detail != "" {
		t.Fatalf("wrapped menu = %+v", got)
	}

	wrappedText := &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{
		Message: &waE2E.Message{Conversation: proto.String("private body")},
	}}
	if kind, ok := botActionSendKind(wrappedText); !ok || kind != "text" {
		t.Fatalf("wrapped text kind = %q ok=%v", kind, ok)
	}
}

func TestBotActionTrustedPassiveMarkerVsBare(t *testing.T) {
	db := newBotActionStore(t)
	w := &waAdapter{db: db, sendProto: protoSender("wamid.passive", nil)}

	bare := passiveBotActionContext(false)
	if err := w.ReplyText(bare, botActionChat, "", "", "bare"); err != nil {
		t.Fatalf("bare send: %v", err)
	}
	if _, ok, _ := db.GetBotAction(context.Background(), botActionChat, "wamid.passive"); ok {
		t.Fatal("bare WithReplyEnvelope context recorded a result")
	}

	marked := passiveBotActionContext(true)
	if err := w.ReplyText(marked, botActionChat, "", "", "marked"); err != nil {
		t.Fatalf("marked send: %v", err)
	}
	got, ok, err := db.GetBotAction(context.Background(), botActionChat, "wamid.passive")
	if err != nil || !ok {
		t.Fatalf("trusted marker not captured: ok=%v err=%v", ok, err)
	}
	if got.Command != "sticker_reply" {
		t.Fatalf("marker command = %q, want sticker_reply", got.Command)
	}

	progress := dispatch.ProgressContext(marked)
	if err := w.ReplyText(progress, botActionChat, "", "", "progress"); err != nil {
		t.Fatalf("progress send: %v", err)
	}
	if _, ok, _ := db.GetBotAction(context.Background(), botActionChat, "wamid.passive"); !ok {
		t.Fatal("progress must not erase an earlier accepted row")
	}
}

func TestBotActionSkipsFailedAmbiguousProgressAndWrongChat(t *testing.T) {
	ctx := botActionContext(t, context.Background())
	db := newBotActionStore(t)
	w := &waAdapter{db: db, sendProto: protoSender("wamid.fail", errors.New("send failed"))}
	if err := w.ReplyText(ctx, botActionChat, "", "", "failed"); err == nil {
		t.Fatal("failed send returned nil")
	}
	if _, ok, _ := db.GetBotAction(context.Background(), botActionChat, "wamid.fail"); ok {
		t.Fatal("failed send recorded as success")
	}

	w.sendProto = protoSender("", nil)
	if err := w.ReplyText(ctx, botActionChat, "", "", "empty id"); err != nil {
		t.Fatalf("empty-id send: %v", err)
	}
	if rows, _ := db.ListBotActions(context.Background(), botActionChat, botActionRequester); len(rows) != 0 {
		t.Fatalf("empty id created rows: %+v", rows)
	}

	w.sendProto = protoSender("wamid.progress", nil)
	if err := w.ReplyText(dispatch.ProgressContext(ctx), botActionChat, "", "", "progress"); err != nil {
		t.Fatalf("progress send: %v", err)
	}
	if _, ok, _ := db.GetBotAction(context.Background(), botActionChat, "wamid.progress"); ok {
		t.Fatal("progress preamble recorded as a result")
	}

	w.sendProto = protoSender("wamid.other", nil)
	if err := w.ReplyText(ctx, "120363000000000099@g.us", "", "", "wrong chat"); err != nil {
		t.Fatalf("wrong-chat send: %v", err)
	}
	if _, ok, _ := db.GetBotAction(context.Background(), "120363000000000099@g.us", "wamid.other"); ok {
		t.Fatal("wrong-chat send recorded")
	}
}

func TestBotActionCanceledCallerStillPersistsAfterAck(t *testing.T) {
	ctx := botActionContext(t, context.Background())
	db := newBotActionStore(t)
	w := &waAdapter{db: db, sendProto: protoSender("wamid.aftercancel", nil)}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := w.ReplyText(canceled, botActionChat, "", "", "post ack"); err != nil {
		t.Fatalf("canceled send: %v", err)
	}
	if _, ok, err := db.GetBotAction(context.Background(), botActionChat, "wamid.aftercancel"); err != nil || !ok {
		t.Fatalf("post-ACK bounded persist failed: ok=%v err=%v", ok, err)
	}
}

func TestBotActionMetadataFailureKeepsSendSuccess(t *testing.T) {
	ctx := botActionContext(t, context.Background())
	db := newBotActionStore(t)
	w := &waAdapter{db: db, sendProto: protoSender("wamid.storedown", nil)}
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	if err := w.ReplyText(ctx, botActionChat, "", "", "accepted"); err != nil {
		t.Fatalf("metadata write failure changed send outcome: %v", err)
	}
}

func TestBotActionResultRefCapture(t *testing.T) {
	ctx := botActionContext(t, context.Background())
	ctx = dispatch.ResultRefsContext(ctx, []dispatch.ResultRef{
		{Kind: "vision_analysis", ItemOrdinal: 1, Summary: "kucing oren duduk di sofa"},
	})
	db := newBotActionStore(t)
	w := &waAdapter{db: db, sendProto: protoSender("wamid.ref", nil)}
	if err := w.ReplyText(ctx, botActionChat, "", "", "kucing oren duduk di sofa"); err != nil {
		t.Fatalf("reply: %v", err)
	}
	rows, err := db.ResultRefsForMessage(context.Background(), botActionChat, botActionRequester, "wamid.ref")
	if err != nil || len(rows) != 1 {
		t.Fatalf("refs: rows=%v err=%v", rows, err)
	}
	got := rows[0]
	if got.RequesterJID != botActionRequester || got.Command != "sticker" || got.Kind != "vision_analysis" ||
		got.ItemOrdinal != 1 || got.Summary != "kucing oren duduk di sofa" {
		t.Fatalf("ref row = %+v", got)
	}
	// bot_actions keeps its metadata-only contract.
	action, ok, err := db.GetBotAction(context.Background(), botActionChat, "wamid.ref")
	if err != nil || !ok || action.Detail != "" {
		t.Fatalf("bot action = %+v ok=%v err=%v", action, ok, err)
	}
}

func TestBotActionResultRefSkipsFailedAmbiguousProgress(t *testing.T) {
	ctx := dispatch.ResultRefsContext(botActionContext(t, context.Background()),
		[]dispatch.ResultRef{{Kind: "image", ItemOrdinal: 2, Summary: "kucing"}})
	db := newBotActionStore(t)

	w := &waAdapter{db: db, sendProto: protoSender("wamid.failref", errors.New("send failed"))}
	if err := w.ReplyText(ctx, botActionChat, "", "", "failed"); err == nil {
		t.Fatal("failed send returned nil")
	}
	if rows, _ := db.ResultRefsForMessage(context.Background(), botActionChat, botActionRequester, "wamid.failref"); len(rows) != 0 {
		t.Fatalf("failed send stored a ref: %v", rows)
	}

	w.sendProto = protoSender("", nil)
	if err := w.ReplyText(ctx, botActionChat, "", "", "empty id"); err != nil {
		t.Fatalf("empty-id send: %v", err)
	}
	if rows, _ := db.ListResultRefs(context.Background(), botActionChat, botActionRequester); len(rows) != 0 {
		t.Fatalf("ambiguous send stored a ref: %v", rows)
	}

	w.sendProto = protoSender("wamid.progressref", nil)
	if err := w.ReplyText(dispatch.ProgressContext(ctx), botActionChat, "", "", "progress"); err != nil {
		t.Fatalf("progress send: %v", err)
	}
	if rows, _ := db.ResultRefsForMessage(context.Background(), botActionChat, botActionRequester, "wamid.progressref"); len(rows) != 0 {
		t.Fatalf("progress preamble stored a ref: %v", rows)
	}

	w.sendProto = protoSender("wamid.otherref", nil)
	if err := w.ReplyText(ctx, "120363000000000099@g.us", "", "", "wrong chat"); err != nil {
		t.Fatalf("wrong-chat send: %v", err)
	}
	if rows, _ := db.ResultRefsForMessage(context.Background(), "120363000000000099@g.us", botActionRequester, "wamid.otherref"); len(rows) != 0 {
		t.Fatalf("wrong-chat send stored a ref: %v", rows)
	}
}

func TestBotActionResultRefAlbumPairsChildren(t *testing.T) {
	ctx := dispatch.ResultRefsContext(botActionContext(t, context.Background()), []dispatch.ResultRef{
		{Kind: "image", ItemOrdinal: 1, Summary: "pertama", SourceURL: "https://example.com/1"},
		{Kind: "image", ItemOrdinal: 2, Summary: "kedua", SourceURL: "https://example.com/2"},
	})
	db := newBotActionStore(t)
	w := &waAdapter{db: db}
	w.sendAlbum = func(context.Context, types.JID, []wapkg.AlbumSource) (wapkg.AlbumResult, error) {
		return wapkg.AlbumResult{ParentID: "album-parent", IDs: []types.MessageID{"album-c1", "album-c2"}, Sent: 2}, nil
	}
	sources := []wapkg.AlbumSource{
		func(context.Context) (wapkg.MediaSpec, error) { return wapkg.MediaSpec{}, nil },
		func(context.Context) (wapkg.MediaSpec, error) { return wapkg.MediaSpec{}, nil },
	}
	if _, err := w.SendAlbum(ctx, parseJID(botActionChat), sources); err != nil {
		t.Fatalf("send album: %v", err)
	}
	for _, tc := range []struct {
		id      string
		ordinal int
		summary string
	}{{"album-c1", 1, "pertama"}, {"album-c2", 2, "kedua"}} {
		rows, err := db.ResultRefsForMessage(context.Background(), botActionChat, botActionRequester, tc.id)
		if err != nil || len(rows) != 1 || rows[0].ItemOrdinal != tc.ordinal || rows[0].Summary != tc.summary {
			t.Fatalf("child %s rows=%v err=%v", tc.id, rows, err)
		}
	}
	if rows, _ := db.ResultRefsForMessage(context.Background(), botActionChat, botActionRequester, "album-parent"); len(rows) != 0 {
		t.Fatalf("album parent got an item ref: %v", rows)
	}
}

func TestAnchorResultRefsShapes(t *testing.T) {
	one := []dispatch.ResultRef{{ItemOrdinal: 1}}
	two := []dispatch.ResultRef{{ItemOrdinal: 1}, {ItemOrdinal: 2}}
	three := []dispatch.ResultRef{{ItemOrdinal: 1}, {ItemOrdinal: 2}, {ItemOrdinal: 3}}
	cases := []struct {
		name string
		ids  []string
		refs []dispatch.ResultRef
		want []string // message id per ref
	}{
		{"single", []string{"a"}, one, []string{"a"}},
		{"album child pairing", []string{"parent", "c1", "c2"}, two, []string{"c1", "c2"}},
		{"carousel one stanza", []string{"m"}, two, []string{"m", "m"}},
		{"partial album mismatch dropped", []string{"parent", "c1"}, three, nil},
		{"no ids", nil, one, nil},
		{"no refs", []string{"a"}, nil, nil},
	}
	for _, tc := range cases {
		got := anchorResultRefs(tc.ids, tc.refs)
		if len(got) != len(tc.want) {
			t.Fatalf("%s: got %v want %v", tc.name, got, tc.want)
		}
		for i, want := range tc.want {
			if got[i].messageID != want {
				t.Fatalf("%s: ref %d anchored to %q, want %q", tc.name, i, got[i].messageID, want)
			}
		}
	}
}

func TestBotActionAlbumPartial(t *testing.T) {
	ctx := botActionContext(t, context.Background())
	db := newBotActionStore(t)
	w := &waAdapter{db: db}
	w.sendAlbum = func(context.Context, types.JID, []wapkg.AlbumSource) (wapkg.AlbumResult, error) {
		return wapkg.AlbumResult{ParentID: "album-parent", IDs: []types.MessageID{"album-child"}, Sent: 1},
			errors.New("partial album")
	}
	sources := []wapkg.AlbumSource{
		func(context.Context) (wapkg.MediaSpec, error) { return wapkg.MediaSpec{}, nil },
	}
	if _, err := w.SendAlbum(ctx, parseJID(botActionChat), sources); err == nil {
		t.Fatal("partial album error not returned")
	}
	for _, id := range []string{"album-parent", "album-child"} {
		got, ok, err := db.GetBotAction(context.Background(), botActionChat, id)
		if err != nil || !ok {
			t.Fatalf("acknowledged album id %q missing: ok=%v err=%v", id, ok, err)
		}
		if got.Kind != "album" || got.Detail != "" {
			t.Fatalf("album row %q = %+v", id, got)
		}
	}
}

func TestBotActionStickerPackUsesAcknowledgedID(t *testing.T) {
	ctx := botActionContext(t, context.Background())
	db := newBotActionStore(t)
	w := &waAdapter{db: db, sender: &wapkg.Sender{}}
	w.sendPack = func(context.Context, types.JID, *pack.Bundle) (wapkg.SendResult, error) {
		return wapkg.SendResult{ID: "pack-ack"}, nil
	}
	b := &pack.Bundle{Scope: pack.ScopeKey(botActionChat)}
	if err := w.SendStickerPack(ctx, botActionChat, b); err != nil {
		t.Fatalf("send pack: %v", err)
	}
	got, ok, err := db.GetBotAction(context.Background(), botActionChat, "pack-ack")
	if err != nil || !ok {
		t.Fatalf("pack ack not captured: ok=%v err=%v", ok, err)
	}
	if got.Kind != "sticker_pack" || got.Detail != "" {
		t.Fatalf("pack row = %+v", got)
	}
}
