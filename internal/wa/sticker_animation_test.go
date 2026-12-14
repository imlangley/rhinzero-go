// sticker_animation_test.go - the ANMF duration/canvas contract every animated
// sticker shares: 10 s inclusive, 512 px canvas, numbers in the refusal. The
// fixtures are structural only (no frame pixels), so no big sample is needed.
package wa

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow"
)

// animatedStickerFixture builds an exact animated WebP: a side×side VP8X canvas
// with the animation flag, one ANIM chunk, and one 24-byte ANMF per duration.
// The send path's strict walker never decodes frame pixels.
func animatedStickerFixture(side int, frameMS ...uint32) []byte {
	vp8x := make([]byte, 10)
	vp8x[0] = 0x02 // animation flag
	for i := 0; i < 2; i++ {
		v := side - 1
		vp8x[4+i*3], vp8x[5+i*3], vp8x[6+i*3] = byte(v), byte(v>>8), byte(v>>16)
	}
	chunks := [][]byte{waTestChunk("VP8X", vp8x), waTestChunk("ANIM", make([]byte, 6))}
	for _, ms := range frameMS {
		anmf := make([]byte, 24)
		anmf[12], anmf[13], anmf[14] = byte(ms), byte(ms>>8), byte(ms>>16)
		chunks = append(chunks, waTestChunk("ANMF", anmf))
	}
	return waTestWebP(chunks...)
}

func prepareStickerWithFake(t *testing.T, data []byte) (calls int, err error) {
	t.Helper()
	up := &fakeUpload{resp: whatsmeow.UploadResponse{URL: "https://sticker", FileLength: uint64(len(data))}}
	_, err = prepareMedia(context.Background(), MediaSpec{Kind: MediaKindSticker, Data: data, MimeType: "image/webp"}, up.fn)
	return up.calls, err
}

func TestPrepareMediaStickerAnimationDuration(t *testing.T) {
	// 5000 + 5000 = exactly 10 s, the inclusive ceiling.
	if calls, err := prepareStickerWithFake(t, animatedStickerFixture(512, 5000, 5000)); err != nil || calls != 1 {
		t.Fatalf("10 s animation = %v, uploads=%d; want accepted", err, calls)
	}
	// 5000 + 5001 = one millisecond over.
	calls, err := prepareStickerWithFake(t, animatedStickerFixture(512, 5000, 5001))
	if err == nil || calls != 0 {
		t.Fatalf("10001 ms animation = %v, uploads=%d; want refused before upload", err, calls)
	}
	for _, want := range []string{"10001", "10000"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("duration error %q missing %q", err, want)
		}
	}
}

func TestPrepareMediaStickerCanvasNumbers(t *testing.T) {
	// Legacy canvases at or under 512 stay accepted.
	if calls, err := prepareStickerWithFake(t, animatedStickerFixture(100, 100)); err != nil || calls != 1 {
		t.Fatalf("100 px canvas = %v, uploads=%d; want accepted", err, calls)
	}
	calls, err := prepareStickerWithFake(t, animatedStickerFixture(513, 100))
	if err == nil || calls != 0 {
		t.Fatalf("513 px canvas = %v, uploads=%d; want refused before upload", err, calls)
	}
	for _, want := range []string{"513", "512"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("canvas error %q missing %q", err, want)
		}
	}
}

func TestPrepareMediaRejectsAnimationWithoutFrames(t *testing.T) {
	calls, err := prepareStickerWithFake(t, animatedStickerFixture(512))
	if err == nil || calls != 0 {
		t.Fatalf("ANIM without ANMF = %v, uploads=%d; want refused before upload", err, calls)
	}
}

// The sound path's bound comes from the ANMF walk too, not only the caller's
// declared DurationMS.
func TestPrepareMediaSoundStickerAnimationDuration(t *testing.T) {
	spec := soundSpec(t)
	spec.Sound.DurationMS = 200
	spec.Data = animatedStickerFixture(512, 10001)
	up := &fakeUpload{}
	if _, err := prepareMedia(context.Background(), spec, up.fn); err == nil || up.calls != 0 {
		t.Fatalf("10001 ms sound animation = %v, uploads=%d; want refused before upload", err, up.calls)
	}
	spec.Data = animatedStickerFixture(512, 10000)
	up = &fakeUpload{}
	if _, err := prepareMedia(context.Background(), spec, up.fn); err != nil || up.calls == 0 {
		t.Fatalf("10000 ms sound animation = %v; want accepted", err)
	}
}

// The Opus clip cap agrees with the pack store's capture cap: a 2 MiB+1 clip
// could be sent but never captured into a pack, so it is refused here.
func TestPrepareMediaSoundStickerAudioCap(t *testing.T) {
	spec := soundSpec(t)
	audio := make([]byte, maxSoundStickerAudioBytes+1)
	copy(audio, "OggS\x00")
	copy(audio[28:], "OpusHead")
	spec.Sound.Data = audio
	up := &fakeUpload{}
	_, err := prepareMedia(context.Background(), spec, up.fn)
	if err == nil || up.calls != 0 {
		t.Fatalf("2 MiB+1 sound clip = %v, uploads=%d; want refused before upload", err, up.calls)
	}
	if !bytes.Contains([]byte(err.Error()), []byte("2097153")) {
		t.Fatalf("audio cap error %q lacks the real size", err)
	}
}
