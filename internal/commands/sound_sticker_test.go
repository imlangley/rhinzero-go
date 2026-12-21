package commands

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/media/sticker"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

type soundMediaFake struct {
	baseMediaFake
	webp, opus, waveform []byte
	duration             uint32
	chat, quote          string
	calls                int
	err                  error
}

func (f *soundMediaFake) SendSoundSticker(ctx context.Context, chat, quote string, webp, opus []byte, ms uint32, waveform []byte) error {
	f.calls++
	f.chat, f.quote = chat, quote
	f.webp, f.opus, f.waveform, f.duration = webp, opus, waveform, ms
	if f.err == nil {
		dispatch.RecordEffect(ctx)
	}
	return f.err
}

func TestSoundStickerAliases(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := registerMakerCommands(reg, &Deps{}); err != nil {
		t.Fatal(err)
	}
	router := reg.Freeze()
	for _, alias := range []string{"soundsticker", "sndsticker", "sndstik", "stikersuara", "ss", "sa", "stikeraudio", "audiosticker", "soundstiker"} {
		route, ok := router.Lookup(alias)
		if !ok || route.Spec.Name != "soundsticker" || route.Spec.Category != "maker" {
			t.Fatalf("route %s = %+v/%v", alias, route, ok)
		}
	}
}

func TestSoundStickerUsageDoesNotDownloadOrSend(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kind   ingest.MediaKind
		quoted *ingest.QuotedMessage
		media  MediaMessenger
		mime   string
	}{
		{"missing", ingest.MediaNone, nil, &soundMediaFake{}, ""},
		{"image", ingest.MediaImage, nil, &soundMediaFake{}, ""},
		{"audio", ingest.MediaAudio, nil, &soundMediaFake{}, ""},
		{"quoted-image-wins", ingest.MediaVideo, &ingest.QuotedMessage{Media: ingest.MediaInfo{Kind: ingest.MediaImage}}, &soundMediaFake{}, ""},
		{"missing-capability", ingest.MediaVideo, nil, &plainMediaFake{}, ""},
		{"missing-adapter", ingest.MediaVideo, nil, nil, ""},
		{"wrong-downloaded-kind", ingest.MediaVideo, nil, &soundMediaFake{}, "image/png"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			d := &Deps{Media: tc.media, DownloadMedia: func(context.Context, ingest.Envelope) ([]byte, string, error) {
				calls++
				return []byte("not-video"), tc.mime, nil
			}}
			cc := &dispatch.CommandContext{Envelope: converterEnvelope("ss", tc.kind, tc.quoted, "")}
			err := d.soundStickerCmd()(context.Background(), cc)
			var usage *dispatch.UsageError
			wantCalls := 0
			if tc.mime != "" {
				wantCalls = 1
			}
			if !errors.As(err, &usage) || usage.Message == "" || cc.MediaFailed() || calls != wantCalls {
				t.Fatalf("err=%v failed=%v downloads=%d", err, cc.MediaFailed(), calls)
			}
			if f, ok := tc.media.(*soundMediaFake); ok && f.calls != 0 {
				t.Fatal("usage sent media")
			}
		})
	}
	d := &Deps{Media: &soundMediaFake{}}
	cc := &dispatch.CommandContext{Envelope: converterEnvelope("ss", ingest.MediaVideo, nil, "")}
	var usage *dispatch.UsageError
	if err := d.soundStickerCmd()(context.Background(), cc); !errors.As(err, &usage) {
		t.Fatalf("missing download = %v", err)
	}
}

