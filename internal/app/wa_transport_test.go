package app

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	wastore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
)

// pairedLIDs is the device store's LID/phone table.
type pairedLIDs struct {
	*wastore.NoopStore
	phones map[string]string
}

func (p pairedLIDs) GetPNForLID(_ context.Context, lid types.JID) (types.JID, error) {
	return parseJID(p.phones[lid.String()]), nil
}

func TestGroupReadsUseOneInfoRequestEach(t *testing.T) {
	ctx := context.Background()
	w, f := adminAdapter(time.Minute)
	// 444 has no phone in the group data, only in the device store.
	f.info.Participants = append(f.info.Participants, types.GroupParticipant{JID: parseJID("444:3@lid"), DisplayName: "Dina"})
	w.client = &whatsmeow.Client{Store: &wastore.Device{LIDs: pairedLIDs{phones: map[string]string{"444@lid": "6284@s.whatsapp.net"}}}}

	members, err := w.GroupMembers(ctx, adminTestGroup)
	if want := []string{"111@lid", "222@lid", "333@lid", "444@lid"}; err != nil || !reflect.DeepEqual(members, want) {
		t.Fatalf("GroupMembers = %v, %v; want %v", members, err, want)
	}
	names, err := w.GroupMemberNames(ctx, adminTestGroup)
	if err != nil || len(names) != 4 {
		t.Fatalf("GroupMemberNames = %+v, %v", names, err)
	}
	if want := (commands.GroupMemberName{JID: "444@lid", AltJID: "6284@s.whatsapp.net", Name: "Dina"}); names[3] != want {
		t.Fatalf("member paired by the device store = %+v, want %+v", names[3], want)
	}
	detail, err := w.GroupInfo(ctx, adminTestGroup, "6281@s.whatsapp.net")
	if err != nil || !detail.IsBotAdmin || !detail.IsUserAdmin {
		t.Fatalf("GroupInfo = %+v, %v; want bot and viewer as admins", detail, err)
	}
	snapshot, err := w.GroupSnapshot(ctx, adminTestGroup, "6283@s.whatsapp.net")
	if err != nil || !snapshot.Detail.IsBotAdmin || snapshot.Detail.IsUserAdmin || len(snapshot.Members) != 4 {
		t.Fatalf("GroupSnapshot = %+v, %v", snapshot, err)
	}
	if f.calls != 4 {
		t.Fatalf("group info requests = %d, want one per call", f.calls)
	}
}

func TestGroupReadsKeepTheCause(t *testing.T) {
	w, f := adminAdapter(time.Minute)
	f.info, f.err = nil, whatsmeow.ErrNotInGroup
	ctx := context.Background()
	_, info := w.GroupInfo(ctx, adminTestGroup, "")
	_, members := w.GroupMembers(ctx, adminTestGroup)
	_, names := w.GroupMemberNames(ctx, adminTestGroup)
	_, snapshot := w.GroupSnapshot(ctx, adminTestGroup, "")
	for name, err := range map[string]error{"info": info, "members": members, "names": names, "snapshot": snapshot} {
		if !errors.Is(err, whatsmeow.ErrNotInGroup) {
			t.Errorf("%s lost the cause: %v", name, err)
		}
	}
}

type fakeTimerClient struct {
	info  *types.GroupInfo
	err   error
	calls []string
}

func (f *fakeTimerClient) SetDisappearingTimer(_ context.Context, chat types.JID, d time.Duration, _ time.Time) error {
	f.calls = append(f.calls, chat.String()+" "+d.String())
	return f.err
}

func (f *fakeTimerClient) SetDefaultDisappearingTimer(_ context.Context, d time.Duration) error {
	f.calls = append(f.calls, "default "+d.String())
	return f.err
}

func (f *fakeTimerClient) GetGroupInfo(context.Context, types.JID) (*types.GroupInfo, error) {
	return f.info, f.err
}

func TestEphemeralTransport(t *testing.T) {
	ctx := context.Background()
	_, group := adminAdapter(0)
	client := &fakeTimerClient{info: group.info}
	client.info.DisappearingTimer = 86400
	tr := ephemeralTransport{client: client, selfJID: "6282:5@s.whatsapp.net"}

	for _, err := range []error{
		tr.SetGroupEphemeralOn(ctx, adminTestGroup, 3600),
		tr.SetGroupEphemeralOff(ctx, adminTestGroup),
		tr.SetDefaultDisappearingMode(ctx, 60),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{adminTestGroup + " 1h0m0s", adminTestGroup + " 0s", "default 1m0s"}; !reflect.DeepEqual(client.calls, want) {
		t.Fatalf("calls = %v, want %v", client.calls, want)
	}
	meta, err := tr.QueryGroupMetadata(ctx, adminTestGroup)
	if err != nil || meta.Ephemeral != 86400 || !meta.IsBotAdmin {
		t.Fatalf("metadata = %+v, %v; the bot is admin by phone number", meta, err)
	}
	client.err = whatsmeow.ErrNotConnected
	if err := tr.SetGroupEphemeralOn(ctx, adminTestGroup, 1); !errors.Is(err, whatsmeow.ErrNotConnected) {
		t.Fatalf("lost cause: %v", err)
	}
}

func TestAutoReadFollowsTheChatKind(t *testing.T) {
	a := &App{ConfigMgr: config.NewManager(filepath.Join(t.TempDir(), "config.json"), &config.FileConfig{})}
	private, group := parseJID("6281@s.whatsapp.net"), parseJID(adminTestGroup)
	for _, tc := range []struct {
		name          string
		chat          types.JID
		readPC, readG bool
		fromMe        bool
		want          bool
	}{
		{"private on", private, true, false, false, true},
		{"private off", private, false, true, false, false},
		{"group on", group, false, true, false, true},
		{"group off", group, true, false, false, false},
		{"own message", private, true, true, true, false},
		{"status is never group chat", types.StatusBroadcastJID, true, true, false, false},
	} {
		if err := a.ConfigMgr.Update(func(c *config.FileConfig) error {
			c.Cfg.AutoReadPC, c.Cfg.AutoReadGC = tc.readPC, tc.readG
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		evt := &events.Message{Info: types.MessageInfo{ID: "M1", MessageSource: types.MessageSource{
			Chat: tc.chat, Sender: private, IsGroup: tc.chat != private, IsFromMe: tc.fromMe,
		}}}
		read := false
		a.autoRead(func(chat, _ types.JID, ids []types.MessageID) {
			read = chat == tc.chat && len(ids) == 1 && ids[0] == "M1"
		}, evt)
		if read != tc.want {
			t.Errorf("%s: read = %v, want %v", tc.name, read, tc.want)
		}
	}
}

func TestSendGroupStatusRefusesBadTargetsAndNoSender(t *testing.T) {
	w := &waAdapter{}
	spec := commands.GroupStatusSpec{Caption: "halo"}
	if err := w.SendGroupStatus(context.Background(), "6281@s.whatsapp.net", spec); err == nil || !strings.Contains(err.Error(), "not a group jid") {
		t.Fatalf("private target: %v", err)
	}
	if err := w.SendGroupStatus(context.Background(), adminTestGroup, spec); err == nil || !strings.Contains(err.Error(), "no sender") {
		t.Fatalf("no sender: %v", err)
	}
}
