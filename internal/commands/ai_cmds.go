// ai_cmds.go — Milestone M3: AI chat (.rhin/.resetaichat) and image edit
// (.txt2img/.imageedit/.aipreset/.aiedit). All handlers are pure closures over
// Deps; they degrade gracefully when the AI provider is absent.
package commands

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/ai/provider"
	"github.com/imlangley/rhinzero-go/internal/ai/vision"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// Outcome contract for this family (see dispatch.UsageError):
//   - "the input was wrong / nothing to do" — no text, no usable media, a
//     missing adapter, an unconfigured provider, or an informational catalog
//     list — returns a *dispatch.UsageError. The dispatcher refunds the lease in
//     FULL exactly once, sends exactly ONE message, and skips the usage counter;
//     the handler must NOT reply on this path.
//   - an ACTUAL failure with a live provider (download error, provider error,
//     unusable provider output, send error) returns a normal error and marks the
//     media failed so the partial refund ratio applies. Returned once.
//
// The error values are constructed inline at each site. The only wrapper is
// aiConfigError, which maps an unset RHIN_API_BASE_URL to a full-refund usage
// outcome (a configuration problem, not a provider/media failure).

// aiConfigError gives the user a clear "API belum di set" reply instead of a
// generic failure when the gateway base URL is missing (v1 had a default).
func aiConfigError(err error) error {
	if errors.Is(err, provider.ErrAPINotConfigured) {
		return &dispatch.UsageError{Message: "API belom di set - isi RHIN_API_BASE_URL dan RHIN_API_KEY dulu ya"}
	}
	return err
}