func soundVideoFixture(t *testing.T, seconds float64, audio bool) []byte {
	t.Helper()
	r := ffmpeg.NewRunner()
	if !r.Available() {
		t.Skip("FFmpeg unavailable: real sound conversion not exercised")
	}
	file := filepath.Join(t.TempDir(), "video.mp4")
	args := []string{"-hide_banner", "-nostdin", "-y", "-loglevel", "error", "-f", "lavfi", "-i", fmt.Sprintf("testsrc=size=64x48:rate=10:duration=%g", seconds)}
	if audio {
		args = append(args, "-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:duration=%g", seconds), "-c:a", "aac")
	}
	args = append(args, "-c:v", "libx264", "-pix_fmt", "yuv420p", "-threads", "2", "-f", "mp4", file)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, r.Bin, args...).CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v: %s", err, out)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestSoundStickerRealOpusDuration(t *testing.T) {
	for _, seconds := range []float64{0.5, 2, 11} {
		video := soundVideoFixture(t, seconds, true)
		opus, err := soundTranscode(context.Background(), video, []string{"-map", "0:a:0", "-vn", "-t", "10", "-c:a", "libopus", "-ac", "1", "-ar", "48000", "-f", "ogg"}, ffmpeg.MaxConvertOutputBytes)
		if err != nil {
			t.Fatal(err)
		}
		pcm, err := soundTranscode(context.Background(), opus, []string{"-ac", "1", "-ar", "16000", "-f", "s16le"}, 10*16000*2)
		if err != nil {
			t.Fatal(err)
		}
		ms := uint32((len(pcm)/2*1000 + 15999) / 16000)
		want := uint32(min(seconds, 10) * 1000)
		if ms < want-100 || ms > want+100 || ms > 10000 {
			t.Fatalf("%gs input gives %dms, want≈%dms", seconds, ms, want)
		}
	}
}

// TestEncodeSoundOpusTrimsToSeconds proves the Opus helper trims to the exact
// requested seconds, which is what keeps a shortened ladder's audio in sync.
func TestEncodeSoundOpusTrimsToSeconds(t *testing.T) {
	video := soundVideoFixture(t, 11, true)
	for _, seconds := range []int{4, 10} {
		opus, err := encodeSoundOpus(context.Background(), video, seconds)
		if err != nil {
			t.Fatalf("%ds: %v", seconds, err)
		}
		if !bytes.HasPrefix(opus, []byte("OggS")) || !bytes.Contains(opus, []byte("OpusHead")) {
			t.Fatalf("%ds: output is not Opus/ogg", seconds)
		}
		pcm, err := soundTranscode(context.Background(), opus, []string{"-map", "0:a:0", "-vn", "-ac", "1", "-ar", "16000", "-f", "s16le"}, maxSoundStickerPCM+2*16000)
		if err != nil {
			t.Fatalf("%ds decode: %v", seconds, err)
		}
		ms := uint32((len(pcm)/2*1000 + 15999) / 16000)
		want := uint32(seconds * 1000)
		if ms < want-100 || ms > want+100 {
			t.Fatalf("encodeSoundOpus(%d) decoded %dms, want ≈%dms", seconds, ms, want)
		}
	}
}

// TestEncodeSoundOpusRejectsNoAudio proves the cheap first step: a video with no
// audio fails at Opus extraction with the typed no-audio sentinel, before the
// sticker ladder runs.
func TestEncodeSoundOpusRejectsNoAudio(t *testing.T) {
	video := soundVideoFixture(t, 1, false)
	if _, err := encodeSoundOpus(context.Background(), video, 10); !errors.Is(err, errSoundNoAudio) {
		t.Fatalf("no-audio error = %v, want errSoundNoAudio", err)
	}
}

// pinterestSoundFixture is a public Pinterest clip (63,314 bytes) whose AAC
// track starts at a -3040-sample priming offset (initial_padding 3040). Its
// Ogg/Opus extraction used to write wrapped granule positions, so the PCM
// decode produced an empty file and .audiosticker failed generically.
func pinterestSoundFixture(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "pinterest-negative-granule.mp4"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return data
}

