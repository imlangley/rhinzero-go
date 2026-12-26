package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func bridgePNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatalf("png: %v", err)
	}
	return buf.Bytes()
}

type bridgeMedia struct {
	mu       sync.Mutex
	images   int
	stickers int
	videos   int
	audios   int
	docs     int
	sounds   int
	imageErr error
}

func (m *bridgeMedia) SendSticker(ctx context.Context, _, _ string, _ []byte) error {
	dispatch.RecordEffect(ctx)
	m.mu.Lock()
	m.stickers++
	m.mu.Unlock()
	return nil
}

func (m *bridgeMedia) SendImage(ctx context.Context, _, _, _ string, _ []byte) error {
	m.mu.Lock()
	if m.imageErr != nil {
		err := m.imageErr
		m.mu.Unlock()
		return err
	}
	m.images++
	m.mu.Unlock()
	dispatch.RecordEffect(ctx)
	return nil
}

func (m *bridgeMedia) SendVideo(ctx context.Context, _, _, _ string, _ []byte) error {
	dispatch.RecordEffect(ctx)
	m.mu.Lock()
	m.videos++
	m.mu.Unlock()
	return nil
}

func (m *bridgeMedia) SendAudio(ctx context.Context, _, _ string, _ []byte, _ bool) error {
	dispatch.RecordEffect(ctx)
	m.mu.Lock()
	m.audios++
	m.mu.Unlock()
	return nil
}

func (m *bridgeMedia) SendDocument(ctx context.Context, _, _, _, _ string, _ []byte) error {
	dispatch.RecordEffect(ctx)
	m.mu.Lock()
	m.docs++
	m.mu.Unlock()
	return nil
}

func (m *bridgeMedia) SendSoundSticker(ctx context.Context, _, _ string, _, _ []byte, _ uint32, _ []byte) error {
	dispatch.RecordEffect(ctx)
	m.mu.Lock()
	m.sounds++
	m.mu.Unlock()
	return nil
}

func (m *bridgeMedia) count(f func(*bridgeMedia) int) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return f(m)
}

type bridgeImageProvider struct {
	mu   sync.Mutex
	reqs []ai.ImageEditRequest
	data []byte
	err  error
}

func (p *bridgeImageProvider) EditImage(_ context.Context, req ai.ImageEditRequest) (ai.ImageEditResponse, error) {
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	if p.err != nil {
		return ai.ImageEditResponse{}, p.err
	}
	return ai.ImageEditResponse{Data: p.data, MimeType: "image/png"}, nil
}

func bridgeApp(t *testing.T) (*App, *captureReply, *bridgeMedia) {
	t.Helper()
	a, replies := e2eApp(t)
	media := &bridgeMedia{}
	a.pending.cmdDeps.Media = media
	return a, replies, media
}

func bridgeWireAction(t *testing.T, a *App, call *ai.ToolCall) *scriptedMemoryProvider {
	t.Helper()
	wirePassive(t, a, "unused", false)
	p := &scriptedMemoryProvider{call: call, text: "oke"}
	wireMemoryProvider(t, a, p)
	return p
}

func bridgeImageEvent(id, chat, sender, caption string) *events.Message {
	chatJID, _ := types.ParseJID(chat)
	senderJID, _ := types.ParseJID(sender)
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chatJID, Sender: senderJID},
			ID:            id, PushName: "tester", Timestamp: time.Unix(1700000000, 0),
		},
		Message: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
			Mimetype: proto.String("image/png"), Caption: proto.String(caption),
		}},
	}
}

func bridgeVideoEvent(id, chat, sender, caption string) *events.Message {
	chatJID, _ := types.ParseJID(chat)
	senderJID, _ := types.ParseJID(sender)
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chatJID, Sender: senderJID},
			ID:            id, PushName: "tester", Timestamp: time.Unix(1700000000, 0),
		},
		Message: &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
			Mimetype: proto.String("video/mp4"), Caption: proto.String(caption),
		}},
	}
}

func bridgeActionCall(t *testing.T, name, args string) *ai.ToolCall {
	t.Helper()
	if !json.Valid(json.RawMessage(args)) {
		t.Fatalf("bad fixture JSON: %s", args)
	}
	return &ai.ToolCall{ID: "bridge-" + name, Name: name, Arguments: json.RawMessage(args)}
}

