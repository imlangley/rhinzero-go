package app

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

const (
	maxSourceURLs    = 8
	maxSourceURLSize = 2048
)

// trustedSourceURLs returns the bounded, distinct http(s) URLs from the
// CURRENT normalized message plus its quoted bubble only. It never parses
// req.Text, history, document text or model output.
func trustedSourceURLs(env ingest.Envelope) []string {
	candidates := make([]string, 0, len(env.URLs)+2)
	candidates = append(candidates, env.URLs...)
	if env.Quoted != nil {
		if len(env.Quoted.URLs) > 0 {
			candidates = append(candidates, env.Quoted.URLs...)
		} else {
			candidates = append(candidates, reactionURLs(env.Quoted.Text)...)
		}
	}
	out := make([]string, 0, maxSourceURLs)
	seen := make(map[string]bool, maxSourceURLs)
	for _, raw := range candidates {
		raw = strings.TrimSpace(raw)
		if raw == "" || len(raw) > maxSourceURLSize {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || u.User != nil {
			continue
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" {
			continue
		}
		host := strings.ToLower(u.Hostname())
		if port := u.Port(); port != "" {
			host += ":" + port
		}
		key := scheme + "://" + host + u.EscapedPath() + "?" + u.RawQuery
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, raw)
		if len(out) == maxSourceURLs {
			break
		}
	}
	return out
}

