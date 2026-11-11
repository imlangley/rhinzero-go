// maker_cmds.go — Milestone M4: sticker & image-maker command family
// (.s/.swm/.burik/.smeme/.qc/.brat/.triggered). Every handler degrades to a
// usage hint when Deps.Media / Deps.DownloadMedia are absent (test harness).
package commands

import (
	"bytes"
	"context"
	"fmt"
	"image/jpeg"
	"image/png"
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

// requireMedia resolves the input media for a maker command. On miss it calls
// MarkMediaFailed and sends the usage hint; ok=false means stop, and err
// (download failure / empty body) must be returned by the handler so the
// dispatcher logs the real cause instead of an err=null media_failed.
func (d *Deps) requireMedia(ctx context.Context, cc *dispatch.CommandContext, usage string) ([]byte, string, string, bool, error) {
	env := cc.Envelope
	hasMedia := env.Media.Kind != ingest.MediaNone || (env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone)
	if !hasMedia || d.Media == nil || d.DownloadMedia == nil {
		// v1 maker.js:330: no media → usage reply only, never a failure
		// (MarkMediaFailed here made the dispatcher add a refund reply).
		_ = cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
		return nil, "", "", false, nil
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
		data, mime, quotedID, ok, mediaErr := d.requireMedia(ctx, cc, usage)
		if !ok {
			return mediaErr
		}
		meta := d.stickerMetadata()
		if mode == "wm" {
			// v1 maker.js:462-506: the whole args text is the packname
			// (required — usage hint when missing), author stays 『 R 』.
			pack := strings.TrimSpace(cc.Envelope.RawArgs)
			if pack == "" {
				cc.MarkMediaFailed()
				_ = cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
					"bikin sticker dengan watermark teks")
				return nil
			}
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
	const usage = "📎 reply/attach gambar dengan caption `.burik`"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, _, quotedID, ok, mediaErr := d.requireMedia(ctx, cc, usage)
		if !ok {
			return mediaErr
		}
		img, _, err := mediaimage.DecodeBounded(bytes.NewReader(data), int64(len(data)), 4096)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("burik decode: %w", err)
		}
		level := 2
		if n := atoiOr(cc.Envelope.Args, 2); n > 0 {
			level = n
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

// atoiOr reads args[0] as an int, falling back to def.
func atoiOr(args []string, def int) int {
	if len(args) == 0 {
		return def
	}
	n := 0
	for _, r := range args[0] {
		if r < '0' || r > '9' {
			return def
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// ── .smeme (stickermeme, stikermeme) ───────────────────────────────────────

func (d *Deps) smemeCmd() dispatch.HandlerFunc {
	const usage = "📎 reply/attach gambar dengan caption `.smeme teks atas | teks bawah`"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, _, quotedID, ok, mediaErr := d.requireMedia(ctx, cc, usage)
		if !ok {
			return mediaErr
		}
		top, bottom, _ := strings.Cut(strings.TrimSpace(cc.Envelope.RawArgs), "|")
		top, bottom = strings.TrimSpace(top), strings.TrimSpace(bottom)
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
			cc.MarkMediaFailed()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
		}
		if d.Media == nil {
			cc.MarkMediaFailed()
			return nil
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
			cc.MarkMediaFailed()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
		}
		if d.Media == nil {
			cc.MarkMediaFailed()
			return nil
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
