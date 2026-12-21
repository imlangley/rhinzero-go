// converter_cmds_test.go — table coverage for the v1 converter family. Media
// verbs are captured by a fake that implements the optional adapter
// capabilities, and the download seam hands back a signature-correct payload
// per case so the handler's MIME/format decisions are observable. PDF output
// is validated structurally (xref, object bounds, text escaping, page count).
//
// The no-work contract is exercised explicitly: every missing/wrong-kind/
// unavailable branch must return *dispatch.UsageError (the dispatcher refunds
// in FULL and sends the single hint), never a handler reply + nil (which would
// burn the charge) and never MarkMediaFailed (which would double-reply).
package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// ── fake media stack ───────────────────────────────────────────────────────

// baseMediaFake records the core MediaMessenger + ReplyMessenger verbs every
// media adapter provides. Optional converter verbs (documents, gif-play,
// explicit audio MIME) are added only by converterMediaFake, so plainMediaFake
// genuinely lacks them.
type baseMediaFake struct {
	reply  []string
	images [][]byte
	videos [][]byte
	audios [][]byte
	ptts   []bool
	reacts []string
}

func (f *baseMediaFake) ReplyText(_ context.Context, _, _, _, text string) error {
	f.reply = append(f.reply, text)
	return nil
}
func (f *baseMediaFake) React(_ context.Context, _, _, emoji string) error {
	f.reacts = append(f.reacts, emoji)
	return nil
}
func (f *baseMediaFake) RevokeMessage(context.Context, string, string, string) error { return nil }
func (f *baseMediaFake) Send(context.Context, string, *waE2E.Message) error          { return nil }
func (f *baseMediaFake) SendSticker(context.Context, string, string, []byte) error   { return nil }
func (f *baseMediaFake) SendImage(_ context.Context, _, _, _ string, img []byte) error {
	f.images = append(f.images, img)
	return nil
}
func (f *baseMediaFake) SendVideo(_ context.Context, _, _, _ string, video []byte) error {
	f.videos = append(f.videos, video)
	return nil
}
func (f *baseMediaFake) SendAudio(_ context.Context, _, _ string, audio []byte, ptt bool) error {
	f.audios = append(f.audios, audio)
	f.ptts = append(f.ptts, ptt)
	return nil
}

// converterMediaFake adds the optional adapter capabilities the converter
// family asserts (DocumentMessenger, GifVideoSender, AudioMimeSender).
type converterMediaFake struct {
	baseMediaFake
	videoGifs    [][]byte
	audioMimes   []string
	documents    int
	documentMime string
	documentName string
	documentData []byte
}

func (f *converterMediaFake) SendDocument(_ context.Context, _, _, name, mime string, data []byte) error {
	f.documents++
	f.documentName = name
	f.documentMime = mime
	f.documentData = data
	return nil
}
func (f *converterMediaFake) SendVideoGif(_ context.Context, _, _ string, video []byte) error {
	f.videoGifs = append(f.videoGifs, video)
	return nil
}
func (f *converterMediaFake) SendAudioMime(_ context.Context, _, _, mime string, audio []byte) error {
	f.audios = append(f.audios, audio)
	f.audioMimes = append(f.audioMimes, mime)
	f.ptts = append(f.ptts, false)
	return nil
}

// plainMediaFake provides the core verbs but deliberately NONE of the optional
// converter verbs, proving the capability-miss branches return a usage error
// instead of mislabelling the file. It must not embed converterMediaFake (which
// would promote those verbs by method promotion).
type plainMediaFake struct{ baseMediaFake }

// ── fixtures ───────────────────────────────────────────────────────────────

func converterAnimatedWebP(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "media", "sticker", "testdata", "fixtures-animated.webp"))
	if err != nil {
		t.Fatalf("animated fixture: %v", err)
	}
	return b
}

func converterStillPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 12, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 12; x++ {
			img.Set(x, y, color.NRGBA{R: 30, G: 200, B: 60, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// converterVideoBytes renders a tiny real MP4 via ffmpeg; skips when the
// binary is unavailable.
func converterVideoBytes(t *testing.T) []byte {
	t.Helper()
	r := ffmpeg.NewRunner()
	if !r.Available() {
		t.Skipf("SKIP (ffmpeg unavailable): real video conversion NOT exercised")
	}
	probe := os.Getenv("FFPROBE_BINARY")
	if probe == "" {
		probe = "ffprobe"
	}
	if _, err := exec.LookPath(probe); err != nil {
		t.Skipf("SKIP (ffprobe unavailable): real video source probe NOT exercised")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "fixture.mp4")
	argv := []string{
		"-hide_banner", "-nostdin", "-y", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", "-f", "mp4", out,
	}
	cmd := exec.Command(r.Bin, argv...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("generate video fixture: %v: %s", err, stderr.String())
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read video fixture: %v", err)
	}
	return b
}

// converterEnvelope builds a minimal envelope so the handler can resolve kind,
// command and args.
func converterEnvelope(cmd string, kind ingest.MediaKind, quoted *ingest.QuotedMessage, args string) ingest.Envelope {
	env := ingest.Envelope{
		MessageID: "conv-" + cmd,
		ChatJID:   userJID,
		SenderJID: userJID,
		Kind:      ingest.KindMessage,
		Prefix:    ".",
		Command:   cmd,
		RawArgs:   args,
		Args:      strings.Fields(args),
		Quoted:    quoted,
	}
	if kind != ingest.MediaNone {
		env.Media = ingest.MediaInfo{Kind: kind}
	}
	return env
}

// runConverter registers the converter family with one media fake and one
// downloader, then dispatches the envelope. Both the CommandContext and the
// handler's returned error are handed back so tests can assert the outcome
// contract.
func runConverter(t *testing.T, env ingest.Envelope, media MediaMessenger, download DownloadMediaFunc) (*dispatch.CommandContext, error) {
	t.Helper()
	deps := &Deps{Media: media, DownloadMedia: download}
	reg := dispatch.NewRegistry()
	if err := registerConverterCommands(reg, deps); err != nil {
		t.Fatalf("registerConverterCommands: %v", err)
	}
	deps.Router = reg.Freeze()
	route, ok := deps.Router.Lookup(env.Command)
	if !ok {
		t.Fatalf("command %q not registered", env.Command)
	}
	cc := &dispatch.CommandContext{Envelope: env, Reply: replyOf(media)}
	err := route.Spec.Handler(context.Background(), cc)
	// The handler owns MarkMediaFailed: real media failures set it themselves,
	// and a UsageError must NOT be turned into a media failure (that would make
	// the dispatcher double-reply and take the wrong refund ratio).
	return cc, err
}

// replyOf returns the ReplyMessenger side of a media fake (every fake embeds
// one); nil-safe so a nil adapter still lets a usage-error test run.
func replyOf(media MediaMessenger) dispatch.ReplyMessenger {
	if m, ok := media.(dispatch.ReplyMessenger); ok {
		return m
	}
	return nil
}

// assertUsage asserts the returned error is a *dispatch.UsageError, the handler
// sent nothing itself, and it did not mark a media failure.
func assertUsage(t *testing.T, cc *dispatch.CommandContext, err error, media *converterMediaFake) {
	t.Helper()
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("error = %v, want *dispatch.UsageError", err)
	}
	if usage.Message == "" {
		t.Fatal("UsageError carries an empty message (user would see nothing)")
	}
	if cc.MediaFailed() {
		t.Fatal("usage path marked media-failed (dispatcher would double-reply)")
	}
	if len(media.reply) != 0 {
		t.Fatalf("handler replied %v on the usage path; the dispatcher owns that message", media.reply)
	}
}

// ── registration ───────────────────────────────────────────────────────────

// TestConverterRegistrationAliases pins every v1 alias to its canonical
// command and rejects any collision introduced with the shared registry.
func TestConverterRegistrationAliases(t *testing.T) {
	reg := dispatch.NewRegistry()
	deps := &Deps{Media: &converterMediaFake{}}
	if err := registerConverterCommands(reg, deps); err != nil {
		t.Fatalf("register: %v", err)
	}
	router := reg.Freeze()
	want := map[string]string{
		"toimage": "toimage", "toimg": "toimage",
		"tomp4": "tomp4", "tovideo": "tomp4", "togif": "tomp4", "mp4": "tomp4",
		"webp2jpg": "webp2jpg", "webptojpg": "webp2jpg", "webp2png": "webp2jpg", "webptopng": "webp2jpg",
		"tomp3": "tomp3", "toaudio": "tomp3", "tovn": "tomp3", "mp3": "tomp3",
		"textdoc": "textdoc", "todoc": "textdoc",
	}
	for alias, canonical := range want {
		route, ok := router.Lookup(alias)
		if !ok {
			t.Fatalf("alias %q missing", alias)
		}
		if route.Name() != canonical {
			t.Fatalf("alias %q → %q, want %q", alias, route.Name(), canonical)
		}
	}
	if got := len(router.Routes()); got != 5 {
		t.Fatalf("registered %d canonical commands, want 5", got)
	}
}

// TestConverterWiringNoCollision proves the parent's single RegisterAll line
// can add the converter family after every existing family without an alias
// collision (guards the exact integration the parent performs).
func TestConverterWiringNoCollision(t *testing.T) {
	reg := dispatch.NewRegistry()
	deps := &Deps{Media: &converterMediaFake{}}
	for _, register := range []func(*dispatch.Registry, *Deps) error{
		Register, registerAICommands, registerMakerCommands,
		registerDownloaderCommands, registerGroupCommands, registerConverterCommands,
	} {
		if err := register(reg, deps); err != nil {
			t.Fatalf("registration: %v", err)
		}
	}
}

// ── no-work branches return UsageError ─────────────────────────────────────

// TestConverterMissingMediaIsUsage proves a media-less invocation returns one
// UsageError, sends nothing itself, and never marks a media failure.
func TestConverterMissingMediaIsUsage(t *testing.T) {
	for _, cmd := range []string{"toimg", "tomp4", "togif", "webp2jpg", "tomp3", "tovn"} {
		t.Run(cmd, func(t *testing.T) {
			media := &converterMediaFake{}
			cc, err := runConverter(t, converterEnvelope(cmd, ingest.MediaNone, nil, ""), media, nil)
			assertUsage(t, cc, err, media)
		})
	}
}

// TestConverterWrongKindIsUsage proves an unrelated media kind (e.g. a voice
// note sent to .toimg) is refused with a UsageError and the downloader never
// runs.
func TestConverterWrongKindIsUsage(t *testing.T) {
	media := &converterMediaFake{}
	cc, err := runConverter(t, converterEnvelope("toimg", ingest.MediaAudio, nil, ""), media,
		func(context.Context, ingest.Envelope) ([]byte, string, error) {
			t.Fatal("downloader must not run for a wrong-kind input")
			return nil, "", nil
		})
	assertUsage(t, cc, err, media)
}

// TestConverterMissingAdapterIsUsage proves that with media present but no
// adapter at all, the command returns a UsageError (full refund, one hint) —
// never a success, never a burned charge.
func TestConverterMissingAdapterIsUsage(t *testing.T) {
	deps := &Deps{Media: nil, DownloadMedia: nil}
	reg := dispatch.NewRegistry()
	if err := registerConverterCommands(reg, deps); err != nil {
		t.Fatal(err)
	}
	deps.Router = reg.Freeze()
	route, _ := deps.Router.Lookup("tomp4")
	cc := &dispatch.CommandContext{
		Envelope: converterEnvelope("tomp4", ingest.MediaSticker, nil, ""),
		Reply:    &converterMediaFake{},
	}
	err := route.Spec.Handler(context.Background(), cc)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("error = %v, want *dispatch.UsageError", err)
	}
	if cc.MediaFailed() {
		t.Fatal("missing-adapter usage path must not also mark media-failed")
	}
}

// TestConverterTomp3CapabilityBeforeDownload proves .tomp3 checks the explicit
// MIME verb BEFORE fetching or encoding, so a miss is one full-refund hint and
// never wastes a download or reaches an unlabelled SendAudio fallback.
func TestConverterTomp3CapabilityBeforeDownload(t *testing.T) {
	media := &plainMediaFake{}
	deps := &Deps{Media: media, DownloadMedia: func(context.Context, ingest.Envelope) ([]byte, string, error) {
		t.Fatal("downloader must not run when SendAudioMime is missing")
		return nil, "", nil
	}}
	reg := dispatch.NewRegistry()
	if err := registerConverterCommands(reg, deps); err != nil {
		t.Fatal(err)
	}
	route, _ := reg.Freeze().Lookup("tomp3")
	cc := &dispatch.CommandContext{
		Envelope: converterEnvelope("tomp3", ingest.MediaVideo, nil, ""),
		Reply:    &media.baseMediaFake,
	}
	err := route.Spec.Handler(context.Background(), cc)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("error = %v, want *dispatch.UsageError", err)
	}
	if cc.MediaFailed() {
		t.Fatal("capability miss must not mark media-failed")
	}
	if len(media.audios) != 0 || len(media.reply) != 0 {
		t.Fatal("capability miss must not send audio or reply itself")
	}
}

