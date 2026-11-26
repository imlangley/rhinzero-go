package app

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// moderationTestApp boots a headless App with a seeded config and swaps in a
// recording fake adapter so moderateGroup's enforcement is observable.
func moderationTestApp(t *testing.T) (*App, *fakeEnforcement) {
	t.Helper()
	env := testEnv(t)
	cfgPath := filepath.Join(env.AuthDir, "config.json")
	fc := &config.FileConfig{BotName: "Mod Bot", Cfg: config.RuntimeCfg{Public: true}}
	if err := config.SaveFileAtomic(cfgPath, fc); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	a := New(Options{
		Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0",
		ConfigPath: cfgPath, TempRoot: filepath.Join(env.AuthDir, "tmp"),
	})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })

	fake := &fakeEnforcement{botAdmin: true}
	a.pending.cmdDeps.Media = fake
	a.pending.cmdDeps.GroupsTransport = fake
	a.pending.dispatcher.Groups = fake
	return a, fake
}

// fakeEnforcement records RevokeMessage / GroupKick calls. It satisfies the
// dispatch.ReplyMessenger + commands.GroupActionTransport + dispatch.GroupInspector
// seams moderateGroup drives (the waAdapter satisfies all three with one type in
// production). botAdmin/userAdmin supply the live metadata the feature gates
// read; a nil-style false value is the fail-closed default.
type fakeEnforcement struct {
	revoked   [][3]string // chat, sender, msgID
	kicked    [][2]string // group, user
	replies   []string    // ReplyText texts, in order
	sent      []*waE2E.Message
	kickErr   error
	botAdmin  bool
	userAdmin bool
	cmdBanned bool
}

func (f *fakeEnforcement) ReplyText(_ context.Context, _, _, _, text string) error {
	f.replies = append(f.replies, text)
	return nil
}
func (f *fakeEnforcement) React(context.Context, string, string, string) error { return nil }
func (f *fakeEnforcement) RevokeMessage(_ context.Context, chat, sender, msgID string) error {
	f.revoked = append(f.revoked, [3]string{chat, sender, msgID})
	return nil
}
func (f *fakeEnforcement) Send(_ context.Context, _ string, msg *waE2E.Message) error {
	f.sent = append(f.sent, msg)
	return nil
}
func (f *fakeEnforcement) GroupInviteLink(context.Context, string, bool) (string, error) {
	return "", nil
}
func (f *fakeEnforcement) GroupSetOpen(context.Context, string, bool) error { return nil }
func (f *fakeEnforcement) GroupParticipants(context.Context, string) ([]string, error) {
	return nil, nil
}
func (f *fakeEnforcement) GroupKick(_ context.Context, group, user string) error {
	f.kicked = append(f.kicked, [2]string{group, user})
	return f.kickErr
}
func (f *fakeEnforcement) IsGroupAdmin(_ context.Context, _, _ string) (bool, bool, error) {
	return f.userAdmin, f.botAdmin, nil
}
func (f *fakeEnforcement) IsCommandBanned(context.Context, string, string) (bool, error) {
	return f.cmdBanned, nil
}
func (f *fakeEnforcement) GroupAdd(context.Context, string, string) error     { return nil }
func (f *fakeEnforcement) GroupPromote(context.Context, string, string) error { return nil }
func (f *fakeEnforcement) GroupDemote(context.Context, string, string) error  { return nil }
func (f *fakeEnforcement) SendSticker(context.Context, string, string, []byte) error {
	return nil
}
func (f *fakeEnforcement) SendImage(context.Context, string, string, string, []byte) error {
	return nil
}
func (f *fakeEnforcement) SendVideo(context.Context, string, string, string, []byte) error {
	return nil
}
func (f *fakeEnforcement) SendAudio(context.Context, string, string, []byte, bool) error {
	return nil
}

var (
	_ commands.MediaMessenger       = (*fakeEnforcement)(nil)
	_ dispatch.ReplyMessenger       = (*fakeEnforcement)(nil)
	_ commands.GroupActionTransport = (*fakeEnforcement)(nil)
	_ dispatch.GroupInspector       = (*fakeEnforcement)(nil)
)

