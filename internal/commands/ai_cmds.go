// ai_cmds.go — Milestone M3: AI chat (.rhin/.resetaichat) and image edit
// (.txt2img/.imageedit/.aipreset/.aiedit). All handlers are pure closures over
// Deps; they degrade gracefully when the AI provider is absent.
package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/ai/vision"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// registerAICommands registers the AI command family.
func registerAICommands(reg *dispatch.Registry, deps *Deps) error {
	specs := []dispatch.RouteSpec{
		// .rhin — AI chat + optional vision turn
		{Name: "rhin", Aliases: []string{"autoai", "aichat", "ai_interactive"},
			Category: "ai", Description: "AI chat (PEL tool loop)",
			Handler: deps.rhinCommand()},
		{Name: "resetaichat", Aliases: []string{"clearsesichat"},
			Category: "ai", Description: "Reset sesi AI chat ini",
			Handler: deps.resetAIChat()},
		// .txt2img — text → image
		{Name: "txt2img", Aliases: []string{"text2img", "stablediffusion", "sdimg2img"},
			Category: "ai", Description: "Generate gambar dari teks",
			Handler: deps.txt2img()},
		// .imageedit — i2i with attached/replied image
		{Name: "imageedit", Aliases: []string{"edit", "i2i"},
			Category: "ai", Description: "Edit gambar (reply gambar + prompt)",
			Handler: deps.imageEdit()},
		// .aipreset — style preset list or apply + image
		{Name: "aipreset", Aliases: dynamicPresetAliases(),
			Category: "ai", Description: "AI preset style (naruto/ghibli/disney…)",
			Handler: deps.aiPreset()},
		// .aiedit — color/style edit list or apply + image. Aliases that
		// collide with presets (ghibli lives in both catalogs; the preset
		// wins) are dropped here so the registry's collision check passes.
		{Name: "aiedit", Aliases: dynamicEditAliases(),
			Category: "ai", Description: "AI edit gaya/warna (ironman/chibi…)",
			Handler: deps.aiEdit()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// dynamicPresetAliases adds every vision.Preset.Name as an alias (e.g. .naruto).
func dynamicPresetAliases() []string {
	out := make([]string, 0, len(vision.Presets))
	for _, p := range vision.Presets {
		out = append(out, p.Name)
	}
	return out
}

// dynamicEditAliases adds every vision.Edit.Name as an alias (e.g. .ironman),
// dropping names that a preset already claimed (e.g. ghibli) so registration
// never collides.
func dynamicEditAliases() []string {
	taken := make(map[string]struct{}, len(vision.Presets))
	for _, p := range vision.Presets {
		taken[strings.ToLower(p.Name)] = struct{}{}
	}
	var out []string
	for _, e := range vision.Edits {
		if _, dup := taken[strings.ToLower(e.Name)]; dup {
			continue
		}
		out = append(out, e.Name)
	}
	return out
}

// ── .rhin (autoai, aichat, ai_interactive) ─────────────────────────────────

func (d *Deps) rhinCommand() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if d.AI == nil {
			_ = cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "fitur AI lagi offline nih, coba lagi nanti ya 🙏")
			return nil // AI offline is not a handler error — don't burn credit
		}
		env := cc.Envelope
		text := env.RawArgs
		// Image input: either quoted image or attached image → vision turn.
		hasMedia := env.Media.Kind != ingest.MediaNone || (env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone)
		images := d.collectImages(ctx, env, hasMedia)
		if hasMedia && len(images) == 0 {
			// Media present but download failed; the error return refunds.
			cc.MarkMediaFailed()
			return nil
		}

		req := pel.TurnRequest{
			ChatJID:   env.ChatJID,
			SenderJID: env.SenderJID,
			Text:      text,
			Images:    images,
			ToolContext: ai.ToolContext{
				ChatJID:   env.ChatJID,
				SenderJID: env.SenderJID,
				IsGroup:   env.IsGroup,
				IsOwner:   cc.IsOwner,
				IsAdmin:   cc.IsGroupAdmin,
				HasMedia:  hasMedia,
			},
		}
		result, err := d.AI.RunTurn(ctx, req)
		if err != nil {
			return fmt.Errorf("rhin: %w", err)
		}
		if result.Text == "" {
			// Defensive: an empty success would be a silent blackhole (no reply,
			// no refund). Treat it as a provider failure so the dispatcher
			// refunds and the frame can retry. Never echo the provider body.
			return errors.New("rhin: AI returned an empty completion")
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, result.Text)
	}
}

// collectImages gathers up to one image from the envelope (quoted image takes
// priority, matching v1 behavior). Nil result means the media could not be
// resolved (no downloader, download error, corrupt or oversized image).
func (d *Deps) collectImages(ctx context.Context, env ingest.Envelope, hasMedia bool) []ai.MediaPart {
	if !hasMedia || d.DownloadMedia == nil {
		return nil
	}
	data, mime, err := d.DownloadMedia(ctx, env)
	if err != nil || len(data) == 0 {
		return nil
	}
	if mime, err = vision.ValidateImage(data, mime); err != nil {
		return nil // corrupt / oversized; fall through to text-only turn
	}
	return []ai.MediaPart{{MimeType: mime, Data: data}}
}