// TestSoundStickerNegativeGranuleSource proves the exact production failure
// (quoted Pinterest mp4 with negative AAC priming) now yields a real sound
// sticker whose Opus track decodes.
func TestSoundStickerNegativeGranuleSource(t *testing.T) {
	if !ffmpeg.NewRunner().Available() {
		t.Skip("FFmpeg unavailable: real sound conversion not exercised")
	}
	media := &soundMediaFake{}
	d := &Deps{Media: media, DownloadMedia: fixtureDownloader(pinterestSoundFixture(t), "video/mp4")}
	cc := &dispatch.CommandContext{Envelope: converterEnvelope("audiosticker", ingest.MediaNone,
		&ingest.QuotedMessage{Media: ingest.MediaInfo{Kind: ingest.MediaVideo}}, "")}
	if err := d.soundStickerCmd()(context.Background(), cc); err != nil {
		t.Fatalf("quoted pinterest video: %v", err)
	}
	if media.calls != 1 || len(media.webp) == 0 || len(media.opus) == 0 || len(media.waveform) != 64 {
		t.Fatalf("send = calls %d webp %d opus %d waveform %d",
			media.calls, len(media.webp), len(media.opus), len(media.waveform))
	}
	if !bytes.HasPrefix(media.opus, []byte("OggS")) || !bytes.Contains(media.opus, []byte("OpusHead")) {
		t.Fatal("sent audio is not Opus/ogg")
	}
	if media.duration == 0 || media.duration > 10000 {
		t.Fatalf("duration = %dms, want 1..10000", media.duration)
	}
	// The sent track itself must decode; the old granule bug produced an Ogg
	// the demuxer rejected packet by packet.
	pcm, err := soundTranscode(context.Background(), media.opus,
		[]string{"-map", "0:a:0", "-vn", "-ac", "1", "-ar", "16000", "-f", "s16le"}, maxSoundStickerPCM+2*16000)
	if err != nil || len(pcm) == 0 {
		t.Fatalf("sent opus does not decode: %v (%d bytes)", err, len(pcm))
	}
}

func TestSoundStickerRealConversionDurationAndSend(t *testing.T) {
	for _, seconds := range []float64{0.5, 2, 11} {
		t.Run(fmt.Sprint(seconds), func(t *testing.T) {
			video := soundVideoFixture(t, seconds, true)
			media := &soundMediaFake{}
			d := &Deps{Media: media, DownloadMedia: fixtureDownloader(video, "video/mp4")}
			cc := &dispatch.CommandContext{Envelope: converterEnvelope("ss", ingest.MediaNone, &ingest.QuotedMessage{Media: ingest.MediaInfo{Kind: ingest.MediaVideo}}, "")}
			if err := d.soundStickerCmd()(context.Background(), cc); err != nil {
				t.Fatal(err)
			}
			want := uint32(min(seconds, 10) * 1000)
			if media.calls != 1 || media.chat != cc.Envelope.ChatJID || media.quote != cc.Envelope.MessageID || media.duration < want-100 || media.duration > want+100 || media.duration > 10000 || len(media.waveform) != 64 {
				t.Fatalf("send calls=%d duration=%d want≈%d waveform=%d", media.calls, media.duration, want, len(media.waveform))
			}
			if !bytes.HasPrefix(media.opus, []byte("OggS")) || !bytes.Contains(media.opus, []byte("OpusHead")) || len(media.webp) > ffmpeg.MaxStickerBytes {
				t.Fatal("output is not calibrated Opus/WebP")
			}
			frames, animationMS := 0, uint32(0)
			for off := 12; off+8 <= len(media.webp); {
				n := int(binary.LittleEndian.Uint32(media.webp[off+4 : off+8]))
				if off+8+n > len(media.webp) {
					t.Fatal("truncated output WebP")
				}
				if string(media.webp[off:off+4]) == "ANMF" {
					if n < 24 {
						t.Fatal("empty animation frame")
					}
					p := off + 8
					animationMS += uint32(media.webp[p+12]) | uint32(media.webp[p+13])<<8 | uint32(media.webp[p+14])<<16
					frames++
				}
				off += 8 + n + n%2
			}
			if frames == 0 || animationMS == 0 || animationMS > 10000 {
				t.Fatalf("animation frames=%d duration=%d", frames, animationMS)
			}
			// The Opus track and the animation must be the same length; a mismatch
			// is the bug a shortened ladder would introduce if the audio were not
			// re-cut to the used duration.
			if diff := int64(animationMS) - int64(media.duration); diff < -200 || diff > 200 {
				t.Fatalf("opus duration %dms != webp animation %dms", media.duration, animationMS)
			}
			meta, err := sticker.ExtractMetadata(media.webp)
			if err != nil || meta.PackName != "『 R 』" || meta.Publisher != "『 R 』" {
				t.Fatalf("metadata=%+v err=%v", meta, err)
			}
			if cc.MediaFailed() {
				t.Fatal("success marked failed")
			}
		})
	}
}

