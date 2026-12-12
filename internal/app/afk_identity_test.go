// afk_identity_test.go — AFK tag target resolution across the verified PN/LID
// pair (interactive.js:913). State is saved under one canonical form; the
// inbound mention/quote may carry the other. Only a trusted roster pair may
// bridge them; same digits in another namespace never match.
package app

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

const (
	afkGroup   = "120363000000000901@g.us"
	afkPN      = "628111111111@s.whatsapp.net"
	afkLID     = "99000000000001@lid"
	afkSender  = "628999999999@s.whatsapp.net"
	afkSenderL = "99990000000009@lid"
)

// afkIdentityLister is the GroupLister + GroupMemberDirectory seam.
type afkIdentityLister struct {
	members []commands.GroupMemberName
	calls   int
	gotCtx  context.Context
	err     error
}

func (l *afkIdentityLister) ListGroups(context.Context) ([]commands.GroupSummary, error) {
	return nil, nil
}
func (l *afkIdentityLister) GroupInfo(context.Context, string, string) (commands.GroupDetail, error) {
	return commands.GroupDetail{}, nil
}
func (l *afkIdentityLister) GroupMembers(context.Context, string) ([]string, error) {
	return nil, nil
}
func (l *afkIdentityLister) LeaveGroup(context.Context, string) error { return nil }
func (l *afkIdentityLister) SendMentions(context.Context, string, string, string, string, []string) error {
	return nil
}
func (l *afkIdentityLister) GroupMemberNames(ctx context.Context, _ string) ([]commands.GroupMemberName, error) {
	l.calls++
	l.gotCtx = ctx
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return l.members, l.err
}

