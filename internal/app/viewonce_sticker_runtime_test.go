package app

import (
	"bytes"
	"context"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// ctxProbeKey proves the caller context reaches adapter.downloadMedia through
// the real dispatcher/handler chain (not a parallel test-only path).
type ctxProbeKey struct{}

const ctxProbeValue = "viewonce-probe"

// viewOnceCapture wires the REAL adapter.downloadMedia and SendSticker capture
// onto the e2e App. The typed client.Download seam is the only fake: it records
// the concrete leaf it received and never reaches the network, so a wrong leaf
// selection fails here instead of being hidden behind a fake DownloadMedia.
type viewOnceCapture struct {
	mu          sync.Mutex
	leaves      []whatsmeow.DownloadableMessage
	ctxValues   []any
	ctxErrs     []error
	ctxDeadline []bool
	stickers    []wapkg.MediaSpec
	sendCalls   int
	dlPayload   []byte
	dlErr       error
	sendErr     error
}

func (c *viewOnceCapture) download(ctx context.Context, m whatsmeow.DownloadableMessage) ([]byte, error) {
	_, hasDeadline := ctx.Deadline()
	c.mu.Lock()
	c.leaves = append(c.leaves, m)
	c.ctxValues = append(c.ctxValues, ctx.Value(ctxProbeKey{}))
	c.ctxErrs = append(c.ctxErrs, ctx.Err())
	c.ctxDeadline = append(c.ctxDeadline, hasDeadline)
	c.mu.Unlock()
	if c.dlErr != nil {
		return nil, c.dlErr
	}
	return c.dlPayload, nil
}

func (c *viewOnceCapture) sendMedia(_ context.Context, _ types.JID, spec wapkg.MediaSpec) (wapkg.SendResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sendCalls++
	if spec.Kind == wapkg.MediaKindSticker {
		c.stickers = append(c.stickers, spec)
	}
	if c.sendErr != nil {
		return wapkg.SendResult{}, c.sendErr
	}
	return wapkg.SendResult{ID: "accepted"}, nil
}

func (c *viewOnceCapture) sentSticker(t *testing.T) wapkg.MediaSpec {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.stickers) != 1 {
		t.Fatalf("stickers sent = %d, want 1", len(c.stickers))
	}
	return c.stickers[0]
}

func wireViewOnceSticker(t *testing.T, a *App, payload []byte) (*viewOnceCapture, *packStoreTracker) {
	t.Helper()
	cap := &viewOnceCapture{dlPayload: payload}
	st := newPackStore(t)
	adapter := &waAdapter{
		logger:    slog.New(slog.DiscardHandler),
		download:  cap.download,
		sendMedia: cap.sendMedia,
		packCache: st.Store,
	}
	a.mu.Lock()
	deps := a.pending.cmdDeps
	cache := a.pending.viewOnce
	a.mu.Unlock()
	deps.Media = adapter
	deps.DownloadMedia = withViewOnceDownload(adapter.downloadMedia, cache)
	return cap, st
}

func probeCtx() context.Context {
	return context.WithValue(context.Background(), ctxProbeKey{}, ctxProbeValue)
}

// viewOnceLeafImage is a leaf carrying every field whatsmeow's typed Download
// requires. Assertions check presence/lengths only, never key material.
func viewOnceLeafImage(path, caption string) *waE2E.ImageMessage {
	return &waE2E.ImageMessage{
		Mimetype:      proto.String("image/png"),
		Caption:       proto.String(caption),
		DirectPath:    proto.String(path),
		MediaKey:      bytes.Repeat([]byte{7}, 32),
		FileSHA256:    bytes.Repeat([]byte{9}, 32),
		FileEncSHA256: bytes.Repeat([]byte{3}, 32),
		FileLength:    proto.Uint64(4096),
	}
}

func viewOnceLeafVideo(path, caption string, size int) *waE2E.VideoMessage {
	return &waE2E.VideoMessage{
		Mimetype:      proto.String("video/mp4"),
		Caption:       proto.String(caption),
		DirectPath:    proto.String(path),
		MediaKey:      bytes.Repeat([]byte{7}, 32),
		FileSHA256:    bytes.Repeat([]byte{9}, 32),
		FileEncSHA256: bytes.Repeat([]byte{3}, 32),
		FileLength:    proto.Uint64(uint64(size)),
		Seconds:       proto.Uint32(1),
	}
}