// registerAICommands registers the AI command family.
func registerAICommands(reg *dispatch.Registry, deps *Deps) error {
	specs := []dispatch.RouteSpec{
		// .rhin — AI chat + optional vision turn
		{Name: "rhin", Aliases: []string{"autoai", "aichat", "ai_interactive"},
			Category: "ai", AllowReaction: true, Description: "AI chat (PEL tool loop)",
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
			Category: "ai", Description: "AI preset style (naruto/ghibli/disney...)",
			Handler: deps.aiPreset()},
		// .aiedit — color/style edit list or apply + image. dynamicEditAliases
		// drops any name a preset already claims so registration never
		// collides; ghibli is edit-only now, so it registers here.
		{Name: "aiedit", Aliases: dynamicEditAliases(),
			Category: "ai", AllowReaction: true, Description: "AI edit gaya/warna (ironman/chibi...)",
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

// Port of v1 helpers/interactive/runtimeHelpers.js isFormattedContent and
// splitCasualChat. Only casual prose is split; formatted answers stay one reply.
var (
	aiURLPattern       = regexp.MustCompile(`https?://`)
	aiBulletPattern    = regexp.MustCompile(`(?m)^[-*]\s`)
	aiNumberPattern    = regexp.MustCompile(`(?m)^\d+\.\s`)
	aiBoldPattern      = regexp.MustCompile(`\*\*[^*]+\*\*`)
	aiQuotePattern     = regexp.MustCompile(`(?m)^>\s`)
	aiEmphasisPattern  = regexp.MustCompile(`(^|[\s\p{Z}])[*_~][^*_~\n]{2,80}[*_~]`)
	aiDelimiterPattern = regexp.MustCompile(`^[\s\p{Z}.!?,;:]`)
	aiParagraphPattern = regexp.MustCompile(`\n\n+`)
	aiSentencePattern  = regexp.MustCompile(`[.!?][\s\p{Z}]+`)
)

var aiSourceMarkers = [...]string{"🔍", "🌐", "📰", "📌", "来源", "Source", "sumber", "Sumber"}

// v1 helpers/interactive/aiInput.js:295 caps the quoted transcript at 1500
// characters before it enters the prompt.
const quotedVoiceTranscriptLimit = 1500

// aiTextLen counts UTF-16 code units, matching JavaScript string.length.
func aiTextLen(s string) int { return len(utf16.Encode([]rune(s))) }

func isFormattedAIReply(text string) bool {
	if strings.Contains(text, "`") || aiURLPattern.MatchString(text) {
		return true
	}
	if len(aiBulletPattern.FindAllStringIndex(text, -1)) >= 2 || len(aiNumberPattern.FindAllStringIndex(text, -1)) >= 2 {
		return true
	}
	for _, marker := range aiSourceMarkers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	if len(aiBoldPattern.FindAllStringIndex(text, -1)) >= 2 || aiQuotePattern.MatchString(text) {
		return true
	}
	// shortcut: RE2 has no lookahead; v1's trailing \s|[.!?,;:]|$ is checked
	// after the match instead, so a candidate without that delimiter is skipped.
	emphasis := 0
	for _, loc := range aiEmphasisPattern.FindAllStringIndex(text, -1) {
		if loc[1] == len(text) || aiDelimiterPattern.MatchString(text[loc[1]:]) {
			emphasis++
		}
	}
	if emphasis >= 2 || aiTextLen(text) > 300 || strings.Count(text, "\n") >= 4 {
		return true
	}
	return false
}

func splitAISentences(text string) []string {
	var out []string
	last := 0
	for _, loc := range aiSentencePattern.FindAllStringIndex(text, -1) {
		out = append(out, text[last:loc[0]+1])
		last = loc[1]
	}
	return append(out, text[last:])
}

func splitCasualAIReply(text string) []string {
	raw := aiParagraphPattern.Split(text, -1)
	parts := make([]string, 0, len(raw))
	for _, p := range raw {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) <= 1 {
		if aiTextLen(text) <= 150 {
			return []string{text}
		}
		var bubbles []string
		current := ""
		for _, sentence := range splitAISentences(text) {
			if aiTextLen(current)+aiTextLen(sentence) < 100 {
				if current != "" {
					current += " "
				}
				current += sentence
				continue
			}
			if current != "" {
				bubbles = append(bubbles, strings.TrimSpace(current))
			}
			current = sentence
		}
		if current != "" {
			bubbles = append(bubbles, strings.TrimSpace(current))
		}
		if len(bubbles) > 3 {
			return []string{strings.Join(bubbles[:2], " "), strings.Join(bubbles[2:], " ")}
		}
		if len(bubbles) > 0 {
			return bubbles
		}
		return []string{text}
	}
	if len(parts) > 3 {
		half := (len(parts) + 1) / 2
		return []string{strings.Join(parts[:half], " "), strings.Join(parts[half:], " ")}
	}
	return parts
}

func aiReplyParts(text string, partResponse bool) []string {
	if !partResponse {
		return []string{text}
	}
	value := strings.TrimSpace(text)
	if isFormattedAIReply(value) {
		return []string{value}
	}
	return splitCasualAIReply(value)
}

func (d *Deps) rhinCommand() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if d.AI == nil {
			return &dispatch.UsageError{Message: "fitur AI lagi offline nih, coba lagi nanti ya"}
		}
		if cc.Reply == nil {
			return errors.New("rhin: reply transport unavailable")
		}
		env := cc.Envelope
		text := strings.TrimSpace(env.RawArgs)
		// Image input: either quoted image or attached image → vision turn.
		hasImage := imagePresent(env)
		images, mediaErr := d.collectImages(ctx, env, hasImage)
		if mediaErr != nil {
			// A UsageError (unusable input) refunds in full; any other error is
			// an actual download failure and refunds the media ratio.
			var usageErr *dispatch.UsageError
			if errors.As(mediaErr, &usageErr) {
				return mediaErr
			}
			cc.MarkMediaFailed()
			return mediaErr
		}
		// v1 helpers/interactive/aiInput.js:285-301 transcribes a replied-to
		// voice note before the AI call. A failed transcript stops this turn so
		// the dispatcher refunds once; v1 only logged and continued.
		quotedTranscript, transcriptErr := d.transcribeQuotedVoice(ctx, env)
		if transcriptErr != nil {
			var usageErr *dispatch.UsageError
			if errors.As(transcriptErr, &usageErr) {
				return transcriptErr
			}
			cc.MarkMediaFailed()
			return transcriptErr
		}
		if quotedTranscript != "" {
			if text == "" {
				text = quotedTranscript
			} else {
				text += "\n\n" + quotedTranscript
			}
		}
		// Nothing to answer: no text and no usable image. Return a usage error
		// so the lease is refunded in full; an empty user turn would otherwise
		// produce the "empty room" hallucination.
		if text == "" && len(images) == 0 {
			return &dispatch.UsageError{Message: "mau ngobrol apa? ketik `.rhin <pesan>` atau kirim/reply gambar buat dianalisa."}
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
			if errors.Is(err, pel.ErrEmptyCompletion) {
				// v1 rhinService.js:482-499 answers an empty/garbage completion with
				// this line. Nothing was delivered and the turn is never persisted
				// or accounted, so this is the shared usage outcome (one message,
				// full refund). Replying here AND returning an error would put the
				// dispatcher's failure line on top of the hint.
				return &dispatch.UsageError{Message: "hm? coba ulang / sebut lebih jelas yang mau dicari."}
			}
			return aiConfigError(fmt.Errorf("rhin: %w", err))
		}
		if strings.TrimSpace(result.Text) == "" {
			return errors.New("rhin: AI returned an empty completion") // whitespace-only counts too
		}
		partResponse := false
		if d.Config != nil {
			if fc := d.Config.Snapshot(); fc != nil {
				partResponse = fc.Cfg.AIInteractive.PartResponse
			}
		}
		// v1 replyCasualBubbles sends sequentially and stops at the first failed
		// bubble: no per-bubble retry and no sleep. An accepted bubble is already
		// delivery evidence, so dispatch journals FailedNoRetry on a later failure
		// instead of replaying accepted bubbles. A failure before any accepted
		// part keeps the one retry granted by the deduper.
		for _, part := range aiReplyParts(result.Text, partResponse) {
			if err := cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, part); err != nil {
				return fmt.Errorf("rhin reply: %w", err)
			}
		}
		cc.MarkEffect()
		accountCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return d.DB.RecordAITurn(accountCtx, env.SenderJID, 3)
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
// Stored name / XP / AI-usage come from store.Profile (d.DB.GetProfile). The
// profile row is the same canonical-JID row the credits service reads; XP is
// not part of UserCreditStatus. A missing row is not an error — the block then
// carries only what PeekStatus knows.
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
			SenderName:  tag,
			SenderTag:   tag,
			IsBot:       tag != "" && credits.CanonicalUserJID(who) == credits.CanonicalUserJID(d.BotJID),
			Text:        env.Quoted.Text,
			MediaType:   mediaTypeLabel(env.Quoted.Media.Kind),
			MediaOrigin: quotedImageOrigin(env),
			Forwarded:   quotedForwarded(env.Quoted.RawQuoted),
			QuotedMediaMeta: composer.QuotedMediaMeta{
				MimeType:        env.Quoted.Media.MimeType,
				SizeBytes:       env.Quoted.Media.Size,
				DurationSeconds: env.Quoted.Media.Seconds,
				Animated:        env.Quoted.Media.Kind == ingest.MediaAnimatedSticker,
				FileName:        env.Quoted.Media.FileName,
			},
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

// quotedImageOrigin reports which leaf .rhin actually uses as its vision
// image: the attached image wins, the quoted image is the fallback. "none"
// means no image is in play. This must mirror collectImages' selection so the
// prompt metadata names the active bytes.
func quotedImageOrigin(env ingest.Envelope) string {
	if env.Media.Kind == ingest.MediaImage {
		return "current"
	}
	if env.Quoted != nil && env.Quoted.Media.Kind == ingest.MediaImage {
		return "quoted"
	}
	return "none"
}

// quotedForwarded reads forwarding markers from the trusted quoted leaf. The
// ingest envelope keeps RawQuoted; no new ingest field or digit inference.
func quotedForwarded(q *waE2E.Message) bool {
	inner, _ := ingest.UnwrapMessage(q)
	if inner == nil {
		return false
	}
	var ci *waE2E.ContextInfo
	switch {
	case inner.GetExtendedTextMessage() != nil:
		ci = inner.GetExtendedTextMessage().GetContextInfo()
	case inner.GetImageMessage() != nil:
		ci = inner.GetImageMessage().GetContextInfo()
	case inner.GetVideoMessage() != nil:
		ci = inner.GetVideoMessage().GetContextInfo()
	case inner.GetPtvMessage() != nil:
		ci = inner.GetPtvMessage().GetContextInfo()
	case inner.GetDocumentMessage() != nil:
		ci = inner.GetDocumentMessage().GetContextInfo()
	case inner.GetAudioMessage() != nil:
		ci = inner.GetAudioMessage().GetContextInfo()
	case inner.GetStickerMessage() != nil:
		ci = inner.GetStickerMessage().GetContextInfo()
	}
	return ci != nil && (ci.GetIsForwarded() || ci.GetForwardingScore() > 0)
}

// collectImages gathers up to one image from the envelope. v1's prepareAIInput
// loads the current image first and falls back to the quoted one; the shared
// adapter is quote-first for other commands, so .rhin trims the quote only for
// this call rather than changing DownloadMedia globally. Outcomes:
//   - parts, nil        → a usable image
//   - nil, nil          → no media was attached (caller decides what to do)
//   - nil, *UsageError  → media attached but UNUSABLE (no adapter, empty or
//     undecodable/oversized bytes): "nothing to do", full refund
//   - nil, other error  → an ACTUAL download failure (normal error, once)
func (d *Deps) collectImages(ctx context.Context, env ingest.Envelope, hasMedia bool) ([]ai.MediaPart, error) {
	if !hasMedia {
		return nil, nil
	}
	if d.DownloadMedia == nil {
		return nil, &dispatch.UsageError{Message: " butuh gambar dari pesan / reply, tapi adapter media belum siap."}
	}
	// v1 helpers/interactive/aiInput.js:268-273. With an attached image the
	// quote must not hijack the download; a non-image current leaf keeps the
	// adapter's quoted-first behavior and its quote fallback.
	if env.Media.Kind == ingest.MediaImage {
		current := env
		current.Quoted = nil
		env = current
	}
	data, mime, err := d.DownloadMedia(ctx, env)
	if err != nil {
		return nil, fmt.Errorf("ai media download: %w", err)
	}
	if len(data) == 0 {
		return nil, &dispatch.UsageError{Message: "gambarnya kosong / ga kebaca, kirim ulang ya"}
	}
	if mime, err = vision.ValidateImage(data, mime); err != nil {
		return nil, &dispatch.UsageError{Message: "gambar tidak didukung, pakai JPEG/PNG/WebP ukuran < 8MB ya."}
	}
	return []ai.MediaPart{{MimeType: mime, Data: data}}, nil
}

// transcribeQuotedVoice downloads and transcribes a replied-to audio bubble
// (v1 helpers/interactive/aiInput.js:285-301). It reuses the existing XTerm
// offline-transcribe helper, including its 16 MiB, 2h, 30s and 4096-byte caps,
// and adds v1's 1500-character transcript cap before the prompt.
func (d *Deps) transcribeQuotedVoice(ctx context.Context, env ingest.Envelope) (string, error) {
	q := env.Quoted
	if q == nil || (q.Media.Kind != ingest.MediaAudio && q.Media.Kind != ingest.MediaVoiceNote) {
		return "", nil
	}
	if d.DownloadMedia == nil {
		return "", &dispatch.UsageError{Message: " butuh audio dari reply, tapi adapter media belum siap."}
	}
	// Download the quoted leaf itself. The shared adapter is quote-first, but
	// clearing the current leaf makes the target explicit and avoids any live
	// adapter mistaking a current audio/image for the quote.
	quotedOnly := env
	quotedOnly.Raw = nil
	quotedOnly.Media = ingest.MediaInfo{}
	data, _, err := d.DownloadMedia(ctx, quotedOnly)
	if err != nil {
		return "", fmt.Errorf("ai quoted audio download: %w", err)
	}
	transcriptEnv := ingest.Envelope{Media: ingest.MediaInfo{Kind: q.Media.Kind, Seconds: q.Media.Seconds}}
	text, err := transcribeOfflineAudio(ctx, newMediaToolsRegistry(d), transcriptEnv, data)
	if err != nil {
		return "", err
	}
	text = truncateAIChars(strings.TrimSpace(text), quotedVoiceTranscriptLimit)
	if text == "" {
		return "", &dispatch.UsageError{Message: offlineTranscribeFailure}
	}
	return "[QUOTED VOICE NOTE TRANSCRIPT]\n" + text + "\n[/QUOTED VOICE NOTE TRANSCRIPT]", nil
}

// truncateAIChars cuts at a rune boundary, counting UTF-16 units like v1's
// String.slice(0, 1500).
func truncateAIChars(s string, max int) string {
	if aiTextLen(s) <= max {
		return s
	}
	var b strings.Builder
	units := 0
	for _, r := range s {
		w := 1
		if r > 0xFFFF {
			w = 2
		}
		if units+w > max {
			break
		}
		b.WriteRune(r)
		units += w
	}
	return b.String()
}

// ── .resetaichat (clearsesichat) ─────────────────────────────────────────────

func (d *Deps) resetAIChat() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if d.DB == nil {
			return &dispatch.UsageError{Message: "database belum siap, sesi AI tidak bisa di-reset."}
		}
		if err := d.DB.ResetAIChat(ctx, cc.Envelope.ChatJID); err != nil {
			return fmt.Errorf("resetaichat: %w", err)
		}
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, " sesi AI chat di-reset. obrolan fresh mulai sekarang!")
	}
}