// aiTurnContext enriches a turn from admitted runtime state, never from model output.
func (a *App) aiTurnContext(ctx context.Context, req pel.TurnRequest) (pel.TurnContext, error) {
	turn := req.Turn
	turn.MemoryConsent = false
	turn.SourceURLs = nil
	// Caller-supplied group overlay is never trusted: clear it before the
	// matched-envelope check so a stale/foreign turn cannot carry it forward.
	turn.GroupFacts = nil
	turn.Mentioned = nil
	turn.MentionedJIDs = nil
	// Caller-supplied latest-media status is never trusted: it is rebuilt below
	// only from the RAM authority, after the matched-envelope check.
	turn.LatestMedia = nil
	// Caller-supplied capability index is never trusted: clear it before the
	// matched-envelope check, then rebuild it only from the live router.
	turn.CapabilityGuide = ""
	a.mu.Lock()
	wiring := a.pending
	a.mu.Unlock()
	if wiring == nil || wiring.cmdDeps == nil {
		return turn, nil
	}
	env, ok := dispatch.ReplyEnvelope(ctx)
	if !ok || env.ChatJID != req.ChatJID || env.SenderJID != req.SenderJID || env.IsGroup != req.ToolContext.IsGroup {
		return turn, nil
	}
	// Authoritative typed text from the matched frame. Set even when empty:
	// captionless audio/document turns must not fall back to req.Text, which
	// also carries document/transcript context.
	turn.UserText = aiTurnUserText(env)
	turn.UserTextSet = true
	turn.SourceURLs = trustedSourceURLs(env)
	// Mention authorization comes only from this matched stanza. It is not the
	// prompt's mention block: the profile-photo tool needs the raw JIDs to bind
	// a target, and model text/history never grants them.
	if env.IsGroup {
		for _, raw := range env.MentionedJIDs {
			if len(turn.MentionedJIDs) == aiMentionedMax {
				break
			}
			if j := canonicalToolJID(raw); j != "" {
				turn.MentionedJIDs = append(turn.MentionedJIDs, j)
			}
		}
	}
	// Fresh image bytes take precedence over the cached text-only media status.
	// Without images, keep the requester-scoped warning against stale analysis.
	if len(req.Images) == 0 {
		turn.LatestMedia = wiring.latestMedia.latest(env.ChatJID, req.SenderJID, time.Now())
	}
	// Memory writes come only from the user's own typed DM text: command args
	// for a command, otherwise the raw message. Forwards, groups and media or
	// document turns are excluded.
	if !env.IsGroup && env.ChatJID == env.SenderJID && !env.IsViewOnce && env.Media.Kind == ingest.MediaNone && !commands.Forwarded(env.Raw) {
		consentSource := env.RawText
		if env.Command != "" {
			consentSource = env.RawArgs
		}
		turn.MemoryConsent = memoryAllowed(consentSource)
	}
	if req.ToolContext.IsGroup {
		turn.Recent = wiring.aiGroup.recent(req.ChatJID, time.Now())
		mentioned, err := a.aiMentionedUsers(ctx, env, wiring.cmdDeps.BotJID, wiring.botLID, turn.Recent)
		if err != nil {
			return pel.TurnContext{}, err
		}
		turn.Mentioned = mentioned
	}
	turn.Access = &composer.AccessInput{IsOwner: req.ToolContext.IsOwner,
		MentionedBot: mentionsBot(env, wiring.cmdDeps.BotJID, wiring.botLID)}
	turn.VoiceLimitHit = a.aiVoice.blocked(env.ChatJID, env.SenderJID, time.Now())
	if env.IsGroup && wiring.cmdDeps.GroupLister != nil {
		info, err := wiring.cmdDeps.GroupLister.GroupInfo(ctx, env.ChatJID, env.SenderJID)
		if err != nil && ctx.Err() != nil {
			return pel.TurnContext{}, ctx.Err()
		}
		if err == nil && info.JID == env.ChatJID {
			turn.Access.AdminKnown = true
			turn.Access.IsAdmin = info.IsUserAdmin
			turn.Access.IsBotAdmin = info.IsBotAdmin
			// Same read, no extra network call: inline only stable facts.
			turn.GroupFacts = &composer.GroupFactsInput{
				ChatJID:          info.JID,
				Subject:          info.Subject,
				Description:      info.Topic,
				MemberCount:      info.Size,
				AdminCount:       len(info.Admins),
				Announce:         info.Announce,
				Locked:           info.Locked,
				EphemeralSeconds: info.EphemeralSeconds,
				BotAdmin:         info.IsBotAdmin,
			}
		}
	}
	// Registered-feature knowledge is separate from the per-turn executable
	// tools: build it from the frozen router after the trusted access facts are
	// resolved, so guard filtering matches what the dispatcher would allow.
	turn.CapabilityGuide = a.aiCapabilityGuide(wiring, env, turn)
	turn.Actions = nil
	if a.Store != nil {
		actions, err := a.Store.ListBotActions(ctx, env.ChatJID, req.SenderJID)
		if err != nil {
			return pel.TurnContext{}, err
		}
		for _, action := range actions {
			turn.Actions = append(turn.Actions, *botActionPromptInput(action))
		}
	}
	turn.Results = nil
	if a.Store != nil {
		refs, err := a.Store.ListResultRefs(ctx, env.ChatJID, req.SenderJID)
		if err != nil {
			return pel.TurnContext{}, err
		}
		for _, ref := range refs {
			turn.Results = append(turn.Results, *resultRefPromptInput(ref))
		}
	}
	turn.Facts = nil
	if !env.IsGroup && env.ChatJID == env.SenderJID && a.Store != nil {
		facts, err := a.Store.ListUserFacts(ctx, env.ChatJID, env.SenderJID)
		if err != nil {
			return pel.TurnContext{}, err
		}
		for _, fact := range facts {
			turn.Facts = append(turn.Facts, composer.UserFactInput{Key: fact.Key, Value: fact.Value})
		}
	}
	if env.Quoted == nil {
		turn.Quoted = nil
		return turn, nil
	}
	var quoted pel.QuotedContext
	if turn.Quoted != nil {
		quoted = *turn.Quoted
	}
	quoted.StanzaID = env.Quoted.StanzaID
	quoted.Action = nil
	quoted.Result = nil
	quoted.IsBot = quotedOwnBot(env, wiring.cmdDeps.BotJID, wiring.botLID)
	quoted.IsCurrentSpeaker = !quoted.IsBot && (sameJID(env.Quoted.Participant, req.SenderJID) ||
		sameJID(env.QuotedParticipantAlt, req.SenderJID) || sameJID(env.Quoted.Participant, env.SenderLID))
	// The model reads the quote. Someone else's words (reply privately, a
	// status), a forward or a file there must not turn into saved facts.
	if (!quoted.IsBot && !quoted.IsCurrentSpeaker) || commands.Forwarded(env.Quoted.RawQuoted) || env.Quoted.Media.Kind != ingest.MediaNone {
		turn.MemoryConsent = false
	}
	// Special payloads (poll/contact/location) have no text but are real
	// quoted content, so they must not be reported as unavailable.
	if strings.TrimSpace(quoted.Text) == "" {
		quoted.Text = ai.SanitizeQuotedText(ingest.DescribeQuotedSpecialContent(env.Quoted.RawQuoted))
	}
	// A reply to a status the bot posted carries only the status id and no
	// quoted leaf; resolve its caption and media from the recorded row.
	statusFound := false
	if strings.TrimSpace(quoted.Text) == "" && env.Quoted.RemoteJID == ingest.StatusBroadcastJID &&
		env.Quoted.Media.Kind == ingest.MediaNone && a.Store != nil && env.Quoted.StanzaID != "" {
		if rec, ok, err := a.Store.StatusContent(ctx, env.Quoted.StanzaID); err == nil && ok {
			statusFound = true
			quoted.Text = ai.SanitizeQuotedText(rec.Caption)
			if quoted.MediaType == "" || quoted.MediaType == "none" {
				quoted.MediaType = statusMediaTypeLabel(rec.MediaKind)
			}
			quoted.QuotedMediaMeta.MimeType = rec.Mime
			quoted.QuotedMediaMeta.SizeBytes = uint64(len(rec.Image))
			if len(rec.Image) > 0 {
				quoted.MediaOrigin = "quoted"
			}
		}
	}
	if statusFound {
		quoted.ContentUnavailable = false
	} else {
		quoted.ContentUnavailable = quoted.Text == "" && env.Quoted.Media.Kind == ingest.MediaNone
	}
	if who := quotedParticipantJID(env); who != "" {
		quoted.SenderTag = jidUserPart(who)
		name, err := a.aiDisplayName(ctx, env, who, turn.Recent)
		if err != nil {
			return pel.TurnContext{}, err
		}
		if name != "" {
			quoted.SenderName = name
		}
	}
	if quoted.IsBot && env.Quoted.StanzaID != "" && a.Store != nil {
		action, found, err := a.Store.GetBotAction(ctx, env.ChatJID, env.Quoted.StanzaID)
		if err != nil {
			return pel.TurnContext{}, err
		}
		if found {
			quoted.Action = botActionPromptInput(action)
		}
		// The richer summary is requester-scoped in SQL: a reactor quoting
		// someone else's result still sees who asked, never what was summarized.
		refs, err := a.Store.ResultRefsForMessage(ctx, env.ChatJID, req.SenderJID, env.Quoted.StanzaID)
		if err != nil {
			return pel.TurnContext{}, err
		}
		if len(refs) > 0 {
			quoted.Result = resultRefPromptInput(refs[0])
		}
	}
	turn.Quoted = &quoted
	return turn, nil
}

