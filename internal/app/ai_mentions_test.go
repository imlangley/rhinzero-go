package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// mentionLister records the one mention send; only GroupMembers/SendMentions
// are exercised here, so the rest of commands.GroupLister stays nil.
type mentionLister struct {
	commands.GroupLister
	members []string
	listErr error
	sendErr error

	chat, quotedID, quotedSender, text string
	mentions                           []string
	sent                               bool
}

func (l *mentionLister) GroupMembers(context.Context, string) ([]string, error) {
	return l.members, l.listErr
}

func (l *mentionLister) SendMentions(_ context.Context, chat, quotedID, quotedSender, text string, mentions []string) error {
	l.sent, l.chat, l.quotedID, l.quotedSender, l.text = true, chat, quotedID, quotedSender, text
	l.mentions = mentions
	return l.sendErr
}

func TestAIMentionReplyTagsOnlyVerifiedMembers(t *testing.T) {
	const group = "120363000000000111@g.us"
	const sender = "6282222222222@s.whatsapp.net"
	cases := []struct {
		name         string
		text         string
		wantHandled  bool
		wantMentions []string
		wantText     string
	}{
		{"verified phone and lid", "halo @6281111111111 dan @999888777", true,
			[]string{"6281111111111@s.whatsapp.net", "999888777@lid"}, "halo @6281111111111 dan @999888777"},
		// An unverifiable number is never left looking like a tag: the body is
		// neutralized and no MentionedJID is sent.
		{"outsider is neutralized", "halo @6289999999999", true, nil, "halo anggota tidak terverifikasi"},
		{"pn/lid digit spoof rejected", "halo @999888777@s.whatsapp.net", true, nil, "halo anggota tidak terverifikasi"},
		{"explicit lid server matches", "halo @999888777@lid", true, []string{"999888777@lid"}, "halo @999888777"},
		{"group jid is not a mention", "halo @120363000000000111", true, nil, "halo anggota tidak terverifikasi"},
		{"no token", "halo semuanya", false, nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := &mentionLister{members: []string{
				"6281111111111@s.whatsapp.net", "999888777@lid", "120363000000000111@g.us",
			}}
			a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{GroupLister: l}}}
			env := ingest.Envelope{ChatJID: group, SenderJID: sender, MessageID: "msg-1", IsGroup: true}
			handled, err := a.aiMentionReply(context.Background(), env, tc.text)
			if err != nil {
				t.Fatal(err)
			}
			if handled != tc.wantHandled || l.sent != tc.wantHandled {
				t.Fatalf("handled=%v sent=%v want %v", handled, l.sent, tc.wantHandled)
			}
			if !tc.wantHandled {
				return
			}
			if strings.Join(l.mentions, ",") != strings.Join(tc.wantMentions, ",") {
				t.Fatalf("mentions = %v, want %v", l.mentions, tc.wantMentions)
			}
			// The reply stays quoted to the invoking message/sender, and the SENT
			// body matches the mention list.
			if l.chat != group || l.quotedID != "msg-1" || l.quotedSender != sender || l.text != tc.wantText {
				t.Fatalf("send = %q %q %q text=%q, want text %q", l.chat, l.quotedID, l.quotedSender, l.text, tc.wantText)
			}
		})
	}
}

// mentionDirLister adds the richer roster seam: a token may name either
// verified form of a member, but the send always uses the primary JID.
type mentionDirLister struct {
	mentionLister
	roster []commands.GroupMemberName
}

func (l *mentionDirLister) GroupMemberNames(context.Context, string) ([]commands.GroupMemberName, error) {
	return l.roster, nil
}

