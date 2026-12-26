// maker_cmds.go — Milestone M4: sticker & image-maker command family
// (.s/.swm/.burik/.smeme/.qc/.brat/.triggered). No-work paths (missing media,
// missing text, missing .swm pack name, no media adapter, unsupported media)
// return a shared *dispatch.UsageError so the dispatcher owns the single hint
// and the full refund; genuine processing/send failures return normally.
package commands

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/media/sticker"
	"github.com/imlangley/rhinzero-go/internal/proctree"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func registerMakerCommands(reg *dispatch.Registry, deps *Deps) error {
	specs := []dispatch.RouteSpec{
		{Name: "s", Aliases: []string{"sticker", "setiker", "stiker", "stc", "stkr"},
			Category: "maker", AllowReaction: true, Description: "Buat stiker dari gambar atau video",
			Usage:   []string{"{c}s", "{c}s teks", "{c}s |teks", "{c}s atas|bawah"},
			Handler: deps.stickerCmd("")},
		{Name: "soundsticker", Aliases: []string{"sndsticker", "sndstik", "stikersuara", "ss", "sa", "stikeraudio", "audiosticker", "soundstiker"},
			Category: "maker", Description: "Buat stiker animasi bersuara",
			Usage:   []string{"{c}soundsticker (balas video bersuara, maksimal 10 detik)"},
			Handler: deps.soundStickerCmd()},
		{Name: "swm", Aliases: []string{"stickerwm", "setikerwm", "colongstiker", "colongstc", "colongsticker"},
			Category: "maker", Description: "Buat stiker dengan nama paket sendiri",
			Usage:   []string{"{c}swm <nama pack>"},
			Handler: deps.stickerCmd("wm")},
		{Name: "burik", Aliases: []string{"burikan", "blur"},
			Category: "maker", AllowReaction: true, Description: "Turunkan kualitas media",
			Usage:   []string{"{c}burik", "{c}blur"},
			Handler: deps.burikCmd()},
		{Name: "smeme", Aliases: []string{"stickermeme", "stikermeme"},
			Category: "maker", Description: "Buat stiker meme",
			Usage:   []string{"{c}smeme teks bawah", "{c}smeme atas | bawah"},
			Handler: deps.smemeCmd()},
		{Name: "qc", Aliases: []string{"quoted"},
			Category: "maker", Description: "Buat stiker gelembung chat",
			Usage:   []string{"{c}qc <teks> [--timestamp=HH:MM]"},
			Handler: deps.qcCmd()},
		{Name: "triggered", Aliases: []string{"triggered-image", "triggered-video"},
			Category: "maker", Description: "Beri efek triggered pada gambar",
			Usage:   []string{"{c}triggered"},
			Handler: deps.triggeredCmd()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// stickerMetadata builds the WhatsApp EXIF pack metadata — v1 hardcodes the
// 『 R 』 pair on every default sticker path (helpers/Events/maker.js).
func (d *Deps) stickerMetadata() sticker.Metadata {
	return sticker.Metadata{PackName: "『 R 』", Publisher: "『 R 』"}
}

// unavailableMediaHint is the honest no-work message when a frame carries no
// downloadable payload. It must not name a specific command (requireMedia is
// shared by .s/.swm/.burik/.smeme/.triggered/.ss) and must not claim the media
// expired or was deleted — only that the bot has nothing to work with.
const unavailableMediaHint = "medianya ga bisa gua ambil nih, kirim ulang medianya terus jalanin lagi ya"

// requireMedia resolves the input media for a maker command. On miss (no
// attachment/quoted media, or no adapter wired) it returns ok=false with a
// *dispatch.UsageError carrying the hint — the dispatcher owns that single
// message and the full refund, so the handler just returns mediaErr. A frame
// with no usable payload (ErrMediaUnavailable) is also a no-work outcome; any
// other download failure is genuine and marks the media failed so the
// dispatcher logs the real cause instead of an err=null media_failed.
func (d *Deps) requireMedia(ctx context.Context, cc *dispatch.CommandContext, usage string) ([]byte, string, string, bool, error) {
	env := cc.Envelope
	hasMedia := env.Media.Kind != ingest.MediaNone || (env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone)
	if !hasMedia || d.Media == nil || d.DownloadMedia == nil {
		// v1 maker.js:330: no media → usage outcome only, never a failure.
		return nil, "", "", false, &dispatch.UsageError{Message: usage}
	}
	data, mime, err := d.DownloadMedia(ctx, env)
	if err != nil {
		if errors.Is(err, ErrMediaUnavailable) {
			return nil, "", "", false, &dispatch.UsageError{Message: unavailableMediaHint}
		}
		cc.MarkMediaFailed()
		return nil, "", "", false, fmt.Errorf("media download: %w", err)
	}
	if len(data) == 0 {
		cc.MarkMediaFailed()
		return nil, "", "", false, fmt.Errorf("media download: empty response")
	}
	return data, mime, env.MessageID, true, nil
}

// ── .s / .swm ───────────────────────────────────────────────────────────────

func (d *Deps) stickerCmd(mode string) dispatch.HandlerFunc {
	// v1 works on reply/attached media (no caption required).
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		usage := uiJoin("Buat stiker dari gambar atau video.", mediaUsage("gambar atau video maksimal 10 detik", menuPrefix(cc.Envelope.Prefix)+fallback(cc.Envelope.Command, "s")))
		// .swm requires a pack name; validate it BEFORE any media download so
		// a missing name is a pure usage outcome with no side effect.
		var pack string
		var top, bottom string
		var meme, singleText bool
		if mode == "wm" {
			pack = strings.TrimSpace(cc.Envelope.RawArgs)
			if pack == "" {
				return &dispatch.UsageError{Message: uiJoin("nama paket stikernya belum ada nih.", usageSteps(menuPrefix(cc.Envelope.Prefix)+"swm <nama paket> (balas stiker atau gambar)"))}
			}
		} else if raw := strings.TrimSpace(cc.Envelope.RawArgs); raw != "" {
			// `.s teks` (bottom text) and `.s atas|bawah` render a meme; empty
			// args keep the plain sticker path.
			top, bottom = splitMemeText(raw)
			meme = strings.Contains(raw, "|")
			singleText = !meme
		}
		data, _, quotedID, ok, mediaErr := d.requireMedia(ctx, cc, usage)
		if !ok {
			return mediaErr
		}
		// Content decides the sticker class: a document's declared MIME/filename
		// is user-chosen, so a PNG/MP4 sent "as document" is still an image/video
		// and a text file labelled image/png is refused.
		kind := sniffStickerInput(data)
		if kind == stickerInputNone {
			return &dispatch.UsageError{Message: usage}
		}
		if meme {
			return d.renderMemeSticker(ctx, cc, data, quotedID, top, bottom)
		}
		// shortcut: v1 also renders video memes; this port has no video meme
		// renderer, so single text on a real video stays a plain sticker.
		if singleText && kind.image() {
			return d.renderMemeSticker(ctx, cc, data, quotedID, top, bottom)
		}
		meta := d.stickerMetadata()
		if mode == "wm" {
			// v1 maker.js:462-506: the whole args text is the packname.
			meta.PackName = pack
		}
		webp, _, err := ffmpeg.ConvertToSticker(ctx, data, kind.animated(), meta)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("sticker: %w", err)
		}
		if err := d.Media.SendSticker(ctx, cc.Envelope.ChatJID, quotedID, webp); err != nil {
			return fmt.Errorf("sticker send: %w", err)
		}
		return nil
	}
}

type withoutPackKey struct{}

// WithoutPack marks a sticker made from typed text or someone else's picture
// (.qc, .brat, .emojimix, .pinstik): it is sent but never kept in the pool.
func WithoutPack(ctx context.Context) context.Context {
	return context.WithValue(ctx, withoutPackKey{}, true)
}

// SkipsPack reports a send marked by WithoutPack.
func SkipsPack(ctx context.Context) bool {
	skip, _ := ctx.Value(withoutPackKey{}).(bool)
	return skip
}

// SoundStickerMessenger is optional so existing media adapters/fakes stay valid.
type SoundStickerMessenger interface {
	SendSoundSticker(context.Context, string, string, []byte, []byte, uint32, []byte) error
}

func (d *Deps) soundStickerCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		command := fallback(cc.Envelope.Command, "soundsticker")
		usage := uiJoin(uiBold("Stiker Suara"), uiNote("Gunakan video bersuara. Durasi stiker maksimal 10 detik."),
			uiSteps("Lampirkan video, atau balas pesan videonya.", "Ketik "+uiCommand(prefix+command)+"."))
		kind := cc.Envelope.Media.Kind
		if q := cc.Envelope.Quoted; q != nil && q.Media.Kind != ingest.MediaNone {
			kind = q.Media.Kind
		}
		sender, ready := d.Media.(SoundStickerMessenger)
		// A document is a candidate too: the WhatsApp document kind says nothing
		// about the payload (a video can be sent "as document"), so the real
		// container is decided from the downloaded bytes below.
		if (kind != ingest.MediaVideo && kind != ingest.MediaDocument) || !ready || d.DownloadMedia == nil {
			return &dispatch.UsageError{Message: usage}
		}
		data, _, quotedID, ok, err := d.requireMedia(ctx, cc, usage)
		if !ok {
			return err
		}
		if sniffStickerInput(data) != stickerInputVideo {
			return &dispatch.UsageError{Message: usage}
		}
		webp, opus, durationMS, waveform, err := makeSoundSticker(ctx, data, d.stickerMetadata())
		if errors.Is(err, errSoundNoAudio) {
			// No audio is a no-work outcome: one clear hint and a full refund,
			// never the generic media-failure line.
			return &dispatch.UsageError{Message: "video ini ga ada suaranya nih, jadi ga bisa gua jadiin stiker suara ya. kirim video yang ada suaranya ya."}
		}
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("sound sticker: %w", err)
		}
		if err := sender.SendSoundSticker(ctx, cc.Envelope.ChatJID, quotedID, webp, opus, durationMS, waveform); err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("sound sticker send: %w", err)
		}
		return nil
	}
}

