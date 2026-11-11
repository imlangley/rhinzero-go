package ingest

import (
	"regexp"
	"strings"
	"time"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// Decision is the guard-lane verdict for one inbound frame (v1:
// helpers/utils.js returning NEXT / SKIP / ERROR).
type Decision uint8

const (
	DecisionNext  Decision = iota // continue into the dispatcher
	DecisionSkip                  // not actionable; reason carries the code
	DecisionError                 // malformed frame, do not touch again
)

// Kind selects how downstream handlers should interpret an Envelope.
type Kind uint8

const (
	KindMessage Kind = iota
	KindReaction
)

// QuotedMessage is the quote target extracted from the leaf ContextInfo so
// commands like .s / .edit replying to an image keep working.
type QuotedMessage struct {
	StanzaID    string
	Participant string
	Text        string
	Media       MediaInfo
	RawQuoted   *waE2E.Message
}

// Envelope is the immutable normalized contract for one actionable inbound
// event.
type Envelope struct {
	MessageID           string
	ChatJID             string
	SenderJID           string
	SenderLID           string
	PushName            string
	Timestamp           time.Time
	IsGroup             bool
	IsFromMe            bool
	IsEdit              bool
	IsViewOnce          bool
	EphemeralExpiration uint32
	Kind                Kind
	ReactionEmoji       string
	ReactionTargetID    string
	RawText             string
	Prefix              string
	Command             string // lowercased
	RawArgs             string
	Args                []string
	URLs                []string
	Media               MediaInfo
	// Raw is the attached message leaf for media download (set alongside
	// Media; the quote target's leaf rides in Quoted.RawQuoted).
	Raw           *waE2E.Message
	Quoted        *QuotedMessage
	MentionedJIDs []string
}

// NormalizeOptions configures the guard lane.
type NormalizeOptions struct {
	// Prefixes that introduce a command, longest-prefix matched (e.g. [".", "!"]).
	// Empty defaults to ["."].
	Prefixes []string
	// AllowFromMeCommands lets the bot's own messages run commands (e.g. .d)
	// while all other loopback echoes still drop.
	AllowFromMeCommands bool
}

// Absolute http(s) URL scanner (v1: URL_REGEX_PRIMARY); trailing closing
// brackets/quotes/punctuation are trimmed, closing paren excluded from the
// match like v1's [^\s)]+.
var urlPattern = regexp.MustCompile(`https?://[^\s)]+`)

// Normalize turns one inbound events.Message into the Envelope contract,
// dropping broadcast/newsletter/loopback/protocol noise along the way. The
// returned reason is empty for DecisionNext.
func Normalize(evt *events.Message, opts NormalizeOptions) (Envelope, Decision, string) {
	if evt == nil {
		return Envelope{}, DecisionError, "nil_event"
	}
	chat := evt.Info.Chat
	switch {
	case evt.Message == nil:
		return Envelope{}, DecisionError, "nil_message"
	case chat.Server == "newsletter":
		return Envelope{}, DecisionSkip, "newsletter"
	case chat.Server == "broadcast": // covers status@broadcast and @broadcast lists
		return Envelope{}, DecisionSkip, "broadcast"
	}

	raw := evt.Message

	env := Envelope{
		MessageID:           evt.Info.ID,
		ChatJID:             chat.String(),
		SenderJID:           evt.Info.Sender.String(),
		SenderLID:           lidOf(evt.Info.Sender, evt.Info.SenderAlt),
		PushName:            evt.Info.PushName,
		Timestamp:           evt.Info.Timestamp,
		IsGroup:             evt.Info.IsGroup,
		IsFromMe:            evt.Info.IsFromMe,
		EphemeralExpiration: raw.GetProtocolMessage().GetEphemeralExpiration(),
	}

	// Edited content carried by a protocol MESSAGE_EDIT frame: the edit target
	// key is the canonical identity (mirrors whatsmeow's client.go rewrite).
	if pm := raw.GetProtocolMessage(); pm.GetType() == waE2E.ProtocolMessage_MESSAGE_EDIT && pm.GetEditedMessage() != nil {
		env.IsEdit = true
		env.MessageID = pm.GetKey().GetID()
		raw = pm.GetEditedMessage()
	}

	inner, wrapperKind := UnwrapMessage(raw)
	if inner == nil {
		return Envelope{}, DecisionSkip, "empty_frame"
	}
	env.IsEdit = env.IsEdit || wrapperKind == WrapperEdited
	env.IsViewOnce = strings.HasPrefix(wrapperKind, "view_once")
	env.Media = MediaInfoOf(inner)
	env.Raw = inner

	// Reactions are their own kind; no command parsing applies.
	if rm := inner.GetReactionMessage(); rm != nil {
		env.Kind = KindReaction
		env.ReactionEmoji = rm.GetText()
		env.ReactionTargetID = rm.GetKey().GetID()
		return env, DecisionNext, ""
	}

	text, buttonID := ExtractText(inner)
	if text == "" && buttonID != "" {
		text = buttonID
	}
	env.RawText = text

	// Loopback: our own messages are noise unless self-commands are allowed.
	if env.IsFromMe {
		if !opts.AllowFromMeCommands {
			return Envelope{}, DecisionSkip, "from_me"
		}
		if _, cmd, _ := resolveCommand(env.RawText, opts); cmd == "" {
			return Envelope{}, DecisionSkip, "from_me"
		}
	}

	// Protocol-only frames (sender-key distribution, ephemeral sync, ...)
	// carry nothing actionable. An edited leaf points at its new content.
	if em := inner.GetProtocolMessage().GetEditedMessage(); em != nil {
		inner = em
		text, buttonID = ExtractText(inner)
		if text == "" && buttonID != "" {
			text = buttonID
		}
		env.RawText = text
		env.Media = MediaInfoOf(inner)
		env.Raw = inner
	}
	if text == "" && env.Media.Kind == MediaNone && isProtocolOnly(inner) {
		return Envelope{}, DecisionSkip, "protocol_only"
	}
	// Nothing readable, no media, no reaction: nothing actionable.
	if text == "" && env.Media.Kind == MediaNone {
		return Envelope{}, DecisionSkip, "empty_frame"
	}

	env.Prefix, env.Command, env.RawArgs = resolveCommand(env.RawText, opts)
	if env.Command != "" {
		if args := strings.Fields(env.RawArgs); len(args) > 0 {
			env.Args = args
		}
	}
	env.URLs = extractURLs(env.RawText)

	if ctx := ctxInfoOf(inner); ctx != nil {
		env.MentionedJIDs = ctx.GetMentionedJID()
		if qm := ctx.GetQuotedMessage(); qm != nil {
			env.Quoted = &QuotedMessage{
				StanzaID:    ctx.GetStanzaID(),
				Participant: ctx.GetParticipant(),
				Text:        extractQuotedText(qm),
				Media:       MediaInfoOf(qm),
				RawQuoted:   qm,
			}
		}
	}
	return env, DecisionNext, ""
}

// extractQuotedText resolves the quote target's text, preferring real text
// over a selected button id.
func extractQuotedText(qm *waE2E.Message) string {
	text, buttonID := ExtractText(qm)
	if text != "" {
		return text
	}
	return buttonID
}

// isProtocolOnly reports whether the leaf carries no user content — pure
// protocol machinery such as sender-key distribution or ephemeral settings.
func isProtocolOnly(inner *waE2E.Message) bool {
	switch {
	case inner.GetProtocolMessage() != nil,
		inner.GetSenderKeyDistributionMessage() != nil,
		inner.GetFastRatchetKeySenderKeyDistributionMessage() != nil,
		inner.GetEncReactionMessage() != nil,
		inner.GetEncCommentMessage() != nil,
		inner.GetEncEventResponseMessage() != nil:
		return true
	default:
		return false
	}
}

// resolveCommand matches the longest configured prefix and splits the command
// word (lowercased) from the raw args. Returns command=="" when the text is
// not a command.
func resolveCommand(text string, opts NormalizeOptions) (prefix, command, rawArgs string) {
	prefixes := opts.Prefixes
	if len(prefixes) == 0 {
		prefixes = []string{"."}
	}
	for _, p := range prefixes {
		if len(p) > len(prefix) && strings.HasPrefix(text, p) {
			prefix = p
		}
	}
	if prefix == "" {
		return "", "", ""
	}
	body := strings.TrimSpace(text[len(prefix):])
	cmd, args, _ := strings.Cut(body, " ")
	if cmd == "" {
		return "", "", ""
	}
	return prefix, strings.ToLower(cmd), strings.TrimSpace(args)
}

// extractURLs pulls absolute http(s) URLs out of the text in first-appearance
// order, deduplicated, trailing punctuation trimmed.
func extractURLs(text string) []string {
	matches := urlPattern.FindAllString(text, -1)
	if len(matches) == 0 {
		return nil
	}
	urls := make([]string, 0, len(matches))
	seen := make(map[string]struct{}, len(matches))
	for _, u := range matches {
		u = strings.TrimRight(u, "\"'`]}.,;!?")
		if _, dup := seen[u]; !dup {
			seen[u] = struct{}{}
			urls = append(urls, u)
		}
	}
	return urls
}

// lidOf resolves the LID form of the sender: with LID addressing Sender itself
// is the LID, otherwise SenderAlt carries the alternative address.
func lidOf(sender, alt types.JID) string {
	if sender.Server == "lid" {
		return sender.String()
	}
	if alt.Server == "lid" {
		return alt.String()
	}
	return ""
}