// groupEnvelope builds one actionable group frame the moderation pre-check
// sees after ingest.Normalize.
func groupEnvelope(chat, sender, msgID, text string) ingest.Envelope {
	return ingest.Envelope{
		MessageID: msgID, ChatJID: chat, SenderJID: sender,
		IsGroup: true, Command: "menu", RawText: text,
	}
}

// TestModerationEnforcement proves the antilink red lane actually enforces:
// delete mode revokes the offending message, kick mode kicks the sender, and
// a clean message passes through to the dispatcher untouched.
func TestModerationEnforcement(t *testing.T) {
	a, fake := moderationTestApp(t)
	ctx := context.Background()
	chat := "6282223334444@g.us"
	sender := "6281111111111@s.whatsapp.net"

	// delete mode: the offending frame is revoked, frame dropped.
	if err := a.Store.UpsertGroupSettings(ctx, store.GroupSettings{GroupJID: chat, AntilinkMode: groups.AntilinkDelete}); err != nil {
		t.Fatal(err)
	}
	result, handled := a.moderateGroup(ctx, groupEnvelope(chat, sender, "MOD1", "join https://chat.whatsapp.com/AbCdEfGhIjKlMnOpQrSt"), nil)
	if !handled || result != dispatch.ResultOK {
		t.Fatalf("antilink delete = (%v, %v), want (OK, true)", result, handled)
	}
	if len(fake.revoked) != 1 || fake.revoked[0] != [3]string{chat, sender, "MOD1"} {
		t.Fatalf("delete mode must revoke once, got %v", fake.revoked)
	}
	if len(fake.kicked) != 0 {
		t.Fatalf("delete mode must not kick, got %v", fake.kicked)
	}

	// kick mode: same detection, the sender is removed.
	if err := a.Store.UpsertGroupSettings(ctx, store.GroupSettings{GroupJID: chat, AntilinkMode: groups.AntilinkKick}); err != nil {
		t.Fatal(err)
	}
	result, handled = a.moderateGroup(ctx, groupEnvelope(chat, sender, "MOD2", "look https://example.com/page"), nil)
	if !handled || result != dispatch.ResultOK {
		t.Fatalf("antilink kick = (%v, %v), want (OK, true)", result, handled)
	}
	if len(fake.kicked) != 1 || fake.kicked[0] != [2]string{chat, sender} {
		t.Fatalf("kick mode must kick the sender, got %v", fake.kicked)
	}

	// Clean message: no enforcement, frame flows on to the dispatcher.
	result, handled = a.moderateGroup(ctx, groupEnvelope(chat, sender, "MOD3", "no links here"), nil)
	if handled || result != dispatch.ResultOK {
		t.Fatalf("clean message = (%v, %v), want (OK, false)", result, handled)
	}
	if len(fake.revoked) != 1 || len(fake.kicked) != 1 {
		t.Fatalf("clean message must not enforce, revoked=%v kicked=%v", fake.revoked, fake.kicked)
	}
}

// TestModerationNoAdapterFailsClosed proves a missing enforcement surface is an
// honest FAILED outcome (retry-once), not a fake success, and never reaches the
// fake adapter.
func TestModerationNoAdapterFailsClosed(t *testing.T) {
	a, fake := moderationTestApp(t)
	a.pending.cmdDeps.Media = nil
	a.pending.cmdDeps.GroupsTransport = nil
	ctx := context.Background()
	chat := "6282223334444@g.us"
	if err := a.Store.UpsertGroupSettings(ctx, store.GroupSettings{GroupJID: chat, AntilinkMode: groups.AntilinkDelete}); err != nil {
		t.Fatal(err)
	}
	result, handled := a.moderateGroup(ctx, groupEnvelope(chat, "6281111111111@s.whatsapp.net", "MOD4", "https://chat.whatsapp.com/AbCdEfGhIjKlMnOpQrSt"), nil)
	if !handled || result != dispatch.ResultFailed {
		t.Fatalf("nil adapter = (%v, %v), want (Failed, true)", result, handled)
	}
	if len(fake.revoked) != 0 || len(fake.kicked) != 0 {
		t.Fatal("nil adapter must not reach the fake")
	}
}