func TestSoundStickerRealFailures(t *testing.T) {
	cause := errors.New("download failed")
	media := &soundMediaFake{}
	d := &Deps{Media: media, DownloadMedia: func(context.Context, ingest.Envelope) ([]byte, string, error) { return nil, "", cause }}
	cc := &dispatch.CommandContext{Envelope: converterEnvelope("ss", ingest.MediaVideo, nil, "")}
	if err := d.soundStickerCmd()(context.Background(), cc); !errors.Is(err, cause) || !cc.MediaFailed() {
		t.Fatalf("download=%v failed=%v", err, cc.MediaFailed())
	}
	// A spoofed/non-media payload is bad input now: content is sniffed, so the
	// declared video MIME cannot push garbage into the encoder. One usage
	// outcome, no charge, no send.
	d.DownloadMedia = fixtureDownloader([]byte("malformed video"), "video/mp4")
	cc = &dispatch.CommandContext{Envelope: converterEnvelope("ss", ingest.MediaVideo, nil, "")}
	var usage *dispatch.UsageError
	if err := d.soundStickerCmd()(context.Background(), cc); !errors.As(err, &usage) || cc.MediaFailed() || media.calls != 0 {
		t.Fatalf("spoofed video=%v failed=%v calls=%d", err, cc.MediaFailed(), media.calls)
	}
	// Operator decision (2026-12-13): a real video with no audio track is a
	// clear no-work outcome with a reason, not the generic failure line. The
	// bytes are fine; the source simply cannot become a sound sticker.
	d.DownloadMedia = fixtureDownloader(soundVideoFixture(t, 1, false), "video/mp4")
	cc = &dispatch.CommandContext{Envelope: converterEnvelope("ss", ingest.MediaVideo, nil, "")}
	if err := d.soundStickerCmd()(context.Background(), cc); !errors.As(err, &usage) ||
		!strings.Contains(strings.ToLower(usage.Message), "suara") || cc.MediaFailed() || media.calls != 0 {
		t.Fatalf("no-audio video=%v failed=%v calls=%d", err, cc.MediaFailed(), media.calls)
	}
	media.err = errors.New("send failed")
	d.DownloadMedia = fixtureDownloader(soundVideoFixture(t, 1, true), "video/mp4")
	cc = &dispatch.CommandContext{Envelope: converterEnvelope("ss", ingest.MediaVideo, nil, "")}
	if err := d.soundStickerCmd()(context.Background(), cc); !errors.Is(err, media.err) || !cc.MediaFailed() || media.calls != 1 {
		t.Fatalf("send=%v failed=%v calls=%d", err, cc.MediaFailed(), media.calls)
	}
}

func TestSoundStickerUsageFullRefund(t *testing.T) {
	for _, kind := range []ingest.MediaKind{ingest.MediaNone, ingest.MediaImage} {
		h := newUsageHarness(t)
		h.fund(t, 100)
		media := &soundMediaFake{}
		h.deps.Media = media
		calls := 0
		h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
			calls++
			return nil, "", errors.New("must not download")
		}
		if result := h.dispatch(t, "sound-usage", "ss", kind, ""); result != dispatch.ResultOK {
			t.Fatalf("usage result = %v", result)
		}
		if h.balance(t) != 100 || h.commandCount(t) != 0 || h.msgr.replies.Load() != 1 || calls != 0 || media.calls != 0 {
			t.Fatalf("usage not fully refunded: balance=%d count=%d replies=%d downloads=%d sends=%d", h.balance(t), h.commandCount(t), h.msgr.replies.Load(), calls, media.calls)
		}
		if h.ledgerRows(t) == 0 {
			t.Fatal("no paid reservation/refund was exercised")
		}
	}
}

func TestSoundWaveform(t *testing.T) {
	pcm := make([]byte, 128)
	binary.LittleEndian.PutUint16(pcm, 0x8000) // abs(-32768) must not overflow.
	binary.LittleEndian.PutUint16(pcm[2:], 16384)
	bars := soundWaveform(pcm)
	if len(bars) != 64 || bars[0] != 100 || bars[1] != 50 || bars[63] != 0 {
		t.Fatalf("waveform=%v", bars)
	}
	if bars := soundWaveform(nil); !bytes.Equal(bars, make([]byte, 64)) {
		t.Fatalf("silence=%v", bars)
	}
}

