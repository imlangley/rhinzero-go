// blacklist_runtime_test.go — the blacklist pre-gate enforcement seam
// (v1 utils.js:690 + interactive.js:996) driven through moderateGroup's app.
package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func seedBlacklist(t *testing.T, a *App, chat string, entries []string) {
	t.Helper()
	if err := a.Store.SetGroupFeature(context.Background(), chat, func(f *store.GroupFeatures) {
		f.Blacklist = entries
	}); err != nil {
		t.Fatalf("seed blacklist: %v", err)
	}
}

type revokeFail struct{ *fakeEnforcement }

func (revokeFail) RevokeMessage(context.Context, string, string, string) error {
	return errors.New("delete boom")
}

func TestEnforceBlacklistDeletesAndSuppresses(t *testing.T) {
	a, fake := moderationTestApp(t)
	ctx := context.Background()
	chat := "6282223334444@g.us"
	sender := "6281111111111@s.whatsapp.net"
	seedBlacklist(t, a, chat, []string{sender})

	res, handled := a.enforceBlacklist(ctx, groupEnvelope(chat, sender, "BL1", "menu"))
	if !handled || res != dispatch.ResultOK {
		t.Fatalf("enforce = (%v, %v), want (OK, true)", res, handled)
	}
	if len(fake.revoked) != 1 || fake.revoked[0] != [3]string{chat, sender, "BL1"} {
		t.Fatalf("revoked = %v, want one delete", fake.revoked)
	}
	if len(fake.replies) != 0 {
		t.Fatalf("a blacklisted frame must run no handler, got replies %v", fake.replies)
	}
	var tx int
	if err := a.Store.QueryRow(`SELECT COUNT(*) FROM credit_transactions`).Scan(&tx); err != nil {
		t.Fatal(err)
	}
	if tx != 0 {
		t.Fatalf("credit reserved for a blacklisted frame: %d", tx)
	}

	// Non-listed sender passes through untouched.
	if res, handled := a.enforceBlacklist(ctx, groupEnvelope(chat, "6282222222222@s.whatsapp.net", "BL2", "hi")); handled {
		t.Fatalf("unlisted sender blocked: (%v, %v)", res, handled)
	}
	// DM never triggers.
	dm := ingest.Envelope{MessageID: "BL3", ChatJID: "6281111111111@s.whatsapp.net", SenderJID: sender, IsGroup: false, Command: "menu"}
	if _, handled := a.enforceBlacklist(ctx, dm); handled {
		t.Fatal("private chat must not trigger blacklist")
	}
	// Device (AD) suffix is stripped before the exact match.
	seedBlacklist(t, a, chat, []string{"6281111111111@s.whatsapp.net"})
	if res, handled := a.enforceBlacklist(ctx, groupEnvelope(chat, "6281111111111:44@s.whatsapp.net", "BL4", "x")); !handled || res != dispatch.ResultOK {
		t.Fatalf("AD suffix = (%v, %v), want (OK, true)", res, handled)
	}
	// A LID sharing digits with a phone entry never matches.
	if _, handled := a.enforceBlacklist(ctx, groupEnvelope(chat, "6281111111111@lid", "BL5", "x")); handled {
		t.Fatal("LID must not match a phone entry by digits")
	}
}

func TestEnforceBlacklistFailuresAreHonest(t *testing.T) {
	a, fake := moderationTestApp(t)
	ctx := context.Background()
	chat := "6282223334444@g.us"
	sender := "6281111111111@s.whatsapp.net"
	seedBlacklist(t, a, chat, []string{sender})

	// Delete failure is FAILED, not a fake success.
	a.pending.cmdDeps.Media = revokeFail{fake}
	if res, handled := a.enforceBlacklist(ctx, groupEnvelope(chat, sender, "BL6", "x")); !handled || res != dispatch.ResultFailed {
		t.Fatalf("delete failure = (%v, %v), want (Failed, true)", res, handled)
	}

	// Bot not admin refuses to act.
	a.pending.cmdDeps.Media = fake
	fake.botAdmin = false
	fake.revoked = nil
	if res, handled := a.enforceBlacklist(ctx, groupEnvelope(chat, sender, "BL7", "x")); !handled || res != dispatch.ResultFailed {
		t.Fatalf("bot-not-admin = (%v, %v), want (Failed, true)", res, handled)
	}
	if len(fake.revoked) != 0 {
		t.Fatalf("delete attempted without bot admin: %v", fake.revoked)
	}
}