// ── .txt2img (text2img, stablediffusion, sdimg2img) ────────────────────────

func (d *Deps) txt2img() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if strings.TrimSpace(cc.Envelope.RawArgs) == "" {
			return &dispatch.UsageError{Message: "buat gambar dari teks, kasih prompt-nya. contoh: `.txt2img kucing oren lucu`"}
		}
		return d.imageEditWithPrompt(ctx, cc, "", cc.Envelope.RawArgs)
	}
}

// ── .imageedit (edit + generic i2i aliases) ─────────────────────────────────

func (d *Deps) imageEdit() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if env.Media.Kind == ingest.MediaNone && (env.Quoted == nil || env.Quoted.Media.Kind == ingest.MediaNone) {
			// Missing required input: not a media failure, just a usage miss.
			return &dispatch.UsageError{Message: " reply/attach gambar yang mau di-edit, terus ketik `.imageedit [prompt]`\nContoh: `.imageedit bikin anime style`"}
		}
		prompt := env.RawArgs
		if prompt == "" {
			prompt = "enhance the image"
		}
		return d.imageEditWithPrompt(ctx, cc, "", prompt)
	}
}

// imageEditWithPrompt runs vision.RunImageEdit and sends the result.
//
// Outcome contract: a missing adapter, a missing/unfetchable input image, or a
// provider that returns nothing usable is "the input was wrong / nothing to do"
// and returns *dispatch.UsageError (full refund, one message, no handler
// reply). Only an ACTUAL failure with a live provider (provider error, unusable
// output, send error) is a real error / MarkMediaFailed so the refund ratio
// applies.
func (d *Deps) imageEditWithPrompt(ctx context.Context, cc *dispatch.CommandContext, presetOrEdit, freeText string) error {
	env := cc.Envelope
	if d.ImageEditP == nil {
		return &dispatch.UsageError{Message: "image editor lagi ga aktif, coba lagi nanti."}
	}
	if d.Media == nil {
		return &dispatch.UsageError{Message: " butuh gambar dari pesan / reply, tapi adapter media belum siap."}
	}
	var image []byte
	if env.Media.Kind != ingest.MediaNone || (env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone) {
		if d.DownloadMedia == nil {
			return &dispatch.UsageError{Message: " butuh gambar dari pesan / reply, tapi adapter media belum siap."}
		}
		data, mime, err := d.DownloadMedia(ctx, env)
		if err != nil {
			// A real download failure with a live adapter is a REAL failure
			// (media refund ratio), never a usage error.
			cc.MarkMediaFailed()
			return fmt.Errorf("imageedit download: %w", err)
		}
		if len(data) == 0 {
			// Bytes came back but there is nothing usable: input was wrong.
			return &dispatch.UsageError{Message: "gambarnya kosong / ga kebaca, kirim ulang ya"}
		}
		mime, err = vision.ValidateImage(data, mime)
		if err != nil {
			return &dispatch.UsageError{Message: "gambar tidak didukung, pakai JPEG/PNG/WebP ukuran < 8MB ya."}
		}
		image = data
		_ = mime
	}
	resp, err := vision.RunImageEdit(ctx, d.ImageEditP, presetOrEdit, freeText, image)
	if err != nil {
		if mapped := aiConfigError(err); mapped != err {
			return mapped
		}
		// Provider error with a live adapter is a REAL failure.
		cc.MarkMediaFailed()
		return fmt.Errorf("imageedit: %w", err)
	}
	if len(resp.Data) == 0 {
		cc.MarkMediaFailed()
		return fmt.Errorf("imageedit: provider returned no image data")
	}
	caption := strings.TrimSpace(freeText)
	if caption == "" && presetOrEdit != "" {
		caption = presetOrEdit
	}
	if err := d.Media.SendImage(ctx, env.ChatJID, env.MessageID, caption, resp.Data); err != nil {
		cc.MarkMediaFailed()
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
			// .aipreset / .aipreset list is an informational catalogue: refund
			// the lease in full (no paid catalogue) and send the list once.
			if len(args) == 0 || strings.EqualFold(args[0], "list") {
				return &dispatch.UsageError{Message: vision.PresetList()}
			}
			presetArg = strings.ToLower(args[0])
			// preset + optional prompt text.
			if len(args) > 1 {
				prompt = strings.Join(args[1:], " ")
			}
		}
		if _, ok := vision.FindPreset(presetArg); !ok {
			return &dispatch.UsageError{Message: "preset ga ditemukan, ketik `.aipreset` buat liat daftar preset.\nContoh: `.aipreset naruto`"}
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
			// .aiedit / .aiedit list is informational: full refund via usage.
			if len(args) == 0 || strings.EqualFold(args[0], "list") {
				return &dispatch.UsageError{Message: vision.EditList()}
			}
			editArg = strings.ToLower(args[0])
			// edit + optional prompt text.
			if len(args) > 1 {
				prompt = strings.Join(args[1:], " ")
			}
		}
		if _, ok := vision.FindEdit(editArg); !ok {
			return &dispatch.UsageError{Message: "edit ga ditemukan, ketik `.aiedit` buat liat daftar edit.\nContoh: `.aiedit ironman`"}
		}
		return d.imageEditWithPrompt(ctx, cc, editArg, prompt)
	}
}
