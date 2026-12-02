package app

import (
	"context"
	"errors"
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
	}{
		{"verified phone and lid", "halo @6281111111111 dan @999888777", true,
			[]string{"6281111111111@s.whatsapp.net", "999888777@lid"}},
		{"outsider is never invented", "halo @6289999999999", false, nil},
		{"pn/lid digit spoof rejected", "halo @999888777@s.whatsapp.net", false, nil},
		{"explicit lid server matches", "halo @999888777@lid", true, []string{"999888777@lid"}},
		{"group jid is not a mention", "halo @120363000000000111", false, nil},
		{"no token", "halo semuanya", false, nil},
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
			// The reply stays quoted to the invoking message/sender.
			if l.chat != group || l.quotedID != "msg-1" || l.quotedSender != sender || l.text != tc.text {
				t.Fatalf("send target = %q %q %q %q", l.chat, l.quotedID, l.quotedSender, l.text)
			}
		})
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
