package panel

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/store"
)

const (
	testGroup  = "120363000000000001@g.us"
	otherGroup = "120363000000000002@g.us"
	botJID     = "628990000000@s.whatsapp.net"
)

// fakeWhatsApp is a group transport that records what was asked of it.
type fakeWhatsApp struct {
	commands.GroupLister
	botAdmin bool
	calls    []string
	reads    int
}

func (f *fakeWhatsApp) did(parts ...string) error {
	f.calls = append(f.calls, strings.Join(parts, " "))
	return nil
}

func (f *fakeWhatsApp) ListGroups(context.Context) ([]commands.GroupSummary, error) {
	return []commands.GroupSummary{{JID: testGroup, Subject: "Kelas <b>A</b>", Members: 3, IsBotAdmin: f.botAdmin}, {JID: otherGroup, Subject: "Arisan", Members: 12}}, nil
}

func (f *fakeWhatsApp) GroupSnapshot(context.Context, string, string) (commands.GroupSnapshot, error) {
	f.reads++
	return commands.GroupSnapshot{
		Detail:  commands.GroupDetail{JID: testGroup, Subject: "Kelas <b>A</b>", IsBotAdmin: f.botAdmin, Admins: []string{botJID}, Created: time.UnixMilli(1)},
		Members: []commands.GroupMemberName{{JID: lidJID, AltJID: testJID, Name: "Budi"}, {JID: ownerJID}, {JID: botJID}},
	}, nil
}
func (f *fakeWhatsApp) LeaveGroup(_ context.Context, g string) error { return f.did("leave", g) }
func (f *fakeWhatsApp) GroupInviteLink(_ context.Context, _ string, reset bool) (string, error) {
	_ = f.did("invite", map[bool]string{true: "reset", false: "read"}[reset])
	return "https://chat.whatsapp.com/contoh", nil
}
func (f *fakeWhatsApp) GroupSetOpen(_ context.Context, _ string, locked bool) error {
	return f.did("open", map[bool]string{true: "close", false: "open"}[locked])
}
func (f *fakeWhatsApp) GroupKick(_ context.Context, _, u string) error    { return f.did("kick", u) }
func (f *fakeWhatsApp) GroupAdd(_ context.Context, _, u string) error     { return f.did("add", u) }
func (f *fakeWhatsApp) GroupPromote(_ context.Context, _, u string) error { return f.did("promote", u) }
func (f *fakeWhatsApp) GroupDemote(_ context.Context, _, u string) error  { return f.did("demote", u) }
func (f *fakeWhatsApp) GroupSetName(_ context.Context, _, n string) error { return f.did("name", n) }
func (f *fakeWhatsApp) GroupSetDescription(_ context.Context, _, n string) error {
	return f.did("description", n)
}

func withWhatsApp(f *fakeWhatsApp) func(*commands.Deps) {
	return func(d *commands.Deps) { d.GroupLister, d.GroupsTransport, d.BotJID = f, f, botJID }
}

func TestGroupSwitchesReachTheBot(t *testing.T) {
	c := newPanel(t, withConfig(t)).signIn()
	wa := &fakeWhatsApp{botAdmin: true}
	d := attachDeps(t, c, withWhatsApp(wa))
	id := c.s.auth.seal(testGroup)
	var info groupInfoView
	if code, _ := c.call("GET", "/api/v1/groups/"+id, "", &info, nil); code != 200 || !info.Live || len(info.Features) < 15 || info.Members != 3 {
		t.Fatalf("info = %d %+v", code, info)
	}
	for _, f := range info.Features {
		for _, v := range []string{"on", "off"} {
			if code, _ := c.call("PATCH", "/api/v1/groups/"+id, `{"key":"`+f.Key+`","value":"`+v+`"}`, nil, nil); code != 200 {
				t.Fatalf("%s %s = %d", f.Key, v, code)
			}
			c.call("GET", "/api/v1/groups/"+id, "", &info, nil)
			i := slices.IndexFunc(info.Features, func(g commands.GroupFeature) bool { return g.Key == f.Key })
			if info.Features[i].On != (v == "on") {
				t.Fatalf("%s stayed %v after %s", f.Key, info.Features[i].On, v)
			}
		}
	}
	for _, body := range []string{`{"key":"antilink","value":"kick"}`, `{"key":"welcome","value":"on"}`} {
		c.call("PATCH", "/api/v1/groups/"+id, body, nil, nil)
	}
	if code, _ := c.call("PATCH", "/api/v1/groups/"+id, `{"key":"meledak","value":"on"}`, nil, nil); code != 400 {
		t.Fatalf("unknown feature = %d", code)
	}
	g, err := d.DB.GetGroupSettings(t.Context(), testGroup)
	if err != nil || g.AntilinkMode != "kick" || !g.WelcomeEnabled {
		t.Fatalf("settings = %+v, %v", g, err)
	}
	if wa.reads != 1 {
		t.Fatalf("WhatsApp was asked %d times, want one cached read", wa.reads)
	}

	// Several groups at once: each one reports for itself.
	var bulk []bulkResult
	c.call("POST", "/api/v1/groups/bulk", `{"ids":["`+id+`","ngawur"],"key":"mute","value":"on"}`, &bulk, nil)
	if len(bulk) != 2 || !bulk[0].OK || bulk[1].OK {
		t.Fatalf("bulk = %+v", bulk)
	}
}

