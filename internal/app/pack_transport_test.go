// pack_transport_test.go — the live `.pack send` fallback: sequential sticker
// sends from the chat's scope, one unreadable sticker skipped, cancellation
// honored, and partial sends reported with actual counts. No WhatsApp socket:
// the media surface is a fake.
package app

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/HugoSmits86/nativewebp"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
)

const packChat = "628111111111@s.whatsapp.net"

// recordingMedia is a commands.MediaMessenger that records sticker sends. It
// can be told to fail after a given number of successful sends, or on the first.
type recordingMedia struct {
	mu        sync.Mutex
	stickers  [][]byte
	failAfter int // fail once len(stickers) reaches this; -1 means never
	sent      int
}

func (m *recordingMedia) SendSticker(_ context.Context, _, _ string, webp []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failAfter >= 0 && m.sent >= m.failAfter {
		return errors.New("socket down")
	}
	m.sent++
	m.stickers = append(m.stickers, append([]byte(nil), webp...))
	return nil
}

func (m *recordingMedia) SendImage(context.Context, string, string, string, []byte) error {
	return nil
}
func (m *recordingMedia) SendVideo(context.Context, string, string, string, []byte) error {
	return nil
}
func (m *recordingMedia) SendAudio(context.Context, string, string, []byte, bool) error {
	return nil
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

func TestPackTransportSendsSequentialStickers(t *testing.T) {
	st := newPackStore(t)
	seedStore(t, st, 3)
	media := &recordingMedia{failAfter: -1}
	tr := NewPackTransport(media, nil)

	bundle := buildBundle(t, st, 1)
	defer bundle.Remove()
	if err := tr.SendStickerPack(context.Background(), packChat, bundle); err != nil {
		t.Fatalf("send pack: %v", err)
	}
	if len(media.stickers) != 3 {
		t.Fatalf("sent %d stickers, want 3", len(media.stickers))
	}
	for i, got := range media.stickers {
		if len(got) < 12 || string(got[8:12]) != "WEBP" {
			t.Errorf("sticker %d is not a WebP: %x", i, got[:min(12, len(got))])
		}
	}
}

func TestPackTransportMissingMedia(t *testing.T) {
	st := newPackStore(t)
	seedStore(t, st, 1)
	bundle := buildBundle(t, st, 1)
	defer bundle.Remove()

	if err := NewPackTransport(nil, nil).SendStickerPack(context.Background(), packChat, bundle); err == nil {
		t.Error("nil media accepted")
	}
	if err := NewPackTransport(&recordingMedia{failAfter: -1}, nil).SendStickerPack(context.Background(), packChat, nil); !errors.Is(err, pack.ErrPackEmpty) {
		t.Errorf("nil bundle err = %v, want ErrPackEmpty", err)
	}
}

func TestPackTransportEmptyAndOutOfRange(t *testing.T) {
	st := newPackStore(t)
	if _, err := st.BuildBundle(context.Background(), packChat, 1); !errors.Is(err, pack.ErrPackEmpty) {
		t.Errorf("empty pack err = %v, want ErrPackEmpty", err)
	}
	seedStore(t, st, 1)
	if _, err := st.BuildBundle(context.Background(), packChat, 2); !errors.Is(err, pack.ErrPackNotFound) {
		t.Errorf("pack 2 err = %v, want ErrPackNotFound", err)
	}
}

func TestPackTransportSkipsUnreadableSticker(t *testing.T) {
	st := newPackStore(t)
	seedStore(t, st, 3)
	bundle := buildBundle(t, st, 1)
	defer bundle.Remove()
	// Delete one blob behind the bundle's back; the transport must skip it and
	// still deliver the rest, but report the partial send truthfully.
	scopeDir, err := singleScopeDir(st.dir)
	if err != nil {
		t.Fatalf("find scope: %v", err)
	}
	entries, err := os.ReadDir(scopeDir)
	if err != nil {
		t.Fatalf("read scope: %v", err)
	}
	removed := false
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".webp") {
			if err := os.Remove(filepath.Join(scopeDir, e.Name())); err != nil {
				t.Fatalf("remove blob: %v", err)
			}
			removed = true
			break
		}
	}
	if !removed {
		t.Fatal("no blob to remove")
	}
	media := &recordingMedia{failAfter: -1}
	tr := NewPackTransport(media, nil)
	err = tr.SendStickerPack(context.Background(), packChat, bundle)
	if err == nil {
		t.Fatal("skip returned nil; a partial send must be reported")
	}
	var partial *PartialSendError
	if !errors.As(err, &partial) {
		t.Fatalf("err = %v, want *PartialSendError", err)
	}
	if partial.Sent != 2 || partial.Total != 3 {
		t.Fatalf("partial = sent %d / total %d, want 2 / 3", partial.Sent, partial.Total)
	}
	if len(media.stickers) != 2 {
		t.Fatalf("delivered %d stickers, want 2", len(media.stickers))
	}
}

