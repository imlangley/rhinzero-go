package ingest

import (
	"net"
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
	// KindRevoke is a message-delete (protocol REVOKE) frame: it carries only
	// the key of the deleted message, no leaf (v1 isDelete, utils.js:294). The
	// antidelete feature consumes it; nothing else should treat it as content.
	KindRevoke
)

// StatusBroadcastJID is the ContextInfo remoteJid of a WhatsApp status (SW)
// reply. Such a reply carries only the status stanza id, never a quoted leaf.
const StatusBroadcastJID = "status@broadcast"

// QuotedMessage is the quote target extracted from the leaf ContextInfo so
// commands like .s / .edit replying to an image keep working.
type QuotedMessage struct {
	StanzaID    string
	Participant string
	// RemoteJID is the ContextInfo remoteJid (StatusBroadcastJID for a status
	// reply, otherwise the quoted chat).
	RemoteJID string
	Text      string
	URLs      []string
	Media     MediaInfo
	RawQuoted *waE2E.Message
}

// Envelope is the immutable normalized contract for one actionable inbound
// event.
type Envelope struct {
	MessageID string
	ChatJID   string
	SenderJID string
	SenderLID string
	// SenderAddress is the sender in its original wire form (non-device): the
	// LID in a LID-addressed group, the phone JID otherwise. Outbound quotes and
	// reactions echo this form so the quote keeps the original namespace; echoing
	// the paired phone JID instead is the suspected (device-unverified) cause of
	// the iOS quote misattribution.
	SenderAddress string
	PushName      string
	Timestamp     time.Time
	IsGroup       bool
	IsFromMe      bool
	IsEdit        bool
	IsViewOnce    bool
	// IsGroupStatusMention marks a group status ("status mention") frame, the
	// trigger for the antitagsw feature (v1 `cht.type ==
	// "groupStatusMentionMessage"`, utils.js:636-641). It is unwrapped like any
	// other frame but stays distinguishable from an ordinary message.
	IsGroupStatusMention bool
	EphemeralExpiration  uint32
	Kind                 Kind
	ReactionEmoji        string
	ReactionTargetID     string
	// RevokeTargetID is the deleted message id for a KindRevoke frame. The
	// frame's own ChatJID/MessageID/sender describe the revoker.
	RevokeTargetID string
	RawText        string
	Prefix         string
	Command        string // lowercased
	RawArgs        string
	Args           []string
	URLs           []string
	Media          MediaInfo
	// Raw is the attached message leaf for media download (set alongside
	// Media; the quote target's leaf rides in Quoted.RawQuoted).
	Raw           *waE2E.Message
	Quoted        *QuotedMessage
	MentionedJIDs []string
	// QuotedParticipantAlt is the phone form of Quoted.Participant when this
	// stanza itself pairs that participant (Sender/SenderAlt, or Chat/
	// RecipientAlt on own frames) and the paired side is a real phone JID.
	// Empty = unresolvable; callers keep the raw Quoted.Participant.
	QuotedParticipantAlt string
}

// NormalizeOptions configures the guard lane.
type NormalizeOptions struct {
	// Prefixes that introduce a command, longest-prefix matched (e.g. [".", "!"]).
	// nil = unconfigured, defaults to ["."] (v1 getConfiguredPrefixes default).
	// An EXPLICIT empty (non-nil) slice = no-prefix mode (v1 cfg prefix "none"):
	// the first token is a command only when KnownCommand accepts it.
	Prefixes []string
	// KnownCommand, when set, lets no-prefix mode promote the first word to a
	// command only if the router knows it (v1 isKnownCommand, utils.js:256-257).
	// An unknown plain word is left as prose (auto-AI), never a ghost command.
	KnownCommand func(token string) bool
	// AllowFromMeCommands lets the bot's own messages run commands (e.g. .d)
	// while all other loopback echoes still drop.
	AllowFromMeCommands bool
	// KeepFromMe returns the bot account's own messages too, for a reader that
	// only shows them and never acts on them.
	KeepFromMe bool
}

// Absolute http(s) URL scanner (v1: URL_REGEX_PRIMARY); trailing closing
// brackets/quotes/punctuation are trimmed, closing paren excluded from the
// match like v1's [^\s)]+.
var urlPattern = regexp.MustCompile(`https?://[^\s)]+`)

// URL_MAX_TOKEN_LENGTH mirrors v1 helpers/utils.js: URL_OVERLONG_TOKEN guards
// the fallback regex against catastrophic backtracking on one huge token.
const maxURLTokenLength = 2048

