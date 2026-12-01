package app

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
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
	// Memory consent is derived only from the current user's own direct
	// message text: command args when this is a command, otherwise the raw
	// plain message. req.Text may contain history/quote/transcript context and
	// must never grant consent. Groups and media/document turns are excluded.
	if !env.IsGroup && env.ChatJID == env.SenderJID && !env.IsViewOnce && env.Media.Kind == ingest.MediaNone {
		consentSource := env.RawText
		if env.Command != "" {
			consentSource = env.RawArgs
		}
		turn.MemoryConsent = explicitMemoryProse(consentSource)
	}
	if req.ToolContext.IsGroup {
		turn.Recent = wiring.aiGroup.recent(req.ChatJID, time.Now())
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
		}
	}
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
	quoted.IsBot = quotedOwnBot(env, wiring.cmdDeps.BotJID, wiring.botLID)
	quoted.IsCurrentSpeaker = !quoted.IsBot && (sameJID(env.Quoted.Participant, req.SenderJID) ||
		sameJID(env.QuotedParticipantAlt, req.SenderJID) || sameJID(env.Quoted.Participant, env.SenderLID))
	quoted.ContentUnavailable = env.Quoted.Text == "" && env.Quoted.Media.Kind == ingest.MediaNone
	if quoted.IsBot && env.Quoted.StanzaID != "" && a.Store != nil {
		action, found, err := a.Store.GetBotAction(ctx, env.ChatJID, env.Quoted.StanzaID)
		if err != nil {
			return pel.TurnContext{}, err
		}
		if found {
			quoted.Action = botActionPromptInput(action)
		}
	}
	turn.Quoted = &quoted
	return turn, nil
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
