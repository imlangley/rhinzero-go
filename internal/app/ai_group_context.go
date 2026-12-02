package app

import (
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

const (
	aiGroupContextChats = 32
	aiGroupContextLines = 32
	aiGroupContextTTL   = 10 * time.Minute
)

type groupContextEntry struct {
	id   string
	at   time.Time
	line composer.ChatLineInput
}

// groupContext keeps only recent, admitted, non-disappearing group text in RAM.
type groupContext struct {
	mu    sync.Mutex
	chats map[string][]groupContextEntry
	// botPN/botLID are the bot's own identities, set once when the live
	// adapter attaches. They let a stored line be marked from_bot without
	// equating PN and LID digits.
	botPN  string
	botLID string
}

func (c *groupContext) remember(env ingest.Envelope, now time.Time) {
	if c == nil || !env.IsGroup || env.IsFromMe || env.Kind != ingest.KindMessage ||
		env.Command != "" || env.MessageID == "" || env.SenderJID == "" ||
		env.IsViewOnce || env.EphemeralExpiration > 0 || ingest.HasPrivateWrapper(env.Raw) {
		return
	}
	if env.Quoted != nil && ingest.HasPrivateWrapper(env.Quoted.RawQuoted) {
		return
	}
	text := ai.SanitizeInputText(ai.SanitizeQuotedText(env.RawText), 500)
	if text == "" {
		return
	}
	line := composer.ChatLineInput{SenderJID: env.SenderJID, Name: env.PushName, Text: text,
		MediaType: offlineMediaLabel(env.Media.Kind), IsBot: c.isBot(env.SenderJID)}
	if env.Quoted != nil {
		line.QuotedSender = env.Quoted.Participant
		if env.QuotedParticipantAlt != "" {
			line.QuotedSender = env.QuotedParticipantAlt
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune(now)
	if c.chats == nil {
		c.chats = make(map[string][]groupContextEntry)
	}
	entries := c.chats[env.ChatJID]
	for _, entry := range entries {
		if entry.id == env.MessageID {
			return
		}
	}
	if len(entries) == 0 && len(c.chats) >= aiGroupContextChats {
		var oldest string
		var at time.Time
		for chat, rows := range c.chats {
			last := rows[len(rows)-1].at
			if oldest == "" || last.Before(at) || last.Equal(at) && strings.Compare(chat, oldest) < 0 {
				oldest, at = chat, last
			}
		}
		delete(c.chats, oldest)
	}
	entries = append(entries, groupContextEntry{id: env.MessageID, at: now, line: line})
	if len(entries) > aiGroupContextLines {
		entries = entries[len(entries)-aiGroupContextLines:]
	}
	c.chats[env.ChatJID] = entries
}

// isBot reports whether a line sender is the bot's own identity
// (namespace-preserving: a LID never matches a phone JID on equal digits).
func (c *groupContext) isBot(sender string) bool {
	for _, id := range []string{c.botPN, c.botLID} {
		if id != "" && sameJID(sender, id) {
			return true
		}
	}
	return false
}

func (c *groupContext) recent(chat string, now time.Time) []composer.ChatLineInput {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune(now)
	var out []composer.ChatLineInput
	for _, entry := range c.chats[chat] {
		out = append(out, entry.line)
	}
	return out
}

func (c *groupContext) purge(chat string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if chat == "" {
		c.chats = nil
	} else {
		delete(c.chats, chat)
	}
}

func (c *groupContext) prune(now time.Time) {
	for chat, entries := range c.chats {
		first := 0
		for first < len(entries) && now.Sub(entries[first].at) > aiGroupContextTTL {
			first++
		}
		if first == len(entries) {
			delete(c.chats, chat)
		} else if first > 0 {
			c.chats[chat] = append([]groupContextEntry(nil), entries[first:]...)
		}
	}
}