// TestAIMentionReplyResolvesRosterAltForm covers the live namespace split: the
// leaderboard reports a member's LID primary while the reply names the phone
// form the humans know. The directory seam must resolve either form to the one
// primary JID, and must never invent an outsider from digits.
func TestAIMentionReplyResolvesRosterAltForm(t *testing.T) {
	const group = "120363000000000111@g.us"
	const sender = "6282222222222@s.whatsapp.net"
	l := &mentionDirLister{
		// The plain JID list deliberately differs: the directory seam must win.
		mentionLister: mentionLister{members: []string{"6281111111111@s.whatsapp.net"}},
		roster: []commands.GroupMemberName{
			{JID: "1111111111@lid", AltJID: "6281111111111@s.whatsapp.net", Name: "Budi"},
			{JID: "2222222222@lid", AltJID: "6282222222222@s.whatsapp.net", Name: "Siti"},
		},
	}
	a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{GroupLister: l}}}
	env := ingest.Envelope{ChatJID: group, SenderJID: sender, MessageID: "msg-1", IsGroup: true}

	handled, err := a.aiMentionReply(context.Background(), env, "top chat 1: @6281111111111 (Budi)")
	if err != nil || !handled || !l.sent {
		t.Fatalf("handled=%v err=%v sent=%v", handled, err, l.sent)
	}
	if len(l.mentions) != 1 || l.mentions[0] != "1111111111@lid" {
		t.Fatalf("mentions = %v, want only Budi's primary LID", l.mentions)
	}
	// The sent body must name the primary handle, not the phone form that was
	// typed: WhatsApp only renders a tag when body and MentionedJID agree.
	if want := "top chat 1: @1111111111 (Budi)"; l.text != want {
		t.Fatalf("rewritten body = %q, want %q", l.text, want)
	}
	// An explicit phone server still resolves to that person's primary JID and
	// is rewritten to the same handle.
	handled, err = a.aiMentionReply(context.Background(), env, "@6281111111111@s.whatsapp.net")
	if err != nil || !handled || len(l.mentions) != 1 || l.mentions[0] != "1111111111@lid" {
		t.Fatalf("explicit server: handled=%v err=%v mentions=%v", handled, err, l.mentions)
	}
	if l.text != "@1111111111" {
		t.Fatalf("explicit server body = %q, want @1111111111", l.text)
	}
	// A non-roster digit string is neutralized instead of posing as a tag.
	l.sent, l.mentions = false, nil
	handled, err = a.aiMentionReply(context.Background(), env, "@6289999999999")
	if err != nil || !handled || !l.sent || len(l.mentions) != 0 {
		t.Fatalf("outsider handled=%v err=%v sent=%v mentions=%v", handled, err, l.sent, l.mentions)
	}
	if l.text != "anggota tidak terverifikasi" {
		t.Fatalf("outsider body = %q, want the neutral label", l.text)
	}
}