// imageWrappers covers the three view-once frames WhatsApp can send around one
// media leaf; v1 normalizes the same set (helpers/utils.js normalizeMessage).
func imageWrappers(leaf *waE2E.Message) map[string]*waE2E.Message {
	fp := func(m *waE2E.Message) *waE2E.FutureProofMessage { return &waE2E.FutureProofMessage{Message: m} }
	return map[string]*waE2E.Message{
		"view_once": {ViewOnceMessage: fp(leaf)},
		"view_once_v2": {
			ViewOnceMessageV2: fp(leaf),
		},
		"view_once_v2_extension": {
			ViewOnceMessageV2Extension: fp(leaf),
		},
	}
}

// viewOnceImageEvent is the device shape of a view-once photo with the ".s"
// caption: whatsmeow already unwrapped evt.Message before delivery; RawMessage
// keeps the wrapper and the IsViewOnce flags carry the privacy provenance.
func viewOnceImageEvent(id, chat, sender, caption string, wrapper *waE2E.Message) *events.Message {
	evt := dmEvent(id, chat, sender, caption)
	evt.Message = wrapper.GetViewOnceMessage().GetMessage()
	if evt.Message == nil {
		evt.Message = wrapper.GetViewOnceMessageV2().GetMessage()
	}
	if evt.Message == nil {
		evt.Message = wrapper.GetViewOnceMessageV2Extension().GetMessage()
	}
	evt.RawMessage = wrapper
	evt.IsViewOnce = true
	evt.IsViewOnceV2 = wrapper.GetViewOnceMessageV2() != nil || wrapper.GetViewOnceMessageV2Extension() != nil
	evt.IsViewOnceV2Extension = wrapper.GetViewOnceMessageV2Extension() != nil
	return evt
}

func viewOnceQuoted(wrapper *waE2E.Message) *waE2E.Message {
	return &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: wrapper}}
}

// replyEvent builds a plain ".s" text reply whose only media is a quoted frame.
func replyEvent(id, chat, sender, targetID string, quoted *waE2E.Message) *events.Message {
	evt := dmEvent(id, chat, sender, ".s")
	evt.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String(".s"),
		ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String(targetID), Participant: proto.String(sender), QuotedMessage: quoted},
	}}
	return evt
}

func requireFFmpeg(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable; real sticker conversion not proven")
	}
}

func assertWebP(t *testing.T, spec wapkg.MediaSpec) {
	t.Helper()
	if spec.MimeType != "image/webp" || len(spec.Data) < 12 ||
		!bytes.HasPrefix(spec.Data, []byte("RIFF")) || !bytes.Equal(spec.Data[8:12], []byte("WEBP")) {
		t.Fatalf("sticker payload is not WebP: mime=%q bytes=%d", spec.MimeType, len(spec.Data))
	}
}

func assertImageLeaf(t *testing.T, got whatsmeow.DownloadableMessage, path string) {
	t.Helper()
	leaf, ok := got.(*waE2E.ImageMessage)
	if !ok {
		t.Fatalf("downloaded %T, want the view-once image leaf", got)
	}
	if leaf.GetDirectPath() != path || len(leaf.GetMediaKey()) != 32 ||
		len(leaf.GetFileSHA256()) != 32 || len(leaf.GetFileEncSHA256()) != 32 {
		t.Fatalf("selected leaf lost download fields: path=%q key=%d sha=%d enc=%d",
			leaf.GetDirectPath(), len(leaf.GetMediaKey()), len(leaf.GetFileSHA256()), len(leaf.GetFileEncSHA256()))
	}
}

