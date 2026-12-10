package app

// Internal producer stages (stage_only) must capture their exact output into
// the turn registry instead of delivering an intermediate result. These prove
// the adapter funnels never touch the network/ACK path, never record a bot
// action, never capture a pack sticker and never fabricate a message id, while
// the normal direct-send semantics stay unchanged.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

// mp4Payload is a minimal ISO-BMFF header (isMP4 only checks the ftyp box).
var mp4Payload = []byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0, 0, 0, 0}

func internalStageCtx(t *testing.T, reg *ai.ArtifactRegistry, kinds ...string) context.Context {
	t.Helper()
	ctx := ai.WithArtifactRegistry(botActionContext(t, context.Background()), reg)
	ctx = ai.WithArtifactCapture(ctx, kinds)
	return ai.WithInternalStage(ctx)
}

func newStageRegistry() *ai.ArtifactRegistry {
	return ai.NewArtifactRegistry(botActionChat, botActionRequester, "turn", time.Hour)
}

func TestInternalStageMediaNoSend(t *testing.T) {
	reg := newStageRegistry()
	called := 0
	w := &waAdapter{sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
		called++
		return wapkg.SendResult{ID: "ack"}, nil
	}}
	ctx := internalStageCtx(t, reg, "image", "video")

	if err := w.SendImage(ctx, botActionChat, "", "cap", pngPayload); err != nil {
		t.Fatalf("stage image: %v", err)
	}
	if err := w.SendVideo(ctx, botActionChat, "", "cap", mp4Payload); err != nil {
		t.Fatalf("stage video: %v", err)
	}
	if called != 0 {
		t.Fatalf("internal stage reached the network send path %d times", called)
	}
	if reg.Revision() != 2 {
		t.Fatalf("revision = %d, want 2", reg.Revision())
	}
	art, ok := reg.TakeNewestMatching(botActionChat, botActionRequester, time.Now(),
		func(k ai.ArtifactKind) bool { return k == ai.ArtifactVideo })
	if !ok || !bytes.Equal(art.Bytes, mp4Payload) {
		t.Fatalf("staged video = %+v, %v", art, ok)
	}
}

func TestInternalStageTextCaptures(t *testing.T) {
	sent := 0
	w := &waAdapter{sendProto: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
		sent++
		return wapkg.SendResult{ID: "ack"}, nil
	}}

	textReg := newStageRegistry()
	textCtx := internalStageCtx(t, textReg, "text")
	if err := w.ReplyText(textCtx, botActionChat, "", "", "halo transkrip"); err != nil {
		t.Fatalf("stage text: %v", err)
	}
	if art, ok := textReg.TakeNewestMatching(botActionChat, botActionRequester, time.Now(),
		func(k ai.ArtifactKind) bool { return k == ai.ArtifactText }); !ok || art.Value != "halo transkrip" {
		t.Fatalf("staged text = %+v, %v", art, ok)
	}

	urlReg := newStageRegistry()
	urlCtx := internalStageCtx(t, urlReg, "url")
	if err := w.ReplyText(urlCtx, botActionChat, "", "", "https://example.com/file.mp4"); err != nil {
		t.Fatalf("stage url: %v", err)
	}
	if art, ok := urlReg.TakeNewestMatching(botActionChat, botActionRequester, time.Now(),
		func(k ai.ArtifactKind) bool { return k == ai.ArtifactURL }); !ok || art.Value != "https://example.com/file.mp4" {
		t.Fatalf("staged url = %+v, %v", art, ok)
	}
	if sent != 0 {
		t.Fatalf("internal stage reached the proto send path %d times", sent)
	}
}

func TestInternalStageAncillarySuppressed(t *testing.T) {
	reg := newStageRegistry()
	sent := 0
	w := &waAdapter{sendProto: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
		sent++
		return wapkg.SendResult{ID: "ack"}, nil
	}}
	ctx := internalStageCtx(t, reg, "image")
	if err := w.ReplyText(ctx, botActionChat, "", "", "preamble"); err != nil {
		t.Fatalf("ancillary stage: %v", err)
	}
	if sent != 0 || reg.Revision() != 0 {
		t.Fatalf("ancillary sent=%d revision=%d", sent, reg.Revision())
	}
}

