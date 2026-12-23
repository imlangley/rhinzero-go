package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// accessFake adds onlyjoingc's invite/member surfaces to the already-wired
// moderation fake. It never supplies private profile data.
type accessFake struct {
	*fakeEnforcement
	inviteJID string
	members   []string
	inviteErr error
	memberErr error
}

func (f *accessFake) InviteInfo(context.Context, string) (commands.GroupInviteDetail, error) {
	if f.inviteErr != nil {
		return commands.GroupInviteDetail{}, f.inviteErr
	}
	return commands.GroupInviteDetail{JID: f.inviteJID}, nil
}

func (f *accessFake) GroupMembers(context.Context, string) ([]string, error) {
	if f.memberErr != nil {
		return nil, f.memberErr
	}
	return f.members, nil
}

func setPublicMode(t *testing.T, a *App, mode string, links ...string) {
	t.Helper()
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		if err := fc.Cfg.SetPublicAccessMode(mode); err != nil {
			return err
		}
		fc.Cfg.GCURLs = append([]string(nil), links...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestNamedPublicModesAdmission covers the v1 client.js gates: onlypc drops a
// non-owner group frame, onlygc drops a non-owner DM, and both leave the bool
// public path (and owner bypass) intact. Denials are silent and journaled, so
// no handler or reply runs on a blocked frame.
func TestNamedPublicModesAdmission(t *testing.T) {
	a, replies := e2eApp(t)
	ctx := context.Background()
	group := "120363000000000001@g.us"
	dm := "6282222222222@s.whatsapp.net"
	sender := "6289999999999@s.whatsapp.net"

	setPublicMode(t, a, "onlypc")
	if got := a.HandleInboundMessage(ctx, groupEvent("PC-G1", group, sender, ".menu")); got != dispatch.ResultOK {
		t.Fatalf("onlypc group frame = %v, want silent drop", got)
	}
	if len(replies.texts) != 0 {
		t.Fatalf("onlypc group frame replied: %v", replies.texts)
	}
	if got := a.HandleInboundMessage(ctx, dmEvent("PC-D1", dm, sender, ".menu")); got != dispatch.ResultOK {
		t.Fatalf("onlypc DM frame = %v, want dispatch", got)
	}
	if len(replies.texts) == 0 || !strings.Contains(replies.texts[len(replies.texts)-1], "E2E Bot") {
		t.Fatalf("onlypc DM reply = %v", replies.texts)
	}

	replies.texts = nil
	setPublicMode(t, a, "onlygc")
	if got := a.HandleInboundMessage(ctx, dmEvent("GC-D1", dm, sender, ".menu")); got != dispatch.ResultOK {
		t.Fatalf("onlygc DM frame = %v, want silent drop", got)
	}
	if len(replies.texts) != 0 {
		t.Fatalf("onlygc DM frame replied: %v", replies.texts)
	}
	if got := a.HandleInboundMessage(ctx, groupEvent("GC-G1", group, sender, ".menu")); got != dispatch.ResultOK {
		t.Fatalf("onlygc group frame = %v, want dispatch", got)
	}
	if len(replies.texts) == 0 || !strings.Contains(replies.texts[len(replies.texts)-1], "E2E Bot") {
		t.Fatalf("onlygc group reply = %v", replies.texts)
	}
}

// TestOnlyJoinGCMemberAndNotice proves the command gate uses a real
// invite->membership lookup, that ownership bypasses it, and that a non-member
// gets the v1 join notice instead of a fabricated grant.
func TestOnlyJoinGCMemberAndNotice(t *testing.T) {
	a, replies := e2eApp(t)
	ctx := context.Background()
	group := "120363000000000002@g.us"
	member := "6289991111111@s.whatsapp.net"
	nonMember := "6289992222222@s.whatsapp.net"
	owner := "6281111111111@s.whatsapp.net"
	link := "https://chat.whatsapp.com/ABCDEFGHIJKLMNOPQRST"
	inviteGroup := "120363000000000099@g.us"
	setPublicMode(t, a, "onlyjoingc", link)
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Owner = []string{owner}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	lidMember := "123456789@lid"
	fake := &accessFake{
		fakeEnforcement: &fakeEnforcement{botAdmin: true},
		inviteJID:       inviteGroup,
		members:         []string{member + ":3@s.whatsapp.net", lidMember},
	}
	a.pending.dispatcher.Groups = fake

	if got := a.HandleInboundMessage(ctx, groupEvent("JG-OK", group, member, ".menu")); got != dispatch.ResultOK {
		t.Fatalf("member command = %v, want dispatch", got)
	}
	if len(replies.texts) == 0 || !strings.Contains(replies.texts[len(replies.texts)-1], "E2E Bot") {
		t.Fatalf("member reply = %v", replies.texts)
	}

	replies.texts = nil
	if got := a.HandleInboundMessage(ctx, groupEvent("JG-NO", group, nonMember, ".menu")); got != dispatch.ResultOK {
		t.Fatalf("non-member command = %v, want silent terminal drop", got)
	}
	if len(replies.texts) != 0 || len(replies.sent) != 1 || !strings.Contains(replies.sent[0].String(), "cta_url") || !strings.Contains(replies.sent[0].String(), link) {
		t.Fatal("expected a single native invitation, no URL text")
	}

	replies.texts = nil
	if got := a.HandleInboundMessage(ctx, groupEvent("JG-LID", group, lidMember, ".menu")); got != dispatch.ResultOK {
		t.Fatalf("LID member command = %v, want dispatch", got)
	}
	if len(replies.texts) == 0 || !strings.Contains(replies.texts[len(replies.texts)-1], "E2E Bot") {
		t.Fatalf("LID member reply = %v", replies.texts)
	}

	// Same digits under a different namespace are NOT the same member.
	replies.texts = nil
	if got := a.HandleInboundMessage(ctx, groupEvent("JG-COLLIDE", group, "123456789@s.whatsapp.net", ".menu")); got != dispatch.ResultOK {
		t.Fatalf("PN/LID collision = %v, want terminal drop", got)
	}
	if len(replies.texts) != 0 || len(replies.sent) != 2 || !strings.Contains(replies.sent[1].String(), link) {
		t.Fatalf("PN/LID collision must not gain access: %v", replies.texts)
	}

	replies.texts = nil
	if got := a.HandleInboundMessage(ctx, groupEvent("JG-OWNER", group, owner, ".menu")); got != dispatch.ResultOK {
		t.Fatalf("owner command = %v, want dispatch", got)
	}
	if len(replies.texts) == 0 || !strings.Contains(replies.texts[len(replies.texts)-1], "E2E Bot") {
		t.Fatalf("owner reply = %v", replies.texts)
	}
}

// TestOnlyJoinGCProbeFailureDoesNotGrantAccess keeps a metadata failure
// retryable: no notice, no command, no false "member" claim.
func TestOnlyJoinGCProbeFailureDoesNotGrantAccess(t *testing.T) {
	a, replies := e2eApp(t)
	link := "https://chat.whatsapp.com/ABCDEFGHIJKLMNOPQRST"
	setPublicMode(t, a, "onlyjoingc", link)
	a.pending.dispatcher.Groups = &accessFake{
		fakeEnforcement: &fakeEnforcement{},
		inviteErr:       errors.New("bounded probe failed"),
	}
	got := a.HandleInboundMessage(context.Background(),
		groupEvent("JG-ERR", "120363000000000003@g.us", "6289993333333@s.whatsapp.net", ".menu"))
	if got != dispatch.ResultFailed {
		t.Fatalf("probe failure = %v, want ResultFailed", got)
	}
	if len(replies.texts) != 0 {
		t.Fatalf("probe failure must not send a join notice: %v", replies.texts)
	}
}

// TestPublicModeFromConfigFileGatesAdmission closes parse -> persisted config
// -> HandleInboundMessage: a string mode seeded on disk at boot must gate the
// first frame without a `.set` call or a restart after boot.
func TestPublicModeFromConfigFileGatesAdmission(t *testing.T) {
	env := testEnv(t)
	path := filepath.Join(env.AuthDir, "config.json")
	fc, err := config.ParseFileConfig([]byte(`{"botname":"Mode Bot","cfg":{"public":"onlygc"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveFileAtomic(path, fc); err != nil {
		t.Fatal(err)
	}
	a := New(Options{
		Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0",
		ConfigPath: path, TempRoot: filepath.Join(env.AuthDir, "tmp"),
	})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	replies := &captureReply{}
	a.Dispatcher.Reply = replies
	ctx := context.Background()
	sender := "6289994444444@s.whatsapp.net"

	if got := a.HandleInboundMessage(ctx, dmEvent("BOOT-GC-DM", "6282222222222@s.whatsapp.net", sender, ".menu")); got != dispatch.ResultOK {
		t.Fatalf("boot onlygc DM = %v, want silent drop", got)
	}
	if len(replies.texts) != 0 {
		t.Fatalf("boot onlygc DM replied: %v", replies.texts)
	}
	if got := a.HandleInboundMessage(ctx, groupEvent("BOOT-GC-G", "120363000000000004@g.us", sender, ".menu")); got != dispatch.ResultOK {
		t.Fatalf("boot onlygc group = %v, want dispatch", got)
	}
	if len(replies.texts) == 0 || !strings.Contains(replies.texts[len(replies.texts)-1], "Mode Bot") {
		t.Fatalf("boot onlygc group reply = %v", replies.texts)
	}
}

// A long invite list must still offer groups to join, never a dead end.
func TestOnlyJoinGCNoticeCapsLongInviteLists(t *testing.T) {
	_, replies := e2eApp(t)
	var links []string
	for i := 0; i < 40; i++ {
		links = append(links, fmt.Sprintf("https://chat.whatsapp.com/ABCDEFGHIJKLMNOPQ%03d", i))
	}
	env := ingest.Envelope{ChatJID: "120363000000000002@g.us", MessageID: "m", SenderJID: "6289992222222@s.whatsapp.net"}
	if err := onlyJoinGCNotice(context.Background(), replies, env, links); err != nil {
		t.Fatal(err)
	}
	if len(replies.texts) != 0 || len(replies.sent) != 1 {
		t.Fatalf("texts = %v, native = %d; want one native invitation", replies.texts, len(replies.sent))
	}
	if got := strings.Count(replies.sent[0].String(), "cta_url"); got != maxJoinGCNoticeLinks {
		t.Fatalf("buttons = %d, want %d", got, maxJoinGCNoticeLinks)
	}
}