// stickerPhaseBudget is the sound-sticker encoding budget. The sticker ladder
// needs v1's predictor (1s probe + up to 3 full encodes) plus a full-length
// last-resort encode; 120s leaves room for that on a slow host without
// inheriting the time already spent on trim/audio.
const stickerPhaseBudget = 120 * time.Second

// soundTranscodeBudget covers the bounded Opus extraction (and, on the
// shortened-ladder branch, its re-encode) plus the PCM decode. The sticker
// ladder has its own budget.
const soundTranscodeBudget = 180 * time.Second

// maxSoundStickerPCM is exactly the sticker length of 16 kHz mono s16le. Opus
// padding can decode a few samples past the trim point, so the raw PCM is
// clamped here instead of rejecting the whole sticker for being 16 bytes over.
const maxSoundStickerPCM = media.MaxStickerSeconds * 16000 * 2

func clampSoundStickerPCM(pcm []byte) []byte {
	if len(pcm) > maxSoundStickerPCM {
		return pcm[:maxSoundStickerPCM]
	}
	return pcm
}

func makeSoundSticker(ctx context.Context, video []byte, meta sticker.Metadata) ([]byte, []byte, uint32, []byte, error) {
	if len(video) == 0 || len(video) > ffmpeg.MaxConvertInputBytes {
		return nil, nil, 0, nil, fmt.Errorf("video is %d bytes, must contain 1..%d", len(video), ffmpeg.MaxConvertInputBytes)
	}
	// 180s: the bounded Opus extraction (plus a re-encode on the shortened-ladder
	// branch) and the PCM decode share this budget; the sticker ladder has its own.
	jobCtx, cancel := context.WithTimeout(ctx, soundTranscodeBudget)
	defer cancel()
	// Extract the bounded Opus track first, at the full sticker cap. A video with
	// no audio fails here after one cheap -vn pass instead of after the whole
	// sticker ladder, and the common 10s result is reused unchanged below.
	opus, err := encodeSoundOpus(jobCtx, video, ffmpeg.MaxVideoStickerSeconds)
	if err != nil {
		return nil, nil, 0, nil, err
	}
	// The sticker ladder gets its own deadline from the caller ctx. Sharing the
	// 60s job budget made the ladder start with almost nothing left.
	stickerCtx, stickerCancel := context.WithTimeout(ctx, stickerPhaseBudget)
	defer stickerCancel()
	webp, used, err := ffmpeg.ConvertToSticker(stickerCtx, video, true, meta)
	if err != nil {
		return nil, nil, 0, nil, err
	}
	// The ladder may shorten the animation as a last resort; the audio track must
	// be cut to the exact same length. Only a shortened ladder pays a re-encode.
	duration := int(used.DurationSeconds)
	if duration <= 0 || duration > media.MaxStickerSeconds {
		duration = media.MaxStickerSeconds
	}
	if duration != media.MaxStickerSeconds {
		if opus, err = encodeSoundOpus(jobCtx, video, duration); err != nil {
			return nil, nil, 0, nil, err
		}
	}
	pcm, err := soundTranscode(jobCtx, opus, []string{"-map", "0:a:0", "-vn", "-ac", "1", "-ar", "16000", "-f", "s16le"}, maxSoundStickerPCM+2*16000)
	if err != nil {
		return nil, nil, 0, nil, err
	}
	// Opus pre-skip/padding can add a few samples past the 10 s trim; keep the
	// sticker valid instead of failing on a 16-byte overflow.
	pcm = clampSoundStickerPCM(pcm)
	if len(pcm)%2 != 0 {
		return nil, nil, 0, nil, fmt.Errorf("invalid PCM sample length")
	}
	// Decoded samples exclude Opus pre-skip/padding; container duration does not.
	durationMS := uint32((len(pcm)/2*1000 + 15999) / 16000)
	if durationMS == 0 || durationMS > media.MaxStickerSeconds*1000 {
		return nil, nil, 0, nil, fmt.Errorf("audio duration %d ms is outside 1..%d", durationMS, media.MaxStickerSeconds*1000)
	}
	return webp, opus, durationMS, soundWaveform(pcm), nil
}