func TestInternalStageAlbumStages(t *testing.T) {
	reg := newStageRegistry()
	sent := 0
	w := &waAdapter{sendAlbum: func(context.Context, types.JID, []wapkg.AlbumSource) (wapkg.AlbumResult, error) {
		sent++
		return wapkg.AlbumResult{ParentID: "fake"}, nil
	}}
	ctx := internalStageCtx(t, reg, "image")
	item := func(context.Context) (wapkg.MediaSpec, error) {
		return wapkg.MediaSpec{Kind: wapkg.MediaKindImage, Data: pngPayload, MimeType: "image/png"}, nil
	}
	to, _ := types.ParseJID(botActionChat)
	result, err := w.SendAlbum(ctx, to, []wapkg.AlbumSource{item, item})
	if err != nil {
		t.Fatalf("stage album: %v", err)
	}
	if sent != 0 {
		t.Fatal("internal stage reached the album send path")
	}
	if result.Sent != 2 || result.ParentID != "" || len(result.IDs) != 0 || result.SendAttempted {
		t.Fatalf("prepared album result = %+v", result)
	}
	if reg.Revision() != 2 {
		t.Fatalf("revision = %d, want 2", reg.Revision())
	}
}

func TestInternalStageCapFailsClosed(t *testing.T) {
	reg := newStageRegistry()
	sent := 0
	w := &waAdapter{sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
		sent++
		return wapkg.SendResult{ID: "ack"}, nil
	}}
	ctx := internalStageCtx(t, reg, "video")
	oversize := make([]byte, ai.MaxTurnArtifactBytes+1)
	if err := w.SendVideo(ctx, botActionChat, "", "", oversize); err == nil {
		t.Fatal("over-cap stage reported success")
	}
	if sent != 0 {
		t.Fatal("over-cap stage fell back to a real send")
	}
	if reg.Revision() != 0 {
		t.Fatal("over-cap stage issued an artifact")
	}
}

func TestInternalStageWrongScopeFailsClosed(t *testing.T) {
	other := ai.NewArtifactRegistry("120363000000000099@g.us", botActionRequester, "turn", time.Hour)
	sent := 0
	w := &waAdapter{sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
		sent++
		return wapkg.SendResult{ID: "ack"}, nil
	}}
	ctx := internalStageCtx(t, other, "image")
	if err := w.SendImage(ctx, botActionChat, "", "", pngPayload); err == nil {
		t.Fatal("foreign-scope stage reported success")
	}
	// Not an admitted turn at all.
	loose := ai.WithInternalStage(ai.WithArtifactCapture(
		ai.WithArtifactRegistry(context.Background(), newStageRegistry()), []string{"image"}))
	if err := w.SendImage(loose, botActionChat, "", "", pngPayload); err == nil {
		t.Fatal("unadmitted stage reported success")
	}
	if sent != 0 {
		t.Fatalf("failed stage reached the send path %d times", sent)
	}
}

func TestInternalStageCanceledFailsClosed(t *testing.T) {
	reg := newStageRegistry()
	sent := 0
	w := &waAdapter{sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
		sent++
		return wapkg.SendResult{ID: "ack"}, nil
	}}
	ctx, cancel := context.WithCancel(internalStageCtx(t, reg, "image"))
	cancel()
	if err := w.SendImage(ctx, botActionChat, "", "", pngPayload); err == nil {
		t.Fatal("canceled stage reported success")
	}
	if sent != 0 || reg.Revision() != 0 {
		t.Fatalf("canceled stage sent=%d revision=%d", sent, reg.Revision())
	}
}

func TestInternalStageControlSendStillSends(t *testing.T) {
	reg := newStageRegistry()
	ctx := ai.WithArtifactRegistry(botActionContext(t, context.Background()), reg)
	ctx = ai.WithArtifactCapture(ctx, []string{"image"})
	w := &waAdapter{sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
		return wapkg.SendResult{ID: "ack-1"}, nil
	}}
	to, _ := types.ParseJID(botActionChat)
	result, err := w.sendMediaEffect(ctx, to, wapkg.MediaSpec{Kind: wapkg.MediaKindImage, Data: pngPayload, MimeType: "image/png"})
	if err != nil {
		t.Fatalf("direct send: %v", err)
	}
	if result.ID != "ack-1" {
		t.Fatalf("direct send id = %q", result.ID)
	}
	if reg.Revision() != 1 {
		t.Fatalf("direct ACK captured revision = %d", reg.Revision())
	}
}