// assertDerivativeCaptured proves the pack cache holds exactly the sticker the
// transport accepted, in the requesting chat only - never the source photo.
func assertDerivativeCaptured(t *testing.T, st *packStoreTracker, chat string, sticker []byte) {
	t.Helper()
	cands, err := st.FollowUpCandidates(context.Background(), chat, 8)
	if err != nil {
		t.Fatalf("pack candidates: %v", err)
	}
	if len(cands) != 1 {
		t.Fatalf("captured stickers in chat = %d, want 1", len(cands))
	}
	stored, err := st.Sticker(context.Background(), chat, cands[0].Hash)
	if err != nil {
		t.Fatalf("pack sticker read: %v", err)
	}
	if !bytes.Equal(stored, sticker) {
		t.Fatalf("captured %d bytes, want the %d byte sticker derivative", len(stored), len(sticker))
	}
	other := "120363000000000001@g.us"
	if other, err := st.FollowUpCandidates(context.Background(), other, 8); err != nil || len(other) != 0 {
		t.Fatalf("other chat capture: %d candidates, err=%v", len(other), err)
	}
}

func assertEmptyCapture(t *testing.T, st *packStoreTracker, chat string) {
	t.Helper()
	stats, err := st.Stats(context.Background(), chat)
	if err != nil {
		t.Fatalf("pack stats: %v", err)
	}
	if stats.Total != 0 {
		t.Fatalf("captured %d stickers, want none", stats.Total)
	}
}

// TestViewOnceImageWrapperMatrix drives the three image wrapper frames through
// ingest -> dispatch -> real sticker handler -> adapter.downloadMedia (typed
// client seam) -> ffmpeg -> SendSticker -> capture. Each case also proves the
// caller context reaches the seam.
func TestViewOnceImageWrapperMatrix(t *testing.T) {
	requireFFmpeg(t)
	for name, leafWrapper := range map[string]func(*waE2E.Message) *waE2E.Message{
		"view_once":              func(m *waE2E.Message) *waE2E.Message { return imageWrappers(m)["view_once"] },
		"view_once_v2":           func(m *waE2E.Message) *waE2E.Message { return imageWrappers(m)["view_once_v2"] },
		"view_once_v2_extension": func(m *waE2E.Message) *waE2E.Message { return imageWrappers(m)["view_once_v2_extension"] },
	} {
		t.Run(name, func(t *testing.T) {
			a, _ := e2eApp(t)
			cap, st := wireViewOnceSticker(t, a, bridgePNG(t))
			dm := "6281111111111@s.whatsapp.net" // private DM: chat == sender
			path := "/v1/media/vo-" + name
			evt := viewOnceImageEvent("VO-"+name, dm, dm, ".s", leafWrapper(&waE2E.Message{ImageMessage: viewOnceLeafImage(path, ".s")}))
			if got := a.HandleInboundMessage(probeCtx(), evt); got != dispatch.ResultOK {
				t.Fatalf("dispatch = %v, want OK", got)
			}
			if len(cap.leaves) != 1 {
				t.Fatalf("download calls = %d, want 1", len(cap.leaves))
			}
			if err := cap.ctxErrs[0]; err != nil {
				t.Fatalf("download context was already done: %v", err)
			}
			if v, ok := cap.ctxValues[0].(string); !ok || v != ctxProbeValue {
				t.Fatal("caller context value did not reach adapter.downloadMedia")
			}
			if !cap.ctxDeadline[0] {
				t.Fatal("adapter.downloadMedia ran without its fetch deadline")
			}
			assertImageLeaf(t, cap.leaves[0], path)
			spec := cap.sentSticker(t)
			assertWebP(t, spec)
			if spec.Quote == nil || spec.Quote.ID != "VO-"+name {
				t.Fatal("sticker quote does not target the requesting message")
			}
			assertDerivativeCaptured(t, st, dm, spec.Data)
		})
	}
}

// TestViewOnceVideoWrapperMatrix is the video half of the same contract: a
// view-once video caption ".s" converts through ffmpeg. PTV is covered by the
// quoted group case below.
func TestViewOnceVideoWrapperMatrix(t *testing.T) {
	requireFFmpeg(t)
	for _, name := range []string{"view_once", "view_once_v2", "view_once_v2_extension"} {
		t.Run(name, func(t *testing.T) {
			video := bridgeTinyVideo(t)
			a, _ := e2eApp(t)
			cap, _ := wireViewOnceSticker(t, a, video)
			dm := "6281111111111@s.whatsapp.net"
			path := "/v1/media/vo-video-" + name
			leaf := &waE2E.Message{VideoMessage: viewOnceLeafVideo(path, ".s", len(video))}
			wrapper := imageWrappers(leaf)[name]
			evt := dmEvent("VO-VID-"+name, dm, dm, ".s")
			evt.Message = leaf
			evt.RawMessage = wrapper
			evt.IsViewOnce = true
			if got := a.HandleInboundMessage(probeCtx(), evt); got != dispatch.ResultOK {
				t.Fatalf("dispatch = %v, want OK", got)
			}
			if len(cap.leaves) != 1 {
				t.Fatalf("download calls = %d, want 1", len(cap.leaves))
			}
			selected, ok := cap.leaves[0].(*waE2E.VideoMessage)
			if !ok || selected.GetDirectPath() != path {
				t.Fatalf("downloaded %T, want the view-once video leaf", cap.leaves[0])
			}
			assertWebP(t, cap.sentSticker(t))
		})
	}
}

