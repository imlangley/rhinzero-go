// builtin_delete_test.go — focused authorization regression for the `.d`
// revoke handler. Proves the handler fails closed before any revoke, delegates
// admin identity to the namespace-preserving group inspector (never digit
// derivation), matches the quoted sender to the bot through the shared
// credits.CanonicalUserJID normalization, reports no-input/not-authorized as one
// dispatcher reply with a full rescind, and propagates real operation errors
// with %w.
//
// These are new, `.d`-scoped checks only. The older shared expectations in
// commands_test.go (TestDelRevokesQuotedBotMessage / TestDelWithoutQuotePrompts)
// still assert the pre-guard behavior and remain RED: they call the handler
// directly and expect a bare nil/revoke, which the fail-closed guard and the
// shared dispatch.UsageError now change. They are reported to the parent, not
// rewritten here.
package commands

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// fakeGroupInspector is a GroupInspector stub that records the exact identity
// arguments it is handed. onCall, when set, drives the verdict (used to model
// the adapter's PN/LID namespace-preserving matching).
type fakeGroupInspector struct {
	userAdmin bool
	botAdmin  bool
	err       error
	onCall    func(groupJID, userJID string) (bool, bool, error)
	calls     int
	gotGroup  string
	gotUser   string
}

func (f *fakeGroupInspector) IsGroupAdmin(_ context.Context, groupJID, userJID string) (bool, bool, error) {
	f.calls++
	f.gotGroup, f.gotUser = groupJID, userJID
	if f.onCall != nil {
		return f.onCall(groupJID, userJID)
	}
	return f.userAdmin, f.botAdmin, f.err
}

func (f *fakeGroupInspector) IsCommandBanned(context.Context, string, string) (bool, error) {
	return false, nil
}

// inspectorTransport satisfies both GroupActionTransport (embedded fakeGroups)
// and dispatch.GroupInspector (its own methods), exactly like waAdapter does in
// production, so Deps.GroupsTransport can be type-asserted to the inspector.
type inspectorTransport struct {
	fakeGroups
	insp *fakeGroupInspector
}

func (t *inspectorTransport) IsGroupAdmin(ctx context.Context, g, u string) (bool, bool, error) {
	return t.insp.IsGroupAdmin(ctx, g, u)
}
func (t *inspectorTransport) IsCommandBanned(ctx context.Context, g, c string) (bool, error) {
	return t.insp.IsCommandBanned(ctx, g, c)
}

const (
	delGroupJID = "120363000000000000@g.us"
	delMember   = "628123456789@s.whatsapp.net"
	delBotJID   = "628000000000@s.whatsapp.net"
)

func newDeleteHarness(t *testing.T) (*Deps, *dispatch.Router, *captureMessenger, *fakeGroupInspector) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "del.sqlite")})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	cfgPath := filepath.Join(dir, "config.json")
	if err := config.SaveFileAtomic(cfgPath, &config.FileConfig{BotName: "DelBot"}); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	loaded, _, err := config.LoadFileWithRecovery(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	insp := &fakeGroupInspector{}
	deps := &Deps{
		Credits:         credits.NewService(db),
		DB:              db,
		Config:          config.NewManager(cfgPath, loaded),
		StartedAt:       time.Now().Add(-time.Hour),
		GroupsTransport: &inspectorTransport{insp: insp},
		BotJID:          delBotJID,
	}
	reg := dispatch.NewRegistry()
	if err := Register(reg, deps); err != nil {
		t.Fatalf("register: %v", err)
	}
	deps.Router = reg.Freeze()
	return deps, deps.Router, &captureMessenger{}, insp
}