// TestConverterCapabilityMissIsUsage proves that when the adapter lacks a
// required optional verb, the command returns a UsageError rather than
// mislabelling the file (e.g. sending a PDF as an image).
func TestConverterCapabilityMissIsUsage(t *testing.T) {
	cases := []struct {
		cmd  string
		kind ingest.MediaKind
	}{{"togif", ingest.MediaSticker}, {"textdoc", ingest.MediaNone}, {"tomp3", ingest.MediaVideo}}
	for _, tc := range cases {
		t.Run(tc.cmd, func(t *testing.T) {
			media := &plainMediaFake{}
			args := ""
			if tc.cmd == "textdoc" {
				args = "halo"
			}
			cc := &dispatch.CommandContext{
				Envelope: converterEnvelope(tc.cmd, tc.kind, nil, args),
				Reply:    &media.baseMediaFake,
			}
			deps := &Deps{Media: media, DownloadMedia: fixtureDownloader(converterAnimatedWebP(t), "image/webp")}
			reg := dispatch.NewRegistry()
			if err := registerConverterCommands(reg, deps); err != nil {
				t.Fatal(err)
			}
			deps.Router = reg.Freeze()
			route, _ := deps.Router.Lookup(tc.cmd)
			err := route.Spec.Handler(context.Background(), cc)
			var usage *dispatch.UsageError
			if !errors.As(err, &usage) {
				t.Fatalf("error = %v, want *dispatch.UsageError", err)
			}
			// The capability miss must send nothing (and must not have spent
			// effort converting): only the core verbs exist on plainMediaFake.
			if len(media.videos) != 0 || len(media.images) != 0 || len(media.audios) != 0 {
				t.Fatal("capability miss must not send anything")
			}
		})
	}
}

// ── happy paths capture format/MIME ────────────────────────────────────────

