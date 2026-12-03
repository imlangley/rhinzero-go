package wa

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

func stickerFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "media", "sticker", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// appendJUNK grows a valid WebP past a byte budget without touching its image
// or animation chunks, so the size gate is exercised on a decodable file.
func appendJUNK(t *testing.T, data []byte, size int) []byte {
	t.Helper()
	out := append([]byte{}, data...)
	chunk := make([]byte, 8+size)
	copy(chunk, "JUNK")
	binary.LittleEndian.PutUint32(chunk[4:8], uint32(size))
	out = append(out, chunk...)
	binary.LittleEndian.PutUint32(out[4:8], uint32(len(out)-8))
	return out
}

func prepareSticker(t *testing.T, data []byte) *waE2E.StickerMessage {
	t.Helper()
	msg, err := prepareMedia(context.Background(), MediaSpec{
		Kind: MediaKindSticker, Data: data, MimeType: "image/webp",
		Quote: &ReplyKey{RemoteJID: "123@s.whatsapp.net", ID: "quote"},
	}, func(_ context.Context, data []byte, kind whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
		if kind != whatsmeow.MediaImage {
			t.Fatalf("upload kind = %s, want image", kind)
		}
		return whatsmeow.UploadResponse{URL: "https://sticker", DirectPath: "/sticker", FileLength: uint64(len(data))}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return msg.GetStickerMessage()
}

func TestStaticStickerProtoDeclaresCanvas(t *testing.T) {
	sm := prepareSticker(t, stickerFixture(t, "fixtures-vp8.webp"))
	if sm.GetWidth() == 0 || sm.GetHeight() == 0 {
		t.Fatalf("canvas missing: %dx%d", sm.GetWidth(), sm.GetHeight())
	}
	if sm.GetIsAnimated() {
		t.Fatal("static sticker declared animated")
	}
}

func TestAnimatedStickerProtoDeclaresAnimation(t *testing.T) {
	sm := prepareSticker(t, stickerFixture(t, "fixtures-animated.webp"))
	if !sm.GetIsAnimated() || sm.GetWidth() == 0 || sm.GetHeight() == 0 {
		t.Fatalf("animation/canvas missing: animated=%v %dx%d", sm.GetIsAnimated(), sm.GetWidth(), sm.GetHeight())
	}
}

func TestStaticStickerRejectsOverPublishedBudget(t *testing.T) {
	big := appendJUNK(t, stickerFixture(t, "fixtures-vp8.webp"), 100*1024)
	if _, err := prepareMedia(context.Background(), MediaSpec{Kind: MediaKindSticker, Data: big, MimeType: "image/webp"},
		func(context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
			t.Fatal("oversize static sticker reached upload")
			return whatsmeow.UploadResponse{}, nil
		}); err == nil {
		t.Fatal("oversize static sticker accepted")
	}
}

func TestAnimatedStickerRejectsOverPublishedBudget(t *testing.T) {
	big := appendJUNK(t, stickerFixture(t, "fixtures-animated.webp"), 500*1024)
	if _, err := prepareMedia(context.Background(), MediaSpec{Kind: MediaKindSticker, Data: big, MimeType: "image/webp"},
		func(context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
			t.Fatal("oversize animated sticker reached upload")
			return whatsmeow.UploadResponse{}, nil
		}); err == nil {
		t.Fatal("oversize animated sticker accepted")
	}
}

func TestStickerRejectsNonWebPBytes(t *testing.T) {
	if _, err := prepareMedia(context.Background(), MediaSpec{Kind: MediaKindSticker, Data: []byte("not a webp"), MimeType: "image/webp"},
		func(context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
			t.Fatal("non-WebP sticker reached upload")
			return whatsmeow.UploadResponse{}, nil
		}); err == nil {
		t.Fatal("non-WebP sticker accepted")
	}
}