// ── .resetaichat (clearsesichat) ─────────────────────────────────────────────

func (d *Deps) resetAIChat() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if d.DB == nil {
			return nil // degrade: no-op
		}
		if err := d.DB.ResetAIChat(ctx, cc.Envelope.ChatJID); err != nil {
			return fmt.Errorf("resetaichat: %w", err)
		}
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "✅ sesi AI chat di-reset. obrolan fresh mulai sekarang! 💬")
	}
}

// ── .txt2img (text2img, stablediffusion, sdimg2img) ────────────────────────

func (d *Deps) txt2img() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		return d.imageEditWithPrompt(ctx, cc, "", cc.Envelope.RawArgs)
	}
}

// ── .imageedit (edit + generic i2i aliases) ─────────────────────────────────

func (d *Deps) imageEdit() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if env.Media.Kind == ingest.MediaNone && (env.Quoted == nil || env.Quoted.Media.Kind == ingest.MediaNone) {
			cc.MarkMediaFailed()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "📎 reply/attach gambar yang mau di-edit, terus ketik `.imageedit [prompt]`\nContoh: `.imageedit bikin anime style`")
		}
		prompt := env.RawArgs
		if prompt == "" {
			prompt = "enhance the image"
		}
		return d.imageEditWithPrompt(ctx, cc, "", prompt)
	}
}

// imageEditWithPrompt runs vision.RunImageEdit and sends the result. Failure
// paths call MarkMediaFailed so the dispatcher refunds the media refund ratio.
func (d *Deps) imageEditWithPrompt(ctx context.Context, cc *dispatch.CommandContext, presetOrEdit, freeText string) error {
	env := cc.Envelope
	if d.ImageEditP == nil {
		cc.MarkMediaFailed()
		_ = cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "image editor lagi ga aktif 🙏 coba lagi nanti.")
		return nil
	}
	var image []byte
	if env.Media.Kind != ingest.MediaNone || (env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone) {
		// All media commands share the Deps.Media interface; without a live
		// adapter (tests) there is nothing to fetch so we flag a media miss.
		if d.Media == nil || d.DownloadMedia == nil {
			cc.MarkMediaFailed()
			_ = cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "📎 butuh gambar dari pesan / reply, tapi adapter media belum siap.")
			return nil
		}
		data, mime, err := d.DownloadMedia(ctx, env)
		if err != nil || len(data) == 0 {
			cc.MarkMediaFailed()
			return nil // dispatcher already sends the generic media-failed reply
		}
		mime, err = vision.ValidateImage(data, mime)
		if err != nil {
			cc.MarkMediaFailed()
			_ = cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "gambar ga didukung 🤔 pakai JPEG/PNG/WebP ukuran < 8MB ya.")
			return nil
		}
		image = data
		_ = mime // RunImageEdit re-validates against the same budget
	}
	resp, err := vision.RunImageEdit(ctx, d.ImageEditP, presetOrEdit, freeText, image)
	if err != nil {
		cc.MarkMediaFailed()
		return fmt.Errorf("imageedit: %w", err)
	}
	if len(resp.Data) == 0 {
		cc.MarkMediaFailed()
		return nil
	}
	caption := strings.TrimSpace(freeText)
	if caption == "" && presetOrEdit != "" {
		caption = presetOrEdit
	}
	if err := d.Media.SendImage(ctx, env.ChatJID, env.MessageID, caption, resp.Data); err != nil {
		return fmt.Errorf("imageedit send: %w", err)
	}
	return nil
}

// ── .aipreset (dynamic preset aliases) ───────────────────────────────────────

func (d *Deps) aiPreset() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		args := env.Args
		// .aipreset or .aipreset list → show preset catalog.
		if len(args) == 0 || strings.EqualFold(args[0], "list") {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, vision.PresetList())
		}
		presetArg := strings.ToLower(args[0])
		if _, ok := vision.FindPreset(presetArg); !ok {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "preset ga ditemukan 🤔 ketik `.aipreset` buat liat daftar preset.\nContoh: `.aipreset naruto`")
		}
		// preset + optional prompt text.
		prompt := ""
		if len(args) > 1 {
			prompt = strings.Join(args[1:], " ")
		}
		return d.imageEditWithPrompt(ctx, cc, presetArg, prompt)
	}
}

// ── .aiedit (dynamic edit aliases) ───────────────────────────────────────────

func (d *Deps) aiEdit() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		args := env.Args
		// .aiedit or .aiedit list → show edit catalog.
		if len(args) == 0 || strings.EqualFold(args[0], "list") {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, vision.EditList())
		}
		editArg := strings.ToLower(args[0])
		if _, ok := vision.FindEdit(editArg); !ok {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "edit ga ditemukan 🤔 ketik `.aiedit` buat liat daftar edit.\nContoh: `.aiedit ironman`")
		}
		// edit + optional prompt text (runs image-edit with the edit prompt).
		prompt := ""
		if len(args) > 1 {
			prompt = strings.Join(args[1:], " ")
		}
		return d.imageEditWithPrompt(ctx, cc, editArg, prompt)
	}
}