// TestConverterStickerToJPEG proves .toimg and .toimage send a JPEG.
func TestConverterStickerToJPEG(t *testing.T) {
	for _, cmd := range []string{"toimg", "toimage"} {
		t.Run(cmd, func(t *testing.T) {
			media := &converterMediaFake{}
			_, err := runConverter(t, converterEnvelope(cmd, ingest.MediaSticker, nil, ""), media,
				fixtureDownloader(converterAnimatedWebP(t), "image/webp"))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(media.images) != 1 {
				t.Fatalf(".%s sent %d images, want 1", cmd, len(media.images))
			}
			if !bytes.HasPrefix(media.images[0], []byte{0xFF, 0xD8, 0xFF}) {
				t.Fatalf(".%s output is not a JPEG", cmd)
			}
		})
	}
}

// TestConverterWebpTargetsFormat proves the .webp2* alias picks the right
// output codec: jpg aliases → JPEG, png aliases → PNG.
func TestConverterWebpTargetsFormat(t *testing.T) {
	cases := []struct {
		cmd  string
		kind ingest.MediaKind
		src  string // "animated-webp" | "still-png"
		want string // "jpeg" | "png"
	}{
		{"webp2jpg", ingest.MediaSticker, "animated-webp", "jpeg"},
		{"webptojpg", ingest.MediaSticker, "animated-webp", "jpeg"},
		{"webp2png", ingest.MediaSticker, "animated-webp", "png"},
		{"webptopng", ingest.MediaSticker, "animated-webp", "png"},
		// A still PNG attachment through the png alias must round-trip as PNG.
		{"webp2png", ingest.MediaImage, "still-png", "png"},
		{"webp2jpg", ingest.MediaImage, "still-png", "jpeg"},
	}
	for _, tc := range cases {
		t.Run(tc.cmd+"-"+tc.src, func(t *testing.T) {
			media := &converterMediaFake{}
			var data []byte
			mime := "image/webp"
			if tc.src == "still-png" {
				data, mime = converterStillPNG(t), "image/png"
			} else {
				data = converterAnimatedWebP(t)
			}
			_, err := runConverter(t, converterEnvelope(tc.cmd, tc.kind, nil, ""), media,
				fixtureDownloader(data, mime))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(media.images) != 1 {
				t.Fatalf("sent %d images, want 1", len(media.images))
			}
			out := media.images[0]
			switch tc.want {
			case "jpeg":
				if !bytes.HasPrefix(out, []byte{0xFF, 0xD8, 0xFF}) {
					t.Fatal("expected a JPEG")
				}
			case "png":
				if !bytes.HasPrefix(out, []byte("\x89PNG\r\n\x1a\n")) {
					t.Fatal("expected a PNG")
				}
			}
		})
	}
}

// TestConverterToMP4AndTogif proves .tomp4/.tovideo send a plain video while
// .togif sends the same MP4 through the gif-playback capability — never a real
// GIF mislabelled as video.
func TestConverterToMP4AndTogif(t *testing.T) {
	if !ffmpeg.NewRunner().Available() {
		t.Skipf("SKIP (ffmpeg unavailable): real video conversion NOT exercised")
	}
	src := converterAnimatedWebP(t)
	for _, cmd := range []string{"tomp4", "tovideo", "mp4"} {
		t.Run(cmd, func(t *testing.T) {
			media := &converterMediaFake{}
			_, err := runConverter(t, converterEnvelope(cmd, ingest.MediaSticker, nil, ""), media,
				fixtureDownloader(src, "image/webp"))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(media.videos) != 1 || !isMP4(media.videos[0]) {
				t.Fatalf(".%s must send one MP4", cmd)
			}
			if len(media.videoGifs) != 0 {
				t.Fatalf(".%s must not use the GIF-playback path", cmd)
			}
		})
	}

	t.Run("togif", func(t *testing.T) {
		media := &converterMediaFake{}
		_, err := runConverter(t, converterEnvelope("togif", ingest.MediaSticker, nil, ""), media,
			fixtureDownloader(src, "image/webp"))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(media.videoGifs) != 1 || !isMP4(media.videoGifs[0]) {
			t.Fatal(".togif must send an MP4 via the gif-playback path")
		}
		if len(media.videos) != 0 {
			t.Fatal(".togif must not send a plain video")
		}
	})
}

