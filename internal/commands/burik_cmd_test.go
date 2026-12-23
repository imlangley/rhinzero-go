// burik_cmd_test.go — command-layer parity for .burik/.burikan/.blur.
//
// Routing and no-work decisions are proven without any external process: the
// resolved kind picks the ffmpeg target (image/sticker/animated -> JPEG,
// video/gif -> MP4, audio/voice including reaction -> MP3), an unsupported kind
// / missing adapter / missing MP3-mime capability is a *dispatch.UsageError with
// no download and no send, and ffmpeg.ErrBurikInput joins the shared usage hint
// while preserving its cause. v1 has no Opus/PTT burik route, so none is tested.
//
// The real pixel/video/audio pipeline is gated behind BURIK_INTEGRATION=1 so
// ordinary test runs stay offline; the VPS/parent lane owns actual ffmpeg.
package commands

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// ── routing / registration ─────────────────────────────────────────────────

func TestBurikRegistrationAliases(t *testing.T) {
	reg := dispatch.NewRegistry()
	deps := &Deps{Media: &converterMediaFake{}}
	if err := registerMakerCommands(reg, deps); err != nil {
		t.Fatalf("registerMakerCommands: %v", err)
	}
	router := reg.Freeze()
	for _, alias := range []string{"burik", "burikan", "blur"} {
		route, ok := router.Lookup(alias)
		if !ok {
			t.Fatalf("alias %q missing", alias)
		}
		if route.Name() != "burik" {
			t.Fatalf("alias %q -> %q, want burik", alias, route.Name())
		}
	}
}

