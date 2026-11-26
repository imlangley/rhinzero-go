// pack_transport_test.go — the live `.pack send` transport now hands one bundle
// to the native StickerPackMessage sender. No WhatsApp socket: the sender is a
// fake. Capture/scoping tests keep the per-chat pool contract.
package app

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"path/filepath"
	"sync"
	"testing"

	"github.com/HugoSmits86/nativewebp"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
)

const packChat = "628111111111@s.whatsapp.net"

// recordingPackSender records native pack sends. One call per successful
// `.pack send`; no sticker-level sends exist in the native path.
type recordingPackSender struct {
	mu     sync.Mutex
	calls  int
	chat   string
	bundle *pack.Bundle
	err    error
	ctxErr bool
}

func (r *recordingPackSender) SendStickerPack(ctx context.Context, chatJID string, b *pack.Bundle) error {
	if r.ctxErr {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.chat = chatJID
	r.bundle = b
	return r.err
}

// packStoreTracker wraps a store with its on-disk cache dir for test helpers.
type packStoreTracker struct {
	*pack.Store
	dir string
}

func newPackStore(t *testing.T) *packStoreTracker {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "cache")
	st, err := pack.Open(dir)
	if err != nil {
		t.Fatalf("open cache: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return &packStoreTracker{Store: st, dir: dir}
}

func seedStore(t *testing.T, st *packStoreTracker, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		side := 16 + i
		img := image.NewNRGBA(image.Rect(0, 0, side, side))
		for y := 0; y < side; y++ {
			for x := 0; x < side; x++ {
				img.SetNRGBA(x, y, color.NRGBA{R: uint8(x ^ i), G: uint8(y + i), B: uint8(i), A: 255})
			}
		}
		var buf bytes.Buffer
		if err := nativewebp.Encode(&buf, img, nil); err != nil {
			t.Fatalf("encode %d: %v", i, err)
		}
		if err := st.Capture(context.Background(), packChat, buf.Bytes()); err != nil {
			t.Fatalf("capture %d: %v", i, err)
		}
	}
}

func buildBundle(t *testing.T, st *packStoreTracker, n int) *pack.Bundle {
	t.Helper()
	b, err := st.BuildBundle(context.Background(), packChat, n)
	if err != nil {
		t.Fatalf("build bundle %d: %v", n, err)
	}
	return b
}

func TestPackTransportSendsOneNativePack(t *testing.T) {
	st := newPackStore(t)
	seedStore(t, st, 3)
	sender := &recordingPackSender{}
	bundle := buildBundle(t, st, 1)
	defer bundle.Remove()

	if err := NewPackTransport(sender, nil).SendStickerPack(context.Background(), packChat, bundle); err != nil {
		t.Fatalf("send pack: %v", err)
	}
	if sender.calls != 1 || sender.chat != packChat || sender.bundle != bundle {
		t.Fatalf("calls=%d chat=%q bundle same=%v", sender.calls, sender.chat, sender.bundle == bundle)
	}
	if len(bundle.Stickers) != 3 || bundle.TrayFileName == "" || len(bundle.CoverThumbnail) == 0 || bundle.ZipPath == "" {
		t.Fatal("bundle lacks native-pack inputs")
	}
}

func TestPackTransportMissingSenderAndEmptyBundle(t *testing.T) {
	st := newPackStore(t)
	seedStore(t, st, 1)
	bundle := buildBundle(t, st, 1)
	defer bundle.Remove()

	if err := NewPackTransport(nil, nil).SendStickerPack(context.Background(), packChat, bundle); err == nil {
		t.Error("nil sender accepted")
	}
	if err := NewPackTransport(&recordingPackSender{}, nil).SendStickerPack(context.Background(), packChat, nil); !errors.Is(err, pack.ErrPackEmpty) {
		t.Errorf("nil bundle err = %v, want ErrPackEmpty", err)
	}
	if _, err := st.BuildBundle(context.Background(), packChat, 2); !errors.Is(err, pack.ErrPackNotFound) {
		t.Errorf("pack 2 err = %v, want ErrPackNotFound", err)
	}
}

func TestPackTransportRejectsCrossChatBundle(t *testing.T) {
	st := newPackStore(t)
	seedStore(t, st, 2)
	bundle := buildBundle(t, st, 1)
	defer bundle.Remove()
	sender := &recordingPackSender{}

	if err := NewPackTransport(sender, nil).SendStickerPack(context.Background(), "628999999999@s.whatsapp.net", bundle); err == nil {
		t.Fatal("cross-chat delivery accepted")
	}
	if sender.calls != 0 {
		t.Fatalf("cross-chat called sender %d times", sender.calls)
	}
}

func TestPackTransportPreservesSendErrorAndCancellation(t *testing.T) {
	st := newPackStore(t)
	seedStore(t, st, 2)
	sentinel := errors.New("native send down")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	bundle := buildBundle(t, st, 1)
	defer bundle.Remove()
	if err := NewPackTransport(&recordingPackSender{err: sentinel}, nil).SendStickerPack(context.Background(), packChat, bundle); !errors.Is(err, sentinel) {
		t.Errorf("send err = %v, want wrapped sentinel", err)
	}

	bundle2 := buildBundle(t, st, 1)
	defer bundle2.Remove()
	err := NewPackTransport(&recordingPackSender{ctxErr: true}, nil).SendStickerPack(ctx, packChat, bundle2)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("canceled err = %v, want context.Canceled", err)
	}
}

func TestCaptureStickerNilStoreIsNoop(t *testing.T) {
	if err := CaptureSticker(context.Background(), nil, packChat, []byte("RIFFxxxxWEBP")); err != nil {
		t.Errorf("nil store capture err = %v", err)
	}
	if err := CaptureSticker(context.Background(), nil, packChat, nil); err != nil {
		t.Errorf("nil bytes capture err = %v", err)
	}
}

func TestCaptureStickerScopesByChat(t *testing.T) {
	st := newPackStore(t)
	if err := CaptureSticker(context.Background(), st.Store, packChat, mustWebP(t, 1)); err != nil {
		t.Fatalf("capture: %v", err)
	}
	stats, err := st.Stats(context.Background(), packChat)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Total != 1 {
		t.Fatalf("own scope total = %d, want 1", stats.Total)
	}
	other, err := st.Stats(context.Background(), "628999999999@s.whatsapp.net")
	if err != nil {
		t.Fatal(err)
	}
	if other.Total != 0 {
		t.Fatalf("other chat saw %d stickers, want 0 (no cross-chat leak)", other.Total)
	}
}

func mustWebP(t *testing.T, i int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	img.SetNRGBA(0, 0, color.NRGBA{R: uint8(i), G: uint8(i * 3), B: uint8(i * 7), A: 255})
	var buf bytes.Buffer
	if err := nativewebp.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode: %v", err)
	}
	return buf.Bytes()
}
