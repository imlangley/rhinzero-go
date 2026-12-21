// group_blacklist_cmds_test.go — v1's `.blacklist`/`.unblacklist` (group.js:
// 264-307) through a real store and the GroupLister trust seam.
package commands

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func newBlacklistDeps(t *testing.T) (*Deps, *fakeLister) {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(t.TempDir(), "bl.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	lister := &fakeLister{
		members: []string{"628111@s.whatsapp.net", "628222@s.whatsapp.net", "628333@s.whatsapp.net"},
		detail:  GroupDetail{Admins: []string{"628999@s.whatsapp.net", "628888@s.whatsapp.net"}, IsBotAdmin: true},
	}
	return &Deps{DB: db, GroupLister: lister, BotJID: "628000@s.whatsapp.net"}, lister
}

func blacklistOwner(jid, _ string) bool { return strings.HasPrefix(jid, "6287777") }

func blacklistEnv(mentions ...string) ingest.Envelope {
	return ingest.Envelope{
		MessageID: "bl", ChatJID: groupJID, SenderJID: "628999@s.whatsapp.net",
		IsGroup: true, MentionedJIDs: mentions,
	}
}

func runBlacklist(d *Deps, remove bool, env ingest.Envelope) error {
	cc := &dispatch.CommandContext{Envelope: env, Reply: &captureMessenger{}}
	return d.blacklistCmd(blacklistOwner, remove)(context.Background(), cc)
}

func storedBlacklist(t *testing.T, db *store.DB) []string {
	t.Helper()
	f, err := db.GetGroupFeatures(context.Background(), groupJID)
	if err != nil {
		t.Fatalf("features: %v", err)
	}
	return f.Blacklist
}

func TestBlacklistAddDedupeNoOpAndRemove(t *testing.T) {
	d, l := newBlacklistDeps(t)

	if err := runBlacklist(d, false, blacklistEnv("628111@s.whatsapp.net", "628111@s.whatsapp.net")); err != nil {
		t.Fatalf("add: %v", err)
	}
	if got := storedBlacklist(t, d.DB); len(got) != 1 || got[0] != "628111@s.whatsapp.net" {
		t.Fatalf("stored = %v, want one deduped entry", got)
	}
	if !strings.Contains(l.sentText, "udah gua") {
		t.Fatalf("add reply = %q", l.sentText)
	}

	// Re-adding reports a no-op, not a fake change.
	l.sentText = ""
	if err := runBlacklist(d, false, blacklistEnv("628111@s.whatsapp.net")); err != nil {
		t.Fatalf("re-add: %v", err)
	}
	if !strings.Contains(l.sentText, "ga ada") {
		t.Fatalf("duplicate add reply = %q", l.sentText)
	}

	// Remove an existing entry.
	l.sentText = ""
	if err := runBlacklist(d, true, blacklistEnv("628111@s.whatsapp.net")); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if got := storedBlacklist(t, d.DB); len(got) != 0 {
		t.Fatalf("stored after remove = %v", got)
	}
	if !strings.Contains(l.sentText, "udah gua cabut") || !strings.Contains(l.sentText, "blacklist") {
		t.Fatalf("remove reply = %q", l.sentText)
	}
}

func TestBlacklistExclusions(t *testing.T) {
	d, l := newBlacklistDeps(t)
	err := runBlacklist(d, false, blacklistEnv(
		"628999@s.whatsapp.net",  // sender (and admin)
		"628888@s.whatsapp.net",  // admin
		"6287777@s.whatsapp.net", // owner
		"628000@s.whatsapp.net",  // bot
		"628111@s.whatsapp.net",  // plain member
	))
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	got := storedBlacklist(t, d.DB)
	if len(got) != 1 || got[0] != "628111@s.whatsapp.net" {
		t.Fatalf("stored = %v, want only the plain member", got)
	}
	for _, want := range []string{"ga gua blacklist", "admin", "owner", "bot", "lu sendiri"} {
		if !strings.Contains(l.sentText, want) {
			t.Fatalf("exclusion note missing %q: %q", want, l.sentText)
		}
	}
	// Only the body's @token may be a native mention; skipped owner/admin/bot/
	// sender are plain notes and must not be tagged.
	if len(l.sentMentions) != 1 || l.sentMentions[0] != "628111@s.whatsapp.net" {
		t.Fatalf("mentions = %v, want only the plain member", l.sentMentions)
	}
	for _, leaked := range []string{"@6287777", "@628888", "@628000", "@628999"} {
		if strings.Contains(l.sentText, leaked) {
			t.Fatalf("skipped target %q still carries an @token: %q", leaked, l.sentText)
		}
	}
}