func TestBurikPlanTargets(t *testing.T) {
	cases := []struct {
		name     string
		kind     ingest.MediaKind
		reaction bool
		want     ffmpeg.Format
		wantOK   bool
	}{
		{"image", ingest.MediaImage, false, ffmpeg.FormatJPEG, true},
		{"sticker", ingest.MediaSticker, false, ffmpeg.FormatJPEG, true},
		{"animated-sticker", ingest.MediaAnimatedSticker, false, ffmpeg.FormatJPEG, true},
		{"video", ingest.MediaVideo, false, ffmpeg.FormatMP4, true},
		{"gif", ingest.MediaGif, false, ffmpeg.FormatMP4, true},
		{"audio", ingest.MediaAudio, false, ffmpeg.FormatMP3, true},
		{"voice-reply", ingest.MediaVoiceNote, false, ffmpeg.FormatMP3, true},
		// v1 reaction mtype is normalized audio, never "ptt": even a reaction on
		// a voice note stays MP3 (no Opus/PTT branch).
		{"voice-reaction", ingest.MediaVoiceNote, true, ffmpeg.FormatMP3, true},
		{"document", ingest.MediaDocument, false, "", false},
		{"none", ingest.MediaNone, false, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := ingest.Envelope{Kind: ingest.KindMessage, Media: ingest.MediaInfo{Kind: tc.kind}}
			if tc.reaction {
				env.Kind = ingest.KindReaction
				env.Quoted = &ingest.QuotedMessage{Media: ingest.MediaInfo{Kind: tc.kind}}
			}
			got, ok := burikPlan(env)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("burikPlan = (%q,%v), want (%q,%v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

// ── no-work → UsageError, no download, no send ─────────────────────────────

func TestBurikNoWorkOutcomes(t *testing.T) {
	cases := []struct {
		name     string
		kind     ingest.MediaKind
		media    MediaMessenger
		wantSub  string
		wantNoDL bool
	}{
		{
			name: "unsupported-document", kind: ingest.MediaDocument,
			media: &converterMediaFake{}, wantSub: "gambar", wantNoDL: true,
		},
		{
			name: "nil-adapter", kind: ingest.MediaImage,
			media: nil, wantSub: "balas gambar", wantNoDL: true,
		},
		{
			name: "mp3-without-mime-verb", kind: ingest.MediaAudio,
			media: &plainMediaFake{}, wantSub: "mp3", wantNoDL: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			downloads := 0
			d := &Deps{Media: tc.media, DownloadMedia: func(context.Context, ingest.Envelope) ([]byte, string, error) {
				downloads++
				return []byte("payload"), "application/octet-stream", nil
			}}
			env := burikEnvelope("burik", tc.kind)
			cc := &dispatch.CommandContext{Envelope: env}

			err := d.burikCmd()(context.Background(), cc)
			var ue *dispatch.UsageError
			if !errors.As(err, &ue) {
				t.Fatalf("err = %v, want *dispatch.UsageError", err)
			}
			if ue.Message == "" || !containsFold(ue.Message, tc.wantSub) {
				t.Fatalf("hint = %q, want it to mention %q", ue.Message, tc.wantSub)
			}
			if cc.MediaFailed() {
				t.Fatal("usage path marked media-failed")
			}
			if tc.wantNoDL && downloads != 0 {
				t.Fatalf("downloads = %d, want 0 before the usage outcome", downloads)
			}
			if n := sentMediaCount(tc.media); n != 0 {
				t.Fatalf("media sends = %d, want 0", n)
			}
		})
	}
}

// TestBurikLongAudioReachesDownload proves the operator correction: there is no
// reply-only 15s metadata guard. Audio/voice over 15s reaches the shared
// ffmpeg.Burik safety path (64MiB/600s actual bounds) whether attached, quoted,
// or a reaction target, and quote priority still selects the quoted media. The
// downloader seam records the envelope so selection is asserted, not assumed.
func TestBurikLongAudioReachesDownload(t *testing.T) {
	reached := errors.New("download reached")
	cases := []struct {
		name     string
		cmd      string
		attached ingest.MediaInfo
		quoted   *ingest.QuotedMessage
		reaction bool
		wantKind ingest.MediaKind
	}{
		{"quoted-audio-16", "burik", ingest.MediaInfo{}, quoteMedia(ingest.MediaAudio, 16), false, ingest.MediaAudio},
		{"quoted-voice-16", "burik", ingest.MediaInfo{}, quoteMedia(ingest.MediaVoiceNote, 16), false, ingest.MediaVoiceNote},
		{"attached-audio-16", "burik", ingest.MediaInfo{Kind: ingest.MediaAudio, Seconds: 16}, nil, false, ingest.MediaAudio},
		{"attached-voice-16-blur", "blur", ingest.MediaInfo{Kind: ingest.MediaVoiceNote, Seconds: 16}, nil, false, ingest.MediaVoiceNote},
		{"reaction-voice-16", "burik", ingest.MediaInfo{Kind: ingest.MediaVoiceNote, Seconds: 16}, quoteMedia(ingest.MediaVoiceNote, 16), true, ingest.MediaVoiceNote},
		{"quoted-audio-16-wins", "burik", ingest.MediaInfo{Kind: ingest.MediaAudio, Seconds: 10}, quoteMedia(ingest.MediaAudio, 16), false, ingest.MediaAudio},
		{"quoted-audio-10-wins-blur", "blur", ingest.MediaInfo{Kind: ingest.MediaAudio, Seconds: 16}, quoteMedia(ingest.MediaAudio, 10), false, ingest.MediaAudio},
		{"quoted-video-16-wins", "burik", ingest.MediaInfo{Kind: ingest.MediaAudio, Seconds: 16}, quoteMedia(ingest.MediaVideo, 16), false, ingest.MediaVideo},
		{"attached-audio-16-text-quote", "burik", ingest.MediaInfo{Kind: ingest.MediaAudio, Seconds: 16}, quoteMedia(ingest.MediaNone, 0), false, ingest.MediaAudio},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			downloads := 0
			var got ingest.Envelope
			media := &converterMediaFake{}
			d := &Deps{Media: media, DownloadMedia: func(_ context.Context, env ingest.Envelope) ([]byte, string, error) {
				downloads++
				got = env
				return nil, "", reached
			}}
			env := burikEnvelope(tc.cmd, tc.attached.Kind)
			env.Media = tc.attached
			env.Quoted = tc.quoted
			if tc.reaction {
				env.Kind = ingest.KindReaction
			}
			cc := &dispatch.CommandContext{Envelope: env}

			err := d.burikCmd()(context.Background(), cc)
			var ue *dispatch.UsageError
			if errors.As(err, &ue) {
				t.Fatalf("err = %v (usage %q), long audio must not be a usage outcome", err, ue.Message)
			}
			if !errors.Is(err, reached) {
				t.Fatalf("err = %v, want it to reach DownloadMedia", err)
			}
			if downloads != 1 {
				t.Fatalf("downloads = %d, want 1", downloads)
			}
			if gotKind := converterMediaKind(got); gotKind != tc.wantKind {
				t.Fatalf("selected kind = %v, want %v (quote priority)", gotKind, tc.wantKind)
			}
			if got.Command != tc.cmd {
				t.Fatalf("download command = %q, want %q", got.Command, tc.cmd)
			}
			if n := sentMediaCount(media); n != 0 {
				t.Fatalf("media sends = %d, want 0", n)
			}
		})
	}
}

// TestBurikInputLimitJoinsUsageAndCause proves input-policy rejections from
// ffmpeg.Burik stay a full-refund usage outcome (hint + joined cause) instead
// of being reported as a processing failure. An over-cap payload trips the
// bound before any probe/transcode, so this needs no external binary.
func TestBurikInputLimitJoinsUsageAndCause(t *testing.T) {
	media := &converterMediaFake{}
	oversized := make([]byte, ffmpeg.MaxConvertInputBytes+1)
	d := &Deps{Media: media, DownloadMedia: fixtureDownloader(oversized, "image/png")}
	env := burikEnvelope("burik", ingest.MediaImage)
	cc := &dispatch.CommandContext{Envelope: env}

	err := d.burikCmd()(context.Background(), cc)
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %v, want *dispatch.UsageError", err)
	}
	if ue.Message != burikInputHint {
		t.Fatalf("hint = %q, want %q", ue.Message, burikInputHint)
	}
	if !errors.Is(err, ffmpeg.ErrBurikInput) {
		t.Fatalf("err = %v, want it to preserve ffmpeg.ErrBurikInput", err)
	}
	if cc.MediaFailed() {
		t.Fatal("input-limit usage path must not MarkMediaFailed")
	}
	if n := sentMediaCount(media); n != 0 {
		t.Fatalf("media sends = %d, want 0", n)
	}
}

