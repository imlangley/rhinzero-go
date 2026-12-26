package app

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
)

const (
	adminTestGroup  = "120363000000000001@g.us"
	adminTestMember = "6281111111111@s.whatsapp.net"
)

// adminAdapter is a waAdapter whose group metadata comes from the returned
// fake: the admin is known by LID and phone, the bot only by phone.
func adminAdapter(ttl time.Duration) (*waAdapter, *fakeGroupInfo) {
	f := &fakeGroupInfo{info: &types.GroupInfo{Participants: []types.GroupParticipant{
		{JID: parseJID("111@lid"), LID: parseJID("111@lid"), PhoneNumber: parseJID("6281@s.whatsapp.net"), IsAdmin: true},
		{JID: parseJID("222@lid"), LID: parseJID("222@lid"), PhoneNumber: parseJID("6282@s.whatsapp.net"), IsSuperAdmin: true},
		{JID: parseJID("333@lid"), PhoneNumber: parseJID("6283@s.whatsapp.net")},
	}}}
	return &waAdapter{botJID: "6282@s.whatsapp.net", groupInfo: f.read, admins: groupAdmins{ttl: ttl}}, f
}

type fakeGroupInfo struct {
	info     *types.GroupInfo
	err      error
	calls    int
	deadline bool
	onRead   func()
}

func (f *fakeGroupInfo) read(ctx context.Context, _ types.JID) (*types.GroupInfo, error) {
	f.calls++
	_, f.deadline = ctx.Deadline()
	if f.onRead != nil {
		f.onRead()
	}
	return f.info, f.err
}

func TestIsGroupAdminMatchesEveryIdentityFromOneRead(t *testing.T) {
	w, f := adminAdapter(time.Minute)
	for _, tc := range []struct {
		user string
		want bool
	}{
		{"111@lid", true}, {"6281@s.whatsapp.net", true}, {"6281:7@s.whatsapp.net", true},
		{"333@lid", false}, {"6283@s.whatsapp.net", false},
		{"6281@lid", false}, // same digits, other namespace
		{"", false},
	} {
		user, bot, err := w.IsGroupAdmin(context.Background(), adminTestGroup, tc.user)
		if err != nil || user != tc.want || !bot {
			t.Errorf("%q = (%v, %v, %v), want (%v, true, nil)", tc.user, user, bot, err, tc.want)
		}
	}
	if f.calls != 1 || !f.deadline {
		t.Fatalf("reads = %d (deadline %v), want one bounded read", f.calls, f.deadline)
	}
}

func TestGroupAdminsRefreshAfterAChange(t *testing.T) {
	w, f := adminAdapter(time.Minute)
	ctx, group := context.Background(), parseJID(adminTestGroup)
	check := func(step string, want bool) {
		t.Helper()
		if got, _, err := w.IsGroupAdmin(ctx, adminTestGroup, "111@lid"); err != nil || got != want {
			t.Fatalf("%s: admin = %v err %v, want %v", step, got, err, want)
		}
	}
	check("first read", true)
	f.info = &types.GroupInfo{} // demoted
	check("no event yet", true)
	w.admins.forget(group)
	check("after the group event", false)

	// A change that lands while an older read is in flight must win.
	w.admins.reset()
	f.onRead = func() { w.admins.forget(group) }
	check("read raced by a change", false)
	f.onRead = nil
	calls := f.calls
	check("next read", false)
	if f.calls != calls+1 {
		t.Fatal("a read that raced a change was cached")
	}
}

func TestCachedGroupInfoMatchesALiveRead(t *testing.T) {
	w, f := adminAdapter(time.Minute)
	ctx := context.Background()
	f.info.JID, f.info.Name, f.info.ParticipantCount = parseJID(adminTestGroup), "Tes", 3
	live, err := w.GroupInfo(ctx, adminTestGroup, "6281@s.whatsapp.net")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.IsGroupAdmin(ctx, adminTestGroup, "111@lid"); err != nil { // fills the cache
		t.Fatal(err)
	}
	calls := f.calls
	cached, err := w.cachedGroupInfo(ctx, adminTestGroup, "6281@s.whatsapp.net")
	if err != nil || !reflect.DeepEqual(cached, live) || !cached.IsUserAdmin || cached.Size != 3 {
		t.Fatalf("cached = %+v (%v), want %+v", cached, err, live)
	}
	if f.calls != calls {
		t.Fatal("a cached group was read again")
	}
	f.info.Name = "Baru"
	w.admins.forget(parseJID(adminTestGroup))
	if cached, _ = w.cachedGroupInfo(ctx, adminTestGroup, ""); cached.Subject != "Baru" {
		t.Fatalf("after the group event: %q", cached.Subject)
	}
}

func TestGroupAdminsSurviveAFailedRefresh(t *testing.T) {
	w, f := adminAdapter(0) // every entry is already expired
	ctx := context.Background()
	if _, _, err := w.IsGroupAdmin(ctx, adminTestGroup, "111@lid"); err != nil {
		t.Fatal(err)
	}
	f.err = errors.New("429 rate-overlimit")
	if admin, _, err := w.IsGroupAdmin(ctx, adminTestGroup, "111@lid"); err != nil || !admin {
		t.Fatalf("expired entry = (%v, %v), want the last known admin", admin, err)
	}
	w.admins.forget(parseJID(adminTestGroup))
	if _, _, err := w.IsGroupAdmin(ctx, adminTestGroup, "111@lid"); !errors.Is(err, f.err) {
		t.Fatalf("err = %v, want the read failure once nothing is known", err)
	}
}

type failingInspector struct{ dispatch.GroupInspector }

func (failingInspector) IsGroupAdmin(context.Context, string, string) (bool, bool, error) {
	return false, false, errors.New("429 rate-overlimit")
}

// A failed admin read used to drop every frame of an antidelete group without a
// word; only a frame an armed rule could act on may still fail closed.
func TestModerationServesHarmlessFrameWhenAdminReadFails(t *testing.T) {
	a, fake := moderationTestApp(t)
	ctx := context.Background()
	if err := a.Store.SetGroupFeature(ctx, adminTestGroup, func(f *store.GroupFeatures) { f.Antidelete = true }); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.UpsertGroupSettings(ctx, store.GroupSettings{GroupJID: adminTestGroup, AntilinkMode: groups.AntilinkDelete}); err != nil {
		t.Fatal(err)
	}
	a.pending.dispatcher.Groups = failingInspector{fake}
	if res, handled := a.moderateGroup(ctx, groupEnvelope(adminTestGroup, adminTestMember, "M1", ".menu"), nil); handled || res != dispatch.ResultOK {
		t.Fatalf(".menu = (%v, %v), want it served", res, handled)
	}
	link := groupEnvelope(adminTestGroup, adminTestMember, "M2", "https://chat.whatsapp.com/abc")
	link.URLs = []string{link.RawText}
	if res, handled := a.moderateGroup(ctx, link, nil); !handled || res != dispatch.ResultFailed {
		t.Fatalf("link = (%v, %v), want fail closed", res, handled)
	}
}