// TestViewOnceWrapperAsMessage proves the ingest side still unwraps when the
// wrapper itself arrives as evt.Message (pre-whatsmeow flattening shape).
func TestViewOnceWrapperAsMessage(t *testing.T) {
	requireFFmpeg(t)
	a, _ := e2eApp(t)
	cap, st := wireViewOnceSticker(t, a, bridgePNG(t))
	dm := "6281111111111@s.whatsapp.net"
	evt := dmEvent("VO-NESTED", dm, dm, ".s")
	evt.Message = imageWrappers(&waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/vo-nested", ".s")})["view_once_v2"]
	evt.RawMessage = evt.Message
	if got := a.HandleInboundMessage(probeCtx(), evt); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
	if len(cap.leaves) != 1 {
		t.Fatalf("download calls = %d, want 1", len(cap.leaves))
	}
	assertImageLeaf(t, cap.leaves[0], "/v1/media/vo-nested")
	spec := cap.sentSticker(t)
	assertWebP(t, spec)
	assertDerivativeCaptured(t, st, dm, spec.Data)
}

// viewOnceMetadataQuote is the upstream quote shape: media metadata with the
// viewOnce flag but no direct path or keys.
func viewOnceMetadataQuote() *waE2E.Message {
	return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Mimetype: proto.String("image/png"),
		ViewOnce: proto.Bool(true),
	}}
}

// TestViewOnceStanzaOnlyStickerHydratesFromStore proves the live chain: an
// inbound view-once is persisted, then a ".s" reply carrying only the stanza id
// or an incomplete view-once quote is hydrated before the adapter downloads.
func TestViewOnceStanzaOnlyStickerHydratesFromStore(t *testing.T) {
	requireFFmpeg(t)
	dm := "6281111111111@s.whatsapp.net"
	cases := map[string]func(target string) *waE2E.ContextInfo{
		"stanza-only": func(target string) *waE2E.ContextInfo {
			return &waE2E.ContextInfo{StanzaID: proto.String(target), Participant: proto.String(dm)}
		},
		"direct-leaf": func(target string) *waE2E.ContextInfo {
			return &waE2E.ContextInfo{StanzaID: proto.String(target), Participant: proto.String(dm)}
		},
		"metadata-only": func(target string) *waE2E.ContextInfo {
			return &waE2E.ContextInfo{
				StanzaID:      proto.String(target),
				Participant:   proto.String(dm),
				QuotedMessage: viewOnceMetadataQuote(),
			}
		},
	}
	for name, quote := range cases {
		t.Run(name, func(t *testing.T) {
			a, _ := e2eApp(t)
			cap, _ := wireViewOnceSticker(t, a, bridgePNG(t))
			srcID := "VO-SRC-" + name
			src := viewOnceImageEvent(srcID, dm, dm, "",
				imageWrappers(&waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/stored", "")})["view_once_v2"])
			if name == "direct-leaf" {
				src.RawMessage, src.IsViewOnce, src.IsViewOnceV2 = nil, false, false
				src.Message.ImageMessage.ViewOnce = proto.Bool(true)
			}
			if got := a.HandleInboundMessage(probeCtx(), src); got != dispatch.ResultOK {
				t.Fatalf("capture dispatch = %v, want OK", got)
			}
			if len(cap.leaves) != 0 {
				t.Fatalf("capture downloaded %d leaves, want 0", len(cap.leaves))
			}

			reply := dmEvent("VO-REPLY-"+name, dm, dm, ".s")
			reply.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text:        proto.String(".s"),
				ContextInfo: quote(srcID),
			}}
			if got := a.HandleInboundMessage(probeCtx(), reply); got != dispatch.ResultOK {
				t.Fatalf("reply dispatch = %v, want OK", got)
			}
			if len(cap.leaves) != 1 {
				t.Fatalf("download calls = %d, want 1", len(cap.leaves))
			}
			assertImageLeaf(t, cap.leaves[0], "/v1/media/stored")
			assertWebP(t, cap.sentSticker(t))
		})
	}
}

