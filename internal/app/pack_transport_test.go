// pack_transport_test.go — the live `.pack send` fallback: sequential sticker
// sends from the cache, one unreadable sticker skipped, cancellation honored.
// No WhatsApp socket: the media surface is a fake.
package app

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/HugoSmits86/nativewebp"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
)

// recordingMedia is a commands.MediaMessenger that records sticker sends.
type recordingMedia struct {
	mu       sync.Mutex
	stickers [][]byte
	err      error
}

func (m *recordingMedia) SendSticker(_ context.Context, _, _ string, webp []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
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
		if err := st.Capture(context.Background(), buf.Bytes(), "🦏"); err != nil {
			t.Fatalf("capture %d: %v", i, err)
		}
	}
}

func TestPackTransportSendsSequentialStickers(t *testing.T) {
	st := newPackStore(t)
	seedStore(t, st, 3)
	media := &recordingMedia{}
	tr := NewPackTransport(media, nil)

	bundle, err := st.BuildBundle(context.Background(), 1)
	if err != nil {
		t.Fatalf("build bundle: %v", err)
	}
	defer bundle.Remove()
	if err := tr.SendStickerPack(context.Background(), "628111@s.whatsapp.net", bundle); err != nil {
		t.Fatalf("send pack: %v", err)
	}
	if len(media.stickers) != 3 {
		t.Fatalf("sent %d stickers, want 3", len(media.stickers))
	}
	// Bytes are the cached WebPs verbatim.
	for i, got := range media.stickers {
		if len(got) < 12 || string(got[8:12]) != "WEBP" {
			t.Errorf("sticker %d is not a WebP: %x", i, got[:min(12, len(got))])
		}
	}
}

func TestPackTransportMissingStoreOrMedia(t *testing.T) {
	st := newPackStore(t)
	seedStore(t, st, 1)
	bundle, err := st.BuildBundle(context.Background(), 1)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	defer bundle.Remove()

	if err := NewPackTransport(nil, nil).SendStickerPack(context.Background(), "x", bundle); err == nil {
		t.Error("nil media accepted")
	}
	if err := NewPackTransport(&recordingMedia{}, nil).SendStickerPack(context.Background(), "x", nil); !errors.Is(err, pack.ErrPackEmpty) {
		t.Errorf("nil bundle err = %v, want ErrPackEmpty", err)
	}
}

func TestPackTransportEmptyAndOutOfRange(t *testing.T) {
	st := newPackStore(t)
	if _, err := st.BuildBundle(context.Background(), 1); !errors.Is(err, pack.ErrPackEmpty) {
		t.Errorf("empty pack err = %v, want ErrPackEmpty", err)
	}
	seedStore(t, st, 1)
	if _, err := st.BuildBundle(context.Background(), 2); !errors.Is(err, pack.ErrPackNotFound) {
		t.Errorf("pack 2 err = %v, want ErrPackNotFound", err)
	}
}

func TestPackTransportSkipsUnreadableSticker(t *testing.T) {
	st := newPackStore(t)
	seedStore(t, st, 3)
	refs, err := st.PackRefs(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := st.BuildBundle(context.Background(), 1)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	defer bundle.Remove()
	// Delete one blob behind the index's back; the transport must skip it and
	// still deliver the rest.
	if err := removeBlob(st, refs[1].Hash); err != nil {
		t.Fatalf("remove blob: %v", err)
	}
	media := &recordingMedia{}
	tr := NewPackTransport(media, nil)
	if err := tr.SendStickerPack(context.Background(), "x", bundle); err != nil {
		t.Fatalf("send pack with one missing blob: %v", err)
	}
	if len(media.stickers) != 2 {
		t.Fatalf("sent %d stickers, want 2 (one skipped)", len(media.stickers))
	}
}

func TestPackTransportSendFailureSurfaces(t *testing.T) {
	st := newPackStore(t)
	seedStore(t, st, 2)
	bundle, err := st.BuildBundle(context.Background(), 1)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	defer bundle.Remove()
	media := &recordingMedia{err: errors.New("socket down")}
	tr := NewPackTransport(media, nil)
	if err := tr.SendStickerPack(context.Background(), "x", bundle); err == nil {
		t.Fatal("send failure swallowed")
	}
}

func TestPackTransportHonorsCancellation(t *testing.T) {
	st := newPackStore(t)
	seedStore(t, st, 2)
	bundle, err := st.BuildBundle(context.Background(), 1)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	defer bundle.Remove()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tr := NewPackTransport(&recordingMedia{}, nil)
	if err := tr.SendStickerPack(ctx, "x", bundle); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled send err = %v, want context.Canceled", err)
	}
}

func TestCaptureStickerNilStoreIsNoop(t *testing.T) {
	if err := CaptureSticker(context.Background(), nil, []byte("RIFFxxxxWEBP"), "🦏"); err != nil {
		t.Errorf("nil store capture err = %v", err)
	}
	if err := CaptureSticker(context.Background(), nil, nil, "🦏"); err != nil {
		t.Errorf("nil bytes capture err = %v", err)
	}
}

// removeBlob deletes a cached blob by hash; the transport test only needs the
// file gone, and the cache dir is a plain temp dir.
func removeBlob(st *packStoreTracker, hash string) error {
	return os.Remove(filepath.Join(st.dir, "blobs", hash+".webp"))
}
