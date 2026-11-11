// ai_cmds.go — Milestone M3: AI chat (.rhin/.resetaichat) and image edit
// (.txt2img/.imageedit/.aipreset/.aiedit). All handlers are pure closures over
// Deps; they degrade gracefully when the AI provider is absent.
package commands

import (
	"context"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/ai/vision"
	"github.com/imlangley/rhinzero-go/internal/credits"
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
		text := strings.TrimSpace(env.RawArgs)
		// Image input: either quoted image or attached image → vision turn.
		hasImage := imagePresent(env)
		images := d.collectImages(ctx, env, hasImage)
		if hasImage && len(images) == 0 {
			// Image present but download failed; the error return refunds.
			cc.MarkMediaFailed()
			return nil
		}
		// Nothing to answer: no text and no usable image. Return the usage hint
		// WITHOUT calling the provider (an empty user turn produces the "empty
		// room" hallucination this whole lane exists to prevent).
		if text == "" && len(images) == 0 {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				"mau ngobrol apa? ketik `.rhin <pesan>` atau kirim/reply gambar buat dianalisa ya 🙌")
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
				HasMedia:  hasImage,
			},
			Turn: d.buildTurnContext(ctx, cc),
		}
		result, err := d.AI.RunTurn(ctx, req)
		if err != nil {
			return fmt.Errorf("rhin: %w", err)
		}
		if result.Text == "" {
			return nil
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, result.Text)
	}
}

// imagePresent reports whether the frame carries an image-like attachment,
// current or quoted. Voice notes, stickers and other non-vision media are
// deliberately excluded: they must not count as "usable image" (an unsupported
// attachment would otherwise create an empty user turn).
func imagePresent(env ingest.Envelope) bool {
	if env.Media.Kind == ingest.MediaImage {
		return true
	}
	return env.Quoted != nil && env.Quoted.Media.Kind == ingest.MediaImage
}

// buildTurnContext assembles the per-turn prompt context from the live
// envelope, the stored profile and credit status. Group turns never carry
// plan/credit fields — the composer's BuildSelfProfileBlock drops them by
// construction.
//
// Stored name / XP / AI-usage come from store.Profile (d.DB.GetProfile) because
// credits.UserCreditStatus does not expose them; the profile row is the same
// canonical-JID row the credits service reads, so there is no second source of
// truth. A missing row is not an error — the block then carries only what
// PeekStatus knows.
func (d *Deps) buildTurnContext(ctx context.Context, cc *dispatch.CommandContext) pel.TurnContext {
	env := cc.Envelope
	tc := pel.TurnContext{}

	var storedName string
	var xp, aiUsage int
	if d.DB != nil {
		if p, err := d.DB.GetProfile(ctx, credits.CanonicalUserJID(env.SenderJID)); err == nil && p != nil {
			storedName = p.PushName
			xp = int(p.XP)
			aiUsage = int(p.AIUsageCount)
		}
	}

	if d.Credits != nil {
		if st, err := d.Credits.PeekStatus(ctx, env.SenderJID, env.PushName, cc.IsOwner, d.Tiers); err == nil {
			if env.IsGroup {
				st = st.PublicGroupSummary()
			}
			tc.Profile = &composer.ProfileBlockInput{
				Name:         storedName,
				PushName:     env.PushName,
				Plan:         st.PlanName,
				Credits:      int(st.TopupBalance),
				DailyCredits: int(st.PlanRemaining),
				ResetLabel:   st.Window.NextResetLabel,
				Affinity:     st.Affinity.TierLabel,
				XP:           xp,
				AIUsageCount: aiUsage,
				IsGroup:      env.IsGroup,
			}
			tc.Affinity = &composer.AffinityBlockInput{
				Tier:    string(st.Affinity.Tier),
				Label:   st.Affinity.TierLabel,
				XP:      xp,
				IsOwner: cc.IsOwner,
			}
		}
	}
	if env.Quoted != nil && (env.Quoted.Text != "" || env.Quoted.Media.Kind != ingest.MediaNone) {
		// Attribution: prefer the phone form (LIDs are opaque), and split the
		// "@server" tail for the tag — v1 buildReplyContext uses
		// quotedSender.split("@")[0] and marks the bot's own bubbles as YOU.
		who := env.Quoted.Participant
		if env.QuotedParticipantAlt != "" {
			who = env.QuotedParticipantAlt
		}
		tag := jidUserPart(who)
		tc.Quoted = &pel.QuotedContext{
			SenderName: tag,
			SenderTag:  tag,
			IsBot:      tag != "" && tag == jidUserPart(d.BotJID),
			Text:       env.Quoted.Text,
			MediaType:  mediaTypeLabel(env.Quoted.Media.Kind),
		}
	}
	return tc
}

