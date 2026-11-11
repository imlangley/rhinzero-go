package groups

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/store"
)

// --- fixtures ---------------------------------------------------------------

func newTestDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{
		AppDataPath: filepath.Join(t.TempDir(), "app-data.sqlite"),
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func snapshot(participants ...Participant) GroupSnapshot {
	return GroupSnapshot{JID: "123-456@g.us", Participants: participants}
}

var (
	admin   = Participant{JID: "admin@s.whatsapp.net", Admin: "admin"}
	super   = Participant{JID: "boss@s.whatsapp.net", Admin: "superadmin"}
	plain   = Participant{JID: "plain@s.whatsapp.net"}
	botA    = Participant{JID: "bot@s.whatsapp.net", Admin: "admin"} // bot as admin
	botUser = Participant{JID: "plain@s.whatsapp.net"}               // the bot itself, plain member
)

// --- admin / botAdmin guards ------------------------------------------------

func TestRequireAdmin(t *testing.T) {
	meta := snapshot(admin, super, plain)
	if err := RequireAdmin(meta, admin.JID); err != nil {
		t.Errorf("admin must pass: %v", err)
	}
	if err := RequireAdmin(meta, super.JID); err != nil {
		t.Errorf("superadmin must pass: %v", err)
	}
	if err := RequireAdmin(meta, plain.JID); !errors.Is(err, ErrNotAdmin) {
		t.Errorf("plain member must fail with ErrNotAdmin, got %v", err)
	}
	if err := RequireAdmin(meta, "stranger@s.whatsapp.net"); !errors.Is(err, ErrNotAdmin) {
		t.Errorf("non-participant must fail closed, got %v", err)
	}
}

func TestRequireBotAdmin(t *testing.T) {
	meta := snapshot(botA, plain)
	if err := RequireBotAdmin(meta, botA.JID); err != nil {
		t.Errorf("bot as admin must pass: %v", err)
	}
	if err := RequireBotAdmin(meta, botUser.JID); !errors.Is(err, ErrBotNotAdmin) {
		t.Errorf("bot as plain member must fail with ErrBotNotAdmin, got %v", err)
	}
}

func TestRequireParticipant(t *testing.T) {
	meta := snapshot(admin, plain)
	if err := RequireParticipant(meta, plain.JID); err != nil {
		t.Errorf("participant must pass: %v", err)
	}
	if err := RequireParticipant(meta, "gone@s.whatsapp.net"); !errors.Is(err, ErrNotInGroup) {
		t.Errorf("non-participant must fail, got %v", err)
	}
}

// --- antilink ---------------------------------------------------------------

func TestAntilinkDetectsWhatsAppInvite(t *testing.T) {
	settings := store.GroupSettings{AntilinkMode: AntilinkDelete}
	v := AntilinkVerdict(settings, "join https://chat.whatsapp.com/AbCdEfGhIjKlMnOpQrSt now")
	if v.Action != ActionDelete || v.Reason != "WhatsApp invite link" {
		t.Errorf("invite link must fire delete: %+v", v)
	}
	if !strings.Contains(v.Matched, "chat.whatsapp.com/") {
		t.Errorf("matched fragment wrong: %q", v.Matched)
	}
}

func TestAntilinkDetectsExternalURL(t *testing.T) {
	settings := store.GroupSettings{AntilinkMode: AntilinkKick}
	v := AntilinkVerdict(settings, "look at https://example.com/page?q=1")
	if v.Action != ActionKick || v.Reason != "external link" {
		t.Errorf("external url must fire kick: %+v", v)
	}
}

func TestAntilinkOffNeverFires(t *testing.T) {
	settings := store.GroupSettings{AntilinkMode: AntilinkOff}
	if v := AntilinkVerdict(settings, "https://chat.whatsapp.com/AbCdEfGhIjKlMnOpQrSt"); v.Action != ActionNone {
		t.Errorf("mode=off must never fire: %+v", v)
	}
	// Unknown / empty mode also fails safe to off.
	empty := store.GroupSettings{}
	if v := AntilinkVerdict(empty, "https://example.com"); v.Action != ActionNone {
		t.Errorf("empty mode must never fire: %+v", v)
	}
}

func TestAntilinkIgnoresPlainText(t *testing.T) {
	settings := store.GroupSettings{AntilinkMode: AntilinkDelete}
	if v := AntilinkVerdict(settings, "no links here, just chat"); v.Action != ActionNone {
		t.Errorf("plain text must not fire: %+v", v)
	}
}

// --- antibot ----------------------------------------------------------------

func TestAntibotDetectsBotJIDs(t *testing.T) {
	cases := map[string]bool{
		"13105551234@lid":         true,
		"somebot@bot":             true,
		"thing@whatsapp.bot":      true,
		"62812345@s.whatsapp.net": false,
		"62812345@g.us":           false,
	}
	for jid, want := range cases {
		if got := IsBotJID(jid); got != want {
			t.Errorf("IsBotJID(%q) = %v, want %v", jid, got, want)
		}
	}
}

func TestAntibotVerdict(t *testing.T) {
	on := store.GroupSettings{AntibotEnabled: true}
	off := store.GroupSettings{}
	if v := AntibotVerdict(on, "13105551234@lid"); v.Action != ActionKick {
		t.Errorf("antibot on + bot jid must kick: %+v", v)
	}
	if v := AntibotVerdict(on, "62812345@s.whatsapp.net"); v.Action != ActionNone {
		t.Errorf("antibot on + human must not fire: %+v", v)
	}
	if v := AntibotVerdict(off, "13105551234@lid"); v.Action != ActionNone {
		t.Errorf("antibot off must never fire: %+v", v)
	}
}

// --- antitoxic --------------------------------------------------------------

func TestAntitoxicVerdict(t *testing.T) {
	on := store.GroupSettings{AntitoxicEnabled: true}
	if v := AntitoxicVerdict(on, "dasar TOLOL kamu"); v.Action != ActionDelete || v.Matched != "tolol" {
		t.Errorf("toxic word must fire delete (case-insensitive): %+v", v)
	}
	if v := AntitoxicVerdict(on, "kamu baik sekali"); v.Action != ActionNone {
		t.Errorf("clean text must not fire: %+v", v)
	}
	if v := AntitoxicVerdict(store.GroupSettings{}, "tolol"); v.Action != ActionNone {
		t.Errorf("antitoxic off must never fire: %+v", v)
	}
}

// --- bancmd / unbancmd ------------------------------------------------------

func TestBannedCmdVerdict(t *testing.T) {
	settings := store.GroupSettings{BannedCmdsJSON: SetBannedCmds([]string{"sticker", "tiktok"})}
	if v := BannedCmdVerdict(settings, ".sticker hello"); v.Action != ActionDelete || v.Matched != "sticker" {
		t.Errorf("banned command must fire: %+v", v)
	}
	if v := BannedCmdVerdict(settings, ".Sticker x"); v.Action != ActionDelete {
		t.Errorf("case-insensitive match expected: %+v", v)
	}
	if v := BannedCmdVerdict(settings, ".menu"); v.Action != ActionNone {
		t.Errorf("allowed command must not fire: %+v", v)
	}
	if v := BannedCmdVerdict(settings, "plain text"); v.Action != ActionNone {
		t.Errorf("non-command must not fire: %+v", v)
	}
	if v := BannedCmdVerdict(store.GroupSettings{}, ".sticker"); v.Action != ActionNone {
		t.Errorf("no ban list must not fire: %+v", v)
	}
}

func TestSetBannedCmdsRoundTrip(t *testing.T) {
	in := []string{"sticker", "tiktok"}
	out := BannedCmds(store.GroupSettings{BannedCmdsJSON: SetBannedCmds(in)})
	if len(out) != 2 || out[0] != "sticker" {
		t.Errorf("round trip broken: %v", out)
	}
	if got := BannedCmds(store.GroupSettings{BannedCmdsJSON: "{corrupt"}); got != nil {
		t.Errorf("corrupt JSON must fail open (nil), got %v", got)
	}
	if got := SetBannedCmds(nil); got != "" {
		t.Errorf("empty list must encode as empty string, got %q", got)
	}
}

// --- settings fallback ------------------------------------------------------

func TestSettingsFallsBackToSafeDefaults(t *testing.T) {
	db := newTestDB(t)
	g, err := Settings(context.Background(), db, "999@g.us")
	if err != nil {
		t.Fatalf("settings: %v", err)
	}
	if g.AntilinkMode != DefaultAntilinkMode || g.AntibotEnabled || g.AntitoxicEnabled {
		t.Errorf("unknown group must fall back to safe defaults: %+v", g)
	}
}

// --- ForgetChat (M6.3) ------------------------------------------------------

func TestForgetChatOnLeaveOrKick(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	gjid := "12345-67890@g.us"
	member := "6281234567890@s.whatsapp.net"

	if err := db.UpsertGroupSettings(ctx, store.GroupSettings{GroupJID: gjid, AntilinkMode: "delete"}); err != nil {
		t.Fatal(err)
	}
	if err := db.FlushGroupMemberStats(ctx, []store.GroupMemberStat{{GroupJID: gjid, MemberJID: member, MsgCount: 3}}); err != nil {
		t.Fatal(err)
	}
	if err := db.AppendAIMessage(ctx, gjid, member, "user", "hello", 5); err != nil {
		t.Fatal(err)
	}

	if err := ForgetChat(ctx, db, gjid); err != nil {
		t.Fatalf("forget chat: %v", err)
	}
	if _, err := db.GetGroupSettings(ctx, gjid); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("settings should be gone, got %v", err)
	}
	var stats int
	if err := db.QueryRow(`SELECT COUNT(*) FROM group_member_stats WHERE group_jid = ?`, gjid).Scan(&stats); err != nil || stats != 0 {
		t.Errorf("member stats should be gone: %v %d", err, stats)
	}
	msgs, err := db.ListAIMessages(ctx, gjid, 0)
	if err != nil || len(msgs) != 0 {
		t.Errorf("ai messages should be gone: %v %d", err, len(msgs))
	}
}