func TestGroupListsKeepTheirRules(t *testing.T) {
	c := newPanel(t, nil).signIn()
	attachDeps(t, c, withWhatsApp(&fakeWhatsApp{}))
	path := "/api/v1/groups/" + c.s.auth.seal(testGroup)
	for _, tc := range []struct {
		method, path, body string
		want               int
	}{
		{"PATCH", "/list", `{"list":"links","value":"tiktok.com","add":true}`, 200},
		{"PATCH", "/list", `{"list":"links","value":"dua kata","add":true}`, 400},
		{"PATCH", "/list", `{"list":"badwords","value":"kasar","add":true}`, 200},
		{"PATCH", "/list", `{"list":"commands","value":"tidakada","add":true}`, 400},
		{"PATCH", "/list", `{"list":"apa","value":"x","add":true}`, 400},
		{"PATCH", "/notice", `{"type":"text","text":"Halo <members>"}`, 200},
		{"PATCH", "/notice", `{"type":"text","text":"Halo <script>"}`, 400},
		{"PATCH", "/notice", `{"type":"hologram","text":""}`, 400},
		{"POST", "/schedules", `{"action":"close","kind":"daily","time":"22:00"}`, 200},
		{"POST", "/schedules", `{"action":"open","kind":"daily","time":"22:00"}`, 400},
		{"POST", "/schedules", `{"action":"open","kind":"weekly","time":"05:30","day":"senin"}`, 200},
		{"POST", "/schedules", `{"action":"open","kind":"weekly","time":"05:30","day":"senin\"]"}`, 400},
		{"POST", "/schedules", `{"action":"none","kind":"daily","time":"08:00"}`, 400},
		{"POST", "/schedules", `{"action":"none","kind":"once","time":"08:00","date":"2001-01-01","message":"x"}`, 400},
		{"POST", "/schedules", `{"action":"none","kind":"once","time":"08:00","date":"` + time.Now().AddDate(0, 0, 3).Format(time.DateOnly) + `","message":"x"}`, 200},
	} {
		if code, _ := c.call(tc.method, path+tc.path, tc.body, nil, nil); code != tc.want {
			t.Errorf("%s %s = %d, want %d", tc.path, tc.body, code, tc.want)
		}
	}
	var info groupInfoView
	c.call("GET", path, "", &info, nil)
	if !slices.Contains(info.Links, "tiktok.com") || len(info.Badwords) != 1 || len(info.Schedules) != 3 || info.Welcome.Text != "Halo <members>" {
		t.Fatalf("info = %+v", info)
	}
	if code, _ := c.call("DELETE", path+"/schedules/"+info.Schedules[0].ID, "", nil, nil); code != 200 {
		t.Fatalf("delete schedule = %d", code)
	}
	if code, _ := c.call("DELETE", "/api/v1/groups/"+c.s.auth.seal(otherGroup)+"/schedules/"+info.Schedules[1].ID, "", nil, nil); code != 404 {
		t.Fatalf("schedule of another group = %d", code)
	}
}