// errSoundNoAudio marks a source whose audio track is absent or empty. The
// command reports it as a clear no-work reason (full refund), never as the
// generic "gagal diproses" failure.
var errSoundNoAudio = errors.New("source has no audio")

// soundNoAudioError reports whether a soundTranscode failure means the source
// carries no usable audio: ffmpeg maps no audio stream, or the produced track
// was empty. Every other ffmpeg failure stays a genuine error.
func soundNoAudioError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "matches no streams") ||
		strings.Contains(msg, "does not contain any stream") ||
		strings.Contains(msg, "output file is empty")
}

// encodeSoundOpus extracts a bounded mono Opus track from video. seconds caps
// the trim; the caller passes the sticker's used duration so the audio and the
// animation stay the same length. Extracting first also rejects a video with no
// audio before the sticker ladder runs.
func encodeSoundOpus(ctx context.Context, video []byte, seconds int) ([]byte, error) {
	opus, err := soundTranscode(ctx, video, []string{
		"-map", "0:a:0", "-vn", "-t", strconv.Itoa(seconds), "-c:a", "libopus", "-f", "ogg",
		"-b:a", "48k", "-ac", "1", "-ar", "48000", "-map_metadata", "-1",
		"-application", "voip", "-compression_level", "5", "-page_duration", "20000",
		// AAC priming/edit lists start the first packets at a negative PTS. The
		// Ogg muxer then writes wrapped granule positions and the demuxer
		// rejects every packet ("Unsupported huge granule pos"), so the PCM
		// decode below silently produces an empty file. Shift to zero first.
		"-avoid_negative_ts", "make_zero",
	}, ffmpeg.MaxConvertOutputBytes)
	if err != nil {
		if soundNoAudioError(err) {
			return nil, fmt.Errorf("%w: %v", errSoundNoAudio, err)
		}
		return nil, err
	}
	return opus, nil
}