// TestConverterVideoToMP4 proves a video input goes through .tomp4 as a real
// re-encode rather than being labelled a GIF.
func TestConverterVideoToMP4(t *testing.T) {
	video := converterVideoBytes(t)
	media := &converterMediaFake{}
	_, err := runConverter(t, converterEnvelope("tomp4", ingest.MediaVideo, nil, ""), media,
		fixtureDownloader(video, "video/mp4"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(media.videos) != 1 || !isMP4(media.videos[0]) {
		t.Fatal("video → mp4 output is not an MP4")
	}
}

// TestConverterToMP3AndVN proves .tomp3 sends labelled MP3 audio and .tovn
// sends a real Opus voice note (ptt=true).
func TestConverterToMP3AndVN(t *testing.T) {
	video := converterVideoBytes(t)

	for _, cmd := range []string{"tomp3", "toaudio", "mp3"} {
		t.Run(cmd, func(t *testing.T) {
			media := &converterMediaFake{}
			_, err := runConverter(t, converterEnvelope(cmd, ingest.MediaVideo, nil, ""), media,
				fixtureDownloader(video, "video/mp4"))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(media.audios) != 1 {
				t.Fatalf("sent %d audios, want 1", len(media.audios))
			}
			if len(media.audioMimes) != 1 || media.audioMimes[0] != "audio/mpeg" {
				t.Fatalf(".tomp3 MIME = %v, want audio/mpeg", media.audioMimes)
			}
			if !bytes.HasPrefix(media.audios[0], []byte("ID3")) && (len(media.audios[0]) < 2 || media.audios[0][0] != 0xFF) {
				t.Fatal(".tomp3 output is not an MP3")
			}
		})
	}

	t.Run("tovn", func(t *testing.T) {
		media := &converterMediaFake{}
		_, err := runConverter(t, converterEnvelope("tovn", ingest.MediaVideo, nil, ""), media,
			fixtureDownloader(video, "video/mp4"))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(media.audios) != 1 || len(media.ptts) != 1 || !media.ptts[0] {
			t.Fatalf(".tovn ptt = %v, want [true]", media.ptts)
		}
		if !bytes.HasPrefix(media.audios[0], []byte("OggS")) || !bytes.Contains(media.audios[0], []byte("OpusHead")) {
			t.Fatal(".tovn output is not a real OGG/Opus stream")
		}
	})
}

// ── textdoc ────────────────────────────────────────────────────────────────

// TestConverterTextDocSendsPDF proves the handler produces a document with the
// PDF MIME type and a valid xref/object structure.
func TestConverterTextDocSendsPDF(t *testing.T) {
	for _, cmd := range []string{"textdoc", "todoc"} {
		t.Run(cmd, func(t *testing.T) {
			media := &converterMediaFake{}
			_, err := runConverter(t, converterEnvelope(cmd, ingest.MediaNone, nil, "halo dunia"), media, nil)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if media.documents != 1 {
				t.Fatalf("sent %d documents, want 1", media.documents)
			}
			if media.documentMime != "application/pdf" || media.documentName != "text.pdf" {
				t.Fatalf("document = %q/%q, want text.pdf/application/pdf", media.documentName, media.documentMime)
			}
			assertValidPDF(t, media.documentData, 1)
			if !bytes.Contains(media.documentData, []byte("(halo dunia)")) {
				t.Fatal("PDF content stream missing the source text")
			}
		})
	}
}

// TestConverterTextDocQuotedFallback proves the quoted text fills in when no
// argument is supplied (v1 parity).
func TestConverterTextDocQuotedFallback(t *testing.T) {
	media := &converterMediaFake{}
	quoted := &ingest.QuotedMessage{Text: "teks dari kutipan"}
	_, err := runConverter(t, converterEnvelope("textdoc", ingest.MediaNone, quoted, ""), media, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if media.documents != 1 || !bytes.Contains(media.documentData, []byte("(teks dari kutipan)")) {
		t.Fatal("PDF missing the quoted text")
	}
}

// TestConverterTextDocEmptyIsUsage proves an empty invocation is one
// UsageError with no document.
func TestConverterTextDocEmptyIsUsage(t *testing.T) {
	media := &converterMediaFake{}
	cc, err := runConverter(t, converterEnvelope("textdoc", ingest.MediaNone, nil, "   "), media, nil)
	assertUsage(t, cc, err, media)
	if media.documents != 0 {
		t.Fatal("empty textdoc produced a document")
	}
}

// TestConverterTextDocOverBoundRejected proves over-bound text is refused
// rather than silently truncated (the v1 data-loss behavior this port fixes).
func TestConverterTextDocOverBoundRejected(t *testing.T) {
	media := &converterMediaFake{}
	long := strings.Repeat("a", textDocMaxChars+1)
	cc, err := runConverter(t, converterEnvelope("textdoc", ingest.MediaNone, nil, long), media, nil)
	assertUsage(t, cc, err, media)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || !strings.Contains(usage.Message, "kepanjangan") {
		t.Fatalf("usage message = %v, want the over-bound hint", err)
	}
	if media.documents != 0 {
		t.Fatal("over-bound text produced a document (silent truncation)")
	}
}

// TestConverterTextDocUnsupportedRuneRefused proves non-WinAnsi text is refused
// up front (a UsageError) rather than silently replaced inside the PDF — no
// document goes out and the user's text is never quietly lost.
func TestConverterTextDocUnsupportedRuneRefused(t *testing.T) {
	media := &converterMediaFake{}
	cc, err := runConverter(t, converterEnvelope("textdoc", ingest.MediaNone, nil, "日本語テスト"), media, nil)
	assertUsage(t, cc, err, media)
	if media.documents != 0 {
		t.Fatal("unsupported text still produced a document (silent data loss)")
	}
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || !strings.Contains(usage.Message, "ga bisa gua tulis di pdf") {
		t.Fatalf("usage message = %v, want the unsupported-charset hint", err)
	}
}

// ── PDF builder unit tests ─────────────────────────────────────────────────

// TestBuildTextPDFPages proves long text spills onto additional pages and the
// page tree count matches.
func TestBuildTextPDFPages(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 500; i++ {
		fmt.Fprintf(&b, "baris %d\n", i)
	}
	pdf := buildTextPDF(b.String())
	pages := assertValidPDF(t, pdf, 0)
	if pages < 2 {
		t.Fatalf("500 lines produced %d page(s), want multiple", pages)
	}
}

// TestBuildTextPDFEscapesLiterals proves the three PDF literal metacharacters
// are escaped so the content stream cannot be broken out of.
func TestBuildTextPDFEscapesLiterals(t *testing.T) {
	pdf := buildTextPDF(`a (b) c \ d`)
	if !bytes.Contains(pdf, []byte(`(a \(b\) c \\ d)`)) {
		t.Fatalf("escaped literal missing; content: %s", excerpt(pdf))
	}
	if bytes.Contains(pdf, []byte(`(a (b)`)) {
		t.Fatal("unescaped parenthesis leaked into the content stream")
	}
}

// TestUnsupportedPDFRune proves the Helvetica/WinAnsi validator accepts the
// full representable set (Latin-1 + CP1252) and rejects anything else, so the
// handler can refuse rather than silently drop user text.
func TestUnsupportedPDFRune(t *testing.T) {
	for _, ok := range []string{"plain ascii", "café — naïve", "curly ‘quote’ “x” • …", ""} {
		if r, bad := unsupportedPDFRune(ok); bad {
			t.Errorf("unsupportedPDFRune(%q) = %q, want representable", ok, string(r))
		}
	}
	for _, bad := range []string{"日本語", "emoji 😀", "Καλημέρα", "Привет"} {
		if _, isBad := unsupportedPDFRune(bad); !isBad {
			t.Errorf("unsupportedPDFRune(%q) = representable, want rejected", bad)
		}
	}
}

// TestBuildTextPDFNonASCII proves representable text is WinAnsi-encoded.
func TestBuildTextPDFNonASCII(t *testing.T) {
	pdf := buildTextPDF("café — naïve")
	if !bytes.Contains(pdf, []byte{0xE9}) {
		t.Fatal("é was not encoded to WinAnsi 0xE9")
	}
	if !bytes.Contains(pdf, []byte{0x97}) {
		t.Fatal("em dash was not encoded to CP1252 0x97")
	}
}

// TestBuildTextPDFHardSplit proves a single over-long word is split, not lost.
func TestBuildTextPDFHardSplit(t *testing.T) {
	long := strings.Repeat("x", pdfWrapChars*2+5)
	pdf := buildTextPDF(long)
	if drawn := bytes.Count(pdf, []byte("(x")); drawn < 3 {
		t.Fatalf("over-long word produced %d drawing runs, want it hard-split", drawn)
	}
}

// TestBuildTextPDFDeclaresWinAnsi proves the font object tells the viewer to
// map the CP1252 high bytes as WinAnsi, so é and the em dash render as those
// glyphs instead of StandardEncoding substitutes.
func TestBuildTextPDFDeclaresWinAnsi(t *testing.T) {
	pdf := buildTextPDF("café — naïve")
	if !bytes.Contains(pdf, []byte("/Encoding /WinAnsiEncoding")) {
		t.Fatalf("font object lacks /Encoding /WinAnsiEncoding: %s", excerpt(pdf))
	}
	// Both representable glyphs land in the content stream.
	if !bytes.Contains(pdf, []byte{0xE9}) {
		t.Fatal("é missing from the content stream")
	}
	if !bytes.Contains(pdf, []byte{0x97}) {
		t.Fatal("em dash missing from the content stream")
	}
}

// TestBuildTextPDFLineAdvance proves readable 14pt line steps and the 7pt
// paragraph gap (v1's converter.js), and that no baseline falls off the page.
func TestBuildTextPDFLineAdvance(t *testing.T) {
	// Two logical lines: each is a paragraph, so the step is 14+7=21.
	ys := pdfBaselines(buildTextPDF("satu\ndua"))
	if len(ys) != 2 {
		t.Fatalf("drew %d lines, want 2", len(ys))
	}
	if step := ys[0] - ys[1]; step != pdfLineAdvance+pdfParagraphAdvance {
		t.Fatalf("paragraph step = %d, want %d", step, pdfLineAdvance+pdfParagraphAdvance)
	}
	if ys[0] != pdfPageHeight-pdfMarginY {
		t.Fatalf("first baseline = %d, want %d", ys[0], pdfPageHeight-pdfMarginY)
	}

	// One line wrapped across two drawn lines steps only 14pt.
	ys = pdfBaselines(buildTextPDF(strings.Repeat("kata ", 40)))
	if len(ys) < 2 || ys[0]-ys[1] != pdfLineAdvance {
		t.Fatalf("wrapped-line step = %v, want %d", ys, pdfLineAdvance)
	}

	// Page break: every baseline stays inside the printable band.
	var b strings.Builder
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&b, "baris %d\n", i)
	}
	for _, y := range pdfBaselines(buildTextPDF(b.String())) {
		if y < pdfMarginY || y > pdfPageHeight-pdfMarginY {
			t.Fatalf("baseline %d outside the printable band [%d,%d]", y, pdfMarginY, pdfPageHeight-pdfMarginY)
		}
	}
}

// pdfBaselines extracts the y coordinate of every "x y Td" drawing run.
func pdfBaselines(pdf []byte) []int {
	var ys []int
	for _, line := range bytes.Split(pdf, []byte("\n")) {
		fields := strings.Fields(string(line))
		for i, f := range fields {
			if f == "Td" && i >= 2 {
				if y, err := strconv.Atoi(fields[i-1]); err == nil {
					ys = append(ys, y)
				}
			}
		}
	}
	return ys
}

// assertValidPDF checks the structural invariants of a PDF produced here and
// returns the declared page count. wantPages==0 skips the exact-count check.
func assertValidPDF(t *testing.T, pdf []byte, wantPages int) int {
	t.Helper()
	if !bytes.HasPrefix(pdf, []byte("%PDF-1.4\n")) {
		t.Fatalf("missing PDF header: %q", excerpt(pdf))
	}
	if !bytes.HasSuffix(pdf, []byte("%%EOF\n")) {
		t.Fatal("missing EOF marker at the end of the PDF")
	}
	startIdx := bytes.LastIndex(pdf, []byte("startxref\n"))
	if startIdx < 0 {
		t.Fatal("missing startxref")
	}
	xrefStart := atoiLine(pdf[startIdx+len("startxref\n"):])
	if xrefStart <= 0 || xrefStart >= len(pdf) {
		t.Fatalf("startxref %d out of bounds (len %d)", xrefStart, len(pdf))
	}
	if !bytes.HasPrefix(pdf[xrefStart:], []byte("xref\n")) {
		t.Fatalf("startxref does not point at the xref table: %q", excerpt(pdf[xrefStart:]))
	}

	// Parse the xref subsection header: "xref\n<start> <count>\n".
	rest := pdf[xrefStart+len("xref\n"):]
	nl := bytes.IndexByte(rest, '\n')
	if nl < 0 {
		t.Fatal("malformed xref header")
	}
	header := strings.Fields(string(rest[:nl]))
	if len(header) != 2 || header[0] != "0" {
		t.Fatalf("xref subsection header = %q, want \"0 N\"", string(rest[:nl]))
	}
	count, _ := strconv.Atoi(header[1])
	if count < 2 {
		t.Fatalf("xref object count = %d, want the free entry plus objects", count)
	}

	entries := rest[nl+1:]
	offsets := make([]int, count)
	for i := 0; i < count; i++ {
		if len(entries) < 20 {
			t.Fatalf("xref truncated after %d entries (want %d)", i, count)
		}
		offsets[i] = atoiLine(entries[:20])
		entries = entries[20:]
	}
	for i, off := range offsets[1:] { // skip the free entry (object 0)
		objNum := i + 1
		prefix := []byte(fmt.Sprintf("%d 0 obj", objNum))
		if off < 0 || off >= len(pdf) || !bytes.HasPrefix(pdf[off:], prefix) {
			t.Fatalf("xref offset for object %d = %d, does not point at %q", objNum, off, prefix)
		}
	}

	if !bytes.Contains(pdf, []byte("1 0 obj\n<< /Type /Catalog")) {
		t.Fatal("object 1 is not the catalog")
	}
	if !bytes.Contains(pdf, []byte("/Root 1 0 R")) {
		t.Fatal("trailer does not point /Root at the catalog")
	}

	pages := countPages(pdf)
	if wantPages > 0 && pages != wantPages {
		t.Fatalf("page count = %d, want %d", pages, wantPages)
	}
	if declared := declaredPageCount(pdf); declared != pages {
		t.Fatalf("/Count says %d pages but %d /Type /Page objects exist", declared, pages)
	}
	return pages
}

// countPages counts "/Type /Page" objects (excluding the "/Type /Pages" tree).
func countPages(pdf []byte) int {
	n := 0
	for idx := 0; ; {
		i := bytes.Index(pdf[idx:], []byte("/Type /Page"))
		if i < 0 {
			break
		}
		pos := idx + i + len("/Type /Page")
		if pos >= len(pdf) || pdf[pos] != 's' {
			n++
		}
		idx = pos
	}
	return n
}

// declaredPageCount extracts the /Count value from the page tree object.
func declaredPageCount(pdf []byte) int {
	i := bytes.Index(pdf, []byte("/Type /Pages"))
	if i < 0 {
		return -1
	}
	j := bytes.Index(pdf[i:], []byte("/Count "))
	if j < 0 {
		return -1
	}
	return atoiLine(pdf[i+j+len("/Count "):])
}

func atoiLine(b []byte) int {
	end := 0
	for end < len(b) && b[end] >= '0' && b[end] <= '9' {
		end++
	}
	n, _ := strconv.Atoi(string(b[:end]))
	return n
}

func excerpt(b []byte) string {
	if len(b) > 120 {
		b = b[:120]
	}
	return string(b)
}

func isMP4(b []byte) bool {
	return len(b) >= 8 && string(b[4:8]) == "ftyp"
}

// fixtureDownloader returns a DownloadMediaFunc serving one fixed payload.
func fixtureDownloader(data []byte, mime string) DownloadMediaFunc {
	return func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return data, mime, nil
	}
}