func bridgeDispatch(t *testing.T, a *App, event *events.Message) {
	t.Helper()
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v", got)
	}
}

func bridgeLedger(t *testing.T, a *App) []passiveLedgerRow { return passiveLedger(t, a) }

// ── boot router catalog gate ───────────────────────────────────────────────

func TestAIParityCommandCatalogRoutes(t *testing.T) {
	a, _ := e2eApp(t)
	missing := []string{}
	for _, d := range actions.All() {
		if !d.Routed() {
			continue
		}
		if d.Command != "" {
			if _, ok := a.Router.Lookup(d.Command); !ok {
				missing = append(missing, d.Source+"->"+d.Command)
			}
			continue
		}
		// Computed commands: prove every produced route exists.
		for _, cmd := range bridgeComputedCommands(t, d) {
			if _, ok := a.Router.Lookup(cmd); !ok {
				missing = append(missing, d.Source+"->"+cmd)
			}
		}
	}
	if len(missing) > 0 {
		t.Fatalf("catalog routes missing from boot router: %v", missing)
	}
}

func bridgeComputedCommands(t *testing.T, d actions.Descriptor) []string {
	t.Helper()
	switch d.Source {
	case "burik":
		return []string{"burik", "blur"}
	case "toggle":
		return []string{"on", "off"}
	case "setwelcome":
		return []string{"setwelcome", "setleave"}
	case "closetime":
		return []string{"closetime", "opentime"}
	case "convert_media":
		return []string{"tomp4", "togif", "toimage", "webp2jpg", "webp2png", "toaudio", "tomp3", "tovn"}
	case "ytdlp":
		return []string{"ytdlp", "ytmp3", "ytm4a", "playvn"}
	default:
		t.Fatalf("%s has no static command and no sample mapper", d.Source)
		return nil
	}
}

// ── generation / media edit ────────────────────────────────────────────────

func TestAIParityActionGeneration(t *testing.T) {
	a, replies, media := bridgeApp(t)
	provider := &bridgeImageProvider{data: bridgePNG(t)}
	a.pending.cmdDeps.ImageEditP = provider
	// A model writes prompts far longer than 64 words; they must reach the provider whole.
	prompt := strings.TrimSpace(strings.Repeat("orange cat ", 100))
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_text2img",
		`{"args":"`+prompt+`","gen":{"size":"1024x1024"}}`))
	bridgeDispatch(t, a, dmEvent("gen-1", passiveChat, passiveUser, "bikin gambar kucing"))
	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_text2img") {
		t.Fatalf("provider reqs=%d", len(p.reqs))
	}
	if len(provider.reqs) != 1 {
		t.Fatalf("image provider calls=%d", len(provider.reqs))
	}
	if !strings.Contains(provider.reqs[0].Prompt, prompt) {
		t.Fatalf("prompt was cut: %q", provider.reqs[0].Prompt)
	}
	gen := provider.reqs[0].Generation
	if gen == nil || gen.Size == nil || *gen.Size != "1024x1024" {
		t.Fatalf("generation = %+v", gen)
	}
	if media.count(func(m *bridgeMedia) int { return m.images }) != 1 {
		t.Fatalf("images sent=%d", media.images)
	}
	if len(replies.texts) != 0 {
		t.Fatalf("generation sent extra text: %q", replies.texts)
	}
	rows := bridgeLedger(t, a)
	if len(rows) != 2 || rows[0].Cost != 1 || rows[1].Cost != 35 ||
		rows[0].Status != "committed" || rows[1].Status != "committed" {
		t.Fatalf("ledger=%+v", rows)
	}
}

func TestAIParityActionGenerationInvalidNoProvider(t *testing.T) {
	a, replies, media := bridgeApp(t)
	provider := &bridgeImageProvider{data: bridgePNG(t)}
	a.pending.cmdDeps.ImageEditP = provider
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_text2img",
		`{"args":"cat","gen":{"size":"huge"}}`))
	bridgeDispatch(t, a, dmEvent("gen-bad", passiveChat, passiveUser, "bikin gambar kucing"))
	if len(provider.reqs) != 0 || media.count(func(m *bridgeMedia) int { return m.images }) != 0 {
		t.Fatal("invalid generation reached provider/media")
	}
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "oke") {
		t.Fatalf("hint=%q", replies.texts)
	}
	if len(p.reqs) == 0 {
		t.Fatal("provider received no completion")
	}
}

