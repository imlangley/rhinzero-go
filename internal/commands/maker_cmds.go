// maker_cmds.go — Milestone M4: sticker & image-maker command family
// (.s/.swm/.burik/.smeme/.qc/.brat/.triggered). Every handler degrades to a
// usage hint when Deps.Media / Deps.DownloadMedia are absent (test harness).
package commands

import (
	"bytes"
	"context"
	"fmt"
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

// stickerMetadata builds the WhatsApp EXIF pack metadata from config.
func (d *Deps) stickerMetadata() sticker.Metadata {
	meta := sticker.Metadata{PackName: "Rhinzero Sticker", Publisher: "Rhinzero"}
	if d.Config != nil {
		snap := d.Config.Snapshot()
		if snap.BotName != "" {
			meta.PackName = snap.BotName + " Sticker"
		}
		if snap.OwnerName != "" {
			meta.Publisher = snap.OwnerName
		}
	}
	return meta
}

// requireMedia resolves the input media for a maker command. On miss it calls
// MarkMediaFailed and sends the usage hint; ok=false means stop.
func (d *Deps) requireMedia(ctx context.Context, cc *dispatch.CommandContext, usage string) ([]byte, string, string, bool) {
	env := cc.Envelope
	hasMedia := env.Media.Kind != ingest.MediaNone || (env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone)
	if !hasMedia || d.Media == nil || d.DownloadMedia == nil {
		cc.MarkMediaFailed()
		_ = cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, usage)
		return nil, "", "", false
	}
	data, mime, err := d.DownloadMedia(ctx, env)
	if err != nil || len(data) == 0 {
		cc.MarkMediaFailed()
		return nil, "", "", false
	}
	return data, mime, env.MessageID, true
}

// ── .s / .swm ───────────────────────────────────────────────────────────────

func (d *Deps) stickerCmd(mode string) dispatch.HandlerFunc {
	const usage = "📎 reply/attach gambar atau video (maks 10 detik) dengan caption `.s`"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, mime, quotedID, ok := d.requireMedia(ctx, cc, usage)
		if !ok {
			return nil
		}
		meta := d.stickerMetadata()
		if mode == "wm" {
			// .swm packname|author
			if pack, author, found := strings.Cut(strings.TrimSpace(cc.Envelope.RawArgs), "|"); found {
				meta.PackName, meta.Publisher = strings.TrimSpace(pack), strings.TrimSpace(author)
			}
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
		data, _, quotedID, ok := d.requireMedia(ctx, cc, usage)
		if !ok {
			return nil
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
		if err := png.Encode(&buf, out); err != nil {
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
		data, _, quotedID, ok := d.requireMedia(ctx, cc, usage)
		if !ok {
			return nil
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
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, usage)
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
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, usage)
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
		data, _, quotedID, ok := d.requireMedia(ctx, cc, usage)
		if !ok {
			return nil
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