// dispatchLister is a minimal GroupLister for the command-dispatch tests.
type dispatchLister struct {
	detail   commands.GroupDetail
	members  []string
	sentText string
}

func (l *dispatchLister) ListGroups(context.Context) ([]commands.GroupSummary, error) {
	return nil, nil
}
func (l *dispatchLister) GroupInfo(context.Context, string, string) (commands.GroupDetail, error) {
	return l.detail, nil
}
func (l *dispatchLister) GroupMembers(context.Context, string) ([]string, error) {
	return l.members, nil
}
func (l *dispatchLister) LeaveGroup(context.Context, string) error { return nil }
func (l *dispatchLister) SendMentions(_ context.Context, _, _, _, text string, _ []string) error {
	l.sentText = text
	return nil
}

func TestBlacklistPipelineSuppressesCommand(t *testing.T) {
	a, fake := moderationTestApp(t)
	ctx := context.Background()
	chat := "120363021212121301@g.us"
	sender := "6281111111111@s.whatsapp.net"
	seedBlacklist(t, a, chat, []string{sender})
	rep := &captureReply{}
	a.pending.dispatcher.Reply = rep

	evt := groupEvent("BP1", chat, sender, ".menu")
	if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultOK {
		t.Fatalf("blacklisted command = %v, want ResultOK", got)
	}
	if len(fake.revoked) != 1 {
		t.Fatalf("want one delete, got %v", fake.revoked)
	}
	if len(rep.texts) != 0 {
		t.Fatalf("a blacklisted command must not run its handler, replies=%v", rep.texts)
	}
	if tx := creditTxCount(t, a); tx != 0 {
		t.Fatalf("credit reserved for a blacklisted command: %d", tx)
	}
	// Redelivery is a duplicate with no second delete.
	if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want ResultDuplicate", got)
	}
	if len(fake.revoked) != 1 {
		t.Fatalf("redelivery re-deleted: %v", fake.revoked)
	}
}

func TestBlacklistPipelineBeatsCommandBan(t *testing.T) {
	a, fake := moderationTestApp(t)
	ctx := context.Background()
	chat := "120363021212121302@g.us"
	sender := "6281111111111@s.whatsapp.net"
	seedBlacklist(t, a, chat, []string{sender})
	fake.cmdBanned = true
	a.pending.dispatcher.Reply = &captureReply{}

	if got := a.HandleInboundMessage(ctx, groupEvent("BP2", chat, sender, ".menu")); got != dispatch.ResultOK {
		t.Fatalf("blacklisted+banned command = %v, want ResultOK", got)
	}
	if len(fake.revoked) != 1 {
		t.Fatalf("a banned command must still be deleted: %v", fake.revoked)
	}
}