func TestAIParityActionGenerationSendFailureNoReplay(t *testing.T) {
	a, _, media := bridgeApp(t)
	media.imageErr = errors.New("send down")
	provider := &bridgeImageProvider{data: bridgePNG(t)}
	a.pending.cmdDeps.ImageEditP = provider
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_text2img", `{"args":"cat"}`))
	event := dmEvent("gen-send-fail", passiveChat, passiveUser, "bikin gambar kucing")
	if got := a.HandleInboundMessage(context.Background(), event); got == dispatch.ResultOK {
		t.Fatalf("send failure reported OK")
	}
	if len(provider.reqs) != 1 || len(p.reqs) != 1 {
		t.Fatalf("provider calls=%d completions=%d", len(provider.reqs), len(p.reqs))
	}
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if len(provider.reqs) != 1 {
		t.Fatalf("send failure replayed provider call: %d", len(provider.reqs))
	}
}

func TestAIParityBridgeFamilyMediaEdit(t *testing.T) {
	a, _, media := bridgeApp(t)
	provider := &bridgeImageProvider{data: bridgePNG(t)}
	a.pending.cmdDeps.ImageEditP = provider
	a.pending.cmdDeps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return bridgePNG(t), "image/png", nil
	}
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_imageedit",
		`{"prompt":"make anime","gen":{"size":"16:9"}}`))
	bridgeDispatch(t, a, bridgeImageEvent("edit-1", passiveChat, passiveUser, "edit gambar ini"))
	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_imageedit") {
		t.Fatal("imageedit not offered")
	}
	if len(provider.reqs) != 1 || len(provider.reqs[0].Image.Data) == 0 {
		t.Fatalf("image payload=%+v", provider.reqs)
	}
	if provider.reqs[0].Generation == nil || provider.reqs[0].Generation.Size == nil || *provider.reqs[0].Generation.Size != "16:9" {
		t.Fatalf("generation=%+v", provider.reqs[0].Generation)
	}
	if media.count(func(m *bridgeMedia) int { return m.images }) != 1 {
		t.Fatal("edited image not sent once")
	}
}

func TestAIParityBridgeFamilySticker(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable; sticker conversion not proven")
	}
	a, _, media := bridgeApp(t)
	a.pending.cmdDeps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return bridgePNG(t), "image/png", nil
	}
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_sticker", `{}`))
	bridgeDispatch(t, a, bridgeImageEvent("sticker-1", passiveChat, passiveUser, "jadiin sticker"))
	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_sticker") {
		t.Fatal("sticker not offered")
	}
	if media.count(func(m *bridgeMedia) int { return m.stickers }) != 1 {
		t.Fatal("sticker not sent once")
	}
}

// ── converter / document / search / personal ───────────────────────────────

func TestAIParityBridgeFamilyConverterDocument(t *testing.T) {
	a, _, media := bridgeApp(t)
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_textdoc", `{"args":"hello world"}`))
	bridgeDispatch(t, a, dmEvent("doc-1", passiveChat, passiveUser, "bikin dokumen hello world"))
	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_textdoc") {
		t.Fatal("textdoc not offered")
	}
	if media.count(func(m *bridgeMedia) int { return m.docs }) != 1 {
		t.Fatal("document not sent once")
	}
}