func TestClampSoundStickerPCM(t *testing.T) {
	over := make([]byte, maxSoundStickerPCM+16)
	if got := clampSoundStickerPCM(over); len(got) != maxSoundStickerPCM {
		t.Fatalf("over-length PCM = %d, want %d", len(got), maxSoundStickerPCM)
	}
	exact := make([]byte, maxSoundStickerPCM)
	if got := clampSoundStickerPCM(exact); len(got) != maxSoundStickerPCM {
		t.Fatalf("exact-length PCM = %d, want %d", len(got), maxSoundStickerPCM)
	}
	short := make([]byte, 16000)
	if got := clampSoundStickerPCM(short); len(got) != len(short) {
		t.Fatalf("short PCM = %d, want %d", len(got), len(short))
	}
}

// TestSoundStickerFakeFFmpeg is the re-exec helper the wrapper runs as ffmpeg.
// It records its argv, fails every non-WebP call (a video with no audio), and
// flags any WebP call so the ordering test can prove it never ran.
func TestSoundStickerFakeFFmpeg(t *testing.T) {
	if os.Getenv("SOUND_FAKE_HELPER") != "1" {
		t.Skip("helper process only")
	}
	var ffargs []string
	for i, a := range os.Args {
		if a == "--" {
			ffargs = os.Args[i+1:]
			break
		}
	}
	if p := os.Getenv("SOUND_FAKE_ARGV"); p != "" {
		_ = os.WriteFile(p, []byte(strings.Join(ffargs, " ")), 0o600)
	}
	for _, a := range ffargs {
		if a == "libwebp" {
			if p := os.Getenv("SOUND_FAKE_WEBP_MARKER"); p != "" {
				_ = os.WriteFile(p, []byte("called"), 0o600)
			}
			os.Exit(0)
		}
	}
	os.Exit(1)
}

// soundFakeFFmpeg writes the per-OS launcher that re-executes the test binary as
// a fake ffmpeg, forwarding argv and environment.
func soundFakeFFmpeg(t *testing.T, dir string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		p := filepath.Join(dir, "fake-ffmpeg.bat")
		script := "@echo off\r\n\"%SOUND_FAKE_BIN%\" -test.run=TestSoundStickerFakeFFmpeg -- %*\r\n"
		if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
			t.Fatalf("write fake ffmpeg: %v", err)
		}
		return p
	}
	p := filepath.Join(dir, "fake-ffmpeg.sh")
	script := "#!/bin/sh\nexec \"$SOUND_FAKE_BIN\" -test.run=TestSoundStickerFakeFFmpeg -- \"$@\"\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake ffmpeg: %v", err)
	}
	return p
}

// TestSoundStickerRejectsNoAudioBeforeLadder is the durable ordering guard: a
// silent video must fail at the Opus extraction without ever invoking the WebP
// ladder, so the cheap rejection cannot regress to ladder-first.
func TestSoundStickerRejectsNoAudioBeforeLadder(t *testing.T) {
	dir := t.TempDir()
	argvLog := filepath.Join(dir, "argv.log")
	marker := filepath.Join(dir, "webp.called")
	t.Setenv("SOUND_FAKE_BIN", os.Args[0])
	t.Setenv("SOUND_FAKE_HELPER", "1")
	t.Setenv("SOUND_FAKE_ARGV", argvLog)
	t.Setenv("SOUND_FAKE_WEBP_MARKER", marker)
	t.Setenv("FFMPEG_BINARY", soundFakeFFmpeg(t, dir))

	_, _, _, _, err := makeSoundSticker(context.Background(), []byte("video-bytes"), sticker.Metadata{PackName: "『 R 』", Publisher: "『 R 』"})
	if err == nil {
		t.Fatal("a video with no audio must fail")
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatal("the WebP ladder ran before the audio check")
	}
	raw, readErr := os.ReadFile(argvLog)
	if readErr != nil {
		t.Fatalf("read argv log: %v", readErr)
	}
	args := string(raw)
	if !strings.Contains(args, "libopus") {
		t.Fatalf("Opus extraction did not run first: %q", args)
	}
	if strings.Contains(args, "libwebp") {
		t.Fatalf("the WebP ladder ran despite no audio: %q", args)
	}
}