// ── real dispatcher integration (temp store, full guard + credit pipeline) ──

// converterPipeline wires a real Dispatcher over the converter family and a
// temp store. It proves the usage contract end-to-end: the handler returns a
// UsageError, the dispatcher refunds in FULL, sends exactly ONE hint, and never
// marks the frame failed. The two fake bugs this catches are exactly the ones
// the fake-media harness could hide: turning a UsageError into a media failure,
// and promoting optional verbs onto a plain adapter via embedding.
type converterPipeline struct {
	d    *dispatch.Dispatcher
	db   *store.DB
	msgr *converterMediaFake
}

func newConverterPipeline(t *testing.T, media MediaMessenger, money int64) *converterPipeline {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "conv.sqlite")})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.GetOrCreateProfile(context.Background(), userJID, "ConverterUser"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if money > 0 {
		if err := db.AddCredits(context.Background(), userJID, money); err != nil {
			t.Fatalf("fund: %v", err)
		}
	}
	reg := dispatch.NewRegistry()
	deps := &Deps{Media: media, DownloadMedia: nil} // no media: forces the usage branch
	if err := registerConverterCommands(reg, deps); err != nil {
		t.Fatalf("register: %v", err)
	}
	router := reg.Freeze()
	reply := replyOf(media)
	return &converterPipeline{
		db:   db,
		msgr: media.(*converterMediaFake),
		d: &dispatch.Dispatcher{
			Router: router, Credits: credits.NewService(db), DB: db,
			Deduper:       ingest.NewDeduper(0, 0, 0),
			Reply:         reply,
			Owner:         func(string, string) bool { return false },
			AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
		},
	}
}