func TestAIParityBridgeFamilyGroup(t *testing.T) {
	a, replies, _ := bridgeApp(t)
	chat := "120363021212121218@g.us"
	sender := "6282222222222@s.whatsapp.net"
	a.pending.cmdDeps.GroupsTransport = bridgeGroupActions{link: "https://chat.whatsapp.com/abc"}
	a.pending.cmdDeps.GroupLister = aiContextGroupLister{info: commands.GroupDetail{JID: chat, IsUserAdmin: true, IsBotAdmin: true}}
	a.pending.dispatcher.Groups = bridgeAdminInspector{}
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_grouplink", `{}`))
	bridgeDispatch(t, a, groupEvent("group-1", chat, sender, ".rhin ambil link grup"))
	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_grouplink") {
		t.Fatal("grouplink not offered")
	}
	if len(replies.texts) != 0 || len(replies.sent) != 1 || !strings.Contains(replies.sent[0].String(), "cta_url") || !strings.Contains(replies.sent[0].String(), "https://chat.whatsapp.com/abc") {
		t.Fatalf("group reply=%q", replies.texts)
	}
}

type bridgeAdminInspector struct{}

func (bridgeAdminInspector) IsGroupAdmin(context.Context, string, string) (bool, bool, error) {
	return true, true, nil
}

func (bridgeAdminInspector) IsCommandBanned(context.Context, string, string) (bool, error) {
	return false, nil
}

type bridgeGroupActions struct{ link string }

func (g bridgeGroupActions) GroupInviteLink(context.Context, string, bool) (string, error) {
	return g.link, nil
}
func (bridgeGroupActions) GroupSetOpen(context.Context, string, bool) error   { return nil }
func (bridgeGroupActions) GroupKick(context.Context, string, string) error    { return nil }
func (bridgeGroupActions) GroupAdd(context.Context, string, string) error     { return nil }
func (bridgeGroupActions) GroupPromote(context.Context, string, string) error { return nil }
func (bridgeGroupActions) GroupDemote(context.Context, string, string) error  { return nil }

func TestAIParityBridgeFamilySearch(t *testing.T) {
	a, _, media := bridgeApp(t)
	tr := newSearchTransport(t)
	tr.attach(t, a)
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_image_search", `{"source":"pinterest","query":"sakura"}`))
	bridgeDispatch(t, a, dmEvent("search-1", passiveChat, passiveUser, "cari gambar sakura"))
	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_image_search") {
		t.Fatal("image_search not offered")
	}
	if media.count(func(m *bridgeMedia) int { return m.images }) == 0 {
		t.Fatal("search sent no image")
	}
	rows := bridgeLedger(t, a)
	if len(rows) != 2 || rows[1].Cost != 2 || rows[1].Status != "committed" {
		t.Fatalf("ledger=%+v", rows)
	}
}

func TestAIParityBridgeFamilyPersonal(t *testing.T) {
	t.Run("remind", func(t *testing.T) {
		a, _, _ := bridgeApp(t)
		p := bridgeWireAction(t, a, bridgeActionCall(t, "action_remind",
			`{"action":"add","duration":"10 menit","text":"minum obat"}`))
		bridgeDispatch(t, a, dmEvent("remind-1", passiveChat, passiveUser, "ingetin minum obat 10 menit lagi"))
		if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_remind") {
			t.Fatal("remind not offered")
		}
		rems, err := a.Store.ListReminders(context.Background(), passiveUser, 10)
		if err != nil || len(rems) != 1 {
			t.Fatalf("reminders=%+v err=%v", rems, err)
		}
	})
	t.Run("checklist", func(t *testing.T) {
		a, _, _ := bridgeApp(t)
		p := bridgeWireAction(t, a, bridgeActionCall(t, "action_checklist",
			`{"action":"add","title":"Belanja","items":["beras","telur"]}`))
		bridgeDispatch(t, a, dmEvent("checklist-1", passiveChat, passiveUser, "bikin checklist belanja"))
		if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_checklist") {
			t.Fatal("checklist not offered")
		}
		lists, err := a.Store.ListChecklists(context.Background(), passiveUser, 10)
		if err != nil || len(lists) != 1 || len(lists[0].Items) != 2 {
			t.Fatalf("checklists=%+v err=%v", lists, err)
		}
	})
}

// ── download no-work / audio ───────────────────────────────────────────────

