// ai_cmds.go — Milestone M3: AI chat (.rhin/.resetaichat) and image edit
// (.txt2img/.imageedit/.aipreset/.aiedit). All handlers are pure closures over
// Deps; they degrade gracefully when the AI provider is absent.
package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"regexp"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/ai/provider"
	"github.com/imlangley/rhinzero-go/internal/ai/vision"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/document"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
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
		return &dispatch.UsageError{Message: "fitur AI belum nyala nih. bilang owner bot ya."}
	}
	return err
}

// aiProviderFailure keeps the config hint and otherwise gives the provider
// outage a persona line; the dispatcher still reports the actual refund.
func aiProviderFailure(err error) error {
	if mapped := aiConfigError(err); mapped != err {
		return mapped
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	return &dispatch.FailureNote{
		Note: "otak gua lagi ga nyambung, coba lagi bentar ya.",
		Err:  err,
	}
}

// registerAICommands registers the AI command family.
func registerAICommands(reg *dispatch.Registry, deps *Deps) error {
	specs := []dispatch.RouteSpec{
		// .rhin — AI chat + optional vision turn
		{Name: "rhin", Aliases: []string{"autoai", "aichat", "ai_interactive"},
			Category: "ai", AllowReaction: true, Description: "Ngobrol dengan AI",
			Handler: deps.rhinCommand()},
		{Name: "resetaichat", Aliases: []string{"clearsesichat"},
			Category: "ai", Description: "Mulai ulang obrolan AI di chat ini",
			Handler: deps.resetAIChat()},
		// .txt2img — text → image
		{Name: "txt2img", Aliases: []string{"text2img", "stablediffusion"},
			Category: "ai", Description: "Buat gambar dari teks",
			Handler: deps.txt2img()},
		// .imageedit — i2i with attached/replied image. v1 ai.js:50-63 puts
		// img2img/i2i/image2image here, and sdimg2img is an i2i alias too
		// (isI2i branch of the txt2img handler), so it moves off txt2img.
		{Name: "imageedit", Aliases: []string{"edit", "i2i", "img2img", "image2image", "sdimg2img"},
			Category: "ai", Description: "Edit gambar sesuai perintah",
			Handler: deps.imageEdit()},
		// .aipreset — style preset list or apply + image
		{Name: "aipreset", Aliases: dynamicPresetAliases(),
			Category: "ai", Description: "Ubah gambar ke gaya siap pakai",
			Handler: deps.aiPreset()},
		// .aiedit — color/style edit list or apply + image. dynamicEditAliases
		// drops any name a preset already claims so registration never
		// collides; ghibli is edit-only now, so it registers here.
		{Name: "aiedit", Aliases: dynamicEditAliases(),
			Category: "ai", AllowReaction: true, Description: "Ubah gaya atau warna gambar dengan AI",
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

// distinctStyles keeps one entry per result: other spellings of the same style
// stay usable as commands but never appear as separate choices.
func distinctStyles(names []string) []string {
	seen := make(map[string]struct{}, len(names))
	kept := make([]string, 0, len(names))
	for _, name := range names {
		result := name
		if preset, ok := vision.FindPreset(name); ok {
			result = preset.Prompt
		} else if edit, ok := vision.FindEdit(name); ok {
			result = edit.Prompt
		}
		if _, dup := seen[result]; dup {
			continue
		}
		seen[result] = struct{}{}
		kept = append(kept, name)
	}
	return kept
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
	if emphasis >= 2 || ai.UTF16Len(text) > 300 || strings.Count(text, "\n") >= 4 {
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
		if ai.UTF16Len(text) <= 150 {
			return []string{text}
		}
		var bubbles []string
		current := ""
		for _, sentence := range splitAISentences(text) {
			if ai.UTF16Len(current)+ai.UTF16Len(sentence) < 100 {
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
			return &dispatch.UsageError{Message: "fitur AI" + NotReady}
		}
		if cc.Reply == nil {
			return errors.New("rhin: reply transport unavailable")
		}
		env := cc.Envelope
		// v1 ai.js:157/220: an explicit control token is ALWAYS handled (even
		// with media/quoted context) and never forwarded as chat. Only the
		// bare noarg token defers to a media-only AI turn — the preserved Go
		// additive behavior — instead of showing the info card.
		// A semantic choice is conversation data, never a settings command.
		if ctrl, ok := aiControlToken(env); env.Command != "ai_continue" && ok && (ctrl != "" || !aiHasMediaContext(env)) {
			return d.handleAIControl(ctx, cc, ctrl)
		}
		// A single passive or explicit frame keeps the original path: its own
		// typed text, media leaf, document text and quoted voice.
		var text string
		var images []ai.MediaPart
		var hasImage, hasDocMedia, hasAudioMedia, hasAnyMedia bool
		var mediaKind string
		var hasURL bool
		text = sanitizeChatText(d, env.RawArgs)
		mediaCtx, releaseMedia := ctx, func() {}
		if aiHasMediaContext(env) {
			var err error
			if mediaCtx, releaseMedia, err = media.AcquirePayload(ctx); err != nil {
				return err
			}
			defer releaseMedia()
		}
		var mediaErr error
		images, hasImage, mediaErr = d.collectImages(mediaCtx, env)
		if mediaErr != nil {
			return classifyAIMediaErr(cc, mediaErr)
		}
		// v1 helpers/interactive/aiInput.js:232-309: document text, current
		// voice and quoted voice are appended after the typed text, each in its
		// own bounded block. A failed transcript/extract stops the turn so the
		// dispatcher refunds once.
		var parts []string
		if text != "" {
			parts = append(parts, text)
		}
		docText, err := d.extractAIDocument(mediaCtx, env)
		if err != nil {
			return classifyAIMediaErr(cc, err)
		}
		if docText != "" {
			parts = append(parts, docText)
		}
		curTranscript, err := d.transcribeCurrentAudio(mediaCtx, env)
		if err != nil {
			return classifyAIMediaErr(cc, err)
		}
		if curTranscript != "" {
			parts = append(parts, curTranscript)
		}
		quotedTranscript, err := d.transcribeQuotedVoice(mediaCtx, env)
		if err != nil {
			return classifyAIMediaErr(cc, err)
		}
		releaseMedia() // the model turn below must not hold the slot
		if quotedTranscript != "" {
			parts = append(parts, quotedTranscript)
		}
		text = strings.Join(parts, "\n\n")
		hasDocMedia = docText != ""
		hasAudioMedia = curTranscript != "" || quotedTranscript != ""
		hasAnyMedia = hasImage
		mediaKind, hasURL = aiActionInput(env)
		// Nothing to answer: no text and no usable image. Return a usage error
		// so the lease is refunded in full; an empty user turn would otherwise
		// produce the "empty room" hallucination.
		if text == "" && len(images) == 0 {
			prefix := menuPrefix(env.Prefix)
			return &dispatch.UsageError{Message: "mau ngobrol apa? ketik " + uiCommand(prefix+"rhin <pesan>") + " atau kirim/reply gambar buat dianalisa."}
		}

		req := pel.TurnRequest{
			ChatJID:   env.ChatJID,
			SenderJID: env.SenderJID,
			Text:      text,
			Images:    images,
			ToolContext: ai.ToolContext{
				ChatJID:   env.ChatJID,
				SenderJID: env.SenderJID,
				SenderLID: env.SenderLID,
				UserText:  trustedAISourceText(env),
				IsGroup:   env.IsGroup,
				IsOwner:   cc.IsOwner,
				IsAdmin:   cc.IsGroupAdmin,
				HasMedia:  hasAnyMedia,
				MediaKind: mediaKind,
				HasURL:    hasURL,
			},
			Turn: d.buildTurnContext(ctx, cc),
		}
		// One short in-persona waiting line before the FIRST tool this turn
		// actually runs. The text comes from the planning response itself (no
		// extra provider call, no keyword routing); a failed progress send is
		// logged and never blocks work the model can still complete.
		req.OnToolStart = func(sendCtx context.Context, line string) error {
			if cc.Reply == nil || strings.TrimSpace(line) == "" {
				return nil
			}
			if err := cc.Reply.ReplyText(dispatch.ProgressContext(sendCtx), env.ChatJID, env.MessageID, env.SenderJID, line); err != nil && d.Logger != nil {
				d.Logger.Warn("ai_preamble_send_failed", "err", err)
			}
			return nil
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
			return aiProviderFailure(fmt.Errorf("rhin: %w", err))
		}
		if result.Terminal {
			if result.NoWork {
				return &dispatch.UsageError{Message: result.Text}
			}
			// A delivered terminal action (command bridge, picker/confirmation)
			// owns its reply; only plain text gets the sticker surprise.
			cc.MarkTerminalAction()
			cc.MarkEffect()
			accountCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			return d.DB.RecordAITurn(accountCtx, env.SenderJID, 3)
		}
		if strings.TrimSpace(result.Text) == "" {
			return errors.New("rhin: AI returned an empty completion") // whitespace-only counts too
		}
		// Declare the analysis reference this reply carries so a later turn can
		// refer to it without the original media bytes. The summary is the
		// model's own produced answer: no extra provider call, no model-supplied
		// path, no bytes. Plain text turns add nothing (history already has it).
		// Only the FIRST accepted bubble carries it, so a split reply does not
		// duplicate one analysis across the ring. The same summary is recorded
		// against the exact inbound media frame (marker-gated) once that first
		// bubble is actually delivered, so the latest-media authority is never
		// populated from an unaccepted send.
		refCtx := ctx
		analysisRef, hasAnalysis := aiAnalysisResultRef(hasImage, hasDocMedia, hasAudioMedia, result.Text)
		if hasAnalysis {
			refCtx = dispatch.ResultRefsContext(ctx, []dispatch.ResultRef{analysisRef})
		}
		attachAnalysis := func() {
			if hasAnalysis && d.LatestMediaAnalysis != nil {
				d.LatestMediaAnalysis(env.ChatJID, env.SenderJID, env.MessageID, analysisRef.Summary)
			}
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
		for i, part := range aiReplyParts(result.Text, partResponse) {
			sendCtx := ctx
			if i == 0 {
				sendCtx = refCtx
			}
			// A group reply whose text names a verified member's @userpart is
			// upgraded to one native mention send so WhatsApp renders the tag.
			// With no readable roster the same seam still sends once, with the
			// selected tokens neutralized. handled=false (no token, nil seam)
			// keeps the plain bubble; an error never replays after an ambiguous
			// send.
			if env.IsGroup && d.AIMentionReply != nil {
				handled, err := d.AIMentionReply(sendCtx, env, part)
				if err != nil {
					return fmt.Errorf("rhin reply: %w", err)
				}
				if handled {
					if i == 0 {
						attachAnalysis()
					}
					continue
				}
			}
			if err := cc.Reply.ReplyText(sendCtx, env.ChatJID, env.MessageID, env.SenderJID, part); err != nil {
				return fmt.Errorf("rhin reply: %w", err)
			}
			if i == 0 {
				attachAnalysis()
			}
		}
		cc.MarkEffect()
		accountCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return d.DB.RecordAITurn(accountCtx, env.SenderJID, 3)
	}
}

// aiAnalysisResultRef builds the bounded result reference for one AI turn whose
// reply is an analysis of attached media/document/audio. The kind names the
// input the model actually received; it is never a label for metadata the
// model did not see.
func aiAnalysisResultRef(hasImage, hasDocument, hasAudio bool, text string) (dispatch.ResultRef, bool) {
	summary := strings.TrimSpace(text)
	if summary == "" {
		return dispatch.ResultRef{}, false
	}
	kind := ""
	switch {
	case hasImage:
		kind = "vision_analysis"
	case hasAudio:
		kind = "audio_analysis"
	case hasDocument:
		kind = "document_analysis"
	default:
		return dispatch.ResultRef{}, false
	}
	return dispatch.ResultRef{Kind: kind, ItemOrdinal: 1, Summary: summary}, true
}

// resultRefContext attaches one bounded result reference (item 1) for a send
// whose summary is output this handler already produced. It never adds a
// provider call and never stores media bytes.
func resultRefContext(ctx context.Context, kind, summary, source string) context.Context {
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return ctx
	}
	return dispatch.ResultRefsContext(ctx, []dispatch.ResultRef{{
		Kind: kind, ItemOrdinal: 1, Summary: summary, SourceURL: source,
	}})
}

// trustedAISourceText is the current user's own typed text: command args when
// this frame is a command, otherwise the raw plain message. Quoted/document/
// transcript/history text never grants consent or draft state.
func trustedAISourceText(env ingest.Envelope) string {
	if strings.TrimSpace(env.Command) != "" {
		return strings.TrimSpace(env.RawArgs)
	}
	return strings.TrimSpace(env.RawText)
}

// sanitizeChatText strips JID mentions (v1 inputSanitizer) and caps the typed
// text at the configured UTF-16 limit. A mention-only/whitespace-only input
// stays EMPTY - the Go deviation from v1's raw fallback: raw mention digits
// must never leak to the provider; the turn becomes no-work instead.
func sanitizeChatText(d *Deps, raw string) string {
	stripped := ai.SanitizeQuotedText(raw)
	if stripped == "" {
		return ""
	}
	return ai.SanitizeInputText(stripped, d.aiInputLimit())
}

// aiInputLimit is the typed AI_INPUT_MAX_CHARS (default 4000 UTF-16 units).
func (d *Deps) aiInputLimit() int {
	if d.Env != nil && d.Env.AIInputMaxChars > 0 {
		return d.Env.AIInputMaxChars
	}
	return ai.DefaultInputMaxChars
}

// classifyAIMediaErr keeps the shared outcome contract: a UsageError is the
// no-work path (dispatcher refunds fully); anything else is an actual media
// failure and marks the media failed for the partial refund ratio.
func classifyAIMediaErr(cc *dispatch.CommandContext, err error) error {
	var usageErr *dispatch.UsageError
	if errors.As(err, &usageErr) {
		return err
	}
	cc.MarkMediaFailed()
	return err
}

// mediaImageLike reports whether a media leaf is a vision input: an image, a
// sticker (still or animated, both image/webp), or an image-MIME document
// (v1 aiInput.js isImageDocument). Other documents/audio never fabricate one.
func mediaImageLike(mi ingest.MediaInfo) bool {
	switch mi.Kind {
	case ingest.MediaImage, ingest.MediaSticker, ingest.MediaAnimatedSticker:
		return true
	case ingest.MediaDocument:
		return strings.HasPrefix(strings.ToLower(mi.MimeType), "image/")
	}
	return false
}

func mediaStickerLike(mi ingest.MediaInfo) bool {
	return mi.Kind == ingest.MediaSticker || mi.Kind == ingest.MediaAnimatedSticker
}

// clearQuoted pins the download to the CURRENT leaf.
func clearQuoted(env ingest.Envelope) ingest.Envelope {
	env.Quoted = nil
	return env
}

// aiImageLeaf selects the image leaf current-first (v1 aiInput.js:268-280):
// with an attached image the quote must not hijack the download; otherwise the
// quoted image/sticker/image-document is the fallback.
func aiImageLeaf(env ingest.Envelope) (ingest.Envelope, bool) {
	if mediaImageLike(env.Media) {
		env.Quoted = nil
		return env, true
	}
	if env.Quoted != nil && mediaImageLike(env.Quoted.Media) {
		env.Raw = nil
		env.Media = ingest.MediaInfo{}
		return env, true
	}
	return env, false
}

// aiDocumentLeaf selects a non-image document leaf current-first, then quoted.
func aiDocumentLeaf(env ingest.Envelope) (ingest.Envelope, ingest.MediaInfo, bool) {
	pick := func(mi ingest.MediaInfo) bool {
		return mi.Kind == ingest.MediaDocument && !strings.HasPrefix(strings.ToLower(mi.MimeType), "image/")
	}
	switch {
	case pick(env.Media):
		env.Quoted = nil
		return env, env.Media, true
	case env.Quoted != nil && pick(env.Quoted.Media):
		env.Raw = nil
		env.Media = ingest.MediaInfo{}
		return env, env.Quoted.Media, true
	}
	return env, ingest.MediaInfo{}, false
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
	if env.Quoted != nil {
		quotedSpecial := ingest.DescribeQuotedSpecialContent(env.Quoted.RawQuoted)
		// Attribution: prefer the phone form (LIDs are opaque), and split the
		// "@server" tail for the tag — v1 buildReplyContext uses
		// quotedSender.split("@")[0] and marks the bot's own bubbles as YOU.
		who := env.Quoted.Participant
		if env.QuotedParticipantAlt != "" {
			who = env.QuotedParticipantAlt
		}
		tag := jidUserPart(who)
		quotedText := env.Quoted.Text
		if strings.TrimSpace(quotedText) == "" {
			quotedText = quotedSpecial
		}
		mediaKind := env.Quoted.Media.Kind
		mediaOrigin := quotedImageOrigin(env)
		mediaMeta := composer.QuotedMediaMeta{
			MimeType:        env.Quoted.Media.MimeType,
			SizeBytes:       env.Quoted.Media.Size,
			DurationSeconds: env.Quoted.Media.Seconds,
			Animated:        env.Quoted.Media.Kind == ingest.MediaAnimatedSticker,
			FileName:        env.Quoted.Media.FileName,
		}
		// A status reply carries no quoted leaf; its caption and image come from
		// the row the bot recorded when it posted the status.
		statusFound := false
		if rec, ok := d.statusReplyContent(ctx, env); ok {
			statusFound = true
			quotedText = rec.Caption
			mediaKind = statusContentMediaKind(rec.MediaKind)
			mediaMeta.MimeType = rec.Mime
			mediaMeta.SizeBytes = uint64(len(rec.Image))
			if len(rec.Image) > 0 {
				mediaOrigin = "quoted"
			}
		}
		tc.Quoted = &pel.QuotedContext{
			StanzaID:           env.Quoted.StanzaID,
			SenderName:         tag,
			SenderTag:          tag,
			IsBot:              tag != "" && credits.CanonicalUserJID(who) == credits.CanonicalUserJID(d.BotJID),
			ContentUnavailable: !statusFound && quotedText == "" && env.Quoted.Media.Kind == ingest.MediaNone,
			Text:               ai.SanitizeQuotedText(quotedText),
			MediaType:          mediaTypeLabel(mediaKind),
			MediaOrigin:        mediaOrigin,
			Forwarded:          Forwarded(env.Quoted.RawQuoted),
			QuotedMediaMeta:    mediaMeta,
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
	if mediaImageLike(env.Media) {
		return "current"
	}
	if env.Quoted != nil && mediaImageLike(env.Quoted.Media) {
		return "quoted"
	}
	return "none"
}

// Forwarded reads forwarding markers from a trusted message leaf (the current
// or the quoted one); no new ingest field or digit inference.
func Forwarded(q *waE2E.Message) bool {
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

// collectImages gathers up to one image from the envelope, current leaf first
// (v1's prepareAIInput); the shared adapter is quote-first for other commands,
// so .rhin pins the leaf itself rather than changing DownloadMedia globally.
// Outcomes:
//   - parts, true, nil  → a usable image (image, sticker, or image-document)
//   - nil, false, nil   → no media was attached (caller decides what to do)
//   - nil, true, *UsageError → media attached but UNUSABLE: full refund
//   - nil, true, other error → an ACTUAL download failure (normal error, once)
func (d *Deps) collectImages(ctx context.Context, env ingest.Envelope) ([]ai.MediaPart, bool, error) {
	target, ok := aiImageLeaf(env)
	if !ok {
		// A reply to a status the bot posted carries no quoted leaf; use the
		// stored vision image (full image bytes or a video thumbnail) instead.
		if part, found := d.statusReplyImage(ctx, env); found {
			return []ai.MediaPart{part}, true, nil
		}
		return nil, false, nil
	}
	part, has, err := d.downloadAIImage(ctx, target)
	if err != nil {
		return nil, has, err
	}
	return []ai.MediaPart{part}, true, nil
}

// statusReplyContent resolves a reply to a bot-posted status. Such a reply
// carries only the status id (remoteJid=status@broadcast) and no quoted leaf,
// so the caption and one vision image come from the row recorded when the bot
// posted the status. nil DB or an unknown id resolves to ok=false.
func (d *Deps) statusReplyContent(ctx context.Context, env ingest.Envelope) (store.StatusContent, bool) {
	q := env.Quoted
	if d.DB == nil || q == nil || q.RemoteJID != ingest.StatusBroadcastJID ||
		q.Media.Kind != ingest.MediaNone || strings.TrimSpace(q.Text) != "" ||
		strings.TrimSpace(q.StanzaID) == "" {
		return store.StatusContent{}, false
	}
	rec, ok, err := d.DB.StatusContent(ctx, q.StanzaID)
	if err != nil || !ok {
		return store.StatusContent{}, false
	}
	return rec, true
}

// statusReplyImage returns the stored status image as one validated vision part.
// An oversized or undecodable image is skipped (the caption still resolves).
func (d *Deps) statusReplyImage(ctx context.Context, env ingest.Envelope) (ai.MediaPart, bool) {
	rec, ok := d.statusReplyContent(ctx, env)
	if !ok || len(rec.Image) == 0 {
		return ai.MediaPart{}, false
	}
	mime, err := vision.ValidateImage(rec.Image, rec.Mime)
	if err != nil {
		return ai.MediaPart{}, false
	}
	return ai.MediaPart{MimeType: mime, Data: rec.Image}, true
}

// statusContentMediaKind maps a recorded status kind onto the ingest kind the
// reply block renders.
func statusContentMediaKind(kind string) ingest.MediaKind {
	switch kind {
	case "image":
		return ingest.MediaImage
	case "video":
		return ingest.MediaVideo
	case "audio":
		return ingest.MediaAudio
	case "sticker":
		return ingest.MediaSticker
	default:
		return ingest.MediaNone
	}
}

// Keep byte counts in diagnostics, not in the recovery step.
func aiImageInputHint(size, limit int) string {
	if size > limit {
		return media.SizeHint(uint64(size), int64(limit))
	}
	return "gambarnya belum bisa gua baca. kirim ulang sebagai JPEG, PNG, atau WebP ya."
}

// downloadAIImage downloads and validates ONE pinned image leaf. It never
// decides which leaf: the caller pins it (current leaf or the shared quote).
func (d *Deps) downloadAIImage(ctx context.Context, target ingest.Envelope) (ai.MediaPart, bool, error) {
	if d.DownloadMedia == nil {
		return ai.MediaPart{}, true, &dispatch.UsageError{Message: "gambarnya belum bisa gua ambil dari pesan ini nih."}
	}
	data, mime, err := d.DownloadMedia(ctx, target)
	if err != nil {
		return ai.MediaPart{}, true, fmt.Errorf("ai media download: %w", err)
	}
	if len(data) == 0 {
		return ai.MediaPart{}, true, &dispatch.UsageError{Message: "gambarnya kosong / ga kebaca, kirim ulang ya."}
	}
	// Sticker bytes are WebP; image-documents may declare any image/* MIME.
	// The decoded format is authoritative, never the declared type.
	mime, err = vision.ValidateImage(data, mime)
	if err != nil {
		return ai.MediaPart{}, true, &dispatch.UsageError{Message: aiImageInputHint(len(data), vision.MaxImageBytes)}
	}
	return ai.MediaPart{MimeType: mime, Data: data}, true, nil
}

// extractAIDocument pulls text from a PDF leaf (current first, then quoted)
// through the shared document extractor; a non-PDF document contributes
// nothing (never fabricated content). Image-MIME documents are handled by
// collectImages instead.
func (d *Deps) extractAIDocument(ctx context.Context, env ingest.Envelope) (string, error) {
	target, mi, ok := aiDocumentLeaf(env)
	if !ok {
		return "", nil
	}
	if !document.IsPDFDocument(mi.MimeType, mi.FileName, nil) {
		return "", nil
	}
	if d.DownloadMedia == nil {
		return "", &dispatch.UsageError{Message: "dokumennya belum bisa gua ambil dari pesan ini nih."}
	}
	data, _, err := d.DownloadMedia(ctx, target)
	if err != nil {
		return "", fmt.Errorf("ai document download: %w", err)
	}
	docs := &documentCommands{deps: d}
	res, err := docs.runExtract(ctx, target, data, mi.FileName, mi.MimeType, nil, "")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(res.Text) == "" {
		return "", nil
	}
	name := mi.FileName
	if name == "" {
		name = "document"
	}
	return fmt.Sprintf("[DOCUMENT TEXT: %s]\n%s\n[/DOCUMENT TEXT]", name, document.ContextText(res.Text)), nil
}

// transcribeCurrentAudio transcribes an attached voice note (v1 transcribes the
// current audio earlier in the flow, aiInput.js:277-283), with the same caps
// and failure contract as the quoted path.
func (d *Deps) transcribeCurrentAudio(ctx context.Context, env ingest.Envelope) (string, error) {
	mi := env.Media
	if mi.Kind != ingest.MediaAudio && mi.Kind != ingest.MediaVoiceNote {
		return "", nil
	}
	if d.DownloadMedia == nil {
		return "", &dispatch.UsageError{Message: "audionya belum bisa gua ambil dari pesan ini nih."}
	}
	data, _, err := d.DownloadMedia(ctx, clearQuoted(env))
	if err != nil {
		return "", fmt.Errorf("ai audio download: %w", err)
	}
	transcriptEnv := ingest.Envelope{Media: ingest.MediaInfo{Kind: mi.Kind, Seconds: mi.Seconds}}
	text, err := transcribeOfflineAudio(ctx, newMediaToolsRegistry(d), transcriptEnv, data)
	if err != nil {
		return "", err
	}
	text = ai.CutUTF16(strings.TrimSpace(text), quotedVoiceTranscriptLimit)
	if text == "" {
		return "", &dispatch.UsageError{Message: offlineTranscribeFailure}
	}
	return "[VOICE NOTE TRANSCRIPT]\n" + text + "\n[/VOICE NOTE TRANSCRIPT]", nil
}

// transcribeQuotedVoice downloads and transcribes a replied-to audio bubble
// (v1 helpers/interactive/aiInput.js:285-301). It reuses the existing
// offline-transcribe helper, including its 16 MiB, 2h and 4096-byte caps,
// and adds v1's 1500-character transcript cap before the prompt.
func (d *Deps) transcribeQuotedVoice(ctx context.Context, env ingest.Envelope) (string, error) {
	q := env.Quoted
	if q == nil || (q.Media.Kind != ingest.MediaAudio && q.Media.Kind != ingest.MediaVoiceNote) {
		return "", nil
	}
	if d.DownloadMedia == nil {
		return "", &dispatch.UsageError{Message: "audionya belum bisa gua ambil dari balasan itu nih."}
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
	text = ai.CutUTF16(strings.TrimSpace(text), quotedVoiceTranscriptLimit)
	if text == "" {
		return "", &dispatch.UsageError{Message: offlineTranscribeFailure}
	}
	return "[QUOTED VOICE NOTE TRANSCRIPT]\n" + text + "\n[/QUOTED VOICE NOTE TRANSCRIPT]", nil
}

// ── .resetaichat (clearsesichat) ─────────────────────────────────────────────

// resetPickerButtons mirrors v1's owner-only bulk choices; the destructive
// scopes still require their separate confirmation in resetAIChat.
func resetPickerButtons(prefix string, owner bool) []interactive.QuickReply {
	buttons := []interactive.QuickReply{{Title: "Chat ini", ID: prefix + "resetaichat current"}}
	if owner {
		buttons = append(buttons,
			interactive.QuickReply{Title: "Semua Chat Pribadi", ID: prefix + "resetaichat private_all"},
			interactive.QuickReply{Title: "Semua Grup", ID: prefix + "resetaichat group_all"},
		)
	}
	return buttons
}

func resetPickerFooter(owner bool) string {
	if owner {
		return "Penghapusan massal memerlukan konfirmasi pemilik bot."
	}
	return "Hanya riwayat chat ini yang dihapus."
}

// resetAIChat ports v1 ai.js:259-347 scoped to the safe surface: no arg shows
// the picker, `current` resets THIS chat only (group admin/owner from trusted
// metadata, DM self always), and owner-only `private_all`/`group_all` send one
// Ya/Batal confirmation before the bulk reset runs.
func (d *Deps) resetAIChat() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if d.DB == nil {
			return &dispatch.UsageError{Message: "data AI-nya" + NotReady}
		}
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		scope := strings.ToLower(strings.TrimSpace(env.RawArgs))
		switch scope {
		case "":
			// No arg must NOT delete: offer the current-chat reset. Without the
			// interactive sender the safe text instruction is the fallback —
			// never a destructive fallback on a failed/ambiguous send.
			if d.InteractiveSender == nil {
				return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
					"Reset memori AI chat ini: ketik "+uiCommand(prefix+"resetaichat current"))
			}
			msg, err := interactive.BuildNativeFlowQuickReplies("Hapus Riwayat AI",
				"Pilih riwayat percakapan yang ingin dihapus.", resetPickerFooter(cc.IsOwner),
				resetPickerButtons(prefix, cc.IsOwner))
			if err != nil {
				return fmt.Errorf("resetaichat picker: %w", err)
			}
			dispatch.MarkNoRetry(ctx)
			if err := d.InteractiveSender.SendInteractive(ctx, env.ChatJID, msg); err != nil {
				return fmt.Errorf("resetaichat picker: %w", err)
			}
			cc.MarkEffect()
			return nil
		case "current":
			if env.IsGroup && !cc.IsOwner && !d.senderIsGroupAdmin(ctx, env) {
				return &dispatch.UsageError{Message: "di grup, reset memori AI cuma buat admin/owner ya."}
			}
			if err := d.DB.ResetAIChat(ctx, env.ChatJID); err != nil {
				return fmt.Errorf("resetaichat: %w", err)
			}
			// The delete is committed; the effect is marked BEFORE the reply so
			// a failed send can never replay the destructive SQL.
			cc.MarkEffect()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				"memori AI di chat ini udah di-reset. obrolan fresh mulai sekarang!")
		case "private_all", "group_all":
			// D1: bulk scopes are owner-only AND need one explicit Ya tap; the
			// row is never touched by the offer itself.
			if !cc.IsOwner {
				return &dispatch.UsageError{Message: "reset massal cuma buat owner bot ya."}
			}
			if d.Confirms == nil || d.InteractiveSender == nil {
				return &dispatch.UsageError{Message: "konfirmasi reset massalnya" + NotReady}
			}
			names := map[string]string{"private_all": "semua chat pribadi", "group_all": "semua grup"}
			prompt := "Reset PERMANEN memori AI untuk " + names[scope] +
				"? Aksi ini ga bisa dibatalin."
			if err := d.Confirms.Offer(ctx, cc.Reply, env, prompt, "sekali tap, langsung jalan", "Ya, reset",
				ConfirmPayload{Kind: "reset_bulk", Scope: scope}); err != nil {
				return err
			}
			cc.MarkEffect()
			return nil
		default:
			return &dispatch.UsageError{Message: "reset memori AI chat ini: ketik " + uiCommand(prefix+"resetaichat current") +
				"."}
		}
	}
}

// senderIsGroupAdmin resolves the requester's admin role from the trusted
// group metadata (GroupLister.GroupInfo), never from route-guard defaults:
// CommandContext.IsGroupAdmin is only resolved for AdminOnly routes. Any
// missing/erroring metadata fails closed.
func (d *Deps) senderIsGroupAdmin(ctx context.Context, env ingest.Envelope) bool {
	if d.GroupLister == nil {
		return false
	}
	detail, err := d.GroupLister.GroupInfo(ctx, env.ChatJID, env.SenderJID)
	if err != nil || detail.JID == "" || detail.JID != env.ChatJID {
		return false
	}
	return detail.IsUserAdmin
}

// ── .rhin control surface (v1 ai.js:118-255) ────────────────────────────────

// aiHasMediaContext reports whether the envelope carries any media or quoted
// leaf, which keeps a bare `.rhin` on the AI-turn path instead of the info card.
func aiHasMediaContext(env ingest.Envelope) bool {
	if env.Media.Kind != ingest.MediaNone {
		return true
	}
	return env.Quoted != nil && (env.Quoted.Text != "" || env.Quoted.Media.Kind != ingest.MediaNone)
}

// aiControlToken matches v1's exact whole-q control tokens (v1 does NOT
// lowercase cht.q — "off-partResponse" is case-sensitive). Empty q is the
// info card; anything else is freeform chat and must NOT be intercepted.
func aiControlToken(env ingest.Envelope) (string, bool) {
	q := strings.TrimSpace(env.RawArgs)
	switch q {
	case "":
		return "", true
	case "on", "off", "on-group", "off-group", "on-private", "off-private",
		"on-all", "off-all", "on-partResponse", "off-partResponse":
		return q, true
	}
	return "", false
}

// handleAIControl applies one v1 control form. Guards are source-exact:
// owner-only for group/private/all/partResponse scopes, and inside a group
// every control needs a group admin/owner from trusted metadata.
func (d *Deps) handleAIControl(ctx context.Context, cc *dispatch.CommandContext, token string) error {
	env := cc.Envelope
	if token == "" {
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, d.aiInfoCard(ctx, env))
	}
	// v1 ai.js:221: every group/private/all/partResponse scope is owner-only.
	switch token {
	case "on-group", "off-group", "on-private", "off-private", "on-all", "off-all", "on-partResponse", "off-partResponse":
		if !cc.IsOwner {
			return &dispatch.UsageError{Message: "pengaturan AI scope ini cuma buat owner ya."}
		}
	}
	if env.IsGroup && !cc.IsOwner && !d.senderIsGroupAdmin(ctx, env) {
		return &dispatch.UsageError{Message: "di grup, cuma admin grup atau owner yang bisa atur AI ya."}
	}
	value := strings.HasPrefix(token, "on")
	switch token {
	case "on", "off":
		if d.DB == nil {
			return &dispatch.UsageError{Message: "data AI-nya" + NotReady}
		}
		if env.IsGroup {
			if err := d.DB.SetGroupFeature(ctx, env.ChatJID, func(f *store.GroupFeatures) { f.AIInteractive = &value }); err != nil {
				return fmt.Errorf("rhin toggle: %w", err)
			}
		} else if err := d.DB.SetAIInteractiveOverride(ctx, env.SenderJID, value); err != nil {
			return fmt.Errorf("rhin toggle: %w", err)
		}
	case "on-group", "off-group":
		// v1 ai.js:225-246: the group scope writes the global group default AND
		// the matching existing override(s). A group invocation pins the
		// current group (v1's endsWith(group)); the DM invocation has no group
		// to pin, so only the default changes (safe deviation from v1's
		// empty-suffix match, which would flip every override).
		if err := d.setAIInteractiveConfig(ctx, func(c *config.AIInteractive) { c.Group = value }); err != nil {
			return err
		}
		if env.IsGroup {
			if d.DB == nil {
				return &dispatch.UsageError{Message: "data AI-nya" + NotReady}
			}
			if err := d.DB.SetGroupFeature(ctx, env.ChatJID, func(f *store.GroupFeatures) { f.AIInteractive = &value }); err != nil {
				return fmt.Errorf("rhin toggle: %w", err)
			}
		}
	case "on-private", "off-private":
		// v1 ai.js:225-246: private scope writes the global private default AND
		// the issuing user's own existing DM override.
		if err := d.setAIInteractiveConfig(ctx, func(c *config.AIInteractive) { c.Private = value }); err != nil {
			return err
		}
		if d.DB == nil {
			return &dispatch.UsageError{Message: "data AI-nya" + NotReady}
		}
		if err := d.DB.SetAIInteractiveOverride(ctx, env.SenderJID, value); err != nil {
			return fmt.Errorf("rhin toggle: %w", err)
		}
	case "on-all", "off-all":
		if err := d.setAIInteractiveConfig(ctx, func(c *config.AIInteractive) { c.Group, c.Private = value, value }); err != nil {
			return err
		}
		if d.DB == nil {
			return &dispatch.UsageError{Message: "data AI-nya" + NotReady}
		}
		if err := d.DB.SetAllAIInteractive(ctx, value); err != nil {
			return fmt.Errorf("rhin toggle: %w", err)
		}
	case "on-partResponse", "off-partResponse":
		if err := d.setAIInteractiveConfig(ctx, func(c *config.AIInteractive) { c.PartResponse = value }); err != nil {
			return err
		}
	}
	cc.MarkEffect()
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
		"AI interaktif "+aiControlTarget(token)+": "+onOffLabel(value)+".")
}

// setAIInteractiveConfig writes one explicit operator toggle through the
// atomic config manager; it never changes defaults, only the named field.
func (d *Deps) setAIInteractiveConfig(ctx context.Context, apply func(*config.AIInteractive)) error {
	if d.Config == nil {
		return &dispatch.UsageError{Message: "konfigurasinya belum dimuat nih, pengaturan AI ga bisa diubah."}
	}
	if err := d.Config.Update(func(fc *config.FileConfig) error {
		apply(&fc.Cfg.AIInteractive)
		return nil
	}); err != nil {
		return fmt.Errorf("rhin config: %w", err)
	}
	return nil
}

func onOffLabel(v bool) string {
	if v {
		return "Aktif"
	}
	return "Nonaktif"
}

// aiControlTarget names the scope the token touched, for the confirmation line.
func aiControlTarget(token string) string {
	switch token {
	case "on", "off":
		return "chat ini"
	case "on-group", "off-group":
		return "grup (bawaan)"
	case "on-private", "off-private":
		return "chat pribadi (bawaan)"
	case "on-all", "off-all":
		return "semua chat (bawaan)"
	case "on-partResponse", "off-partResponse":
		return "balasan terpisah"
	}
	return token
}

// aiInfoCard renders the noarg card from LIVE fields only: global defaults,
// the current chat's own toggle, and the real usage — never a capability that
// is not wired.
func (d *Deps) aiInfoCard(ctx context.Context, env ingest.Envelope) string {
	prefix := menuPrefix(env.Prefix)
	var snap *config.FileConfig
	if d.Config != nil {
		snap = d.Config.Snapshot()
	}
	rows := []string{
		uiFact("Chat", uiCommand(prefix+"rhin <pesan>")+" · Kirim atau balas gambar untuk menganalisisnya."),
	}
	if snap != nil {
		rows = append(rows,
			uiFact("Chat pribadi", onOffLabel(snap.Cfg.AIInteractive.Private)),
			uiFact("Grup", onOffLabel(snap.Cfg.AIInteractive.Group)),
			uiFact("Balasan terpisah", onOffLabel(snap.Cfg.AIInteractive.PartResponse)),
		)
	}
	if d.DB != nil {
		if env.IsGroup {
			if f, err := d.DB.GetGroupFeatures(ctx, env.ChatJID); err == nil {
				rows = append(rows, uiFact("AI chat ini", groupAIState(f, snap)))
			}
		} else if on, set, err := d.DB.GetAIInteractiveOverride(ctx, env.SenderJID); err == nil && set {
			rows = append(rows, uiFact("AI chat ini", onOffLabel(on)+" (khusus)"))
		}
	}
	rows = append(rows, uiFact("Kontrol", uiCommand(prefix+"rhin on/off")+" (chat ini), "+uiCommand(prefix+"rhin on-group/off-group")+" (khusus pemilik)"))
	return uiCard("Rhinzero AI", rows...)
}

func groupAIState(f store.GroupFeatures, snap *config.FileConfig) string {
	if f.AIInteractive != nil {
		return onOffLabel(*f.AIInteractive)
	}
	if snap != nil {
		return onOffLabel(snap.Cfg.AIInteractive.Group) + " (bawaan)"
	}
	return "Bawaan"
}

// ── .txt2img (text2img, stablediffusion, sdimg2img) ────────────────────────

func (d *Deps) txt2img() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if strings.TrimSpace(cc.Envelope.RawArgs) == "" {
			prefix := menuPrefix(cc.Envelope.Prefix)
			return &dispatch.UsageError{Message: commandUsage("Buat gambar dari teks.", prefix+"txt2img <deskripsi gambar>", prefix+"txt2img kucing oren lucu")}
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
			prefix := menuPrefix(env.Prefix)
			return &dispatch.UsageError{Message: commandUsage("Edit gambar sesuai perintah.", prefix+"imageedit <perintah> (balas atau lampirkan gambar)", prefix+"imageedit ubah jadi gaya anime")}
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
		return &dispatch.UsageError{Message: "image editor-nya lagi ga aktif nih, coba lagi bentar ya."}
	}
	if d.Media == nil {
		return &dispatch.UsageError{Message: "gambarnya belum bisa gua ambil dari pesan/reply itu nih."}
	}
	// v1 ai.js:350-385: the imageedit family turns a sticker source back into a
	// real sticker with EXIF; animated stickers are rejected (isNoAnimated).
	// Preset/generation aliases keep the image output even with a sticker
	// attached — v1 only wires sticker output on the edit command itself.
	stickerOutput := aiEditFamilyCommand(env.Command) &&
		(mediaStickerLike(env.Media) || (env.Quoted != nil && mediaStickerLike(env.Quoted.Media)))
	if stickerOutput && (env.Media.Kind == ingest.MediaAnimatedSticker ||
		(env.Quoted != nil && env.Quoted.Media.Kind == ingest.MediaAnimatedSticker)) {
		return &dispatch.UsageError{Message: "stiker animasi ga bisa diedit, pakai stiker statis atau gambar ya."}
	}
	var image []byte
	if env.Media.Kind != ingest.MediaNone || (env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone) {
		if d.DownloadMedia == nil {
			return &dispatch.UsageError{Message: "gambarnya belum bisa gua ambil dari pesan/reply itu nih."}
		}
		info := env.Media
		if env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone {
			info = env.Quoted.Media
		}
		// Refuse on the declared size before download. A chained artifact brings
		// its own bytes, so the message's size says nothing about it.
		if _, chained := dispatch.TrustedInputFrom(ctx); !chained && info.Size > vision.MaxEditBytes {
			return &dispatch.UsageError{Message: media.SizeHint(info.Size, vision.MaxEditBytes)}
		}
		mediaCtx, releaseMedia, err := media.AcquirePayload(ctx)
		if err != nil {
			return err
		}
		data, _, err := d.DownloadMedia(mediaCtx, env)
		releaseMedia()
		if err != nil {
			// A real download failure with a live adapter is a REAL failure
			// (media refund ratio), never a usage error.
			cc.MarkMediaFailed()
			return fmt.Errorf("imageedit download: %w", err)
		}
		if len(data) == 0 {
			// Bytes came back but there is nothing usable: input was wrong.
			return &dispatch.UsageError{Message: "gambarnya kosong / ga kebaca, kirim ulang ya."}
		}
		if _, err := vision.ValidateEditImage(data); err != nil {
			return &dispatch.UsageError{Message: aiImageInputHint(len(data), vision.MaxEditBytes)}
		}
		image = data
	}
	if stickerOutput {
		// v1 convertStickerMediaToPng: the edit backend wants a real PNG, not
		// the raw WebP sticker bytes.
		pngBytes, err := stickerInputToPNG(image)
		if err != nil {
			return &dispatch.UsageError{Message: "stikernya ga kebaca, kirim ulang ya."}
		}
		image = pngBytes
	}
	// Actual generation/edit attempt starts next; a same-message redelivery
	// after any failure must not replay the generative call. The context is
	// the dispatcher handler ctx, so cc and ctx share the same mark.
	dispatch.MarkNoRetry(ctx)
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
	if stickerOutput {
		// v1 exif.writeExifImg: the edited image goes back out as a real WebP
		// sticker with the operator pack metadata, not an image caption.
		webp, _, err := ffmpeg.ConvertToSticker(ctx, resp.Data, false, d.stickerMetadata())
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("imageedit sticker: %w", err)
		}
		if err := d.Media.SendSticker(ctx, env.ChatJID, env.MessageID, webp); err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("imageedit send: %w", err)
		}
		return nil
	}
	if err := d.Media.SendImage(ctx, env.ChatJID, env.MessageID, caption, resp.Data); err != nil {
		cc.MarkMediaFailed()
		return fmt.Errorf("imageedit send: %w", err)
	}
	return nil
}

