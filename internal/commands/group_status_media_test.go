package commands

import (
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/sticker"
)

// ── synthetic ISO-BMFF helpers ─────────────────────────────────────────────

func statusTestBox(typ string, payload []byte) []byte {
	out := make([]byte, 8, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(8+len(payload)))
	copy(out[4:8], typ)
	return append(out, payload...)
}

func statusTestMVHD(version byte, timescale uint32, duration uint64) []byte {
	body := []byte{version, 0, 0, 0} // version + flags
	if version == 1 {
		body = append(body, make([]byte, 16)...) // creation + modification
		body = binary.BigEndian.AppendUint32(body, timescale)
		body = binary.BigEndian.AppendUint64(body, duration)
	} else {
		body = append(body, make([]byte, 8)...)
		body = binary.BigEndian.AppendUint32(body, timescale)
		body = binary.BigEndian.AppendUint32(body, uint32(duration))
	}
	return statusTestBox("mvhd", body)
}

// statusTestMP4 builds a minimal MP4 whose movie header declares seconds. moov
// sits AFTER mdat unless moovFirst, matching both faststart and plain files.
func statusTestMP4(version byte, seconds float64, moovFirst bool) []byte {
	const timescale = 1000
	moov := statusTestBox("moov", statusTestMVHD(version, timescale, uint64(seconds*timescale)))
	ftyp := statusTestBox("ftyp", []byte("isom\x00\x00\x02\x00isomiso2"))
	mdat := statusTestBox("mdat", make([]byte, 16))
	if moovFirst {
		return append(append(ftyp, moov...), mdat...)
	}
	return append(append(ftyp, mdat...), moov...)
}