// runDel drives one `.d` frame through the real dispatcher (real ledger).
func runDel(t *testing.T, deps *Deps, router *dispatch.Router, msgr dispatch.ReplyMessenger, env ingest.Envelope, isOwner bool) dispatch.Result {
	t.Helper()
	d := &dispatch.Dispatcher{
		Router: router, Credits: deps.Credits, DB: deps.DB,
		Deduper:       ingest.NewDeduper(0, 0, 0),
		Reply:         msgr,
		Owner:         func(string, string) bool { return isOwner },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	return d.Dispatch(context.Background(), env, time.Now())
}

func delEnv(msgID, sender string, isGroup bool, q *ingest.QuotedMessage) ingest.Envelope {
	// Distinct message id keys the dedupe journal per case.
	env := ingest.Envelope{
		MessageID: msgID, ChatJID: delGroupJID, SenderJID: sender,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: "d", IsGroup: isGroup, Quoted: q,
	}
	if !isGroup {
		env.ChatJID = sender
	}
	return env
}

func quotedFrom(participant, stanza string) *ingest.QuotedMessage {
	return &ingest.QuotedMessage{StanzaID: stanza, Participant: participant}
}

// ── authorized paths ───────────────────────────────────────────────────────

func TestBuiltinDeleteOwnerAllowed(t *testing.T) {
	deps, router, msgr, insp := newDeleteHarness(t)
	env := delEnv("d-owner", delMember, true, quotedFrom(delMember, "orig-1"))
	if got := runDel(t, deps, router, msgr, env, true); got != dispatch.ResultOK {
		t.Fatalf("result = %v, want OK", got)
	}
	if len(msgr.revoked) != 1 {
		t.Fatalf("revoked = %v, want 1", msgr.revoked)
	}
	if msgr.revoked[0] != [3]string{delGroupJID, delMember, "orig-1"} {
		t.Fatalf("revoke = %v, want [chat sender msgid]", msgr.revoked[0])
	}
	if insp.calls != 0 {
		t.Fatalf("owner path must not consult the inspector, got %d calls", insp.calls)
	}
}

func TestBuiltinDeleteLiveAdminAllowed(t *testing.T) {
	deps, router, msgr, insp := newDeleteHarness(t)
	insp.userAdmin = true // real group metadata says this member is admin
	env := delEnv("d-admin", delMember, true, quotedFrom("628777777777@s.whatsapp.net", "orig-2"))
	if got := runDel(t, deps, router, msgr, env, false); got != dispatch.ResultOK {
		t.Fatalf("result = %v, want OK", got)
	}
	if len(msgr.revoked) != 1 {
		t.Fatalf("revoked = %v, want 1", msgr.revoked)
	}
	// The handler must ask about the ACTUAL caller, never a digit-derived form.
	if insp.gotUser != delMember || insp.gotGroup != delGroupJID {
		t.Fatalf("inspector queried (%q,%q), want (%q,%q)", insp.gotGroup, insp.gotUser, delGroupJID, delMember)
	}
}

// ── denied paths (fail closed, no revoke) ──────────────────────────────────

func TestBuiltinDeleteUnauthorizedDMNoRevoke(t *testing.T) {
	deps, router, msgr, insp := newDeleteHarness(t)
	env := delEnv("d-dm", delMember, false, quotedFrom("628777777777@s.whatsapp.net", "orig-3"))
	if got := runDel(t, deps, router, msgr, env, false); got != dispatch.ResultOK {
		t.Fatalf("result = %v, want OK (usage)", got)
	}
	if len(msgr.revoked) != 0 {
		t.Fatalf("revoked = %v, want none", msgr.revoked)
	}
	if len(msgr.replies) != 1 {
		t.Fatalf("replies = %v, want exactly one", msgr.replies)
	}
	if insp.calls != 0 {
		t.Fatalf("DM must not hit the group inspector, got %d calls", insp.calls)
	}
}

func TestBuiltinDeleteUnauthorizedGroupNoRevoke(t *testing.T) {
	deps, router, msgr, insp := newDeleteHarness(t)
	insp.userAdmin = false // member is not an admin
	env := delEnv("d-grp", delMember, true, quotedFrom("628777777777@s.whatsapp.net", "orig-4"))
	if got := runDel(t, deps, router, msgr, env, false); got != dispatch.ResultOK {
		t.Fatalf("result = %v, want OK (usage)", got)
	}
	if len(msgr.revoked) != 0 {
		t.Fatalf("revoked = %v, want none", msgr.revoked)
	}
	if len(msgr.replies) != 1 {
		t.Fatalf("replies = %v, want exactly one", msgr.replies)
	}
}

// TestBuiltinDeletePNLIDCollisionDenied: the caller is a phone JID whose digits
// happen to match a group member's LID; the inspector applies namespace-
// preserving matching and reports not-admin, so the handler denies. No admin
// is fabricated from digit similarity.
func TestBuiltinDeletePNLIDCollisionDenied(t *testing.T) {
	deps, router, msgr, insp := newDeleteHarness(t)
	insp.onCall = func(_, userJID string) (bool, bool, error) {
		// Same digit string, different namespace ⇒ not a match.
		if strings.HasPrefix(userJID, "628123456789") {
			return false, false, nil
		}
		return true, false, nil
	}
	env := delEnv("d-collision", delMember, true, quotedFrom("628777777777@s.whatsapp.net", "orig-5"))
	if got := runDel(t, deps, router, msgr, env, false); got != dispatch.ResultOK {
		t.Fatalf("result = %v, want OK (denied usage)", got)
	}
	if len(msgr.revoked) != 0 {
		t.Fatalf("digit-collision must not grant delete, revoked = %v", msgr.revoked)
	}
}

// ── no input / capability failures (no API call) ───────────────────────────

func TestBuiltinDeleteNilQuoteSingleReplyNoCalls(t *testing.T) {
	for _, tc := range []struct {
		name string
		q    *ingest.QuotedMessage
	}{
		{"nil", nil},
		{"empty-stanza", quotedFrom(delMember, "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps, router, msgr, insp := newDeleteHarness(t)
			env := delEnv("d-noinput-"+tc.name, delMember, true, tc.q)
			if got := runDel(t, deps, router, msgr, env, false); got != dispatch.ResultOK {
				t.Fatalf("result = %v, want OK (usage)", got)
			}
			if len(msgr.revoked) != 0 {
				t.Fatalf("revoked = %v, want none", msgr.revoked)
			}
			if len(msgr.replies) != 1 {
				t.Fatalf("replies = %v, want exactly one usage", msgr.replies)
			}
			if insp.calls != 0 {
				t.Fatalf("no-input must not hit the inspector, got %d calls", insp.calls)
			}
		})
	}
}

func TestBuiltinDeleteNotFoundInspectorFailsClosed(t *testing.T) {
	deps, router, msgr, insp := newDeleteHarness(t)
	// No GroupInspector wired at all (transport lacks the capability).
	deps.GroupsTransport = &fakeGroups{}
	env := delEnv("d-nocap", delMember, true, quotedFrom("628777777777@s.whatsapp.net", "orig-6"))
	if got := runDel(t, deps, router, msgr, env, false); got != dispatch.ResultOK {
		t.Fatalf("result = %v, want OK (denied usage)", got)
	}
	if len(msgr.revoked) != 0 {
		t.Fatalf("missing inspector must deny, revoked = %v", msgr.revoked)
	}
	if insp.calls != 0 {
		t.Fatalf("unused inspector was called %d times", insp.calls)
	}
}

// ── quoted-message ownership (v1 others.js:947) ────────────────────────────

// TestBuiltinDeleteBotOwnQuoteAllowedNonAdmin: a non-admin may delete the
// BOT's own quoted message (v1 cht.quoted.sender === Exp.number). The admin
// lookup still runs and says "not admin", so the allowance must come from the
// bot-ownership branch, not a permissive default.
func TestBuiltinDeleteBotOwnQuoteAllowedNonAdmin(t *testing.T) {
	deps, router, msgr, insp := newDeleteHarness(t)
	insp.userAdmin = false
	env := delEnv("d-botquote", delMember, true, quotedFrom(delBotJID, "orig-10"))
	if got := runDel(t, deps, router, msgr, env, false); got != dispatch.ResultOK {
		t.Fatalf("result = %v, want OK", got)
	}
	if len(msgr.revoked) != 1 {
		t.Fatalf("revoked = %v, want 1 (bot's own quote)", msgr.revoked)
	}
	if msgr.revoked[0] != [3]string{delGroupJID, delBotJID, "orig-10"} {
		t.Fatalf("revoke = %v, want [chat botid msgid]", msgr.revoked[0])
	}
	if insp.calls == 0 {
		t.Fatal("non-owner path must consult the inspector before the bot check")
	}
}

// TestBuiltinDeleteForeignQuoteDenied: a non-admin quoting a THIRD PARTY's
// message must not revoke; v1 replies infos.messages.isAdmin. This is the
// "wrong sender" case — no admin and not the bot's message ⇒ fail closed.
func TestBuiltinDeleteForeignQuoteDenied(t *testing.T) {
	deps, router, msgr, insp := newDeleteHarness(t)
	insp.userAdmin = false
	env := delEnv("d-foreign", delMember, true, quotedFrom("628777777777@s.whatsapp.net", "orig-11"))
	if got := runDel(t, deps, router, msgr, env, false); got != dispatch.ResultOK {
		t.Fatalf("result = %v, want OK (denied usage)", got)
	}
	if len(msgr.revoked) != 0 {
		t.Fatalf("foreign quote must not delete, revoked = %v", msgr.revoked)
	}
	if len(msgr.replies) != 1 {
		t.Fatalf("replies = %v, want one denial", msgr.replies)
	}
}

// TestBuiltinDeleteBotQuoteLIDCollisionDenied: a quoted sender in the @lid
// namespace whose digits equal the bot's phone number is NOT the bot. The
// comparison must be namespace-preserving (credits.CanonicalUserJID), so no
// revoke happens on digit similarity alone.
func TestBuiltinDeleteBotQuoteLIDCollisionDenied(t *testing.T) {
	deps, router, msgr, insp := newDeleteHarness(t)
	insp.userAdmin = false
	env := delEnv("d-botlid", delMember, true, quotedFrom("628000000000@lid", "orig-12"))
	if got := runDel(t, deps, router, msgr, env, false); got != dispatch.ResultOK {
		t.Fatalf("result = %v, want OK (denied usage)", got)
	}
	if len(msgr.revoked) != 0 {
		t.Fatalf("lid/phone digit collision must not match the bot, revoked = %v", msgr.revoked)
	}
}

// TestSameUserJIDNamespacePreserving pins the comparison rule directly: a
// device suffix is ignored, phone JIDs canonicalize to one form, and an @lid
// never collapses onto the phone JID that shares its digits.
func TestSameUserJIDNamespacePreserving(t *testing.T) {
	cases := []struct {
		name string
		a, b string
		want bool
	}{
		{"device-suffix", "628123456789:14@s.whatsapp.net", "628123456789@s.whatsapp.net", true},
		{"same-phone", "628123456789@s.whatsapp.net", "628123456789@s.whatsapp.net", true},
		{"lid-vs-phone", "628123456789@lid", "628123456789@s.whatsapp.net", false},
		{"different-people", "628123456789@s.whatsapp.net", "628999999999@s.whatsapp.net", false},
		{"empty", "", "628123456789@s.whatsapp.net", false},
	}
	for _, tc := range cases {
		if got := sameUserJID(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: sameUserJID(%q,%q) = %v, want %v", tc.name, tc.a, tc.b, got, tc.want)
		}
	}
}

// ── real error propagation + full rescind ──────────────────────────────────

func TestBuiltinDeleteLookupErrorPropagates(t *testing.T) {
	deps, router, msgr, insp := newDeleteHarness(t)
	boom := errors.New("group info unavailable")
	insp.err = boom
	env := delEnv("d-lookuperr", delMember, true, quotedFrom(delMember, "orig-7"))
	if got := runDel(t, deps, router, msgr, env, false); got != dispatch.ResultFailed {
		t.Fatalf("result = %v, want Failed (real error, not usage)", got)
	}
	if len(msgr.revoked) != 0 {
		t.Fatalf("lookup error must not revoke, revoked = %v", msgr.revoked)
	}
}

// TestBuiltinDeleteRevokeErrorWrapped: an authorized revoke failure is a real
// error wrapped with %w, not a usage outcome.
func TestBuiltinDeleteRevokeErrorWrapped(t *testing.T) {
	_, router, _, _ := newDeleteHarness(t)
	boom := errors.New("revoke boom")
	msgr := &errRevokeMessenger{err: boom}
	route, ok := router.Lookup("d")
	if !ok {
		t.Fatal(".d not registered")
	}
	env := delEnv("d-revoke-err", delMember, true, quotedFrom(delMember, "orig-8"))
	cc := &dispatch.CommandContext{Envelope: env, Reply: msgr, IsOwner: true}
	err := route.Spec.Handler(context.Background(), cc)
	if !errors.Is(err, boom) {
		t.Fatalf("handler err = %v, want wrapped %v", err, boom)
	}
}

// TestBuiltinDeleteUsageFullRescind: a denied non-owner pays nothing — the
// dispatcher refunds the whole reservation on the usage path.
func TestBuiltinDeleteUsageFullRescind(t *testing.T) {
	deps, router, msgr, insp := newDeleteHarness(t)
	insp.userAdmin = false
	ctx := context.Background()
	if _, err := deps.DB.GetOrCreateProfile(ctx, delMember, "Member"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := deps.DB.AddCredits(ctx, delMember, 50); err != nil {
		t.Fatalf("fund: %v", err)
	}
	before, err := deps.DB.GetProfile(ctx, delMember)
	if err != nil {
		t.Fatalf("profile read: %v", err)
	}
	env := delEnv("d-rescind", delMember, true, quotedFrom("628777777777@s.whatsapp.net", "orig-9"))
	if got := runDel(t, deps, router, msgr, env, false); got != dispatch.ResultOK {
		t.Fatalf("result = %v, want OK", got)
	}
	if len(msgr.replies) != 1 {
		t.Fatalf("replies = %v, want one", msgr.replies)
	}
	after, err := deps.DB.GetProfile(ctx, delMember)
	if err != nil {
		t.Fatalf("profile read: %v", err)
	}
	if after.Credits != before.Credits {
		t.Fatalf("balance moved %d -> %d, want full rescind", before.Credits, after.Credits)
	}
}

// errRevokeMessenger records revokes and fails the actual revoke call.
type errRevokeMessenger struct {
	captureMessenger
	err error
}

func (m *errRevokeMessenger) RevokeMessage(context.Context, string, string, string) error {
	return m.err
}