func TestViewOnceIncompleteDuplicateKeepsFullSourceForSticker(t *testing.T) {
	requireFFmpeg(t)
	a, _ := e2eApp(t)
	cap, _ := wireViewOnceSticker(t, a, bridgePNG(t))
	dm := "6281111111111@s.whatsapp.net"
	fullID := "VO-FULL"
	full := viewOnceImageEvent(fullID, dm, dm, "",
		imageWrappers(&waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/full", "")})["view_once_v2"])
	if got := a.HandleInboundMessage(probeCtx(), full); got != dispatch.ResultOK {
		t.Fatalf("capture full = %v, want OK", got)
	}
	// Same-stanza redelivery with only metadata: remember must reject it, so the
	// complete row survives for the later .s reply.
	inc := viewOnceImageEvent(fullID, dm, dm, "",
		imageWrappers(&waE2E.Message{ImageMessage: &waE2E.ImageMessage{
			Mimetype: proto.String("image/png"),
			ViewOnce: proto.Bool(true),
		}})["view_once_v2"])
	if got := a.HandleInboundMessage(probeCtx(), inc); got != dispatch.ResultOK && got != dispatch.ResultDuplicate {
		t.Fatalf("incomplete duplicate = %v, want OK or Duplicate", got)
	}

	reply := dmEvent("VO-REPLY-FULL", dm, dm, ".s")
	reply.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String(".s"),
		ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String(fullID)},
	}}
	if got := a.HandleInboundMessage(probeCtx(), reply); got != dispatch.ResultOK {
		t.Fatalf("stanza-only reply = %v, want OK", got)
	}
	if len(cap.leaves) != 1 {
		t.Fatalf("download calls = %d, want 1", len(cap.leaves))
	}
	assertImageLeaf(t, cap.leaves[0], "/v1/media/full")
	assertWebP(t, cap.sentSticker(t))
}

func TestViewOnceMetadataOnlyNoCacheUnavailable(t *testing.T) {
	a, replies := e2eApp(t)
	cap, _ := wireViewOnceSticker(t, a, bridgePNG(t))
	dm := "6281111111111@s.whatsapp.net"
	reply := dmEvent("VO-MISS", dm, dm, ".s")
	reply.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String(".s"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:      proto.String("VO-MISSING"),
			Participant:   proto.String(dm),
			QuotedMessage: viewOnceMetadataQuote(),
		},
	}}
	if got := a.HandleInboundMessage(probeCtx(), reply); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK (no-work)", got)
	}
	if len(cap.leaves) != 0 || cap.sendCalls != 0 {
		t.Fatalf("downloads=%d sends=%d, want none", len(cap.leaves), cap.sendCalls)
	}
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "Kirim ulang media biasa") {
		t.Fatalf("hint = %q, want the shared re-send hint", replies.texts)
	}
}