func TestLiveGroupActionsCheckTheGroupAgain(t *testing.T) {
	c := newPanel(t, nil).signIn()
	wa := &fakeWhatsApp{}
	d := attachDeps(t, c, withWhatsApp(wa))
	path := "/api/v1/groups/" + c.s.auth.seal(testGroup)
	member := path + "/members/" + c.s.auth.seal(testJID)
	res := c.request("GET", path+"/members", "", nil)
	if raw, _ := io.ReadAll(res.Body); strings.Contains(string(raw), strings.TrimSuffix(testJID, "@s.whatsapp.net")) || strings.Count(string(raw), `"id"`) != 3 {
		t.Fatalf("members = %s", raw)
	}
	// The bot is not an admin, so WhatsApp is never asked.
	for _, a := range []string{"kick", "promote", "demote"} {
		if code, _ := c.call("POST", member+"/"+a, "", nil, nil); code != 400 {
			t.Fatalf("%s without admin = %d", a, code)
		}
	}
	if len(wa.calls) != 0 {
		t.Fatalf("calls = %v", wa.calls)
	}
	wa.botAdmin = true
	for _, protected := range []string{ownerJID, botJID} {
		for _, a := range []string{"kick", "demote", "blacklist", "warn"} {
			if code, _ := c.call("POST", path+"/members/"+c.s.auth.seal(protected)+"/"+a, "", nil, nil); code != 400 {
				t.Fatalf("%s %s = %d", a, protected, code)
			}
		}
	}
	if code, _ := c.call("POST", member+"/kick", "", nil, nil); code != 200 || wa.calls[0] != "kick "+lidJID {
		t.Fatalf("kick = %d, %v", code, wa.calls)
	}
	if code, _ := c.call("POST", path+"/members/"+c.s.auth.seal("628777777777@s.whatsapp.net")+"/kick", "", nil, nil); code != 400 {
		t.Fatalf("stranger = %d", code)
	}
	for _, a := range []string{"warn", "warn", "unwarn", "blacklist"} {
		if code, _ := c.call("POST", member+"/"+a, "", nil, nil); code != 200 {
			t.Fatalf("%s = %d", a, code)
		}
	}
	var members []memberView
	c.call("GET", path+"/members", "", &members, nil)
	i := slices.IndexFunc(members, func(m memberView) bool { return m.Name == "Budi" })
	if members[i].Warnings != 1 || !members[i].Blacklisted {
		t.Fatalf("member = %+v", members[i])
	}
	c.call("PATCH", path+"/info", `{"what":"name","value":"Kelas B"}`, nil, nil)
	c.call("PATCH", path+"/info", `{"what":"close"}`, nil, nil)
	if !slices.Contains(wa.calls, "name Kelas B") || !slices.Contains(wa.calls, "open close") {
		t.Fatalf("calls = %v", wa.calls)
	}
	if code, _ := c.call("PATCH", path+"/info", `{"what":"name","value":"dua\nbaris"}`, nil, nil); code != 400 {
		t.Fatalf("name with a line break = %d", code)
	}
	if code, _ := c.call("POST", path+"/leave", "", nil, nil); code != 400 || slices.Contains(wa.calls, "leave "+testGroup) {
		t.Fatalf("leave without the word = %d", code)
	}
	if code, _ := c.call("POST", path+"/leave", "", nil, func(r *http.Request) { r.Header.Set(confirmHeader, "KELUAR") }); code != 200 {
		t.Fatalf("leave = %d", code)
	}
	if code, _ := c.call("DELETE", path, "", nil, func(r *http.Request) { r.Header.Set(confirmHeader, "HAPUS") }); code != 200 {
		t.Fatalf("forget = %d", code)
	}
	if f, err := d.DB.GetGroupFeatures(t.Context(), testGroup); err != nil || len(f.Blacklist) != 0 {
		t.Fatalf("after forget = %+v, %v", f, err)
	}
	if entries, err := d.DB.ListAudit(t.Context(), store.AuditQuery{Action: "group.", Target: testGroup}); err != nil || len(entries) < 8 {
		t.Fatalf("audit = %d entries, %v", len(entries), err)
	}
}