// bareURLTLDs is v1 URL_REGEX_FALLBACK's public TLD list. The source's list
// excludes .be, so youtu.be is handled explicitly below rather than by widening
// the TLD list (which would auto-upgrade unrelated hosts).
var bareURLTLDs = map[string]struct{}{
	"com": {}, "watch": {}, "net": {}, "org": {}, "it": {}, "xyz": {},
	"id": {}, "co": {}, "io": {}, "ru": {}, "uk": {}, "kg": {}, "gov": {},
	"edu": {}, "dev": {}, "tech": {}, "codes": {}, "ai": {}, "shop": {},
	"me": {}, "info": {}, "online": {}, "store": {}, "biz": {}, "pro": {},
	"aka": {}, "moe": {},
}

// bareURLDownloaderHosts covers the supported downloader hosts whose TLD is
// missing from v1's fallback list. This is a known-host exception, not a claim
// that v1's regex supports every .be host. Removed downloader platforms
// (twitch.tv, dai.ly) are intentionally absent so bare mentions stay text.
var bareURLDownloaderHosts = []string{"youtu.be"}

// ExtractURLs is the shared bounded URL scanner used by ingest and downstream
// context consumers. It accepts absolute http(s) URLs and v1-style bare
// host.tld[/path] tokens, adds https:// exactly once to bare hosts, preserves
// order and path/query case, and rejects email/IP/private/credential/ftp
// pseudo-URLs. Tokens over 2048 chars are skipped, so no fallback regex ever
// scans an unbounded run.
func ExtractURLs(text string) []string {
	if text == "" {
		return nil
	}
	var urls []string
	seen := make(map[string]struct{})
	add := func(raw string) {
		raw = strings.TrimRight(raw, "\"'`]}.,;!?")
		if raw == "" {
			return
		}
		if _, dup := seen[raw]; dup {
			return
		}
		seen[raw] = struct{}{}
		urls = append(urls, raw)
	}
	for token := range strings.FieldsSeq(text) {
		if len(token) > maxURLTokenLength {
			continue
		}
		if strings.Contains(token, "http://") || strings.Contains(token, "https://") {
			for _, m := range urlPattern.FindAllString(token, -1) {
				add(m)
			}
			continue
		}
		if !strings.ContainsRune(token, '.') {
			continue
		}
		if bare, ok := bareURL(token); ok {
			add(bare)
		}
	}
	return urls
}

// bareURL recognizes a v1 fallback token and returns it with https://. It
// deliberately rejects userinfo, IP literals, localhost/private pseudo-hosts,
// non-http schemes and malformed ports before any caller can fetch it.
func bareURL(token string) (string, bool) {
	s := strings.TrimLeft(token, "([{<\"'`")
	s = strings.TrimRight(s, ")]}>\"'`.,;!?")
	if s == "" || strings.Contains(s, "@") || strings.Contains(s, "://") {
		return "", false
	}
	host := s
	if i := strings.IndexAny(host, "/?#"); i >= 0 {
		host = host[:i]
	}
	if host == "" {
		return "", false
	}
	if i := strings.LastIndexByte(host, ':'); i >= 0 {
		if !AllDigits(host[i+1:]) {
			return "", false
		}
		host = host[:i]
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" || net.ParseIP(host) != nil {
		return "", false
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return "", false
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return "", false
			}
		}
	}
	allowed := false
	if _, ok := bareURLTLDs[labels[len(labels)-1]]; ok {
		allowed = true
	} else {
		for _, known := range bareURLDownloaderHosts {
			if host == known || strings.HasSuffix(host, "."+known) {
				allowed = true
				break
			}
		}
	}
	if !allowed {
		return "", false
	}
	return "https://" + s, true
}