func TestInternalStagePrepareMediaLeafNoUpload(t *testing.T) {
	reg := newStageRegistry()
	ctx := internalStageCtx(t, reg, "image", "video")
	// A nil sender would fail the real upload path; the stage must not need it.
	w := &waAdapter{}
	leaf, err := w.PrepareMediaLeaf(ctx, "image", pngPayload)
	if err != nil {
		t.Fatalf("stage leaf: %v", err)
	}
	img := leaf.GetImageMessage()
	if img == nil || img.GetURL() != "" || img.GetMediaKey() != nil || img.GetMimetype() != "image/png" {
		t.Fatalf("stage leaf faked provenance: %+v", img)
	}
	if _, err := w.PrepareMediaLeaf(ctx, "video", mp4Payload); err != nil {
		t.Fatalf("stage video leaf: %v", err)
	}
	if reg.Revision() != 2 {
		t.Fatalf("revision = %d, want 2", reg.Revision())
	}
}

func TestInternalStageStickerSkipsPackCapture(t *testing.T) {
	webp, err := os.ReadFile(filepath.Join("..", "media", "sticker", "testdata", "fixtures-animated.webp"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	st := newPackStore(t)
	reg := newStageRegistry()
	sent := 0
	w := &waAdapter{packCache: st.Store, sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
		sent++
		return wapkg.SendResult{ID: "ack"}, nil
	}}
	ctx := internalStageCtx(t, reg, "sticker", "audio")
	if err := w.SendSticker(ctx, botActionChat, "quoted-in", webp); err != nil {
		t.Fatalf("stage sticker: %v", err)
	}
	rows, err := st.List(context.Background(), botActionChat)
	if err != nil {
		t.Fatalf("list pack: %v", err)
	}
	if len(rows) != 0 || sent != 0 {
		t.Fatalf("stage captured rows=%d sent=%d", len(rows), sent)
	}

	// Control: the same fixture is capturable on a real ACK, so the guard (not a
	// validation failure) is what keeps the stage out of the pack.
	direct := &waAdapter{packCache: st.Store, sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
		return wapkg.SendResult{ID: "ack-direct"}, nil
	}}
	directCtx := ai.WithArtifactRegistry(botActionContext(t, context.Background()), newStageRegistry())
	if err := direct.SendSticker(directCtx, botActionChat, "quoted-in", webp); err != nil {
		t.Fatalf("direct sticker: %v", err)
	}
	if rows, _ := st.List(context.Background(), botActionChat); len(rows) != 1 {
		t.Fatalf("control capture rows = %d, want 1", len(rows))
	}
}

func TestInternalStageSoundStickerStagesAudio(t *testing.T) {
	webp, err := os.ReadFile(filepath.Join("..", "media", "sticker", "testdata", "fixtures-animated.webp"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	reg := newStageRegistry()
	sent := 0
	w := &waAdapter{sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
		sent++
		return wapkg.SendResult{ID: "ack"}, nil
	}}
	ctx := internalStageCtx(t, reg, "sticker", "audio")
	opus := []byte("opus-bytes")
	if err := w.SendSoundSticker(ctx, botActionChat, "quoted-in", webp, opus, 1200, make([]byte, 64)); err != nil {
		t.Fatalf("stage sound sticker: %v", err)
	}
	if sent != 0 || reg.Revision() != 2 {
		t.Fatalf("sound stage sent=%d revision=%d", sent, reg.Revision())
	}
	art, ok := reg.TakeNewestMatching(botActionChat, botActionRequester, time.Now(),
		func(k ai.ArtifactKind) bool { return k == ai.ArtifactAudio })
	if !ok || !bytes.Equal(art.Bytes, opus) {
		t.Fatalf("staged audio = %+v, %v", art, ok)
	}
}

func TestInternalStageAudioCaptionSkipsCaption(t *testing.T) {
	reg := newStageRegistry()
	protoSent := 0
	w := &waAdapter{sendProto: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
		protoSent++
		return wapkg.SendResult{ID: "ack"}, nil
	}}
	ctx := internalStageCtx(t, reg, "text", "audio")
	if err := w.SendAudioCaption(ctx, botActionChat, "quoted-in", "metadata caption", []byte("mp3"), false); err != nil {
		t.Fatalf("stage audio caption: %v", err)
	}
	if protoSent != 0 {
		t.Fatalf("stage audio caption sent %d protos", protoSent)
	}
	if reg.Revision() != 1 {
		t.Fatalf("revision = %d, want the audio only", reg.Revision())
	}
	if _, ok := reg.TakeNewestMatching(botActionChat, botActionRequester, time.Now(),
		func(k ai.ArtifactKind) bool { return k == ai.ArtifactText }); ok {
		t.Fatal("stage captured the audio metadata caption as text")
	}
}