func TestAIParityBridgeFamilyDownloadNoWork(t *testing.T) {
	a, replies, _ := bridgeApp(t)
	a.pending.cmdDeps.Queue = nil
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_ytdlp",
		`{"url":"https://youtu.be/abc"}`))
	bridgeDispatch(t, a, dmEvent("dl-1", passiveChat, passiveUser, "download https://youtu.be/abc"))
	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_ytdlp") {
		t.Fatal("ytdlp not offered")
	}
	if len(replies.texts) != 1 {
		t.Fatalf("download no-work hints=%q, want one", replies.texts)
	}
	if rows := bridgeLedger(t, a); len(rows) != 2 || rows[0].Status != "refunded" || rows[1].Status != "refunded" {
		t.Fatalf("download no-work ledger=%+v", rows)
	}
	if passiveCommandCount(t, a, passiveUser) != 0 {
		t.Fatal("download no-work counted a command")
	}
}

func TestAIParityPassiveAudioAction(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable; audio sticker not proven")
	}
	a, _, media := bridgeApp(t)
	video := bridgeTinyVideo(t)
	a.pending.cmdDeps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return video, "video/mp4", nil
	}
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_soundsticker", `{}`))
	bridgeDispatch(t, a, bridgeVideoEvent("audio-1", passiveChat, passiveUser, "bikin sticker bersuara"))
	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_soundsticker") {
		t.Fatal("soundsticker not offered")
	}
	if media.count(func(m *bridgeMedia) int { return m.sounds }) != 1 {
		t.Fatal("sound sticker not sent once")
	}
	rows := bridgeLedger(t, a)
	if len(rows) != 2 || rows[1].Cost != 1 || rows[1].Status != "committed" {
		t.Fatalf("ledger=%+v", rows)
	}
}

// TestAIParityQuotedVideoSoundSticker proves a quoted video the requester did
// not download still resolves: the quote's own media feeds action_soundsticker
// without any durable result ref (the production "udah ga ada" failure).
func TestAIParityQuotedVideoSoundSticker(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable; audio sticker not proven")
	}
	a, replies, media := bridgeApp(t)
	video := bridgeTinyVideo(t)
	a.pending.cmdDeps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return video, "video/mp4", nil
	}
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_soundsticker", `{"ref":"quote"}`))
	chatJID, _ := types.ParseJID(passiveChat)
	senderJID, _ := types.ParseJID(passiveUser)
	evt := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chatJID, Sender: senderJID},
			ID:            "audio-quote-1", PushName: "tester", Timestamp: time.Unix(1700000000, 0),
		},
		Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String("stiker audio in dong su"),
			ContextInfo: &waE2E.ContextInfo{
				StanzaID:      proto.String("QUOTED-PINTEREST-VIDEO"),
				QuotedMessage: &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Mimetype: proto.String("video/mp4")}},
			},
		}},
	}
	bridgeDispatch(t, a, evt)
	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_soundsticker") {
		t.Fatal("soundsticker not offered for a quoted video")
	}
	if media.count(func(m *bridgeMedia) int { return m.sounds }) != 1 {
		t.Fatal("quoted video sound sticker not sent")
	}
	for _, text := range replies.texts {
		if strings.Contains(text, "udah ga ada") {
			t.Fatalf("quote resolved as missing: %q", text)
		}
	}
}

// TestQuoteMediaConsumed pins which quoted media kinds satisfy an action's
// declared consumed kinds. A document's declared MIME is the only hint before
// the child command downloads and sniffs the bytes.
func TestQuoteMediaConsumed(t *testing.T) {
	consumes := func(kinds ...string) func(string) bool {
		return func(k string) bool {
			for _, want := range kinds {
				if k == want {
					return true
				}
			}
			return false
		}
	}
	for _, tc := range []struct {
		name    string
		media   ingest.MediaInfo
		consume []string
		want    bool
	}{
		{"video-for-video", ingest.MediaInfo{Kind: ingest.MediaVideo}, []string{"video"}, true},
		{"video-for-image", ingest.MediaInfo{Kind: ingest.MediaVideo}, []string{"image"}, false},
		{"voice-for-audio", ingest.MediaInfo{Kind: ingest.MediaVoiceNote}, []string{"audio"}, true},
		{"sticker-for-image", ingest.MediaInfo{Kind: ingest.MediaSticker}, []string{"image"}, true},
		{"mp4-document-for-video", ingest.MediaInfo{Kind: ingest.MediaDocument, MimeType: "video/mp4"}, []string{"video"}, true},
		{"audio-document-for-audio", ingest.MediaInfo{Kind: ingest.MediaDocument, MimeType: "audio/mpeg"}, []string{"audio"}, true},
		{"pdf-document-for-document", ingest.MediaInfo{Kind: ingest.MediaDocument, MimeType: "application/pdf"}, []string{"document"}, true},
		{"text-document-for-video", ingest.MediaInfo{Kind: ingest.MediaDocument, MimeType: "text/plain"}, []string{"video"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := quoteMediaConsumed(tc.media, consumes(tc.consume...)); got != tc.want {
				t.Fatalf("quoteMediaConsumed(%+v, %v) = %v, want %v", tc.media, tc.consume, got, tc.want)
			}
		})
	}
}