func TestBlacklistRemoveStaleEntry(t *testing.T) {
	d, _ := newBlacklistDeps(t)
	ctx := context.Background()
	// A stale entry not in the current member list must still be removable.
	if err := d.DB.SetGroupFeature(ctx, groupJID, func(f *store.GroupFeatures) {
		f.Blacklist = []string{"628444@s.whatsapp.net"}
	}); err != nil {
		t.Fatal(err)
	}
	if err := runBlacklist(d, true, blacklistEnv("628444@s.whatsapp.net")); err != nil {
		t.Fatalf("remove stale: %v", err)
	}
	if got := storedBlacklist(t, d.DB); len(got) != 0 {
		t.Fatalf("stale entry not removed: %v", got)
	}
}

func TestBlacklistRejectsNonPersonalMentions(t *testing.T) {
	d, l := newBlacklistDeps(t)
	err := runBlacklist(d, false, blacklistEnv(
		"abcd@s.whatsapp.net", // malformed: no phone digits
		"123@g.us",            // group
		"456@newsletter",      // newsletter
		"789@broadcast",       // broadcast
	))
	if err != nil {
		t.Fatalf("add non-personal: %v", err)
	}
	if got := storedBlacklist(t, d.DB); len(got) != 0 {
		t.Fatalf("non-personal mentions stored: %v", got)
	}
	if !strings.Contains(l.sentText, "bukan akun pengguna") {
		t.Fatalf("expected a non-user note, got %q", l.sentText)
	}
	if len(l.sentMentions) != 0 {
		t.Fatalf("non-personal mentions were tagged: %v", l.sentMentions)
	}
}

// LID members are eligible targets, and a skipped LID admin is never printed
// raw nor tagged.
func TestBlacklistLIDTargetAndSkippedLIDNote(t *testing.T) {
	d, l := newBlacklistDeps(t)
	l.members = append(l.members, "abc123@lid")
	l.detail.Admins = append(l.detail.Admins, "def456@lid")
	if err := runBlacklist(d, false, blacklistEnv("abc123@lid", "def456@lid", "628111@s.whatsapp.net")); err != nil {
		t.Fatalf("add: %v", err)
	}
	got := storedBlacklist(t, d.DB)
	if len(got) != 2 {
		t.Fatalf("stored = %v, want the LID and the phone", got)
	}
	for _, want := range []string{"abc123@lid", "628111@s.whatsapp.net"} {
		found := false
		for _, e := range got {
			if e == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("stored = %v, missing %q", got, want)
		}
	}
	if !strings.Contains(l.sentText, "@abc123") || !strings.Contains(l.sentText, "@628111") {
		t.Fatalf("body tokens = %q", l.sentText)
	}
	if strings.Contains(l.sentText, "def456") {
		t.Fatalf("skipped LID admin leaked raw: %q", l.sentText)
	}
	if got := strings.Join(l.sentMentions, ","); got != "628111@s.whatsapp.net,abc123@lid" && got != "abc123@lid,628111@s.whatsapp.net" {
		t.Fatalf("mentions = %q", got)
	}
}

func TestBlacklistTrustFailClosed(t *testing.T) {
	d, l := newBlacklistDeps(t)

	// Missing mention.
	if err := runBlacklist(d, false, blacklistEnv()); !isUsageOutcome(err) {
		t.Fatalf("no mention err = %v, want UsageError", err)
	}
	// No owner verifier on ADD is refused (never silently add an owner).
	cc := &dispatch.CommandContext{Envelope: blacklistEnv("628111@s.whatsapp.net"), Reply: &captureMessenger{}}
	err := d.blacklistCmd(nil, false)(context.Background(), cc)
	if !isUsageOutcome(err) {
		t.Fatalf("nil owner verifier err = %v, want UsageError", err)
	}
	// Bot not admin refuses the mutation.
	l.detail.IsBotAdmin = false
	if err := runBlacklist(d, false, blacklistEnv("628111@s.whatsapp.net")); !isUsageOutcome(err) {
		t.Fatalf("bot-not-admin err = %v, want UsageError", err)
	}
	// Non-member is skipped with a note, not stored.
	l.detail.IsBotAdmin = true
	if err := runBlacklist(d, false, blacklistEnv("628555@s.whatsapp.net")); err != nil {
		t.Fatalf("non-member: %v", err)
	}
	if got := storedBlacklist(t, d.DB); len(got) != 0 {
		t.Fatalf("non-member stored: %v", got)
	}
}
