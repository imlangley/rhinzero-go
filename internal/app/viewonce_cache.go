// viewonce_cache.go — bounded RAM retention for inbound view-once payloads.
//
// WhatsApp omits the quoted media from a reply, so a later .rvo/.rvome/.s
// cannot download it from ContextInfo. V1 kept a message store; this is the
// bounded equivalent: only view-once media protos (keys/URLs, never bytes),
// chat-scoped, TTL'd, capped. Entries are never logged or persisted.
package app

import (
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

const (
	viewOnceMaxPerChat    = 50
	viewOnceMaxChats      = 32
	viewOnceMaxTotalBytes = 8 << 20
	viewOnceMaxLeafBytes  = 512 << 10
	viewOnceTTL           = 15 * time.Minute
)

type viewOnceEntry struct {
	leaf    *waE2E.Message
	size    int
	stamped time.Time
}

type viewOnceCache struct {
	mu         sync.Mutex
	chats      map[string]map[string]*viewOnceEntry
	chatOrder  []string
	totalBytes int
}

func newViewOnceCache() *viewOnceCache {
	return &viewOnceCache{chats: make(map[string]map[string]*viewOnceEntry)}
}

// remember clones and retains one inbound view-once leaf. The caller's proto
// may be mutated later; the clone is owned by this cache.
func (c *viewOnceCache) remember(chat, id string, leaf *waE2E.Message, now time.Time) {
	if leaf == nil || chat == "" || id == "" {
		return
	}
	size := proto.Size(leaf)
	if size <= 0 || size > viewOnceMaxLeafBytes {
		return
	}
	clone := proto.Clone(leaf).(*waE2E.Message)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneLocked(now)
	entries := c.chats[chat]
	if entries == nil {
		for len(c.chats) >= viewOnceMaxChats {
			c.evictOldestChatLocked()
		}
		entries = make(map[string]*viewOnceEntry)
		c.chats[chat] = entries
	}
	c.touchChatLocked(chat)
	if old, ok := entries[id]; ok {
		c.totalBytes -= old.size
		old.leaf, old.size, old.stamped = clone, size, now
		c.totalBytes += size
		return
	}
	entries[id] = &viewOnceEntry{leaf: clone, size: size, stamped: now}
	c.totalBytes += size
	for len(entries) > viewOnceMaxPerChat {
		c.dropOldestLocked(entries)
	}
	for c.totalBytes > viewOnceMaxTotalBytes && len(c.chats) > 0 {
		c.evictOldestChatLocked()
	}
}

// get returns a clone for the quoted stanza id. It does not consume the entry:
// .rvo, .rvome and .s may each use the same payload until the TTL expires.
func (c *viewOnceCache) get(chat, id string) *waE2E.Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.pruneLocked(now)
	entries := c.chats[chat]
	if entries == nil {
		return nil
	}
	entry := entries[id]
	if entry == nil {
		return nil
	}
	if now.Sub(entry.stamped) > viewOnceTTL {
		c.dropLocked(chat, entries, id)
		return nil
	}
	return proto.Clone(entry.leaf).(*waE2E.Message)
}

// withViewOnceQuoted fills a quote that carries only a stanza id with the
// retained view-once leaf, so the shared downloader and .s/.rvo can use it.
func withViewOnceQuoted(env ingest.Envelope, lookup func(string, string) *waE2E.Message) ingest.Envelope {
	if lookup == nil || env.Quoted == nil || env.Quoted.StanzaID == "" {
		return env
	}
	leaf := lookup(env.ChatJID, env.Quoted.StanzaID)
	if leaf == nil {
		return env
	}
	quoted := *env.Quoted
	quoted.RawQuoted = leaf
	quoted.Media = ingest.MediaInfoOf(leaf)
	env.Quoted = &quoted
	return env
}

func (c *viewOnceCache) has(chat, id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneLocked(time.Now())
	return c.chats[chat][id] != nil
}

func (c *viewOnceCache) purgeAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.chats = make(map[string]map[string]*viewOnceEntry)
	c.chatOrder = nil
	c.totalBytes = 0
}

func (c *viewOnceCache) pruneLocked(now time.Time) {
	for chat, entries := range c.chats {
		for id, entry := range entries {
			if now.Sub(entry.stamped) > viewOnceTTL {
				c.dropLocked(chat, entries, id)
			}
		}
	}
}

func (c *viewOnceCache) dropLocked(chat string, entries map[string]*viewOnceEntry, id string) {
	entry := entries[id]
	if entry == nil {
		return
	}
	delete(entries, id)
	c.totalBytes -= entry.size
	if len(entries) == 0 {
		delete(c.chats, chat)
		c.chatOrder = removeMsgID(c.chatOrder, chat)
	}
}

func (c *viewOnceCache) dropOldestLocked(entries map[string]*viewOnceEntry) {
	var oldestID string
	var oldest time.Time
	for id, entry := range entries {
		if oldestID == "" || entry.stamped.Before(oldest) {
			oldestID, oldest = id, entry.stamped
		}
	}
	if oldestID != "" {
		c.totalBytes -= entries[oldestID].size
		delete(entries, oldestID)
	}
}

func (c *viewOnceCache) touchChatLocked(chat string) {
	c.chatOrder = removeMsgID(c.chatOrder, chat)
	c.chatOrder = append(c.chatOrder, chat)
}

func (c *viewOnceCache) evictOldestChatLocked() {
	if len(c.chatOrder) == 0 {
		return
	}
	chat := c.chatOrder[0]
	for _, entry := range c.chats[chat] {
		c.totalBytes -= entry.size
	}
	delete(c.chats, chat)
	c.chatOrder = c.chatOrder[1:]
}