// jidUserPart returns the user half of a JID ("62812@s.whatsapp.net" →
// "62812"); a non-JID string is returned unchanged.
func jidUserPart(jid string) string {
	if i := strings.IndexByte(jid, '@'); i >= 0 {
		return jid[:i]
	}
	return jid
}

// mediaTypeLabel maps a MediaKind onto the short label the reply block shows.
func mediaTypeLabel(k ingest.MediaKind) string {
	switch k {
	case ingest.MediaImage:
		return "image"
	case ingest.MediaVideo:
		return "video"
	case ingest.MediaGif:
		return "gif"
	case ingest.MediaSticker, ingest.MediaAnimatedSticker:
		return "sticker"
	case ingest.MediaAudio:
		return "audio"
	case ingest.MediaVoiceNote:
		return "voice"
	case ingest.MediaDocument:
		return "document"
	default:
		return "none"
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
		presetArg, prompt := "", ""
		if env.Command != "aipreset" {
			// Alias invocation (.naruto): the command word IS the preset, and
			// any trailing text is the free prompt. v1 ai.js:453-455 does the
			// same (cht.cmd → aifilters key).
			presetArg = env.Command
			prompt = strings.TrimSpace(env.RawArgs)
		} else {
			args := env.Args
			// .aipreset or .aipreset list → show preset catalog.
			if len(args) == 0 || strings.EqualFold(args[0], "list") {
				return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, vision.PresetList())
			}
			presetArg = strings.ToLower(args[0])
			// preset + optional prompt text.
			if len(args) > 1 {
				prompt = strings.Join(args[1:], " ")
			}
		}
		if _, ok := vision.FindPreset(presetArg); !ok {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "preset ga ditemukan 🤔 ketik `.aipreset` buat liat daftar preset.\nContoh: `.aipreset naruto`")
		}
		return d.imageEditWithPrompt(ctx, cc, presetArg, prompt)
	}
}

// ── .aiedit (dynamic edit aliases) ───────────────────────────────────────────

func (d *Deps) aiEdit() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		editArg, prompt := "", ""
		if env.Command != "aiedit" {
			// Alias invocation (.ironman): the command word IS the edit, and
			// any trailing text is the free prompt (v1 ai.js:524-525).
			editArg = env.Command
			prompt = strings.TrimSpace(env.RawArgs)
		} else {
			args := env.Args
			// .aiedit or .aiedit list → show edit catalog.
			if len(args) == 0 || strings.EqualFold(args[0], "list") {
				return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, vision.EditList())
			}
			editArg = strings.ToLower(args[0])
			// edit + optional prompt text.
			if len(args) > 1 {
				prompt = strings.Join(args[1:], " ")
			}
		}
		if _, ok := vision.FindEdit(editArg); !ok {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "edit ga ditemukan 🤔 ketik `.aiedit` buat liat daftar edit.\nContoh: `.aiedit ironman`")
		}
		return d.imageEditWithPrompt(ctx, cc, editArg, prompt)
	}
}