// --- PruneStaleGroups (M6.3 acceptance) -------------------------------------

// fakeInspector lets the test script each inspector call.
type fakeInspector struct {
	all      []string
	allErr   error
	stillMap map[string]bool // jid -> exists
	stillErr map[string]error
}

func (f *fakeInspector) QueryAllGroups(ctx context.Context) ([]string, error) {
	return f.all, f.allErr
}

func (f *fakeInspector) GroupStillExists(ctx context.Context, jid string) (bool, error) {
	if err, ok := f.stillErr[jid]; ok {
		return false, err
	}
	return f.stillMap[jid], nil
}

// M6.3 acceptance: raw 400/403 errors NEVER trigger ForgetChat pruning.
// A 403 is surfaced as a confirmation error (bot is a non-admin member of a
// LIVE group), and an ambiguous 400 as well — both keep the record. Only a
// server-confirmed absence (metadata demonstrably does not answer with an
// absence error) prunes.
func TestPruneStaleGroupsRaw400and403NeverPrune(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	live := "111@g.us"   // still in the server's list
	gone := "222@g.us"   // omitted from the list, confirmed absent
	denied := "333@g.us" // omitted from the list, but 403 not-authorized
	ambig := "444@g.us"  // omitted from the list, raw 400
	known := []string{live, gone, denied, ambig}

	inspector := &fakeInspector{
		all:      []string{live},
		stillMap: map[string]bool{gone: false},
		stillErr: map[string]error{
			denied: errors.New("403 not-authorized"),
			ambig:  errors.New("400 bad-request"),
		},
	}

	report, err := PruneStaleGroups(ctx, db, known, inspector)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if len(report.Pruned) != 1 || report.Pruned[0] != gone {
		t.Errorf("only the confirmed-absent group may be pruned, got %v", report.Pruned)
	}
	if len(report.Kept) != 2 {
		t.Errorf("raw 400/403 groups must be KEPT (v1 semantics), got %v", report.Kept)
	}
	for _, jid := range []string{denied, ambig} {
		if _, err := db.GetGroupSettings(ctx, jid); !errors.Is(err, store.ErrNotFound) && jid == gone {
			t.Errorf("%s should have been forgotten", jid)
		}
	}
	if db == nil {
		t.Fatal("unreachable")
	}
}