// statusMediaTypeLabel maps a recorded status kind onto the reply block's media
// label. The stored kinds already match those labels.
func statusMediaTypeLabel(kind string) string {
	switch kind {
	case "image", "video", "audio", "sticker":
		return kind
	default:
		return "none"
	}
}

// aiTurnUserText is the sender's own typed text for this frame: command args
// for a command, otherwise raw plain text. Quoted/document/transcript text is
// deliberately excluded.
func aiTurnUserText(env ingest.Envelope) string {
	if strings.TrimSpace(env.Command) != "" {
		return strings.TrimSpace(env.RawArgs)
	}
	return strings.TrimSpace(env.RawText)
}

func botActionPromptInput(action store.BotAction) *composer.BotActionInput {
	return &composer.BotActionInput{MessageID: action.MessageID, RequesterJID: action.RequesterJID,
		Command: action.Command, Kind: action.Kind, Detail: action.Detail, CreatedAt: action.CreatedAt}
}

func resultRefPromptInput(ref store.ResultRef) *composer.ResultRefInput {
	return &composer.ResultRefInput{MessageID: ref.MessageID, Command: ref.Command, Kind: ref.Kind,
		Summary: ref.Summary, SourceURL: ref.SourceURL, ItemOrdinal: ref.ItemOrdinal, CreatedAt: ref.CreatedAt}
}
