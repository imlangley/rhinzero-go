// antidelete.go — bounded, OPT-IN, group-only, in-memory message history for the
// antidelete feature (v1 helpers/utils.js:610-616 +
// helpers/interactive.js:1004-1052). The v1 port blindly resurrected the deleted
// leaf, INCLUDING view-once/disappearing content — a privacy defect v2
// deliberately does NOT port. This cache therefore:
//
//   - retains a frame ONLY while the group's `antidelete` toggle is ON;
//   - never touches SQL, disk or logs: message bodies live only in RAM;
//   - refuses view-once ANY nested wrapper (incl. a view-once quote) and
//     ephemeral/disappearing frames (ingest.HasPrivateWrapper), plus unsupported
//     frames (ingest.CloneAllowedLeaf returns nil);
//   - clones only an allowed leaf with unrelated quoted context stripped;
//   - is bounded by per-chat entries, chat count, total bytes, per-leaf bytes and
//     a TTL, with deterministic eviction.
//
// The runtime capture/consume/clear hooks live in runtime.go; this file is the
// pure storage + rendering logic so it is testable without a live socket.
package app

import (
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// Bounds. Deliberately small: an opt-in convenience, never a group archive.
const (
	antideleteMaxPerChat    = 200
	antideleteMaxChats      = 32
	antideleteMaxTotalBytes = 8 << 20   // 8 MiB across all chats
	antideleteMaxLeafBytes  = 256 << 10 // 256 KiB per retained leaf
	antideleteTTL           = 10 * time.Minute
)

// antideleteEntry is one retained message. leaf is an owned proto clone.
type antideleteEntry struct {
	chat      string
	msgID     string
	sender    string
	senderLID string
	push      string
	leaf      *waE2E.Message
	size      int
	stamped   time.Time
}

// antideleteCache is a bounded, TTL'd, per-chat LRU store of retained leaves.
type antideleteCache struct {
	mu         sync.Mutex
	chats      map[string]*antideleteChat
	chatOrder  []string // oldest-first chat recency
	totalBytes int
}

type antideleteChat struct {
	index map[string]*antideleteEntry
	order []string // msgID oldest-first
}

func newAntideleteCache() *antideleteCache {
	return &antideleteCache{chats: make(map[string]*antideleteChat)}
}

// capture stores one cloned leaf. It is a no-op for a nil/oversized leaf or an
// empty chat/id. now is injected so TTL/eviction are deterministic under test.
func (c *antideleteCache) capture(chat, msgID, sender, senderLID, push string, leaf *waE2E.Message, size int, now time.Time) {
	if leaf == nil || msgID == "" || chat == "" || size > antideleteMaxLeafBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneLocked(now)

	ch := c.chats[chat]
	if ch == nil {
		for len(c.chats) >= antideleteMaxChats {
			c.evictOldestChatLocked()
		}
		ch = &antideleteChat{index: make(map[string]*antideleteEntry)}
		c.chats[chat] = ch
	}
	c.touchChatLocked(chat)

	if old, ok := ch.index[msgID]; ok {
		c.totalBytes -= old.size
		old.leaf, old.size, old.stamped = leaf, size, now
		old.sender, old.senderLID, old.push = sender, senderLID, push
		c.totalBytes += size
		return
	}
	ch.index[msgID] = &antideleteEntry{
		chat: chat, msgID: msgID, sender: sender, senderLID: senderLID, push: push,
		leaf: leaf, size: size, stamped: now,
	}
	ch.order = append(ch.order, msgID)
	c.totalBytes += size

	for len(ch.order) > antideleteMaxPerChat {
		c.dropLocked(ch, ch.order[0])
	}
	for c.totalBytes > antideleteMaxTotalBytes && len(c.chats) > 0 {
		c.evictOldestChatLocked()
	}
}

// take removes and returns the retained entry for (chat, msgID). An expired or
// unknown entry yields nil, so a stale revoke can never resurrect a leaf.
func (c *antideleteCache) take(chat, msgID string, now time.Time) *antideleteEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := c.chats[chat]
	if ch == nil {
		return nil
	}
	e, ok := ch.index[msgID]
	if !ok {
		return nil
	}
	c.dropLocked(ch, msgID)
	if len(ch.index) == 0 {
		c.forgetChatLocked(chat)
	}
	if now.Sub(e.stamped) > antideleteTTL {
		return nil
	}
	return e
}