// creditsOf reads the user's spendable balance.
func (p *converterPipeline) credits(t *testing.T) int64 {
	t.Helper()
	prof, err := p.db.GetProfile(context.Background(), userJID)
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	return prof.Credits
}

// TestConverterUsageRefundsThroughRealDispatcher proves the two harness bugs
// catch at the real pipeline: a media-less .tomp3 (cost 2) returns ResultOK
// (usage is a served outcome), refunds the FULL charge, sends exactly one hint,
// and does NOT route through the media-failure refund path.
func TestConverterUsageRefundsThroughRealDispatcher(t *testing.T) {
	p := newConverterPipeline(t, &converterMediaFake{}, 50)
	env := converterEnvelope("tomp3", ingest.MediaNone, nil, "")
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("media-less .tomp3 = %v, want ResultOK (usage outcome)", got)
	}
	if bal := p.credits(t); bal != 50 {
		t.Fatalf("balance = %d, want 50 (full refund of the cost-2 reservation)", bal)
	}
	if len(p.msgr.reply) != 1 {
		t.Fatalf("replies = %v, want exactly one usage hint", p.msgr.reply)
	}
	if strings.Contains(p.msgr.reply[0], "gagal") || strings.Contains(p.msgr.reply[0], "refund") {
		t.Fatalf("usage reply leaked failure/refund wording: %q", p.msgr.reply[0])
	}
}