func TestBlacklistPipelineSuppressesAFK(t *testing.T) {
	a, fake := moderationTestApp(t)
	ctx := context.Background()
	chat := "120363021212121303@g.us"
	sender := "6281111111111@s.whatsapp.net"
	target := "6282222222222@s.whatsapp.net"
	seedBlacklist(t, a, chat, []string{sender})
	if err := a.Store.SetAFK(ctx, target, "tidur", time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	a.HandleInboundMessage(ctx, groupMentionEvent("BP3", chat, sender, "@target halo", []string{target}))
	if len(fake.revoked) != 1 {
		t.Fatalf("want one delete, got %v", fake.revoked)
	}
	for _, r := range fake.replies {
		if strings.Contains(strings.ToLower(r), "afk") {
			t.Fatalf("blacklisted frame must not AFK-reply: %q", r)
		}
	}
	var tags int
	if err := a.Store.QueryRow(`SELECT COUNT(*) FROM group_afk_tags`).Scan(&tags); err != nil {
		t.Fatal(err)
	}
	if tags != 0 {
		t.Fatalf("blacklisted frame bumped an AFK counter: %d", tags)
	}
	// An unlisted sender is unaffected.
	if got := a.HandleInboundMessage(ctx, groupEvent("BP4", chat, "6283333333333@s.whatsapp.net", "halo")); got != dispatch.ResultOK {
		t.Fatalf("unlisted frame = %v, want ResultOK", got)
	}
	if len(fake.revoked) != 1 {
		t.Fatalf("unlisted frame was deleted: %v", fake.revoked)
	}
}

func TestBlacklistPipelineDeleteFailureRetries(t *testing.T) {
	a, fake := moderationTestApp(t)
	ctx := context.Background()
	chat := "120363021212121304@g.us"
	sender := "6281111111111@s.whatsapp.net"
	seedBlacklist(t, a, chat, []string{sender})
	a.pending.cmdDeps.Media = revokeFail{fake}

	evt := groupEvent("BP5", chat, sender, ".menu")
	if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultFailed {
		t.Fatalf("delete failure = %v, want ResultFailed", got)
	}
	// Retry-once: a redelivery is NOT served as a duplicate.
	if got := a.HandleInboundMessage(ctx, evt); got == dispatch.ResultDuplicate {
		t.Fatal("failed delete must stay retryable, not journaled as served")
	}
}

func TestBlacklistPipelineBotNotAdmin(t *testing.T) {
	a, fake := moderationTestApp(t)
	ctx := context.Background()
	chat := "120363021212121305@g.us"
	sender := "6281111111111@s.whatsapp.net"
	seedBlacklist(t, a, chat, []string{sender})
	fake.botAdmin = false

	if got := a.HandleInboundMessage(ctx, groupEvent("BP6", chat, sender, ".menu")); got != dispatch.ResultFailed {
		t.Fatalf("bot-not-admin = %v, want ResultFailed", got)
	}
	if len(fake.revoked) != 0 {
		t.Fatalf("delete attempted without bot admin: %v", fake.revoked)
	}
}

func TestBlacklistDispatchGuards(t *testing.T) {
	a, fake := moderationTestApp(t)
	ctx := context.Background()
	chat := "120363021212121306@g.us"
	sender := "6281111111111@s.whatsapp.net"
	lister := &dispatchLister{
		detail:  commands.GroupDetail{IsBotAdmin: true, Admins: []string{sender}},
		members: []string{"6282222222222@s.whatsapp.net"},
	}
	a.pending.cmdDeps.GroupLister = lister
	a.pending.dispatcher.Reply = &captureReply{}
	if _, err := a.Store.GetOrCreateProfile(ctx, sender, "Admin"); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.AddCredits(ctx, sender, 100); err != nil {
		t.Fatal(err)
	}
	evt := groupMentionEvent("BG1", chat, sender, ".blacklist @6282222222222", []string{"6282222222222@s.whatsapp.net"})

	// Non-admin: the registered guard refuses before the handler mutates.
	fake.userAdmin = false
	if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultGuardRejected {
		t.Fatalf("non-admin = %v, want ResultGuardRejected", got)
	}
	if got, _ := a.Store.GetGroupFeatures(ctx, chat); len(got.Blacklist) != 0 {
		t.Fatalf("non-admin mutated blacklist: %v", got.Blacklist)
	}

	// Admin: the guard passes and the handler persists the entry.
	fake.userAdmin = true
	evt2 := groupMentionEvent("BG2", chat, sender, ".blacklist @6282222222222", []string{"6282222222222@s.whatsapp.net"})
	if got := a.HandleInboundMessage(ctx, evt2); got != dispatch.ResultOK {
		t.Fatalf("admin = %v, want ResultOK", got)
	}
	if got, _ := a.Store.GetGroupFeatures(ctx, chat); len(got.Blacklist) != 1 {
		t.Fatalf("admin did not persist blacklist: %v", got.Blacklist)
	}
}

func creditTxCount(t *testing.T, a *App) int {
	t.Helper()
	var n int
	if err := a.Store.QueryRow(`SELECT COUNT(*) FROM credit_transactions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestBlacklistPublicOffHasPrecedence proves the global public-mode gate runs
// BEFORE the blacklist (v1 client.js:219-230), so an explicit public-off policy
// wins and no destructive delete happens.
func TestBlacklistPublicOffHasPrecedence(t *testing.T) {
	a, fake := moderationTestApp(t)
	ctx := context.Background()
	chat := "120363021212121307@g.us"
	sender := "6281111111111@s.whatsapp.net"
	seedBlacklist(t, a, chat, []string{sender})
	if a.ConfigMgr == nil {
		t.Skip("no config manager in harness")
	}
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Cfg.Public = true
		fc.Cfg.PublicMode = "onlypc"
		return nil
	}); err != nil {
		t.Fatalf("config update: %v", err)
	}
	a.HandleInboundMessage(ctx, groupEvent("BP7", chat, sender, ".menu"))
	if len(fake.revoked) != 0 {
		t.Fatalf("public-off must not delete: %v", fake.revoked)
	}
}