// AllDigits reports whether s is a non-empty run of ASCII digits.
func AllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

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

	// LID addressing: Info.Sender carries the LID and Info.SenderAlt the phone
	// JID (whatsmeow MessageSource.SenderAlt). All persisted v1 data (owner
	// numbers, AI history, profiles) is keyed by phone JIDs, so the phone form
	// is canonical wherever it is known; the LID rides along in SenderLID.
	senderPhone := phoneJIDOf(evt.Info.Sender, evt.Info.SenderAlt)
	senderJID := senderPhone
	if senderJID.IsEmpty() {
		senderJID = evt.Info.Sender
	}
	senderAddress := evt.Info.Sender.ToNonAD().String()
	if senderAddress == "" {
		senderAddress = senderJID.String()
	}
	env := Envelope{
		MessageID:           evt.Info.ID,
		ChatJID:             canonicalChatJID(evt.Info, senderPhone),
		SenderJID:           senderJID.String(),
		SenderLID:           lidOf(evt.Info.Sender, evt.Info.SenderAlt),
		SenderAddress:       senderAddress,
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

	// Revoke / delete frame: it carries only the key of the deleted message, so
	// it must be classified BEFORE the protocol-only drop. v1 skips our own
	// deletions (utils.js:610-616 !is.me), so a from-me revoke stays a skip.
	// REVOKE is proto enum 0, so a real revoke is required to carry a target key
	// id (an ephemeral-expiration protocol frame has no key and is not a delete).
	if pm := raw.GetProtocolMessage(); pm != nil && pm.GetType() == waE2E.ProtocolMessage_REVOKE && pm.GetKey().GetID() != "" {
		if env.IsFromMe {
			return Envelope{}, DecisionSkip, "from_me"
		}
		env.Kind = KindRevoke
		env.RevokeTargetID = pm.GetKey().GetID()
		return env, DecisionNext, ""
	}

	inner, wrapperKind := UnwrapMessage(raw)
	if inner == nil {
		return Envelope{}, DecisionSkip, "empty_frame"
	}
	// Privacy provenance from the WHOLE wrapper chain, not just the innermost
	// wrapper: a device-sent or document-with-caption wrapper around a view-once
	// or ephemeral leaf must not conceal the flag. whatsmeow itself already
	// unwrapped evt.Message before delivery, so the wrapper chain (and its
	// IsViewOnce/IsEphemeral flags) is read from evt.RawMessage as well — without
	// replacing evt.Message, which still carries the real caption/content. Read
	// before flattening so antidelete/custom/broadcast/SWGC can independently
	// refuse the frame.
	privacy := ChainPrivacyFlags(raw)
	if evt.RawMessage != nil {
		p := ChainPrivacyFlags(evt.RawMessage)
		privacy.ViewOnce = privacy.ViewOnce || p.ViewOnce
		privacy.Ephemeral = privacy.Ephemeral || p.Ephemeral
		if privacy.Expiration == 0 {
			privacy.Expiration = p.Expiration
		}
	}
	privacy.ViewOnce = privacy.ViewOnce || evt.IsViewOnce
	privacy.Ephemeral = privacy.Ephemeral || evt.IsEphemeral
	env.IsEdit = env.IsEdit || wrapperKind == WrapperEdited
	env.IsViewOnce = privacy.ViewOnce
	if privacy.Expiration > 0 {
		env.EphemeralExpiration = privacy.Expiration
	}
	env.IsGroupStatusMention = env.IsGroupStatusMention || wrapperKind == WrapperGroupStatusMention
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
	if env.IsFromMe && !opts.KeepFromMe {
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
		if _, kind := UnwrapMessage(inner); kind == WrapperGroupStatusMention {
			env.IsGroupStatusMention = true
		}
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
	env.URLs = ExtractURLs(env.RawText)

	if ctx := ctxInfoOf(inner); ctx != nil {
		env.MentionedJIDs = ctx.GetMentionedJID()
		// A WhatsApp view-once reply often carries only stanzaId/participant and
		// no quotedMessage. Keep that identity so the runtime's retained
		// view-once lookup can resolve the original payload.
		if qm := ctx.GetQuotedMessage(); qm != nil || ctx.GetStanzaID() != "" {
			quoted := &QuotedMessage{
				StanzaID:    ctx.GetStanzaID(),
				Participant: ctx.GetParticipant(),
				RemoteJID:   ctx.GetRemoteJID(),
			}
			if qm != nil {
				quoted.Text = extractQuotedText(qm)
				quoted.URLs = ExtractURLs(quoted.Text)
				quoted.Media = MediaInfoOf(qm)
				quoted.RawQuoted = qm
			}
			env.Quoted = quoted
			env.QuotedParticipantAlt = altForParticipant(ctx.GetParticipant(), evt.Info)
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
	if prefixes == nil {
		// nil = the caller did not configure prefixes: use v1's default "."
		// so an unconfigured boot still parses `.cmd`.
		prefixes = []string{"."}
	}
	// An EXPLICIT empty slice means "no prefix configured": nothing is a
	// command. This must NOT fall back to the default, otherwise every prose
	// token in a prefix-less group would be misread as an unknown command.
	for _, p := range prefixes {
		if p != "" && len(p) > len(prefix) && strings.HasPrefix(text, p) {
			prefix = p
		}
	}
	if prefix != "" {
		body := strings.TrimSpace(text[len(prefix):])
		cmd, args, _ := strings.Cut(body, " ")
		if cmd == "" {
			return "", "", ""
		}
		return prefix, strings.ToLower(cmd), strings.TrimSpace(args)
	}
	// No prefix matched. In no-prefix mode (explicit empty list, v1 cfg
	// "none") the FIRST token is a command only when the router knows it;
	// an unknown plain word stays prose so it can reach the AI lane instead
	// of becoming a ghost unknown-command. (v1 "all" mode is not ported yet.)
	if len(prefixes) == 0 && opts.KnownCommand != nil {
		body := strings.TrimSpace(text)
		token, rest, _ := strings.Cut(body, " ")
		if token != "" && opts.KnownCommand(strings.ToLower(token)) {
			return "", strings.ToLower(token), strings.TrimSpace(rest)
		}
	}
	return "", "", ""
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

// phoneJIDOf returns whichever JID is a phone-number user address
// (<digits>@s.whatsapp.net), preferring sender. Empty when neither is.
func phoneJIDOf(sender, alt types.JID) types.JID {
	if sender.Server == types.DefaultUserServer && sender.User != "" {
		return sender
	}
	if alt.Server == types.DefaultUserServer && alt.User != "" {
		return alt
	}
	return types.JID{}
}

// canonicalChatJID picks the persisted chat id. Groups keep their @g.us id;
// 1:1 DMs canonicalize to the phone JID when known (in LID mode Info.Chat may
// be @lid, and for an incoming DM the other party is the sender), falling back
// to the chat as received so nothing is lost.
func canonicalChatJID(info types.MessageInfo, senderPhone types.JID) string {
	if info.IsGroup || info.Chat.Server == types.GroupServer {
		return info.Chat.String()
	}
	if info.Chat.Server == types.DefaultUserServer {
		return info.Chat.String()
	}
	if info.IsFromMe {
		// Own message: Chat is the recipient, so Sender's phone form is wrong;
		// RecipientAlt is the phone form of the recipient in LID-mode DMs.
		if ra := info.RecipientAlt; ra.Server == types.DefaultUserServer && ra.User != "" {
			return ra.String()
		}
		return info.Chat.String()
	}
	if !senderPhone.IsEmpty() {
		return senderPhone.ToNonAD().String() // a linked device is the same chat
	}
	return info.Chat.String()
}

// altForParticipant returns the phone form of a quoted participant, resolved
// ONLY from the pairing this stanza itself carries: when the quoted participant
// is the sender (Sender/SenderAlt) or — for the bot's own frames — the chat
// peer (Chat/RecipientAlt), the stanza holds both forms and the phone side is
// the alternate. LIDs are opaque (their digits are not a phone number), so
// there is no digit derivation and no store lookup on the hot path. An
// unresolvable participant keeps the raw string ("" here; the caller falls
// back to Quoted.Participant).
func altForParticipant(participant string, info types.MessageInfo) string {
	pj, err := types.ParseJID(participant)
	if err != nil || pj.User == "" {
		return ""
	}
	if pj.Server == types.DefaultUserServer {
		return "" // already the phone form; nothing to resolve
	}
	pj = pj.ToNonAD()
	// (lidSide, phoneSide) pairs visible in this one stanza.
	type jidPair struct{ lid, phone types.JID }
	pairs := []jidPair{
		{info.Sender, info.SenderAlt},
		{info.SenderAlt, info.Sender},
		{info.Chat, info.RecipientAlt},
	}
	for _, pair := range pairs {
		if pair.phone.Server != types.DefaultUserServer || pair.phone.User == "" {
			continue
		}
		if pair.lid.Server != types.HiddenUserServer || pair.lid.User == "" {
			continue
		}
		if pair.lid.ToNonAD() == pj {
			return pair.phone.ToNonAD().String()
		}
	}
	return ""
}

// TypedText is the sender's own typed text: the arguments of a command,
// otherwise the plain message. Quoted, document and transcript text is left out,
// so it can never grant consent.
func (e Envelope) TypedText() string {
	if strings.TrimSpace(e.Command) != "" {
		return strings.TrimSpace(e.RawArgs)
	}
	return strings.TrimSpace(e.RawText)
}

// JIDUserPart returns the part before the @ for display; it never proves
// identity. Text without an @ is returned unchanged.
func JIDUserPart(jid string) string {
	user, _, _ := strings.Cut(jid, "@")
	return user
}