// ── real ffmpeg pipeline (gated) ───────────────────────────────────────────

func TestBurikIntegration(t *testing.T) {
	if os.Getenv("BURIK_INTEGRATION") != "1" {
		t.Skip("set BURIK_INTEGRATION=1 to run real ffmpeg burik pipeline")
	}
	if !ffmpeg.NewRunner().Available() {
		t.Skip("ffmpeg unavailable: real burik pipeline not exercised")
	}

	t.Run("image-downscale-highres", func(t *testing.T) {
		src := burikGradientPNG(t, 6000, 1000)
		media := &converterMediaFake{}
		d := &Deps{Media: media, DownloadMedia: fixtureDownloader(src, "image/png")}
		cc := &dispatch.CommandContext{Envelope: burikEnvelope("burik", ingest.MediaImage)}
		if err := d.burikCmd()(context.Background(), cc); err != nil {
			t.Fatalf("burik: %v", err)
		}
		if len(media.images) != 1 {
			t.Fatalf("images = %d, want 1", len(media.images))
		}
		img, err := jpeg.Decode(bytes.NewReader(media.images[0]))
		if err != nil {
			t.Fatalf("decode jpeg: %v", err)
		}
		// v1 low-res ladder: iw >= 1280 -> 300 wide, aspect preserved.
		if got := img.Bounds().Dx(); got != 300 {
			t.Fatalf("width = %d, want 300 (6000px source accepted then downscaled)", got)
		}
		if got := img.Bounds().Dy(); got != 50 {
			t.Fatalf("height = %d, want 50", got)
		}
	})

	t.Run("blur-differs-from-burik", func(t *testing.T) {
		src := burikGradientPNG(t, 64, 48)
		run := func(cmd string) []byte {
			media := &converterMediaFake{}
			d := &Deps{Media: media, DownloadMedia: fixtureDownloader(src, "image/png")}
			cc := &dispatch.CommandContext{Envelope: burikEnvelope(cmd, ingest.MediaImage)}
			if err := d.burikCmd()(context.Background(), cc); err != nil {
				t.Fatalf("%s: %v", cmd, err)
			}
			if len(media.images) != 1 {
				t.Fatalf("%s images = %d, want 1", cmd, len(media.images))
			}
			return media.images[0]
		}
		if bytes.Equal(run("burik"), run("blur")) {
			t.Fatal("blur output equals burik output; the two filters are not distinct")
		}
	})

	t.Run("video-routing", func(t *testing.T) {
		src := converterVideoBytes(t)
		media := &converterMediaFake{}
		d := &Deps{Media: media, DownloadMedia: fixtureDownloader(src, "video/mp4")}
		cc := &dispatch.CommandContext{Envelope: burikEnvelope("burik", ingest.MediaVideo)}
		if err := d.burikCmd()(context.Background(), cc); err != nil {
			t.Fatalf("burik video: %v", err)
		}
		if len(media.videos) != 1 {
			t.Fatalf("videos = %d, want 1", len(media.videos))
		}
		if !isMP4(media.videos[0]) {
			t.Fatalf("video bytes are not an MP4 container")
		}
	})

	t.Run("audio-mp3-mime", func(t *testing.T) {
		media := &converterMediaFake{}
		d := &Deps{Media: media, DownloadMedia: fixtureDownloader(burikWAV(t), "audio/wav")}
		cc := &dispatch.CommandContext{Envelope: burikEnvelope("burik", ingest.MediaAudio)}
		if err := d.burikCmd()(context.Background(), cc); err != nil {
			t.Fatalf("burik audio: %v", err)
		}
		if len(media.audioMimes) != 1 || media.audioMimes[0] != "audio/mpeg" {
			t.Fatalf("audio mimes = %v, want [audio/mpeg]", media.audioMimes)
		}
		if len(media.audios) != 1 || !isMP3(media.audios[0]) {
			t.Fatalf("audios = %d, want one MP3 payload", len(media.audios))
		}
		if len(media.ptts) != 1 || media.ptts[0] {
			t.Fatalf("ptts = %v, want [false] for ordinary audio", media.ptts)
		}
	})

	t.Run("reaction-voice-note-mp3-mime", func(t *testing.T) {
		media := &converterMediaFake{}
		d := &Deps{Media: media, DownloadMedia: fixtureDownloader(burikWAV(t), "audio/wav")}
		env := burikEnvelope("burik", ingest.MediaVoiceNote)
		env.Kind = ingest.KindReaction
		env.Quoted = &ingest.QuotedMessage{
			StanzaID: "Q-VOICE", Participant: userJID,
			Media: ingest.MediaInfo{Kind: ingest.MediaVoiceNote},
		}
		cc := &dispatch.CommandContext{Envelope: env}
		if err := d.burikCmd()(context.Background(), cc); err != nil {
			t.Fatalf("burik reaction: %v", err)
		}
		// v1 reaction mtype is normalized audio, never "ptt": MP3 non-PTT.
		if len(media.audioMimes) != 1 || media.audioMimes[0] != "audio/mpeg" {
			t.Fatalf("audio mimes = %v, want [audio/mpeg]", media.audioMimes)
		}
		if len(media.audios) != 1 || !isMP3(media.audios[0]) {
			t.Fatalf("audios = %d, want one MP3 payload", len(media.audios))
		}
		if len(media.ptts) != 1 || media.ptts[0] {
			t.Fatalf("ptts = %v, want [false] (no PTT path)", media.ptts)
		}
	})

	t.Run("quoted-audio-16-mp3-mime", func(t *testing.T) {
		// Real >15s reply audio must be processed (no metadata-only guard); the
		// shared ffmpeg.Burik 64MiB/600s safety is the only audio bound.
		media := &converterMediaFake{}
		d := &Deps{Media: media, DownloadMedia: fixtureDownloader(burikWAVSeconds(t, 16), "audio/wav")}
		env := burikEnvelope("burik", ingest.MediaNone)
		env.Quoted = quoteMedia(ingest.MediaAudio, 16)
		cc := &dispatch.CommandContext{Envelope: env}
		if err := d.burikCmd()(context.Background(), cc); err != nil {
			t.Fatalf("burik long quoted audio: %v", err)
		}
		if len(media.audioMimes) != 1 || media.audioMimes[0] != "audio/mpeg" {
			t.Fatalf("audio mimes = %v, want [audio/mpeg]", media.audioMimes)
		}
		if len(media.audios) != 1 || !isMP3(media.audios[0]) {
			t.Fatalf("audios = %d, want one MP3 payload", len(media.audios))
		}
		if len(media.ptts) != 1 || media.ptts[0] {
			t.Fatalf("ptts = %v, want [false]", media.ptts)
		}
	})
}