// statusTestAnimatedWebP builds a structurally complete animated WebP (VP8X with
// the animation flag, ANIM, one realistic 24-byte ANMF frame carrying frameMS) so
// the real container checks - canvas and frame duration - are exercised. A real
// ANMF is x(3) y(3) w-1(3) h-1(3) duration(3) flags(1) plus frame data.
func statusTestAnimatedWebP(t *testing.T, frameMS uint32) []byte {
	t.Helper()
	const side = sticker.MaxSide
	canvas := uint32(side - 1)
	extent := []byte{byte(canvas), byte(canvas >> 8), byte(canvas >> 16)}
	vp8x := append([]byte{0x02, 0, 0, 0}, extent...)
	vp8x = append(vp8x, extent...)
	anim := make([]byte, 6)
	frame := make([]byte, 24)
	copy(frame[6:9], extent)  // frame width-1
	copy(frame[9:12], extent) // frame height-1
	frame[12], frame[13], frame[14] = byte(frameMS), byte(frameMS>>8), byte(frameMS>>16)
	body := append([]byte("WEBP"),
		webpTestChunk("VP8X", vp8x)...)
	body = append(body, webpTestChunk("ANIM", anim)...)
	body = append(body, webpTestChunk("ANMF", frame)...)
	out := make([]byte, 8, 8+len(body))
	copy(out, "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(len(body)))
	return append(out, body...)
}

// webpTestAppendChunk appends one chunk and refreshes the RIFF length, so a
// padded container stays structurally valid for the real walkers.
func webpTestAppendChunk(container []byte, fourcc string, data []byte) []byte {
	body := append(append([]byte(nil), container[8:]...), webpTestChunk(fourcc, data)...)
	out := make([]byte, 8, 8+len(body))
	copy(out, "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(len(body)))
	return append(out, body...)
}

func webpTestChunk(fourcc string, data []byte) []byte {
	out := make([]byte, 8, 8+len(data)+1)
	copy(out[0:4], fourcc)
	binary.LittleEndian.PutUint32(out[4:8], uint32(len(data)))
	out = append(out, data...)
	if len(data)%2 == 1 {
		out = append(out, 0)
	}
	return out
}

// ── duration reader ────────────────────────────────────────────────────────

func TestGroupStatusMP4SecondsReadsMovieHeader(t *testing.T) {
	for _, tc := range []struct {
		name   string
		data   []byte
		want   float64
		wantOK bool
	}{
		{"v0-moov-last", statusTestMP4(0, 42, false), 42, true},
		{"v0-moov-first", statusTestMP4(0, 42, true), 42, true},
		{"v1", statusTestMP4(1, 12.5, true), 12.5, true},
		{"not-mp4", []byte("definitely not a video"), 0, false},
		{"empty", nil, 0, false},
		{"truncated-header", statusTestBox("ftyp", nil)[:6], 0, false},
		{"zero-duration", statusTestBox("moov", statusTestMVHD(0, 1000, 0)), 0, false},
		{"zero-timescale", statusTestBox("moov", statusTestMVHD(0, 0, 5000)), 0, false},
		{"no-moov", statusTestBox("mdat", make([]byte, 32)), 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := groupStatusMP4Seconds(tc.data)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if ok && got != tc.want {
				t.Fatalf("seconds = %v, want %v", got, tc.want)
			}
		})
	}
}

// ── video duration guard ───────────────────────────────────────────────────

func TestGroupStatusVideoGuardBoundary(t *testing.T) {
	if limit := media.MaxStatusVideoSeconds; limit != 90 {
		t.Fatalf("MaxStatusVideoSeconds = %d, want the operator-approved 90", limit)
	}
	// 90 s is INCLUSIVE.
	if err := groupStatusVideoGuard(statusTestMP4(0, 90, false), 0); err != nil {
		t.Fatalf("90 s video rejected: %v", err)
	}
	err := groupStatusVideoGuard(statusTestMP4(0, 90.5, false), 0)
	if err == nil {
		t.Fatal("90.5 s video accepted")
	}
	msg := statusUsageMessage(t, err)
	if !strings.Contains(msg, "video aslinya terlalu panjang") || !strings.Contains(msg, "91 detik") || !strings.Contains(msg, "potong jadi maksimal 90 detik") {
		t.Fatalf("hint = %q, want actionable video-duration recovery", msg)
	}
}

// A leaf whose metadata is empty or understates the length must not smuggle a
// long video through: the container's own duration wins.
func TestGroupStatusVideoGuardIgnoresLyingMetadata(t *testing.T) {
	long := statusTestMP4(0, 200, false)
	if err := groupStatusVideoGuard(long, 0); err == nil {
		t.Fatal("empty metadata hid a 200 s video")
	}
	if err := groupStatusVideoGuard(long, 5); err == nil {
		t.Fatal("understated metadata hid a 200 s video")
	}
	// Overstated metadata on a short video is not punished: the measured
	// duration is the truth.
	if err := groupStatusVideoGuard(statusTestMP4(0, 20, false), 300); err != nil {
		t.Fatalf("20 s video rejected on overstated metadata: %v", err)
	}
}

// An unmeasurable container falls back to a VALID declared seconds value; when
// neither the container nor the metadata can prove the length, the video is
// refused with the limit rather than trusted as short.
func TestGroupStatusVideoGuardRejectsUnprovableDuration(t *testing.T) {
	unknown := []byte("opaque payload")
	msg := statusUsageMessage(t, groupStatusVideoGuard(unknown, 0))
	if !strings.Contains(msg, "90") {
		t.Fatalf("unknown-duration hint = %q, want the limit", msg)
	}
	if err := groupStatusVideoGuard(unknown, 90); err != nil {
		t.Fatalf("declared 90 s rejected: %v", err)
	}
	msg = statusUsageMessage(t, groupStatusVideoGuard(unknown, 91))
	if !strings.Contains(msg, "potong jadi maksimal 90 detik") {
		t.Fatalf("declared 91 s hint = %q, want trim recovery", msg)
	}
}

// ── per-kind byte guard ────────────────────────────────────────────────────

func TestGroupStatusMediaGuardStickerCaps(t *testing.T) {
	// A real still WebP passes the delegated sticker guard; zeroed bytes do not.
	if err := groupStatusMediaGuard("sticker", tinyWebPSticker(t), 0); err != nil {
		t.Fatalf("valid still sticker rejected: %v", err)
	}
	err := groupStatusMediaGuard("sticker", make([]byte, sticker.MaxStaticBytes+1), 0)
	if err == nil {
		t.Fatal("static sticker over 100 KiB accepted")
	}
	assertMediaSizeRecovery(t, statusUsageMessage(t, err), uint64(sticker.MaxStaticBytes+1), "stiker aslinya", "kompres", "stiker lain")

	animated := statusTestAnimatedWebP(t, 5000)
	if len(animated) > sticker.MaxAnimatedBytes {
		t.Fatalf("fixture animated webp %d bytes exceeds the animated cap", len(animated))
	}
	if err := groupStatusMediaGuard("sticker", animated, 0); err != nil {
		t.Fatalf("animated sticker under 500 KiB rejected: %v", err)
	}
}

// TestGroupStatusStickerGuardLimits pins the ONE sticker guard: a valid animation
// passes up to the 10 s bound (inclusive) and is refused past it, while the
// animated byte ceiling still applies to a structurally valid animation.
func TestGroupStatusStickerGuardLimits(t *testing.T) {
	if err := GroupStatusStickerGuard(statusTestAnimatedWebP(t, 100)); err != nil {
		t.Fatalf("100 ms animation refused: %v", err)
	}
	if err := GroupStatusStickerGuard(statusTestAnimatedWebP(t, 10000)); err != nil {
		t.Fatalf("10 s animation refused (the bound is inclusive): %v", err)
	}
	msg := statusUsageMessage(t, GroupStatusStickerGuard(statusTestAnimatedWebP(t, 10001)))
	if !strings.Contains(msg, "stiker animasinya terlalu panjang") || !strings.Contains(msg, "potong jadi maksimal 10 detik") {
		t.Fatalf("duration hint = %q, want actionable sticker-duration recovery", msg)
	}
	msg = statusUsageMessage(t, GroupStatusStickerGuard(statusTestAnimatedWebP(t, 0)))
	if !strings.Contains(msg, "ga kebaca") || !strings.Contains(msg, "maksimal 10 detik") {
		t.Fatalf("zero-duration hint = %q, want a readable-duration request", msg)
	}
	// A padded but still structurally valid animation keeps the animated ceiling.
	padded := webpTestAppendChunk(statusTestAnimatedWebP(t, 100), "XTRA", make([]byte, sticker.MaxAnimatedBytes))
	msg = statusUsageMessage(t, GroupStatusStickerGuard(padded))
	assertMediaSizeRecovery(t, msg, uint64(len(padded)), "stiker aslinya", "kegedean", "kompres", "stiker lain")
}

// TestGroupStatusInlineLimits pins the per-kind ceiling mapping without
// allocating a 100 MB fixture: video takes the 100 MB inline cap, image/audio
// the inline image/audio cap (a larger one would be turned into a document by
// the shared prepare path, and a status cannot carry a document), stickers the
// animated ceiling until the bytes prove static.
func TestGroupStatusInlineLimits(t *testing.T) {
	if got := statusInlineLimit("video"); got != int64(media.MaxInlineVideoBytes) {
		t.Fatalf("video limit = %d, want %d", got, int64(media.MaxInlineVideoBytes))
	}
	for _, kind := range []string{"image", "audio"} {
		if got := statusInlineLimit(kind); got != int64(media.MaxInlineImageAudioBytes) {
			t.Fatalf("%s limit = %d, want %d", kind, got, int64(media.MaxInlineImageAudioBytes))
		}
	}
	if got := statusInlineLimit("sticker"); got != int64(media.MaxStickerAnimatedBytes) {
		t.Fatalf("sticker pre-check limit = %d, want the animated ceiling", got)
	}
}

func TestGroupStatusMediaGuardPassesSmallMedia(t *testing.T) {
	for _, kind := range []string{"image", "audio"} {
		if err := groupStatusMediaGuard(kind, []byte("small"), 0); err != nil {
			t.Fatalf("%q small payload rejected: %v", kind, err)
		}
	}
	// A video needs a provable length: a small payload with real metadata passes.
	if err := groupStatusMediaGuard("video", []byte("small"), 30); err != nil {
		t.Fatalf("small video with declared 30 s rejected: %v", err)
	}
	if err := groupStatusMediaGuard("", []byte("small"), 0); err != nil {
		t.Fatalf("text status rejected: %v", err)
	}
}

// statusUsageMessage asserts err is a user-facing *dispatch.UsageError and
// returns its message (the dispatcher sends exactly this and refunds).
func statusUsageMessage(t *testing.T, err error) string {
	t.Helper()
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("err = %v (%T), want a *dispatch.UsageError", err, err)
	}
	if strings.TrimSpace(usage.Message) == "" {
		t.Fatal("usage error carries no message")
	}
	return usage.Message
}