// TestConverterCapabilityMissRefundsThroughRealDispatcher proves a plain
// adapter (no SendAudioMime / SendVideoGif / SendDocument) yields a usage
// refund — never a mislabelled file and never a burned charge — for each
// capability-dependent alias.
func TestConverterCapabilityMissRefundsThroughRealDispatcher(t *testing.T) {
	cases := []struct {
		cmd  string
		kind ingest.MediaKind
		args string
	}{
		{"togif", ingest.MediaSticker, ""},
		{"textdoc", ingest.MediaNone, "halo"},
	}
	for _, tc := range cases {
		t.Run(tc.cmd, func(t *testing.T) {
			media := &plainMediaFake{}
			dir := t.TempDir()
			db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "c.sqlite")})
			if err != nil {
				t.Fatalf("store: %v", err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if _, err := db.GetOrCreateProfile(context.Background(), userJID, "U"); err != nil {
				t.Fatal(err)
			}
			if err := db.AddCredits(context.Background(), userJID, 50); err != nil {
				t.Fatal(err)
			}
			reg := dispatch.NewRegistry()
			// A downloader is present so the capability branch (not the
			// missing-adapter branch) is what fires.
			deps := &Deps{Media: media, DownloadMedia: fixtureDownloader(converterAnimatedWebP(t), "image/webp")}
			if err := registerConverterCommands(reg, deps); err != nil {
				t.Fatal(err)
			}
			d := &dispatch.Dispatcher{
				Router: reg.Freeze(), Credits: credits.NewService(db), DB: db,
				Deduper:       ingest.NewDeduper(0, 0, 0),
				Reply:         &media.baseMediaFake,
				Owner:         func(string, string) bool { return false },
				AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
			}
			env := converterEnvelope(tc.cmd, tc.kind, nil, tc.args)
			if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
				t.Fatalf(".%s = %v, want ResultOK (usage outcome)", tc.cmd, got)
			}
			prof, err := db.GetProfile(context.Background(), userJID)
			if err != nil {
				t.Fatal(err)
			}
			if prof.Credits != 50 {
				t.Fatalf("balance = %d, want 50 (capability miss must refund fully)", prof.Credits)
			}
			if len(media.videos) != 0 || len(media.images) != 0 || len(media.audios) != 0 {
				t.Fatal("capability miss sent media (mislabelled file)")
			}
		})
	}
}