// ── fixtures / helpers ─────────────────────────────────────────────────────

func burikEnvelope(cmd string, kind ingest.MediaKind) ingest.Envelope {
	return ingest.Envelope{
		MessageID: "burik-" + cmd, ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: ".",
		Command: cmd, Media: ingest.MediaInfo{Kind: kind},
	}
}

// quoteMedia builds a reply quote with explicit media kind/seconds metadata.
func quoteMedia(kind ingest.MediaKind, seconds uint32) *ingest.QuotedMessage {
	return &ingest.QuotedMessage{
		StanzaID: "Q-MEDIA", Participant: userJID,
		Media: ingest.MediaInfo{Kind: kind, Seconds: seconds},
	}
}

func burikGradientPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := img.PixOffset(x, y)
			img.Pix[i] = byte(x)
			img.Pix[i+1] = byte(y)
			img.Pix[i+2] = byte((x + y) % 256)
			img.Pix[i+3] = 255
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png: %v", err)
	}
	return buf.Bytes()
}

// burikWAV builds a tiny 8kHz mono PCM WAV the ffmpeg audio route can decode.
func burikWAV(t *testing.T) []byte { return burikWAVSeconds(t, 0.2) }

// burikWAVSeconds builds a mono 8kHz PCM WAV of the requested duration.
func burikWAVSeconds(t *testing.T, seconds float64) []byte {
	t.Helper()
	const rate = 8000
	samples := int(seconds * rate)
	data := make([]byte, samples*2)
	for i := 0; i < samples; i++ {
		v := int16(6000 * math.Sin(2*math.Pi*440*float64(i)/rate))
		binary.LittleEndian.PutUint16(data[i*2:], uint16(v))
	}
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+len(data)))
	buf.WriteString("WAVEfmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // PCM
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // mono
	_ = binary.Write(&buf, binary.LittleEndian, uint32(rate))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(rate*2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(data)))
	buf.Write(data)
	return buf.Bytes()
}

// sentMediaCount counts every media verb so a usage outcome can prove it did no
// outbound work, even when the fake only implements the core surface.
func sentMediaCount(media MediaMessenger) int {
	switch m := media.(type) {
	case *converterMediaFake:
		return len(m.images) + len(m.videos) + len(m.audios) + len(m.videoGifs)
	case *plainMediaFake:
		return len(m.images) + len(m.videos) + len(m.audios)
	default:
		return 0
	}
}

func containsFold(s, sub string) bool {
	return bytes.Contains(bytes.ToLower([]byte(s)), bytes.ToLower([]byte(sub)))
}

func isMP3(b []byte) bool {
	if bytes.HasPrefix(b, []byte("ID3")) {
		return true
	}
	return len(b) >= 2 && b[0] == 0xFF && b[1]&0xE0 == 0xE0
}