// TestAIMentionReplyAmbiguousBareDigitsFailClosed proves a bare @digits that
// matches two different unpaired people (a PN and a LID with the same digits)
// notifies neither, while an explicit namespace stays precise.
func TestAIMentionReplyAmbiguousBareDigitsFailClosed(t *testing.T) {
	const group = "120363000000000111@g.us"
	const sender = "6282222222222@s.whatsapp.net"
	env := ingest.Envelope{ChatJID: group, SenderJID: sender, MessageID: "msg-1", IsGroup: true}

	t.Run("directory roster", func(t *testing.T) {
		l := &mentionDirLister{
			mentionLister: mentionLister{members: []string{"12345@s.whatsapp.net"}},
			roster: []commands.GroupMemberName{
				{JID: "12345@lid", Name: "Lid Only"},
				{JID: "12345@s.whatsapp.net", Name: "Phone Only"},
			},
		}
		a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{GroupLister: l}}}
		handled, err := a.aiMentionReply(context.Background(), env, "halo @12345")
		if err != nil || !handled || len(l.mentions) != 0 {
			t.Fatalf("ambiguous bare digits handled=%v err=%v mentions=%v", handled, err, l.mentions)
		}
		if l.text != "halo anggota tidak terverifikasi" {
			t.Fatalf("ambiguous body = %q, want the neutral label", l.text)
		}
		if handled, err := a.aiMentionReply(context.Background(), env, "@12345@lid"); err != nil || !handled {
			t.Fatalf("explicit lid handled=%v err=%v", handled, err)
		}
		if len(l.mentions) != 1 || l.mentions[0] != "12345@lid" {
			t.Fatalf("explicit lid mentions = %v", l.mentions)
		}
		if l.text != "@12345" {
			t.Fatalf("explicit lid body = %q, want @12345", l.text)
		}
	})

	t.Run("plain jid list", func(t *testing.T) {
		l := &mentionLister{members: []string{"12345@s.whatsapp.net", "12345@lid"}}
		a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{GroupLister: l}}}
		handled, err := a.aiMentionReply(context.Background(), env, "halo @12345")
		if err != nil || !handled || len(l.mentions) != 0 {
			t.Fatalf("ambiguous fallback handled=%v err=%v mentions=%v", handled, err, l.mentions)
		}
		if l.text != "halo anggota tidak terverifikasi" {
			t.Fatalf("ambiguous fallback body = %q", l.text)
		}
		if handled, err := a.aiMentionReply(context.Background(), env, "@12345@s.whatsapp.net"); err != nil || !handled {
			t.Fatalf("explicit pn handled=%v err=%v", handled, err)
		}
		if len(l.mentions) != 1 || l.mentions[0] != "12345@s.whatsapp.net" {
			t.Fatalf("explicit pn mentions = %v", l.mentions)
		}
		if l.text != "@12345" {
			t.Fatalf("explicit pn body = %q, want @12345", l.text)
		}
	})
}

// TestAIMentionReplyKeepsRankingOrder proves mentions follow the reply's own
// order and a repeated handle tags that person once.
func TestAIMentionReplyKeepsRankingOrder(t *testing.T) {
	const group = "120363000000000111@g.us"
	l := &mentionDirLister{
		roster: []commands.GroupMemberName{
			{JID: "1111111111@lid", AltJID: "6281111111111@s.whatsapp.net", Name: "Satu"},
			{JID: "2222222222@lid", AltJID: "6282222222222@s.whatsapp.net", Name: "Dua"},
		},
	}
	a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{GroupLister: l}}}
	env := ingest.Envelope{ChatJID: group, SenderJID: "6289999999999@s.whatsapp.net", MessageID: "m", IsGroup: true}
	handled, err := a.aiMentionReply(context.Background(), env, "1. Dua @6282222222222; 2. Satu @6281111111111; Dua lagi @6282222222222")
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	want := []string{"2222222222@lid", "1111111111@lid"}
	if strings.Join(l.mentions, ",") != strings.Join(want, ",") {
		t.Fatalf("mentions = %v, want reply order %v", l.mentions, want)
	}
	// Every phone-form token was rewritten to the primary LID handle the
	// MentionedJID carries, in the same order.
	wantText := "1. Dua @2222222222; 2. Satu @1111111111; Dua lagi @2222222222"
	if l.text != wantText {
		t.Fatalf("sent body = %q, want %q", l.text, wantText)
	}
}

