package app

// wiring_more_test.go — hermetic tests for the wiring added with the final
// subsystems: ephemeral toggle engine, group archive forget/prune, cookie
// sync, and the interactive menu path. No live socket anywhere.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ephemeral"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// fakeToggleTransport records ephemeral.Transport calls.
type fakeToggleTransport struct {
	onOffs []string
}

// openTestAppDB opens a throwaway app-data store with a whatsmeow container
// (disconnected client over it answers IQs with ErrNotConnected — no panic).
func openTestAppDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{
		AppDataPath:   filepath.Join(t.TempDir(), "app-data.sqlite"),
		WhatsmeowPath: filepath.Join(t.TempDir(), "wa.sqlite"),
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func (f *fakeToggleTransport) SetGroupEphemeralOn(_ context.Context, jid string, sec uint32) error {
	f.onOffs = append(f.onOffs, fmt.Sprintf("on:%s:%d", jid, sec))
	return nil
}
func (f *fakeToggleTransport) SetGroupEphemeralOff(_ context.Context, jid string) error {
	f.onOffs = append(f.onOffs, "off:"+jid)
	return nil
}
func (f *fakeToggleTransport) SetDefaultDisappearingMode(_ context.Context, _ uint32) error {
	return nil
}
func (f *fakeToggleTransport) QueryGroupMetadata(_ context.Context, jid string) (ephemeral.GroupMeta, error) {
	return ephemeral.GroupMeta{JID: jid}, nil
}

// TestEphemeralToggleShapes drives the two engines the wired toggle closure
// composes, proving the group write shapes v1's quirks (a)/(b) survive the
// wiring: on → <ephemeral 86400>, off → boolean path.
func TestEphemeralToggleShapes(t *testing.T) {
	tr := &fakeToggleTransport{}
	states := ephemeral.ScopeStates{All: 1, Group: 1, Private: 1}
	if err := ephemeral.ToggleScope(context.Background(), tr, states, ephemeral.ScopeGroup, true, []string{"120363021212121212@g.us"}); err != nil {
		t.Fatalf("ToggleScope on: %v", err)
	}
	res := ephemeral.SweepGroups(context.Background(), tr, []string{"120363021212121212@g.us"}, ephemeral.OnSeconds, ephemeral.SweepOptions{})
	if res.Aborted || len(res.Applied) != 1 {
		t.Fatalf("sweep on = %+v, want one applied", res)
	}
	if len(tr.onOffs) == 0 || tr.onOffs[len(tr.onOffs)-1] != "on:120363021212121212@g.us:86400" {
		t.Fatalf("group on calls = %v, want on:...:86400 (quirk a)", tr.onOffs)
	}
	if err := ephemeral.ToggleScope(context.Background(), tr, states, ephemeral.ScopeGroup, false, []string{"120363021212121212@g.us"}); err != nil {
		t.Fatalf("ToggleScope off: %v", err)
	}
	if !strings.Contains(strings.Join(tr.onOffs, ","), "off:120363021212121212@g.us") {
		t.Fatalf("group off calls = %v, want the boolean off path (quirk b)", tr.onOffs)
	}
}

// TestForgetOnBotLeave proves the events.GroupInfo hook drops the archive
// record when THIS bot is in evt.Leave, and leaves the record alone when
// someone else left.
func TestForgetOnBotLeave(t *testing.T) {
	env := testEnv(t)
	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", TempRoot: env.AuthDir})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })

	jid := "120363021212121212@g.us"
	db := a.Store
	if err := db.UpsertGroupSettings(context.Background(), store.GroupSettings{GroupJID: jid, UpdatedAt: 1}); err != nil {
		t.Fatalf("seed group settings: %v", err)
	}
	w := &waAdapter{db: db, botJID: "628123456789@s.whatsapp.net", logger: a.Logger}

	// Someone else leaves: record must stay.
	w.forgetOnBotLeave(context.Background(), &events.GroupInfo{
		JID:   mustJID(t, jid),
		Leave: []types.JID{mustJID(t, "628555@s.whatsapp.net")},
	})
	known, err := db.ListKnownGroupJIDs(context.Background())
	if err != nil || len(known) != 1 {
		t.Fatalf("record removed on other's leave: known=%v err=%v", known, err)
	}

	// The bot itself is removed: record must go.
	w.forgetOnBotLeave(context.Background(), &events.GroupInfo{
		JID:   mustJID(t, jid),
		Leave: []types.JID{mustJID(t, "628123456789@s.whatsapp.net")},
	})
	known, err = db.ListKnownGroupJIDs(context.Background())
	if err != nil || len(known) != 0 {
		t.Fatalf("record not forgotten on bot removal: known=%v err=%v", known, err)
	}
}

// TestPruneInspectorErrorContract pins the v1 quirk on the wired inspector:
// an ambiguous GetGroupInfo failure (nil store ⇒ panic-free transport error,
// never ErrGroupNotFound) surfaces as an ERROR so the pruner keeps the record
// instead of guessing.
func TestPruneInspectorErrorContract(t *testing.T) {
	p := pruneInspector{}
	jid, err := types.ParseJID("120363021212121212@g.us")
	if err != nil {
		t.Fatal(err)
	}
	appDB := openTestAppDB(t)
	device, err := appDB.Whatsmeow().GetFirstDevice(context.Background())
	if err != nil {
		t.Fatalf("get device: %v", err)
	}
	p.client = whatsmeow.NewClient(device, nil)
	exists, err := p.GroupStillExists(context.Background(), jid.String())
	if exists {
		t.Fatal("unreachable group query reports exists; want ambiguous")
	}
	if err == nil {
		t.Fatal("ambiguous query must be an ERROR so the pruner keeps the record")
	}
	if errors.Is(err, whatsmeow.ErrGroupNotFound) {
		t.Fatal("an unreachable query must NOT classify as positive absence (404)")
	}
	// Malformed JIDs are errors too (never a prune signal).
	if _, err := p.GroupStillExists(context.Background(), "not-a-jid"); err == nil {
		t.Fatal("malformed jid must error, not prune")
	}
}

// TestCookieCacheWired proves the production CookieCache path: a merged
// source mtime change regenerates the provider file the runners read.
func TestCookieCacheWired(t *testing.T) {
	root := t.TempDir()
	cookiesDir := filepath.Join(root, ".cookies")
	if err := os.MkdirAll(cookiesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(cookiesDir, "cookies.txt")
	merged := "# Netscape HTTP Cookie File\n.instagram.com\tTRUE\t/\tTRUE\t0\tsid_tt\tuser-session-1\n.reddit.com\tTRUE\t/\tTRUE\t0\treddit_session\tre-1\n"
	if err := os.WriteFile(src, []byte(merged), 0o600); err != nil {
		t.Fatal(err)
	}
	cache := download.NewCookieCache(root)
	if ran, err := cache.SyncIfNeeded(); err != nil || !ran {
		t.Fatalf("first sync ran=%v err=%v, want true/nil", ran, err)
	}
	ig, err := os.ReadFile(filepath.Join(cookiesDir, "instagram-cookies.txt"))
	if err != nil || !strings.Contains(string(ig), "sid_tt") {
		t.Fatalf("instagram provider file = %q err=%v, want the synced login row", ig, err)
	}
	// No source change: the second check is a no-op.
	if ran, err := cache.SyncIfNeeded(); err != nil || ran {
		t.Fatalf("unchanged sync ran=%v err=%v, want false/nil", ran, err)
	}
}

// TestInteractiveSenderSurface pins the adapter onto commands.InteractiveSender
// so the menu's interactive path cannot silently drift unimplemented.
func TestInteractiveSenderSurface(t *testing.T) {
	var _ commands.InteractiveSender = (*waAdapter)(nil)
}

func mustJID(t *testing.T, s string) types.JID {
	t.Helper()
	jid, err := types.ParseJID(s)
	if err != nil {
		t.Fatalf("parse jid %s: %v", s, err)
	}
	return jid
}