// TestPackTransportAllUnreadableReportsZero also proves a bundle whose every
// blob is gone still returns the real 0/total partial, never a false success.
func TestPackTransportAllUnreadableReportsZero(t *testing.T) {
	st := newPackStore(t)
	seedStore(t, st, 2)
	bundle := buildBundle(t, st, 1)
	defer bundle.Remove()
	scopeDir, err := singleScopeDir(st.dir)
	if err != nil {
		t.Fatalf("find scope: %v", err)
	}
	entries, err := os.ReadDir(scopeDir)
	if err != nil {
		t.Fatalf("read scope: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".webp") {
			if err := os.Remove(filepath.Join(scopeDir, e.Name())); err != nil {
				t.Fatalf("remove blob: %v", err)
			}
		}
	}
	media := &recordingMedia{failAfter: -1}
	err = NewPackTransport(media, nil).SendStickerPack(context.Background(), packChat, bundle)
	if err == nil {
		t.Fatal("all-unreadable returned nil")
	}
	var partial *PartialSendError
	if !errors.As(err, &partial) {
		t.Fatalf("err = %v, want *PartialSendError", err)
	}
	if partial.Sent != 0 || partial.Total != 2 {
		t.Fatalf("partial = sent %d / total %d, want 0 / 2", partial.Sent, partial.Total)
	}
	if len(media.stickers) != 0 {
		t.Fatalf("delivered %d stickers, want 0", len(media.stickers))
	}
}

// TestPackTransportRejectsCrossChatBundle proves a bundle built for one chat
// cannot be delivered to a different chat through a stale/shared reference.
func TestPackTransportRejectsCrossChatBundle(t *testing.T) {
	st := newPackStore(t)
	seedStore(t, st, 2)
	bundle := buildBundle(t, st, 1)
	defer bundle.Remove()
	media := &recordingMedia{failAfter: -1}
	tr := NewPackTransport(media, nil)
	if err := tr.SendStickerPack(context.Background(), "628999999999@s.whatsapp.net", bundle); err == nil {
		t.Fatal("cross-chat delivery accepted")
	}
	if len(media.stickers) != 0 {
		t.Fatalf("cross-chat sent %d stickers, want 0", len(media.stickers))
	}
}

// TestPackTransportPartialFailureReportsActualCounts proves a mid-pack send
// failure reports how many actually went out, so the caller never claims a full
// pack was delivered.
func TestPackTransportPartialFailureReportsActualCounts(t *testing.T) {
	st := newPackStore(t)
	seedStore(t, st, 4)
	bundle := buildBundle(t, st, 1)
	defer bundle.Remove()

	media := &recordingMedia{failAfter: 2} // 2 succeed, the 3rd fails
	tr := NewPackTransport(media, nil)
	err := tr.SendStickerPack(context.Background(), packChat, bundle)
	if err == nil {
		t.Fatal("partial failure returned nil")
	}
	var partial *PartialSendError
	if !errors.As(err, &partial) {
		t.Fatalf("err = %v, want *PartialSendError", err)
	}
	if partial.Sent != 2 || partial.Total != 4 {
		t.Fatalf("partial = sent %d / total %d, want 2 / 4", partial.Sent, partial.Total)
	}
	if len(media.stickers) != 2 {
		t.Fatalf("delivered %d stickers, want 2", len(media.stickers))
	}
}

func TestPackTransportHonorsCancellation(t *testing.T) {
	st := newPackStore(t)
	seedStore(t, st, 2)
	bundle := buildBundle(t, st, 1)
	defer bundle.Remove()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tr := NewPackTransport(&recordingMedia{failAfter: -1}, nil)
	if err := tr.SendStickerPack(ctx, packChat, bundle); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled send err = %v, want context.Canceled", err)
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

// TestCaptureStickerScopesByChat proves the capture hook writes into the chat's
// own scope, never a shared pool.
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

// singleScopeDir returns the one per-chat scope directory under the cache root.
func singleScopeDir(root string) (string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if e.IsDir() {
			return filepath.Join(root, e.Name()), nil
		}
	}
	return "", errors.New("no scope directory found")
}