// purgeChat clears one chat (feature toggled OFF / bot left the group).
func (c *antideleteCache) purgeChat(chat string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.forgetChatLocked(chat)
}

// has reports whether (chat, msgID) is currently retained. Test/diagnostic only.
func (c *antideleteCache) has(chat, msgID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := c.chats[chat]
	if ch == nil {
		return false
	}
	_, ok := ch.index[msgID]
	return ok
}

func (c *antideleteCache) dropLocked(ch *antideleteChat, msgID string) {
	e, ok := ch.index[msgID]
	if !ok {
		return
	}
	delete(ch.index, msgID)
	c.totalBytes -= e.size
	ch.order = removeMsgID(ch.order, msgID)
}

func (c *antideleteCache) forgetChatLocked(chat string) {
	ch := c.chats[chat]
	if ch == nil {
		return
	}
	for _, e := range ch.index {
		c.totalBytes -= e.size
	}
	delete(c.chats, chat)
	c.chatOrder = removeMsgID(c.chatOrder, chat)
}

// touchChatLocked refreshes a chat's recency (move to newest).
func (c *antideleteCache) touchChatLocked(chat string) {
	c.chatOrder = removeMsgID(c.chatOrder, chat)
	c.chatOrder = append(c.chatOrder, chat)
}

// evictOldestChatLocked drops the least-recently-used chat entirely. Whole-chat
// eviction is a lazy bound: it can drop a chat slightly early but is
// deterministic and never exceeds the byte cap.
// shortcut: whole-chat LRU eviction, upgrade to per-entry if a chat must outlive
// a global byte squeeze.
func (c *antideleteCache) evictOldestChatLocked() {
	if len(c.chatOrder) == 0 {
		return
	}
	c.forgetChatLocked(c.chatOrder[0])
}

// pruneLocked drops every entry older than the TTL.
func (c *antideleteCache) pruneLocked(now time.Time) {
	for _, ch := range c.chats {
		for _, e := range ch.index {
			if now.Sub(e.stamped) > antideleteTTL {
				c.dropLocked(ch, e.msgID)
			}
		}
	}
	for chat, ch := range c.chats {
		if len(ch.index) == 0 {
			c.forgetChatLocked(chat)
		}
	}
}

func removeMsgID(list []string, s string) []string {
	for i, v := range list {
		if v == s {
			return append(list[:i:i], list[i+1:]...)
		}
	}
	return list
}

// ── policy + rendering (v1 interactive.js:1004-1052, locale id.js:511-513) ──

// antideleteCapture decides whether an already-privacy-checked leaf is retained:
// the live toggle must be ON and the clone must fit the per-leaf cap.
func antideleteCapture(features store.GroupFeatures, isGroup bool, leaf *waE2E.Message, size int) bool {
	return features.Antidelete && isGroup && leaf != nil && size <= antideleteMaxLeafBytes
}

// prepareAntidelete turns a raw inbound frame into a storable leaf, or nil when
// it is not retainable: view-once/ephemeral anywhere (including a private quote)
// is refused (ingest.HasPrivateWrapper), and an unsupported/protocol leaf yields
// nil. CloneAllowedLeaf also strips the leaf's ContextInfo, so no unrelated quote
// (and no private-quote content) survives into RAM. Because that clone loses the
// mention metadata, any raw "@<number>" in the retained text is rewritten to the
// neutral label first: it can never re-ping or expose a raw LID on resurrection.
func prepareAntidelete(msg *waE2E.Message) *waE2E.Message {
	if msg == nil || ingest.HasPrivateWrapper(msg) {
		return nil
	}
	leaf := ingest.CloneAllowedLeaf(msg)
	if leaf == nil {
		return nil
	}
	neutralizeAntideleteMentions(leaf, ingest.MentionedJIDsOf(msg))
	return leaf
}