// soundTranscode reuses the runner's binary/timeout and the shared bounded file
// reader; whitelisted containers exclude playlists and local-file indirection.
func soundTranscode(ctx context.Context, input []byte, outArgs []string, cap int64) ([]byte, error) {
	dir, err := os.MkdirTemp("", "rhinzero-sound-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	in, out := filepath.Join(dir, "input.bin"), filepath.Join(dir, "output.bin")
	if err := os.WriteFile(in, input, 0600); err != nil {
		return nil, err
	}
	diagnostics, err := os.Create(filepath.Join(dir, "stderr"))
	if err != nil {
		return nil, err
	}
	defer diagnostics.Close()
	r := ffmpeg.NewRunner()
	ctx, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()
	args := []string{"-hide_banner", "-nostdin", "-y", "-loglevel", "error", "-protocol_whitelist", "file,pipe",
		"-format_whitelist", "mov,matroska,webm,avi,mpeg,mpegts,flv,ogg", "-threads", "4", "-i", in}
	args = append(args, outArgs...)
	args = append(args, "-threads", "4", "-fs", strconv.FormatInt(cap+1, 10), out)
	cmd := exec.CommandContext(ctx, r.Bin, args...)
	proctree.Configure(cmd, proctree.DefaultGrace)
	cmd.Stderr = diagnostics
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("sound ffmpeg: %w", ctx.Err())
		}
		if _, seekErr := diagnostics.Seek(0, io.SeekStart); seekErr != nil {
			return nil, fmt.Errorf("sound ffmpeg: %w", err)
		}
		detail, _ := io.ReadAll(io.LimitReader(diagnostics, 8192))
		return nil, fmt.Errorf("sound ffmpeg: %w: %s", err, strings.TrimSpace(string(detail)))
	}
	return readMediaFile(out, cap)
}

