package app

import (
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

const reactionTargetTTL = 10 * time.Minute
const reactionTargetLimit = 2048

type reactionTarget struct {
	chat, rawChat, id, sender string
	fromMe                    bool
	leaf                      *waE2E.Message
	stamped                   time.Time
}

type reactionTargetCache struct {
	mu      sync.Mutex
	entries map[string]reactionTarget
	order   []string
}

func newReactionTargetCache() *reactionTargetCache {
	return &reactionTargetCache{entries: make(map[string]reactionTarget)}
}

func reactionTargetKey(chat, id string) string { return chat + "\x00" + id }

func (c *reactionTargetCache) remember(chat, rawChat, id, sender string, fromMe bool, leaf *waE2E.Message, now time.Time) {
	if c == nil || chat == "" || rawChat == "" || id == "" || leaf == nil || proto.Size(leaf) > antideleteMaxLeafBytes {
		return
	}
	key := reactionTargetKey(chat, id)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneLocked(now)
	if _, ok := c.entries[key]; !ok {
		c.order = append(c.order, key)
	}
	c.entries[key] = reactionTarget{chat: chat, rawChat: rawChat, id: id, sender: sender, fromMe: fromMe, leaf: proto.Clone(leaf).(*waE2E.Message), stamped: now}
	for len(c.order) > reactionTargetLimit {
		delete(c.entries, c.order[0])
		c.order = c.order[1:]
	}
}

func (c *reactionTargetCache) get(chat, id string, now time.Time) (reactionTarget, bool) {
	if c == nil || chat == "" || id == "" {
		return reactionTarget{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneLocked(now)
	t, ok := c.entries[reactionTargetKey(chat, id)]
	return t, ok
}

func (c *reactionTargetCache) pruneLocked(now time.Time) {
	kept := c.order[:0]
	for _, key := range c.order {
		if t, ok := c.entries[key]; ok && now.Sub(t.stamped) <= reactionTargetTTL {
			kept = append(kept, key)
		} else {
			delete(c.entries, key)
		}
	}
	c.order = kept
}

func normalizeReactionEmoji(emoji string) string {
	return strings.ReplaceAll(emoji, "️", "")
}

func reactionRoute(emoji string) (command, args string) {
	switch normalizeReactionEmoji(emoji) {
	case "🎵", "🎶", "🎧", "▶":
		return "ytm4a", ""
	case "📥", "⬇":
		return "download", ""
	case "🔎", "🔍":
		return "rhin", ""
	// Internal marker: v1 rewrites the target text, then re-enters AI input.
	case "🌐", "🆔":
		return "translate", ""
	case "🔈", "🔉", "🔊", "🎙", "🎤":
		return "voice", ""
	case "🔗", "📎", "🏷", "📤", "⬆":
		return "tourl", ""
	case "🖼", "🖨", "🤳", "🤳🏻", "🤳🏼", "🤳🏽", "🤳🏾", "🤳🏿":
		return "convert", ""
	case "📸", "📷":
		return "ssweb", ""
	case "🧱":
		return "burik", ""
	case "🌫":
		return "blur", ""
	case "📋":
		return "menu", ""
	case "🦶", "🦵", "🦵🏻", "🦵🏼", "🦵🏽", "🦵🏾", "🦵🏿", "🦿", "🦶🏼", "🦶🏽", "🦶🏾", "🦶🏿":
		return "kick", ""
	// All nine v1 recolor words are dynamic .aiedit aliases (vision.Edits); none stay unmapped.
	case "🟥":
		return "merahkan", ""
	case "🟧":
		return "orenkan", ""
	case "🟨":
		return "kuningkan", ""
	case "🟩":
		return "hijaukan", ""
	case "🟦":
		return "birukan", ""
	case "🟪":
		return "ungukan", ""
	case "⬛":
		return "hitamkan", ""
	case "⬜":
		return "putihkan", ""
	case "🟫":
		return "gelapkan", ""
	case "🗑", "❌":
		return "d", ""
	default:
		return "", ""
	}
}

func reactionURLs(text string) []string {
	var urls []string
	for _, field := range strings.Fields(text) {
		if !strings.HasPrefix(field, "http://") && !strings.HasPrefix(field, "https://") {
			continue
		}
		trimmed := strings.TrimRight(field, "\"'`]}.,;!?")
		if u, err := url.Parse(trimmed); err == nil && u.Hostname() != "" {
			urls = append(urls, trimmed)
		}
	}
	return urls
}

func reactionDownloadRoute(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case host == "youtube.com" || strings.HasSuffix(host, ".youtube.com") || host == "youtu.be":
		return "ytdlp", true
	case host == "music.youtube.com":
		return "ytm4a", true
	case host == "tiktok.com" || strings.HasSuffix(host, ".tiktok.com"):
		return "tiktok", true
	case host == "instagram.com" || strings.HasSuffix(host, ".instagram.com"):
		return "instagramdl", true
	case host == "facebook.com" || strings.HasSuffix(host, ".facebook.com") || host == "fb.watch":
		return "facebookdl", true
	case host == "x.com" || strings.HasSuffix(host, ".x.com") || host == "twitter.com" || strings.HasSuffix(host, ".twitter.com"):
		return "ytdlp", true
	case host == "pinterest.com" || strings.HasSuffix(host, ".pinterest.com") || host == "pin.it":
		return "pinterestdl", true
	case host == "spotify.com" || strings.HasSuffix(host, ".spotify.com"):
		return "spotify", true
	case host == "soundcloud.com" || strings.HasSuffix(host, ".soundcloud.com"):
		return "ytdlp", true
	case host == "bandcamp.com" || strings.HasSuffix(host, ".bandcamp.com"):
		return "ytdlp", true
	case host == "mixcloud.com" || strings.HasSuffix(host, ".mixcloud.com"):
		return "ytdlp", true
	case host == "vimeo.com" || strings.HasSuffix(host, ".vimeo.com"):
		return "ytdlp", true
	case host == "dailymotion.com" || strings.HasSuffix(host, ".dailymotion.com"):
		return "ytdlp", true
	case host == "twitch.tv" || strings.HasSuffix(host, ".twitch.tv"):
		return "ytdlp", true
	case host == "reddit.com" || strings.HasSuffix(host, ".reddit.com"):
		return "ytdlp", true
	case host == "mediafire.com" || strings.HasSuffix(host, ".mediafire.com"):
		return "mediafire", true
	case host == "github.com" || strings.HasSuffix(host, ".github.com"):
		return "gitclone", true
	default:
		return "", false
	}
}

func (a *App) prepareReaction(env ingest.Envelope, cache *reactionTargetCache, now time.Time) (ingest.Envelope, bool) {
	if env.Kind != ingest.KindReaction {
		return env, true
	}
	cmd, args := reactionRoute(env.ReactionEmoji)
	if cmd == "" {
		return env, true // unsupported reactions are not command events
	}
	if cache == nil {
		return env, false
	}
	target, ok := cache.get(env.ChatJID, env.ReactionTargetID, now)
	if !ok {
		return env, false
	}
	if cmd == "convert" {
		if media := ingest.MediaInfoOf(target.leaf); media.Kind == ingest.MediaSticker || media.Kind == ingest.MediaAnimatedSticker {
			cmd = "toimage"
		} else {
			cmd = "s"
		}
	}
	if cmd == "blur" {
		cmd = "burik"
	}
	rawReaction := env.Raw
	if rawReaction == nil || rawReaction.GetReactionMessage() == nil {
		return env, false
	}
	key := rawReaction.GetReactionMessage().GetKey()
	if key == nil || key.GetRemoteJID() == "" || key.GetID() != target.id {
		return env, false
	}
	remote, err := types.ParseJID(key.GetRemoteJID())
	if err != nil || remote.ToNonAD().String() != target.rawChat {
		return env, false
	}
	// The reaction key describes the TARGET: FromMe says the bot authored it,
	// Participant names its author in groups. The reactor is env.SenderJID and
	// is deliberately NOT compared to the target author — any chat member may
	// react to somebody else's message. Fail closed when the key cannot prove
	// which message/author it points at.
	if key.GetFromMe() != target.fromMe {
		return env, false
	}
	participant := key.GetParticipant()
	if target.fromMe {
		if participant != "" && !sameJID(participant, target.sender) {
			return env, false
		}
	} else {
		if env.IsGroup && participant == "" {
			return env, false
		}
		if participant != "" && !sameJID(participant, target.sender) {
			return env, false
		}
	}
	leaf, wrapper := ingest.UnwrapMessage(target.leaf)
	if leaf == nil || wrapper != "" || ingest.HasPrivateWrapper(target.leaf) {
		return env, false
	}
	media := ingest.MediaInfoOf(leaf)
	text, _ := ingest.ExtractText(leaf)
	if cmd == "translate" {
		if text == "" {
			return env, false // v1 returns early when resolveText() is empty
		}
		cmd = "rhin"
		args = "Terjemahkan ke bahasa indonesia\n\n" + text
	}
	urls := reactionURLs(text)
	if len(urls) == 0 && cmd == "download" {
		return env, false
	}
	if cmd == "ssweb" {
		if len(urls) == 0 {
			return env, false
		}
		args = urls[0]
	}
	if len(urls) > 0 && (cmd == "download" || cmd == "ytm4a") {
		var supported bool
		cmd, supported = reactionDownloadRoute(urls[0])
		if !supported {
			return env, false
		}
		args = urls[0]
	}
	if cmd == "kick" {
		// v1 kicks the reactor (mention:[reactor]); env.SenderJID is that
		// reactor, while the quoted target only supplies the reaction leaf.
		args = env.SenderJID
	}
	if (cmd == "rhin" || cmd == "ytm4a" || cmd == "voice" || cmd == "burik" || cmd == "ssweb") && text == "" && media.Kind == ingest.MediaNone {
		return env, false
	}
	env.Command = cmd
	env.RawArgs = args
	if env.RawArgs == "" && cmd != "menu" && cmd != "s" && cmd != "toimage" && cmd != "tourl" && cmd != "d" && cmd != "ssweb" && cmd != "pinterestdl" && cmd != "mediafire" && cmd != "gitclone" && cmd != "spotify" {
		env.RawArgs = text
	}
	env.Args = strings.Fields(env.RawArgs)
	env.RawText = text
	env.URLs = nil
	env.Media = media
	env.Raw = proto.Clone(leaf).(*waE2E.Message)
	env.Quoted = &ingest.QuotedMessage{
		StanzaID: target.id, Participant: target.sender, Text: text,
		Media: media, RawQuoted: proto.Clone(leaf).(*waE2E.Message),
	}
	env.QuotedParticipantAlt = ""
	if text != "" {
		env.URLs = reactionURLs(text)
	}
	return env, true
}