// TestAIParityQuotedVideoSoundStickerGroupTwoSenders mirrors the production
// incident: two different group members quote the same bot-sent Pinterest video
// and ask for a sound sticker. Neither of them downloaded it, so no durable
// result ref exists for them; the quote's own bytes must resolve, and the real
// Pinterest fixture (negative AAC priming) must convert.
func TestAIParityQuotedVideoSoundStickerGroupTwoSenders(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable; audio sticker not proven")
	}
	a, replies, media := bridgeApp(t)
	if err := a.Store.SetGroupFeature(context.Background(), passiveGroup, func(f *store.GroupFeatures) {
		enabled := true
		f.AIInteractive = &enabled
	}); err != nil {
		t.Fatalf("group feature: %v", err)
	}
	a.pending.cmdDeps.BotJID = "628123456789@s.whatsapp.net"
	video := pinterestQuotedVideo(t)
	a.pending.cmdDeps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return video, "video/mp4", nil
	}
	for i, sender := range []string{"628555555555@s.whatsapp.net", "628666666666@s.whatsapp.net"} {
		if _, err := a.Store.GetOrCreateProfile(context.Background(), sender, "member"); err != nil {
			t.Fatalf("profile: %v", err)
		}
		if err := a.Store.AddCredits(context.Background(), sender, 100); err != nil {
			t.Fatalf("credits: %v", err)
		}
		p := &scriptedMemoryProvider{
			call: bridgeActionCall(t, "action_soundsticker", `{"ref":"quote"}`),
			text: "oke",
		}
		wireMemoryProvider(t, a, p)
		evt := passiveEvent(fmt.Sprintf("group-audio-quote-%d", i), passiveGroup, sender,
			passiveQuoted("rhin stiker audio in dong su", &waE2E.Message{
				VideoMessage: &waE2E.VideoMessage{Mimetype: proto.String("video/mp4")},
			}))
		evt.Info.IsGroup = true
		bridgeDispatch(t, a, evt)
		if len(p.reqs) == 0 || !offeredTool(p.reqs[0], "action_soundsticker") {
			t.Fatalf("sender %d: soundsticker not offered", i)
		}
	}
	if got := media.count(func(m *bridgeMedia) int { return m.sounds }); got != 2 {
		t.Fatalf("sound stickers sent = %d, want 2 (one per sender)", got)
	}
	for _, text := range replies.texts {
		if strings.Contains(text, "udah ga ada") {
			t.Fatalf("quote resolved as missing: %q", text)
		}
	}
	for _, row := range bridgeLedger(t, a) {
		if row.Status != "committed" {
			t.Fatalf("ledger row not committed: %+v", row)
		}
	}
}

// pinterestQuotedVideo reads the public Pinterest clip used by the command
// regression so the AI path is proven on the same failing bytes.
func pinterestQuotedVideo(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "commands", "testdata", "pinterest-negative-granule.mp4"))
	if err != nil {
		t.Fatalf("read pinterest fixture: %v", err)
	}
	return data
}

func bridgeTinyVideo(t *testing.T) []byte {
	t.Helper()
	path := t.TempDir() + "/tiny.mp4"
	cmd := exec.Command("ffmpeg", "-y",
		"-f", "lavfi", "-i", "color=c=red:s=32x32:d=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-shortest", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg fixture unavailable: %v (%s)", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read video: %v", err)
	}
	return data
}