// soundWaveform matches v1's mean absolute amplitude, normalized to 64 bars.
func soundWaveform(pcm []byte) []byte {
	bars := make([]byte, 64)
	samples, block := len(pcm)/2, (len(pcm)/2+63)/64
	var levels [64]float64
	peak := 0.001
	for bar := range bars {
		start, end := bar*block, min((bar+1)*block, samples)
		for i := start; i < end; i++ {
			v := int32(int16(binary.LittleEndian.Uint16(pcm[2*i:])))
			if v < 0 {
				v = -v
			}
			levels[bar] += float64(v) / 32768
		}
		if end > start {
			levels[bar] /= float64(end - start)
		}
		peak = max(peak, levels[bar])
	}
	for i := range bars {
		bars[i] = byte(levels[i] / peak * 100)
	}
	return bars
}

// ── .burik (burikan, blur) ─────────────────────────────────────────────────

var (
	// burikInputHint is the no-work message when ffmpeg.Burik rejects the source
	// itself (unreadable, over the INPUT byte/dimension/duration bound). OUTPUT
	// cap failures keep their own cause and are reported as pipeline failures,
	// never as this INPUT hint. The MiB figure is ffmpeg.MaxConvertInputBytes —
	// the same bound Burik enforces, not an extra invented limit.
	burikInputHint = burikInputHintText(".")
)

func burikInputHintText(prefix string) string {
	return fmt.Sprintf(
		"file aslinya belum bisa gua proses. kecilkan resolusi gambar atau potong video/audio jadi maksimal 10 menit, lalu coba %s atau %s lagi ya.",
		uiCommand(prefix+"burik"), uiCommand(prefix+"blur"),
	)
}

func burikInputHintFor(prefix string) string {
	if menuPrefix(prefix) == "." {
		return burikInputHint
	}
	return burikInputHintText(prefix)
}

// burikAudioAdapterHintText is the full-refund copy when the adapter lacks the
// explicit-MIME audio verb. It applies to EVERY burik audio/voice route
// (all MP3 non-PTT), so it must not suggest a voice-note workaround.
func burikAudioAdapterHintText(prefix string) string {
	return "audio mp3-nya belum bisa gua kirim nih; " + uiCommand(prefix+"burik") + " buat gambar/video masih bisa ya"
}

