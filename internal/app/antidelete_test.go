// antidelete_test.go — bounded-cache, privacy-gate and rendering tests for the
// OPT-IN antidelete slice (v1 utils.js:610-616 / interactive.js:1004-1052). The
// privacy tests are the point: view-once ANY wrapper and ephemeral content must
// never be retained, unlike the v1 port.
package app

import (
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func convLeaf(s string) *waE2E.Message { return &waE2E.Message{Conversation: proto.String(s)} }

func viewOnce(img *waE2E.Message) *waE2E.Message {
	return &waE2E.Message{ViewOnceMessage: &waE2E.FutureProofMessage{Message: img}}
}
func ephemeralWrap(inner *waE2E.Message) *waE2E.Message {
	return &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: inner}}
}

// TestAntideleteCachePerChatCapAndTTL proves the per-chat entry cap evicts
// oldest-first and a TTL-expired entry is never returned.
func TestAntideleteCachePerChatCapAndTTL(t *testing.T) {
	c := newAntideleteCache()
	now := time.Unix(1700000000, 0)
	for i := 0; i < antideleteMaxPerChat+5; i++ {
		id := "m" + itoa(i)
		c.capture("g@g.us", id, "s@s", "", "p", convLeaf("hi"), 10, now)
	}
	ch := c.chats["g@g.us"]
	if ch == nil || len(ch.index) != antideleteMaxPerChat {
		t.Fatalf("per-chat entries = %d, want %d", len(ch.index), antideleteMaxPerChat)
	}
	if _, ok := ch.index["m0"]; ok {
		t.Fatal("oldest entry must have been evicted")
	}
	// TTL: an expired entry is not returned. The take is one-shot, so check
	// expiry and freshness on two different retained ids.
	if e := c.take("g@g.us", "m4", now.Add(antideleteTTL+time.Minute)); e != nil {
		t.Fatalf("expired entry must not be returned: %+v", e)
	}
	if e := c.take("g@g.us", "m5", now.Add(time.Minute)); e == nil {
		t.Fatal("fresh entry should be returned")
	}
}

// TestAntideleteCacheChatByteBounds proves the chat-count and total-byte caps
// hold, and an oversized leaf is refused outright.
func TestAntideleteCacheChatByteBounds(t *testing.T) {
	c := newAntideleteCache()
	now := time.Unix(1700000000, 0)
	// 40 chats of ~250 KiB each (under the per-leaf cap but over the 8 MiB
	// total) must trigger whole-chat eviction.
	big := strings.Repeat("x", 200000)
	for i := 0; i < 40; i++ {
		c.capture("g"+itoa(i)+"@g.us", "m", "s@s", "", "p", convLeaf(big), 250000, now)
	}
	if len(c.chats) > antideleteMaxChats {
		t.Fatalf("chats = %d, want <= %d", len(c.chats), antideleteMaxChats)
	}
	if c.totalBytes > antideleteMaxTotalBytes {
		t.Fatalf("totalBytes = %d, want <= %d", c.totalBytes, antideleteMaxTotalBytes)
	}
	// Oversized leaf is refused (not stored).
	c2 := newAntideleteCache()
	c2.capture("g@g.us", "big", "s@s", "", "p", convLeaf("x"), antideleteMaxLeafBytes+1, now)
	if len(c2.chats) != 0 {
		t.Fatal("oversized leaf must not be stored")
	}
	// purgeChat drops one retained chat and returns its bytes to the budget.
	if c.chats["g39@g.us"] == nil {
		t.Fatal("expected newest chat retained")
	}
	before := c.totalBytes
	c.purgeChat("g39@g.us")
	if c.chats["g39@g.us"] != nil {
		t.Fatal("purgeChat kept the chat")
	}
	if c.totalBytes >= before {
		t.Fatalf("purgeChat did not release bytes: %d -> %d", before, c.totalBytes)
	}
}