// TestViewOnceQuotedMatrix covers a ".s" reply quoting a view-once image (V2)
// and a view-once PTV/video (V2Extension) in a group with distinct IDs.
func TestViewOnceQuotedMatrix(t *testing.T) {
	requireFFmpeg(t)
	t.Run("quoted image", func(t *testing.T) {
		a, _ := e2eApp(t)
		cap, _ := wireViewOnceSticker(t, a, bridgePNG(t))
		dm := "6281111111111@s.whatsapp.net"
		quoted := viewOnceQuoted(&waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/vo-quoted-image", "")})
		if got := a.HandleInboundMessage(probeCtx(), replyEvent("VO-QIMG", dm, dm, "VO-TARGET-IMG", quoted)); got != dispatch.ResultOK {
			t.Fatalf("dispatch = %v, want OK", got)
		}
		if len(cap.leaves) != 1 {
			t.Fatalf("download calls = %d, want 1", len(cap.leaves))
		}
		assertImageLeaf(t, cap.leaves[0], "/v1/media/vo-quoted-image")
		assertWebP(t, cap.sentSticker(t))
	})
	t.Run("quoted group PTV", func(t *testing.T) {
		video := bridgeTinyVideo(t)
		a, _ := e2eApp(t)
		cap, _ := wireViewOnceSticker(t, a, video)
		chat := "120363021212121218@g.us"
		sender := "6281111111111@s.whatsapp.net"
		ptv := viewOnceLeafVideo("/v1/media/vo-quoted-ptv", "", len(video))
		quoted := &waE2E.Message{ViewOnceMessageV2Extension: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{PtvMessage: ptv},
		}}
		evt := groupEvent("VO-QPTV", chat, sender, ".s")
		evt.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(".s"),
			ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("VO-TARGET-PTV"), Participant: proto.String(sender), QuotedMessage: quoted},
		}}
		if got := a.HandleInboundMessage(probeCtx(), evt); got != dispatch.ResultOK {
			t.Fatalf("dispatch = %v, want OK", got)
		}
		if len(cap.leaves) != 1 {
			t.Fatalf("download calls = %d, want 1", len(cap.leaves))
		}
		leaf, ok := cap.leaves[0].(*waE2E.VideoMessage)
		if !ok || leaf.GetDirectPath() != "/v1/media/vo-quoted-ptv" {
			t.Fatalf("downloaded %T, want the view-once PTV leaf", cap.leaves[0])
		}
		assertWebP(t, cap.sentSticker(t))
	})
}

// TestViewOnceNoPayloadHonestHint proves a frame WhatsApp delivered without a
// direct path is a no-work outcome: no download attempt, no sticker, one honest
// hint that never claims the bot can bypass WhatsApp's view-once restriction.
func TestViewOnceNoPayloadHonestHint(t *testing.T) {
	a, replies := e2eApp(t)
	cap, st := wireViewOnceSticker(t, a, nil)
	dm := "6281111111111@s.whatsapp.net"
	evt := viewOnceImageEvent("VO-STUB", dm, dm, ".s", imageWrappers(&waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/stub", ".s")})["view_once_v2"])
	evt.Message.ImageMessage.DirectPath = nil
	evt.Message.ImageMessage.MediaKey = nil
	evt.Message.ImageMessage.FileSHA256 = nil
	evt.Message.ImageMessage.FileEncSHA256 = nil
	if got := a.HandleInboundMessage(probeCtx(), evt); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK (no-work)", got)
	}
	if len(cap.leaves) != 0 || cap.sendCalls != 0 {
		t.Fatalf("downloads=%d sends=%d, want none", len(cap.leaves), cap.sendCalls)
	}
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "Kirim ulang media biasa") {
		t.Fatalf("hint = %q, want the single shared re-send hint", replies.texts)
	}
	assertEmptyCapture(t, st, dm)
}

// TestViewOnceExpiredHonestHint proves an expired (410) download is no-work with
// the same honest hint, not a retry loop and not a sticker.
func TestViewOnceExpiredHonestHint(t *testing.T) {
	a, replies := e2eApp(t)
	cap, st := wireViewOnceSticker(t, a, nil)
	cap.dlErr = whatsmeow.ErrMediaDownloadFailedWith410
	dm := "6281111111111@s.whatsapp.net"
	evt := viewOnceImageEvent("VO-410", dm, dm, ".s", imageWrappers(&waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/expired", ".s")})["view_once_v2"])
	if got := a.HandleInboundMessage(probeCtx(), evt); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK (no-work)", got)
	}
	if len(cap.leaves) != 1 || cap.sendCalls != 0 {
		t.Fatalf("downloads=%d sends=%d, want one download and no send", len(cap.leaves), cap.sendCalls)
	}
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "Kirim ulang media biasa") {
		t.Fatalf("hint = %q, want the single shared re-send hint", replies.texts)
	}
	assertEmptyCapture(t, st, dm)
}