// burikPlan maps the resolved input kind to the ffmpeg target. v1
// maker.js:953-1047: image/sticker/animated -> JPEG (animated uses its first
// frame), video/gif -> MP4, audio/voice -> MP3. Reaction never changes the
// codec: reaction `mtype` is normalized audio, never "ptt", so every audio route
// stays MP3 non-PTT (no Opus/PTT branch). All audio paths rely on the shared
// ffmpeg.Burik byte/duration safety (64MiB/600s); there is no reply-only 15s
// guard because it was inconsistent with attached/reaction and not a real limit.
func burikPlan(env ingest.Envelope) (target ffmpeg.Format, ok bool) {
	switch converterMediaKind(env) {
	case ingest.MediaImage, ingest.MediaSticker, ingest.MediaAnimatedSticker:
		return ffmpeg.FormatJPEG, true
	case ingest.MediaVideo, ingest.MediaGif:
		return ffmpeg.FormatMP4, true
	case ingest.MediaAudio, ingest.MediaVoiceNote:
		return ffmpeg.FormatMP3, true
	default:
		return "", false
	}
}

func (d *Deps) burikCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		usage := commandUsage("Turunkan kualitas atau buramkan media.", prefix+"burik (balas gambar, video, atau audio)", prefix+"blur (balas gambar, video, atau audio)")
		target, ok := burikPlan(env)
		if !ok {
			return &dispatch.UsageError{Message: usage}
		}
		// v1 maker.js:993-997 sends audio with explicit mimetype "audio/mpeg"
		// (non-PTT), so the adapter must expose that verb. Check it BEFORE the
		// download: a missing verb is a cheap full refund, never wasted work.
		var mimeSender AudioMimeSender
		if target == ffmpeg.FormatMP3 {
			cap, okCap := d.Media.(AudioMimeSender)
			if !okCap {
				return &dispatch.UsageError{Message: burikAudioAdapterHintText(prefix)}
			}
			mimeSender = cap
		}
		data, _, quotedID, ok, mediaErr := d.requireMedia(ctx, cc, usage)
		if !ok {
			return mediaErr
		}
		out, err := ffmpeg.Burik(ctx, data, target, env.Command == "blur")
		if err != nil {
			if errors.Is(err, ffmpeg.ErrBurikInput) {
				// INPUT policy, not a pipeline failure: keep the cause joined for
				// logs while the dispatcher refunds in full and says one hint.
				return errors.Join(&dispatch.UsageError{Message: burikInputHintFor(prefix)}, err)
			}
			cc.MarkMediaFailed()
			return fmt.Errorf("burik: %w", err)
		}
		switch target {
		case ffmpeg.FormatJPEG:
			if err := d.Media.SendImage(ctx, env.ChatJID, quotedID, "", out); err != nil {
				return fmt.Errorf("burik send: %w", err)
			}
		case ffmpeg.FormatMP4:
			if err := d.Media.SendVideo(ctx, env.ChatJID, quotedID, "", out); err != nil {
				return fmt.Errorf("burik send: %w", err)
			}
		case ffmpeg.FormatMP3:
			if err := mimeSender.SendAudioMime(ctx, env.ChatJID, quotedID, "audio/mpeg", out); err != nil {
				return fmt.Errorf("burik send: %w", err)
			}
		}
		return nil
	}
}

// ── .smeme (stickermeme, stikermeme) ───────────────────────────────────────

// splitMemeText splits the raw caption on the first `|`: left is the top text,
// right the bottom text. No pipe means bottom; a leading pipe means top-only
// (operator shorthand). Two nonempty sides keep their original positions.
func splitMemeText(raw string) (top, bottom string) {
	left, right, ok := strings.Cut(strings.TrimSpace(raw), "|")
	if !ok {
		return "", left
	}
	left, right = strings.TrimSpace(left), strings.TrimSpace(right)
	if left == "" {
		return right, ""
	}
	return left, right
}