// neutralizeAntideleteMentions rewrites mention tokens in the retained text and
// captions to the neutral label. The resurrected frame carries no mention
// metadata, so leaving "@<number>" would just print digits (and leak a LID).
func neutralizeAntideleteMentions(leaf *waE2E.Message, jids []string) {
	if leaf.GetConversation() != "" {
		leaf.Conversation = proto.String(mention.Passive(leaf.GetConversation(), jids))
	}
	if m := leaf.GetExtendedTextMessage(); m != nil && m.GetText() != "" {
		m.Text = proto.String(mention.Passive(m.GetText(), jids))
	}
	if m := leaf.GetImageMessage(); m != nil && m.GetCaption() != "" {
		m.Caption = proto.String(mention.Passive(m.GetCaption(), jids))
	}
	if m := leaf.GetVideoMessage(); m != nil && m.GetCaption() != "" {
		m.Caption = proto.String(mention.Passive(m.GetCaption(), jids))
	}
	if m := leaf.GetDocumentMessage(); m != nil && m.GetCaption() != "" {
		m.Caption = proto.String(mention.Passive(m.GetCaption(), jids))
	}
}

// markForwarded stamps the retained leaf with v1's `contextInfo.isForwarded`
// (interactive.js:1047-1049) so the resurrection reads as a forward, and only
// the quoted-context fields are ever set on the stored clone.
func markForwarded(leaf *waE2E.Message) {
	ci := &waE2E.ContextInfo{IsForwarded: proto.Bool(true)}
	switch {
	case leaf.GetExtendedTextMessage() != nil:
		leaf.ExtendedTextMessage.ContextInfo = ci
	case leaf.GetImageMessage() != nil:
		leaf.ImageMessage.ContextInfo = ci
	case leaf.GetVideoMessage() != nil:
		leaf.VideoMessage.ContextInfo = ci
	case leaf.GetAudioMessage() != nil:
		leaf.AudioMessage.ContextInfo = ci
	case leaf.GetDocumentMessage() != nil:
		leaf.DocumentMessage.ContextInfo = ci
	case leaf.GetStickerMessage() != nil:
		leaf.StickerMessage.ContextInfo = ci
	}
}

// antideleteTypeLabel maps a retained leaf to v1's `deleted.type`-style label.
func antideleteTypeLabel(leaf *waE2E.Message) string {
	switch {
	case leaf.GetConversation() != "":
		return "teks"
	case leaf.GetExtendedTextMessage() != nil:
		return "teks"
	case leaf.GetImageMessage() != nil:
		return "gambar"
	case leaf.GetVideoMessage() != nil:
		return "video"
	case leaf.GetAudioMessage() != nil:
		return "audio"
	case leaf.GetDocumentMessage() != nil:
		return "dokumen"
	case leaf.GetStickerMessage() != nil:
		return "sticker"
	default:
		return "pesan"
	}
}

// antideleteBody renders the v1 body ("*anti delete*\n\nuser: <n> / <name>\ntipe: <t>").
// A phone sender keeps its bare number (v1 printed the number, no '@'); an
// opaque LID sender never shows its raw user part, only the neutral label.
func antideleteBody(senderJID, pushName string, leaf *waE2E.Message) string {
	user := mention.Label(senderJID, "")
	if c := mention.Canonical(senderJID); strings.HasSuffix(c, "@s.whatsapp.net") {
		user = jidUserPart(c)
	}
	name := mention.Label(senderJID, pushName)
	if strings.TrimSpace(pushName) == "" {
		name = user
	}
	if name != user {
		user += " · " + name
	}
	return "*Pesan Dihapus*\n- *Pengirim*: " + user + "\n- *Jenis*: " + antideleteTypeLabel(leaf)
}

// antideleteNoteText is v1's locale antiDeleteNote (id.js:513), with the live
// command prefix so no-prefix mode renders `off antidelete`.
func antideleteNoteText(prefix string) string {
	prefix = strings.TrimSpace(prefix)
	return "Admin dapat menonaktifkan fitur ini dengan `" + prefix + "off antidelete`."
}