func afkTestApp(t *testing.T) (*App, *store.DB) {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(t.TempDir(), "afk.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &App{Logger: slog.New(slog.DiscardHandler)}, db
}

func setAFK(t *testing.T, db *store.DB, jid string) {
	t.Helper()
	if err := db.SetAFK(context.Background(), jid, "tidur", time.Now().UnixMilli()); err != nil {
		t.Fatalf("set afk %s: %v", jid, err)
	}
}

func afkFrame(text string, mentions []string) ingest.Envelope {
	return ingest.Envelope{
		ChatJID: afkGroup, IsGroup: true,
		SenderJID: afkSender, SenderLID: afkSenderL, SenderAddress: afkSenderL,
		RawText: text, MentionedJIDs: mentions,
	}
}

// TestAFKTagPairedLIDFindsPNState is the reported bug: AFK saved under the
// canonical PN, inbound mention is the LID; the verified roster pair resolves
// the PN state.
func TestAFKTagPairedLIDFindsPNState(t *testing.T) {
	a, db := afkTestApp(t)
	setAFK(t, db, afkPN)
	l := &afkIdentityLister{members: []commands.GroupMemberName{{JID: afkLID, AltJID: afkPN}}}
	got, ok := a.afkTagTarget(context.Background(), db, l, afkFrame("oi @"+afkLID, []string{afkLID}))
	if !ok || got != afkPN {
		t.Fatalf("target = %q ok=%v, want the PN state", got, ok)
	}
	if l.calls != 1 {
		t.Fatalf("roster reads = %d, want 1", l.calls)
	}
}

// TestAFKTagDeviceSuffixExact proves a device-suffixed mention hits the
// canonical state without any roster read.
func TestAFKTagDeviceSuffixExact(t *testing.T) {
	a, db := afkTestApp(t)
	setAFK(t, db, afkPN)
	got, ok := a.afkTagTarget(context.Background(), db, nil,
		afkFrame("oi @"+afkPN, []string{"628111111111:7@s.whatsapp.net"}))
	if !ok || got != afkPN {
		t.Fatalf("device target = %q ok=%v", got, ok)
	}
}

// TestAFKTagNeverSelf proves the sender's own PN/LID is never a target, even
// when a trusted pair exists, and no roster read is paid for it.
func TestAFKTagNeverSelf(t *testing.T) {
	a, db := afkTestApp(t)
	setAFK(t, db, afkSender)
	setAFK(t, db, afkSenderL)
	l := &afkIdentityLister{members: []commands.GroupMemberName{{JID: afkSenderL, AltJID: afkSender}}}
	if got, ok := a.afkTagTarget(context.Background(), db, l, afkFrame("@", []string{afkSenderL, afkSender})); ok {
		t.Fatalf("self tagged: %q", got)
	}
	if l.calls != 0 {
		t.Fatalf("roster reads = %d, want 0 for self", l.calls)
	}
}

// TestAFKTagSameDigitsOtherNamespaceNoMatch proves equal digits in the LID
// namespace never resolve to a PN state without a verified pair.
func TestAFKTagSameDigitsOtherNamespaceNoMatch(t *testing.T) {
	a, db := afkTestApp(t)
	const pn = "628123456789@s.whatsapp.net"
	const lid = "628123456789@lid"
	setAFK(t, db, pn)
	rosters := [][]commands.GroupMemberName{
		nil,
		{{JID: lid}}, // unpaired
		{{JID: lid, AltJID: "628000000001@s.whatsapp.net"}}, // paired to someone else
	}
	for _, roster := range rosters {
		l := &afkIdentityLister{members: roster}
		if got, ok := a.afkTagTarget(context.Background(), db, l, afkFrame("@"+lid, []string{lid})); ok {
			t.Fatalf("digit coincidence tagged %q (roster %v)", got, roster)
		}
	}
}

// TestAFKTagQuoteProvenance proves a quote-only frame uses the quoted
// participant's own form (and stanza alt), never the unrelated original sender.
func TestAFKTagQuoteProvenance(t *testing.T) {
	a, db := afkTestApp(t)
	const quotedPN = "628222222222@s.whatsapp.net"
	const quotedLID = "77000000000077@lid"
	setAFK(t, db, quotedPN)
	setAFK(t, db, afkSender) // sender is away too: must not be chosen

	env := afkFrame("", nil)
	env.Quoted = &ingest.QuotedMessage{Participant: quotedLID}
	l := &afkIdentityLister{members: []commands.GroupMemberName{{JID: quotedLID, AltJID: quotedPN}}}
	if got, ok := a.afkTagTarget(context.Background(), db, l, env); !ok || got != quotedPN {
		t.Fatalf("quote target = %q ok=%v, want %q", got, ok, quotedPN)
	}

	// The stanza's own paired alt is provenance too, no roster needed.
	env = afkFrame("", nil)
	env.Quoted = &ingest.QuotedMessage{Participant: quotedLID}
	env.QuotedParticipantAlt = quotedPN
	if got, ok := a.afkTagTarget(context.Background(), db, nil, env); !ok || got != quotedPN {
		t.Fatalf("quote alt target = %q ok=%v", got, ok)
	}
}

// TestAFKTagUnpairedFailsClosed proves an outsider/unpaired mention with no
// exact state is not resolved from digits or an unavailable roster.
func TestAFKTagUnpairedFailsClosed(t *testing.T) {
	a, db := afkTestApp(t)
	setAFK(t, db, "888@s.whatsapp.net") // same digits as the LID below
	const outsider = "888@lid"
	for _, l := range []commands.GroupLister{nil, &afkIdentityLister{}} {
		if got, ok := a.afkTagTarget(context.Background(), db, l, afkFrame("@"+outsider, []string{outsider})); ok {
			t.Fatalf("outsider tagged: %q", got)
		}
	}
	// A failing roster read stays exact-only.
	boom := errors.New("roster down")
	l := &afkIdentityLister{err: boom}
	if got, ok := a.afkTagTarget(context.Background(), db, l, afkFrame("@"+outsider, []string{outsider})); ok {
		t.Fatalf("roster failure tagged: %q", got)
	}
	if l.calls != 1 {
		t.Fatalf("roster reads = %d, want 1", l.calls)
	}
}

// TestAFKTagRosterOnceAndContext proves multiple misses share ONE roster read
// and the read receives the caller's own context (never a detached one).
func TestAFKTagRosterOnceAndContext(t *testing.T) {
	a, db := afkTestApp(t)
	l := &afkIdentityLister{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env := afkFrame("@x", []string{"111@lid", "222@lid"})
	if _, ok := a.afkTagTarget(ctx, db, l, env); ok {
		t.Fatal("no state must resolve")
	}
	if l.calls != 1 {
		t.Fatalf("roster reads = %d, want 1 for the whole frame", l.calls)
	}
	if l.gotCtx != ctx {
		t.Fatal("roster read did not receive the caller context")
	}
}

// TestAFKTagCancelledNoDetachedFetch proves a cancelled frame does not run a
// detached roster fetch and fails closed.
func TestAFKTagCancelledNoDetachedFetch(t *testing.T) {
	a, db := afkTestApp(t)
	l := &afkIdentityLister{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := a.afkTagTarget(ctx, db, l, afkFrame("@x", []string{afkLID})); ok {
		t.Fatal("cancelled frame must not resolve a target")
	}
	if l.calls > 0 && l.gotCtx != ctx {
		t.Fatal("roster fetch used a detached context")
	}
}

// TestAFKTagCounterUsesResolvedCanonicalTarget proves the resolved pair becomes
// the counter key (no duplicate counter under the LID) and no billing is
// involved on this path.
func TestAFKTagCounterUsesResolvedCanonicalTarget(t *testing.T) {
	a, db := afkTestApp(t)
	setAFK(t, db, afkPN)
	a.pending = &pendingWiring{cmdDeps: &commands.Deps{}}
	l := &afkIdentityLister{members: []commands.GroupMemberName{{JID: afkLID, AltJID: afkPN}}}
	env := afkFrame("@"+afkLID, []string{afkLID})
	target, ok := a.afkTagTarget(context.Background(), db, l, env)
	if !ok || target != afkPN {
		t.Fatalf("target = %q ok=%v", target, ok)
	}
	if _, handled := a.handleAFKTag(context.Background(), db, env, target); !handled {
		t.Fatal("handleAFKTag did not handle the resolved target")
	}
	count, err := db.IncrementAFKTag(context.Background(), afkPN, env.SenderJID, time.Now().UnixMilli())
	if err != nil || count != 2 {
		t.Fatalf("PN counter = %d err=%v, want 2", count, err)
	}
	lidCount, err := db.IncrementAFKTag(context.Background(), afkLID, env.SenderJID, time.Now().UnixMilli())
	if err != nil || lidCount != 1 {
		t.Fatalf("LID counter = %d err=%v, want 1 (no duplicate counter)", lidCount, err)
	}
}