// renderMemeSticker draws the caption on the 512 canvas and sends it through
// the shared sticker pipeline. The caller validates text and fetches media.
func (d *Deps) renderMemeSticker(ctx context.Context, cc *dispatch.CommandContext, data []byte, quotedID, top, bottom string) error {
	// Fill the 512 square first: the meme text is drawn on the
	// final sticker canvas, not on the raw source dimensions.
	img, _, err := mediaimage.DecodeBounded(bytes.NewReader(data), int64(len(data)), 4096)
	if err != nil {
		cc.MarkMediaFailed()
		return fmt.Errorf("smeme decode: %w", err)
	}
	drawn := drawMemeText(mediaimage.ResizeFit512(img), top, bottom)
	var buf bytes.Buffer
	if err := png.Encode(&buf, drawn); err != nil {
		cc.MarkMediaFailed()
		return fmt.Errorf("smeme encode: %w", err)
	}
	webp, _, err := ffmpeg.ConvertToSticker(ctx, buf.Bytes(), false, d.stickerMetadata())
	if err != nil {
		cc.MarkMediaFailed()
		return fmt.Errorf("smeme sticker: %w", err)
	}
	if err := d.Media.SendSticker(ctx, cc.Envelope.ChatJID, quotedID, webp); err != nil {
		return fmt.Errorf("smeme send: %w", err)
	}
	return nil
}

func (d *Deps) smemeCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		usage := commandUsage("Buat stiker meme dari gambar.", prefix+"smeme <teks bawah> (balas gambar)", prefix+"smeme <teks atas>|<teks bawah> (balas gambar)")
		// v1 renderMemeSticker throws "Sertakan teks meme" on empty text;
		// validate it BEFORE the media fetch so a missing caption is a pure
		// usage outcome with no side effect.
		top, bottom := splitMemeText(cc.Envelope.RawArgs)
		if top == "" && bottom == "" {
			return &dispatch.UsageError{Message: uiJoin("teks memenya belum ada nih.", usageSteps(prefix+"smeme <teks bawah> (balas gambar)", prefix+"smeme <teks atas>|<teks bawah> (balas gambar)"))}
		}
		data, _, quotedID, ok, mediaErr := d.requireMedia(ctx, cc, usage)
		if !ok {
			return mediaErr
		}
		if !sniffStickerInput(data).image() {
			return &dispatch.UsageError{Message: usage}
		}
		return d.renderMemeSticker(ctx, cc, data, quotedID, top, bottom)
	}
}

// ── .qc (quoted) ────────────────────────────────────────────────────────────

func (d *Deps) qcCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		text, ts, err := splitIQCArgs(cc.Envelope.RawArgs, "qc", menuPrefix(cc.Envelope.Prefix))
		if err != nil {
			return err
		}
		return d.iosQuoteSticker(ctx, cc, text, ts)
	}
}

// ── .triggered (triggered-image, triggered-video) ──────────────────────────

func (d *Deps) triggeredCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		usage := uiJoin("Beri efek triggered pada gambar.", mediaUsage("gambar", prefix+"triggered"))
		data, _, quotedID, ok, mediaErr := d.requireMedia(ctx, cc, usage)
		if !ok {
			return mediaErr
		}
		if !sniffStickerInput(data).image() {
			return &dispatch.UsageError{Message: usage}
		}
		img, _, err := mediaimage.DecodeBounded(bytes.NewReader(data), int64(len(data)), 4096)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("triggered decode: %w", err)
		}
		// Frame-shaken GIF goes through the animated sticker ladder; the
		// source pipeline renders it as a short animated WebP sticker.
		webp, _, err := ffmpeg.ConvertToSticker(ctx, renderTriggered(img), true, d.stickerMetadata())
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("triggered: %w", err)
		}
		if err := d.Media.SendSticker(ctx, cc.Envelope.ChatJID, quotedID, webp); err != nil {
			return fmt.Errorf("triggered send: %w", err)
		}
		return nil
	}
}
