// maker_cmds.go — Milestone M4: sticker & image-maker command family
// (.s/.swm/.burik/.smeme/.qc/.brat/.triggered). No-work paths (missing media,
// missing text, missing .swm pack name, no media adapter, out-of-range level)
// return a shared *dispatch.UsageError so the dispatcher owns the single hint
// and the full refund; genuine processing/send failures return normally.
package commands

import (
	"bytes"
	"context"
	"fmt"
	"image/jpeg"
	"image/png"
	"strconv"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/media/sticker"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func registerMakerCommands(reg *dispatch.Registry, deps *Deps) error {
	specs := []dispatch.RouteSpec{
		{Name: "s", Aliases: []string{"sticker", "setiker", "stiker", "stc", "stkr"},
			Category: "maker", Description: "Jadiin media jadi sticker",
			Handler: deps.stickerCmd("")},
		{Name: "swm", Aliases: []string{"stickerwm", "setikerwm", "colongstiker", "colongstc", "colongsticker"},
			Category: "maker", Description: "Sticker dengan pack|author kustom",
			Handler: deps.stickerCmd("wm")},
		{Name: "burik", Aliases: []string{"burikan", "blur"},
			Category: "maker", Description: "Efek gambar burik/blur",
			Handler: deps.burikCmd()},
		{Name: "smeme", Aliases: []string{"stickermeme", "stikermeme"},
			Category: "maker", Description: "Sticker meme teks atas|bawah",
			Handler: deps.smemeCmd()},
		{Name: "qc", Aliases: []string{"quoted"},
			Category: "maker", Description: "Bubble chat bergaya WA",
			Handler: deps.qcCmd()},
		{Name: "brat", Aliases: []string{"brathd", "bart", "bratgenerator"},
			Category: "maker", Description: "Teks brat-style jadi gambar",
			Handler: deps.bratCmd()},
		{Name: "triggered", Aliases: []string{"triggered-image", "triggered-video"},
			Category: "maker", Description: "Efek triggered GIF",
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

// requireMedia resolves the input media for a maker command. On miss (no
// attachment/quoted media, or no adapter wired) it returns ok=false with a
// *dispatch.UsageError carrying the hint — the dispatcher owns that single
// message and the full refund, so the handler just returns mediaErr. A genuine
// download failure marks the media failed and returns a plain error so the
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
	const usage = "reply/attach gambar atau video (maks 10 detik)"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		// .swm requires a pack name; validate it BEFORE any media download so
		// a missing name is a pure usage outcome with no side effect.
		var pack string
		if mode == "wm" {
			pack = strings.TrimSpace(cc.Envelope.RawArgs)
			if pack == "" {
				return &dispatch.UsageError{Message: "bikin sticker dengan watermark teks"}
			}
		}
		data, mime, quotedID, ok, mediaErr := d.requireMedia(ctx, cc, usage)
		if !ok {
			return mediaErr
		}
		meta := d.stickerMetadata()
		if mode == "wm" {
			// v1 maker.js:462-506: the whole args text is the packname.
			meta.PackName = pack
		}
		isVideo := strings.HasPrefix(mime, "video/") || mime == "image/gif"
		webp, _, err := ffmpeg.ConvertToSticker(ctx, data, isVideo, meta)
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

// ── .burik (burikan, blur) ─────────────────────────────────────────────────

func (d *Deps) burikCmd() dispatch.HandlerFunc {
	const usage = "📎 reply/attach gambar dengan caption `.burik [level 1-10]`"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		level, levelErr := burikLevel(cc.Envelope.Args)
		if levelErr != nil {
			return levelErr
		}
		data, _, quotedID, ok, mediaErr := d.requireMedia(ctx, cc, usage)
		if !ok {
			return mediaErr
		}
		img, _, err := mediaimage.DecodeBounded(bytes.NewReader(data), int64(len(data)), 4096)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("burik decode: %w", err)
		}
		out := mediaimage.ApplyBurik(img, level)
		var buf bytes.Buffer
		// v1 re-encodes the fried image (ffmpeg -q:v 22 jpg). JPEG at quality
		// 90 keeps the full-res result sharp without the PNG cloud cost.
		if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 90}); err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("burik encode: %w", err)
		}
		if err := d.Media.SendImage(ctx, cc.Envelope.ChatJID, quotedID, "", buf.Bytes()); err != nil {
			return fmt.Errorf("burik send: %w", err)
		}
		return nil
	}
}