func TestPruneStaleGroupsUnreadableListPrunesNothing(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	inspector := &fakeInspector{allErr: errors.New("network down")}
	report, err := PruneStaleGroups(ctx, db, []string{"x@g.us", "y@g.us"}, inspector)
	if err != nil {
		t.Fatalf("unreadable list must not error the caller: %v", err)
	}
	if report.Candidates != 0 || len(report.Pruned) != 0 {
		t.Errorf("unreadable list must yield no candidates: %+v", report)
	}
	inspector2 := &fakeInspector{all: nil}
	report, err = PruneStaleGroups(ctx, db, []string{"x@g.us"}, inspector2)
	if err != nil {
		t.Fatalf("empty list must not error the caller: %v", err)
	}
	if report.Candidates != 0 || len(report.Pruned) != 0 {
		t.Errorf("empty list must yield no candidates: %+v", report)
	}
}

func TestPruneStaleGroupsMetadataStillAnswersKeeps(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	// Membership list missed it, but the metadata answers: keep.
	inspector := &fakeInspector{
		all:      []string{"other@g.us"},
		stillMap: map[string]bool{"missed@g.us": true},
	}
	report, err := PruneStaleGroups(ctx, db, []string{"missed@g.us"}, inspector)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if len(report.Kept) != 1 || len(report.Pruned) != 0 {
		t.Errorf("live-metadata group must be kept, got %+v", report)
	}
}