// TestAIMentionReplyCoversEveryRankingSlot tags all 25 leaderboard slots and
// ignores a 26th token, matching the tool's 1-25 cap.
func TestAIMentionReplyCoversEveryRankingSlot(t *testing.T) {
	const group = "120363000000000111@g.us"
	roster := make([]commands.GroupMemberName, 0, 26)
	var sb strings.Builder
	for i := 1; i <= 26; i++ {
		roster = append(roster, commands.GroupMemberName{
			JID:    fmt.Sprintf("90000000000%02d@lid", i),
			AltJID: fmt.Sprintf("62810000000%02d@s.whatsapp.net", i),
		})
		fmt.Fprintf(&sb, "@62810000000%02d ", i)
	}
	l := &mentionDirLister{roster: roster}
	a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{GroupLister: l}}}
	env := ingest.Envelope{ChatJID: group, SenderJID: "6289999999999@s.whatsapp.net", MessageID: "m", IsGroup: true}
	if handled, err := a.aiMentionReply(context.Background(), env, sb.String()); err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	if len(l.mentions) != 25 {
		t.Fatalf("mentions = %d, want the 25 ranking slots", len(l.mentions))
	}
	if l.mentions[0] != "9000000000001@lid" || l.mentions[24] != "9000000000025@lid" {
		t.Fatalf("mention order = %v", l.mentions)
	}
	// The sent body carries the same primary handles, not the phone forms; the
	// 26th token is beyond the cap and is neutralized instead of faking a tag.
	if !strings.Contains(l.text, "@9000000000001") || !strings.Contains(l.text, "@9000000000025") {
		t.Fatalf("body lost the primary handles: %q", l.text)
	}
	if strings.Contains(l.text, "@6281000000001") || strings.Contains(l.text, "@6281000000026") {
		t.Fatalf("body kept a phone-form token: %q", l.text)
	}
	if !strings.Contains(l.text, "anggota tidak terverifikasi") {
		t.Fatalf("26th token was not neutralized: %q", l.text)
	}
	for _, m := range l.mentions {
		if m == "9000000000026@lid" {
			t.Fatalf("26th token was tagged beyond the ranking cap: %v", l.mentions)
		}
	}
}

// TestAIMentionReplyDedupsPrimary proves a roster that repeats the same person
// (both entries resolving to one primary) yields a single MentionedJID.
func TestAIMentionReplyDedupsPrimary(t *testing.T) {
	const group = "120363000000000111@g.us"
	dup := commands.GroupMemberName{JID: "1111111111@lid", AltJID: "6281111111111@s.whatsapp.net"}
	l := &mentionDirLister{roster: []commands.GroupMemberName{dup, dup}}
	a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{GroupLister: l}}}
	env := ingest.Envelope{ChatJID: group, SenderJID: "6289999999999@s.whatsapp.net", MessageID: "m", IsGroup: true}
	if handled, err := a.aiMentionReply(context.Background(), env, "@6281111111111 @1111111111"); err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	if len(l.mentions) != 1 || l.mentions[0] != "1111111111@lid" {
		t.Fatalf("mentions = %v, want one primary", l.mentions)
	}
	// Both forms are rewritten to the one primary handle; only one tag rides.
	if want := "@1111111111 @1111111111"; l.text != want {
		t.Fatalf("sent body = %q, want %q", l.text, want)
	}
}

// TestAIMentionReplyBoundariesDoNotTag proves the scanner never turns an email,
// URL, code span, quoted line, longer numeric token or a glued suffix into a
// mention, and preserves that unrelated text byte-for-byte.
func TestAIMentionReplyBoundariesDoNotTag(t *testing.T) {
	const group = "120363000000000111@g.us"
	const sender = "6282222222222@s.whatsapp.net"
	roster := []commands.GroupMemberName{
		{JID: "1111111111@lid", AltJID: "6281111111111@s.whatsapp.net", Name: "Budi"},
	}
	env := ingest.Envelope{ChatJID: group, SenderJID: sender, MessageID: "m", IsGroup: true}
	// None of these is a mention: email local part, URL path, code span,
	// quoted line, a run longer than 20 digits, a glued suffix, and plain
	// digits without '@'. The text must be left byte-for-byte untouched.
	for _, text := range []string{
		"kirim ke budi@6281111111111 ya",
		"lihat https://wa.me/@6281111111111",
		"pakai `@6281111111111` saja",
		"> @6281111111111 kutipan orang",
		"nomor @628111111111122222222222 panjang",
		"awalan @6281111111111x bukan token",
		"harga 6281111111111 tanpa at",
	} {
		l := &mentionDirLister{roster: roster}
		a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{GroupLister: l}}}
		handled, err := a.aiMentionReply(context.Background(), env, text)
		if err != nil || handled || l.sent {
			t.Fatalf("%q handled=%v err=%v sent=%v", text, handled, err, l.sent)
		}
	}

	// A real token at a punctuation boundary still tags and is rewritten.
	l := &mentionDirLister{roster: roster}
	a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{GroupLister: l}}}
	handled, err := a.aiMentionReply(context.Background(), env, "(lihat @6281111111111)")
	if err != nil || !handled || len(l.mentions) != 1 || l.mentions[0] != "1111111111@lid" {
		t.Fatalf("punctuation token handled=%v err=%v mentions=%v", handled, err, l.mentions)
	}
	if want := "(lihat @1111111111)"; l.text != want {
		t.Fatalf("sent body = %q, want %q", l.text, want)
	}
}