// burikLevel reads the optional amplitude level for `.burik`. No argument uses
// the v1 default (2); a present argument must be an integer in 1..10 — anything
// else (non-numeric, overflow, out of range) is reported as a usage outcome
// instead of silently falling back to the default. strconv.Atoi rejects
// overflow rather than wrapping the way a hand-rolled digit loop would.
func burikLevel(args []string) (int, error) {
	const def, min, max = 2, 1, 10
	if len(args) == 0 || strings.TrimSpace(args[0]) == "" {
		return def, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(args[0]))
	if err != nil {
		return 0, &dispatch.UsageError{Message: "level burik harus angka 1-10 ya (contoh `.burik 4`)"}
	}
	if n < min || n > max {
		return 0, &dispatch.UsageError{Message: "level burik cuma 1-10 ya"}
	}
	return n, nil
}

// ── .smeme (stickermeme, stikermeme) ───────────────────────────────────────

func (d *Deps) smemeCmd() dispatch.HandlerFunc {
	const usage = "📎 reply/attach gambar dengan caption `.smeme teks atas | teks bawah`"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		// v1 renderMemeSticker throws "Sertakan teks meme" on empty text;
		// validate it BEFORE the media fetch so a missing caption is a pure
		// usage outcome with no side effect.
		top, bottom, _ := strings.Cut(strings.TrimSpace(cc.Envelope.RawArgs), "|")
		top, bottom = strings.TrimSpace(top), strings.TrimSpace(bottom)
		if top == "" && bottom == "" {
			return &dispatch.UsageError{Message: "sertakan teks meme ya, contoh `.smeme teks atas | teks bawah`"}
		}
		data, _, quotedID, ok, mediaErr := d.requireMedia(ctx, cc, usage)
		if !ok {
			return mediaErr
		}
		// Draw the meme text with the pure-Go imaging stack, then push it
		// through the shared sticker pipeline for the EXIF + resize pass.
		img, _, err := mediaimage.DecodeBounded(bytes.NewReader(data), int64(len(data)), 4096)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("smeme decode: %w", err)
		}
		drawn := drawMemeText(img, top, bottom)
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
}

// ── .qc (quoted) ────────────────────────────────────────────────────────────

func (d *Deps) qcCmd() dispatch.HandlerFunc {
	const usage = "💬 `.qc <teks>` buat jadiin teks bubble chat WA"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		text := strings.TrimSpace(env.RawArgs)
		if text == "" {
			return &dispatch.UsageError{Message: usage}
		}
		if d.Media == nil {
			return &dispatch.UsageError{Message: "adapter media belum siap, butuh koneksi WA aktif 🎨"}
		}
		img := renderChatBubble(text, env.PushName)
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("qc encode: %w", err)
		}
		webp, _, err := ffmpeg.ConvertToSticker(ctx, buf.Bytes(), false, d.stickerMetadata())
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("qc sticker: %w", err)
		}
		if err := d.Media.SendSticker(ctx, env.ChatJID, env.MessageID, webp); err != nil {
			return fmt.Errorf("qc send: %w", err)
		}
		return nil
	}
}

// ── .brat (brathd, bart, bratgenerator) ────────────────────────────────────

func (d *Deps) bratCmd() dispatch.HandlerFunc {
	const usage = "🖋️ `.brat <teks>` buat gambar brat-style"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		text := strings.TrimSpace(env.RawArgs)
		if text == "" {
			return &dispatch.UsageError{Message: usage}
		}
		if d.Media == nil {
			return &dispatch.UsageError{Message: "adapter media belum siap, butuh koneksi WA aktif 🎨"}
		}
		img := renderBratImage(text)
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("brat encode: %w", err)
		}
		if err := d.Media.SendImage(ctx, env.ChatJID, env.MessageID, "", buf.Bytes()); err != nil {
			return fmt.Errorf("brat send: %w", err)
		}
		return nil
	}
}

// ── .triggered (triggered-image, triggered-video) ──────────────────────────

func (d *Deps) triggeredCmd() dispatch.HandlerFunc {
	const usage = "📎 reply/attach gambar dengan caption `.triggered`"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, _, quotedID, ok, mediaErr := d.requireMedia(ctx, cc, usage)
		if !ok {
			return mediaErr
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