// TestAntideletePrivacyGate is the core privacy guarantee: view-once ANY wrapper
// (including a private quote) and ephemeral content are refused; an allowed leaf
// is cloned with its unrelated quote stripped and the original is not mutated.
func TestAntideletePrivacyGate(t *testing.T) {
	img := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}
	if prepareAntidelete(viewOnce(img)) != nil {
		t.Fatal("view-once must be refused")
	}
	if prepareAntidelete(ephemeralWrap(convLeaf("secret"))) != nil {
		t.Fatal("ephemeral must be refused")
	}
	quoteVO := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("lihat"),
		ContextInfo: &waE2E.ContextInfo{QuotedMessage: viewOnce(img)},
	}}
	if prepareAntidelete(quoteVO) != nil {
		t.Fatal("a view-once quote must disqualify the frame")
	}
	// Unsupported leaf (reaction) is not retained.
	if prepareAntidelete(&waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{}}) != nil {
		t.Fatal("unsupported leaf must not be retained")
	}
	// Allowed: text with unrelated context is cloned, quote stripped.
	original := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("halo"),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"a@s"}},
	}}
	got := prepareAntidelete(original)
	if got == nil || got.GetExtendedTextMessage().GetText() != "halo" {
		t.Fatalf("allowed text clone = %+v", got)
	}
	if got.GetExtendedTextMessage().GetContextInfo() != nil {
		t.Fatal("unrelated quoted context must be stripped from the clone")
	}
	if original.GetExtendedTextMessage().GetContextInfo() == nil {
		t.Fatal("the original frame must not be mutated")
	}
	// Sticker/image leaves are allowed.
	if prepareAntidelete(&waE2E.Message{StickerMessage: &waE2E.StickerMessage{}}) == nil {
		t.Fatal("sticker leaf should be retainable")
	}
	if prepareAntidelete(img) == nil {
		t.Fatal("plain image leaf should be retainable")
	}
}

// TestAntideleteCaptureGate proves the toggle gates capture.
func TestAntideleteCaptureGate(t *testing.T) {
	on := store.GroupFeatures{Antidelete: true}
	if !antideleteCapture(on, true, convLeaf("x"), 10) {
		t.Fatal("on + group + small leaf should capture")
	}
	if antideleteCapture(store.GroupFeatures{}, true, convLeaf("x"), 10) {
		t.Fatal("off toggle must not capture")
	}
	if antideleteCapture(on, false, convLeaf("x"), 10) {
		t.Fatal("non-group must not capture")
	}
	if antideleteCapture(on, true, nil, 10) {
		t.Fatal("nil leaf must not capture")
	}
}

// TestAntideleteBodyAndLabel proves the v1 notice text/shape.
func TestAntideleteBodyAndLabel(t *testing.T) {
	body := antideleteBody("628111@s.whatsapp.net", "Budi", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}})
	if !strings.Contains(body, "*Pengirim*: 628111 · Budi") || !strings.Contains(body, "*Jenis*: gambar") {
		t.Fatalf("body = %q", body)
	}
	if got := antideleteNoteText("."); !strings.Contains(got, "`.off antidelete`") {
		t.Fatalf("note = %q", got)
	}
	if got := antideleteNoteText(""); !strings.Contains(got, "`off antidelete`") {
		t.Fatalf("no-prefix note = %q", got)
	}
	if got := antideleteTypeLabel(convLeaf("x")); got != "teks" {
		t.Fatalf("conversation label = %q", got)
	}
	if got := antideleteTypeLabel(&waE2E.Message{StickerMessage: &waE2E.StickerMessage{}}); got != "sticker" {
		t.Fatalf("sticker label = %q", got)
	}
}

// TestAntideleteBodyHidesLID proves the notice never prints a raw LID user part
// while a phone sender keeps v1's bare number (no '@').
func TestAntideleteBodyHidesLID(t *testing.T) {
	img := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}
	if pn := antideleteBody("628111@s.whatsapp.net", "Budi", img); !strings.Contains(pn, "*Pengirim*: 628111 · Budi") {
		t.Fatalf("phone body = %q", pn)
	}
	lid := antideleteBody("30168034869324@lid", "Budi", img)
	if strings.Contains(lid, "30168034869324") || !strings.Contains(lid, "*Pengirim*: anggota · Budi") {
		t.Fatalf("lid body leaked raw id: %q", lid)
	}
	// A hostile push name is not echoed raw either.
	if bad := antideleteBody("628111@s.whatsapp.net", "@30168034869324", img); strings.Contains(bad, "30168034869324") {
		t.Fatalf("push name leaked: %q", bad)
	}
}

// TestAntideleteCloneNeutralizesMentions proves the retained clone rewrites
// mention tokens to the neutral label (its ContextInfo is stripped) without
// mutating the original frame.
func TestAntideleteCloneNeutralizesMentions(t *testing.T) {
	original := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("cek @555000111 dan @30168034869324"),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"555000111@s.whatsapp.net"}},
	}}
	got := prepareAntidelete(original)
	if got == nil {
		t.Fatal("clone = nil")
	}
	if text := got.GetExtendedTextMessage().GetText(); text != "cek anggota dan anggota" {
		t.Fatalf("clone text = %q", text)
	}
	if original.GetExtendedTextMessage().GetText() != "cek @555000111 dan @30168034869324" {
		t.Fatal("original frame must not be mutated")
	}
}

// itoa is a tiny local int formatter (keeps the test free of strconv noise).
func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [20]byte
	pos := len(b)
	for i > 0 {
		pos--
		b[pos] = byte('0' + i%10)
		i /= 10
	}
	return string(b[pos:])
}
