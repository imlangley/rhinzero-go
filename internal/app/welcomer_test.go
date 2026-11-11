package app

import (
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/store"
	"go.mau.fi/whatsmeow/types"
)

func jid(user string) types.JID {
	return types.NewJID(user, types.DefaultUserServer)
}

// TestNoticeForGateOff proves a disabled welcome sends nothing (v1
// Data.preferences[groupId].welcome gate, stubTypeMsg.js:63).
func TestNoticeForGateOff(t *testing.T) {
	_, ok := noticeFor(store.GroupSettings{WelcomeEnabled: false}, false, []types.JID{jid("628111")}, "Grup", "desc")
	if ok {
		t.Fatal("disabled welcome must not produce a notice")
	}
}

// TestNoticeForDefaultWelcome asserts the exact v1 default template with the
// <members>/<subject>/<desc> substitutions (stubTypeMsg.js:54-56).
func TestNoticeForDefaultWelcome(t *testing.T) {
	n, ok := noticeFor(
		store.GroupSettings{WelcomeEnabled: true},
		false,
		[]types.JID{jid("628111"), jid("628222")},
		"Grup Keren", "Salam kenal",
	)
	if !ok {
		t.Fatal("expected a welcome notice")
	}
	for _, want := range []string{"[ WELCOME ]", "Hai @628111, @628222", "> _*Grup Keren*_", "Salam kenal"} {
		if !strings.Contains(n.Text, want) {
			t.Errorf("welcome text missing %q:\n%s", want, n.Text)
		}
	}
	if len(n.Mentions) != 2 || n.Mentions[0] != "628111@s.whatsapp.net" {
		t.Fatalf("mentions = %v, want both JIDs", n.Mentions)
	}
	if !strings.Contains(n.Text, readMore) {
		t.Error("welcome with a description must carry the readMore pad")
	}
}

// TestNoticeForDefaultLeave asserts the exact v1 default goodbye template.
func TestNoticeForDefaultLeave(t *testing.T) {
	n, ok := noticeFor(
		store.GroupSettings{WelcomeEnabled: true},
		true,
		[]types.JID{jid("628333")},
		"Grup", "",
	)
	if !ok {
		t.Fatal("expected a leave notice")
	}
	if !strings.Contains(n.Text, "[ GOOD BYE ]") || !strings.Contains(n.Text, "Selamat tinggal @628333") {
		t.Fatalf("leave text = %q", n.Text)
	}
	if strings.Contains(n.Text, readMore) {
		t.Error("leave with no description must not carry the readMore pad")
	}
}

// TestNoticeForCustomText proves stored WelcomeText/LeaveText override the
// defaults (v1 chatDb.wtxt/ltxt, stubTypeMsg.js:52-53).
func TestNoticeForCustomText(t *testing.T) {
	n, ok := noticeFor(
		store.GroupSettings{WelcomeEnabled: true, WelcomeText: "hi <members> di <subject>"},
		false,
		[]types.JID{jid("628111")},
		"Grup", "",
	)
	if !ok || n.Text != "hi @628111 di Grup" {
		t.Fatalf("custom welcome = %q (ok=%v)", n.Text, ok)
	}
	n, ok = noticeFor(
		store.GroupSettings{WelcomeEnabled: true, LeaveText: "bye <members>"},
		true,
		[]types.JID{jid("628111")},
		"Grup", "",
	)
	if !ok || n.Text != "bye @628111" {
		t.Fatalf("custom leave = %q (ok=%v)", n.Text, ok)
	}
}

// TestRenderNoticeUnknownTagIntact proves unknown tags survive (v1
// tagReplacer only substitutes known keys).
func TestRenderNoticeUnknownTagIntact(t *testing.T) {
	if got := renderNotice("a <bogus> b", "m", "s", "d"); got != "a <bogus> b" {
		t.Fatalf("unknown tag rewritten: %q", got)
	}
}

// TestNoticeForNoMembers skips a notice when nothing is mentionable (an empty
// join/leave list would otherwise send a dangling "@").
func TestNoticeForNoMembers(t *testing.T) {
	if _, ok := noticeFor(store.GroupSettings{WelcomeEnabled: true}, false, nil, "G", ""); ok {
		t.Fatal("no participants must not produce a notice")
	}
}