func TestAIMentionReplyUnverifiableRosterOrSend(t *testing.T) {
	env := ingest.Envelope{ChatJID: "g@g.us", SenderJID: "u@s.whatsapp.net", MessageID: "m", IsGroup: true}

	l := &mentionLister{members: []string{"6281111111111@s.whatsapp.net"}, listErr: errors.New("iq failed")}
	a := &App{pending: &pendingWiring{cmdDeps: &commands.Deps{GroupLister: l}}}
	if handled, err := a.aiMentionReply(context.Background(), env, "halo @6281111111111"); err != nil || handled || l.sent {
		t.Fatalf("unverified roster handled=%v err=%v sent=%v", handled, err, l.sent)
	}

	cause := errors.New("send rejected")
	l = &mentionLister{members: []string{"6281111111111@s.whatsapp.net"}, sendErr: cause}
	a = &App{pending: &pendingWiring{cmdDeps: &commands.Deps{GroupLister: l}}}
	if handled, err := a.aiMentionReply(context.Background(), env, "halo @6281111111111"); handled || !errors.Is(err, cause) {
		t.Fatalf("send failure handled=%v err=%v", handled, err)
	}

	// DM never mentions, even with a roster wired.
	a = &App{pending: &pendingWiring{cmdDeps: &commands.Deps{GroupLister: &mentionLister{}}}}
	if handled, _ := a.aiMentionReply(context.Background(), ingest.Envelope{ChatJID: "u@s.whatsapp.net", SenderJID: "u@s.whatsapp.net"}, "halo @6281111111111"); handled {
		t.Fatal("DM reply asked for a mention send")
	}
}

func TestGroupContextMarksBotLinesNamespaceSafe(t *testing.T) {
	var cache groupContext
	cache.botPN, cache.botLID = "6280000000000@s.whatsapp.net", "987000000@lid"
	now := time.Now()
	for _, env := range []ingest.Envelope{
		{ChatJID: "g@g.us", SenderJID: "6280000000000@s.whatsapp.net", MessageID: "bot-pn", IsGroup: true, RawText: "jawaban bot"},
		{ChatJID: "g@g.us", SenderJID: "987000000@lid", MessageID: "bot-lid", IsGroup: true, RawText: "lagi"},
		{ChatJID: "g@g.us", SenderJID: "6280000000000@lid", MessageID: "spoof", IsGroup: true, RawText: "bukan bot"},
	} {
		cache.remember(env, now)
	}
	lines := cache.recent("g@g.us", now)
	if len(lines) != 3 || !lines[0].IsBot || !lines[1].IsBot || lines[2].IsBot {
		t.Fatalf("self attribution = %+v", lines)
	}
	block := composer.BuildRecentChatBlock(lines)
	if !strings.Contains(block, "from_bot=true") || !strings.Contains(block, "Lines with from_bot=true are YOUR earlier messages") {
		t.Fatalf("recent context lacks self attribution:\n%s", block)
	}
	if !strings.Contains(block, `from_bot=false speaker="6280000000000@lid"`) {
		t.Fatalf("digit-only PN spoof line not kept separate:\n%s", block)
	}
}