// TestViewOnceCanceledDownloadIsFailure documents the ACTUAL retry contract: a
// canceled transport is a real failure (journal FailedRetryOnce), so the first
// redelivery retries exactly once and the next is a duplicate. No sticker and
// no capture may exist at any point.
func TestViewOnceCanceledDownloadIsFailure(t *testing.T) {
	a, replies := e2eApp(t)
	cap, st := wireViewOnceSticker(t, a, nil)
	cap.dlErr = context.Canceled
	dm := "6281111111111@s.whatsapp.net"
	newEvent := func() *events.Message {
		return viewOnceImageEvent("VO-CANCEL", dm, dm, ".s", imageWrappers(&waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/cancel", ".s")})["view_once_v2"])
	}
	if got := a.HandleInboundMessage(probeCtx(), newEvent()); got != dispatch.ResultFailed {
		t.Fatalf("canceled download = %v, want ResultFailed", got)
	}
	if got := a.HandleInboundMessage(probeCtx(), newEvent()); got != dispatch.ResultFailed {
		t.Fatalf("first redelivery = %v, want the journaled single retry (ResultFailed)", got)
	}
	if got := a.HandleInboundMessage(probeCtx(), newEvent()); got != dispatch.ResultDuplicate {
		t.Fatalf("second redelivery = %v, want ResultDuplicate", got)
	}
	if len(cap.leaves) != 2 || cap.sendCalls != 0 {
		t.Fatalf("downloads=%d sends=%d, want 2/0 (one retry, never a sticker)", len(cap.leaves), cap.sendCalls)
	}
	if len(replies.texts) != 2 {
		t.Fatalf("failure replies = %d, want one per failed attempt", len(replies.texts))
	}
	assertEmptyCapture(t, st, dm)
}

// TestViewOnceSendFailureNoCapture proves a failed transport sends no fallback
// bubble of its own and captures nothing; the pack cache is only written after
// an accepted send. It does not assert a retry policy for ambiguous sends.
func TestViewOnceSendFailureNoCapture(t *testing.T) {
	requireFFmpeg(t)
	a, replies := e2eApp(t)
	cap, st := wireViewOnceSticker(t, a, bridgePNG(t))
	cap.sendErr = errTestSendFailed{}
	dm := "6281111111111@s.whatsapp.net"
	evt := viewOnceImageEvent("VO-SENDFAIL", dm, dm, ".s", imageWrappers(&waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/sendfail", ".s")})["view_once_v2"])
	if got := a.HandleInboundMessage(probeCtx(), evt); got != dispatch.ResultFailed {
		t.Fatalf("send failure = %v, want ResultFailed", got)
	}
	if cap.sendCalls != 1 {
		t.Fatalf("send calls = %d, want exactly 1 transport attempt", cap.sendCalls)
	}
	if len(replies.texts) != 1 {
		t.Fatalf("failure replies = %d, want exactly the dispatcher outcome", len(replies.texts))
	}
	assertEmptyCapture(t, st, dm)
}

// TestViewOnceDuplicateDoesNotReconvert proves a redelivered served frame never
// re-downloads nor re-converts.
func TestViewOnceDuplicateDoesNotReconvert(t *testing.T) {
	requireFFmpeg(t)
	a, _ := e2eApp(t)
	cap, _ := wireViewOnceSticker(t, a, bridgePNG(t))
	dm := "6281111111111@s.whatsapp.net"
	newEvent := func() *events.Message {
		return viewOnceImageEvent("VO-DUP", dm, dm, ".s", imageWrappers(&waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/dup", ".s")})["view_once_v2"])
	}
	if got := a.HandleInboundMessage(probeCtx(), newEvent()); got != dispatch.ResultOK {
		t.Fatalf("first dispatch = %v, want OK", got)
	}
	if got := a.HandleInboundMessage(probeCtx(), newEvent()); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want ResultDuplicate", got)
	}
	if len(cap.leaves) != 1 || cap.sendCalls != 1 {
		t.Fatalf("downloads=%d sends=%d after redelivery, want 1/1", len(cap.leaves), cap.sendCalls)
	}
}

// errTestSendFailed is a plain transport error; the test makes no claim about
// whether this is post-delivery ambiguity.
type errTestSendFailed struct{}

func (errTestSendFailed) Error() string { return "send: transport failed" }