// aiEditFamilyCommand reports whether the typed command is the v1 imageedit
// handler family (the only surface with sticker output).
func aiEditFamilyCommand(cmd string) bool {
	switch cmd {
	case "imageedit", "edit", "i2i", "img2img", "image2image", "sdimg2img":
		return true
	}
	return false
}

// stickerInputToPNG re-encodes validated sticker bytes as PNG (v1
// convertStickerMediaToPng) so the edit backend never receives raw WebP.
func stickerInputToPNG(data []byte) ([]byte, error) {
	img, _, err := mediaimage.DecodeBounded(bytes.NewReader(data), vision.MaxImageBytes, vision.MaxImageDimension)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// ── .aipreset (dynamic preset aliases) ───────────────────────────────────────

func (d *Deps) aiPreset() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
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
				return d.exampleChoices(ctx, cc, "Gaya Gambar", "Gaya", "aipreset", imageStyleLabels, distinctStyles(dynamicPresetAliases()), vision.PresetList(prefix))
			}
			presetArg = strings.ToLower(args[0])
			// preset + optional prompt text.
			if len(args) > 1 {
				prompt = strings.Join(args[1:], " ")
			}
		}
		if _, ok := vision.FindPreset(presetArg); !ok {
			return &dispatch.UsageError{Message: "preset-nya ga ketemu nih. ketik " + uiCommand(prefix+"aipreset") + " buat lihat daftarnya.\ncontoh: " + uiCommand(prefix+"aipreset naruto")}
		}
		return d.imageEditWithPrompt(ctx, cc, presetArg, prompt)
	}
}

// ── .aiedit (dynamic edit aliases) ───────────────────────────────────────────

func (d *Deps) aiEdit() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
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
				return d.exampleChoices(ctx, cc, "Efek Gambar", "Efek", "aiedit", imageStyleLabels, distinctStyles(dynamicEditAliases()), vision.EditList(prefix))
			}
			editArg = strings.ToLower(args[0])
			// edit + optional prompt text.
			if len(args) > 1 {
				prompt = strings.Join(args[1:], " ")
			}
		}
		if _, ok := vision.FindEdit(editArg); !ok {
			return &dispatch.UsageError{Message: "edit-nya ga ketemu nih. ketik " + uiCommand(prefix+"aiedit") + " buat lihat daftarnya.\ncontoh: " + uiCommand(prefix+"aiedit ironman")}
		}
		return d.imageEditWithPrompt(ctx, cc, editArg, prompt)
	}
}
