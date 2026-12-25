package panel

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HugoSmits86/nativewebp"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"go.mau.fi/whatsmeow/proto/waE2E"
)

func TestChangeLogReadsAsSentences(t *testing.T) {
	c := newPanel(t, withConfig(t)).signIn()
	attachDeps(t, c, withWhatsApp(&fakeWhatsApp{}))
	id := c.s.auth.seal(testGroup)
	for _, body := range []string{`{"key":"antilink","value":"on"}`, `{"key":"autodownload","value":"on"}`} {
		if code, e := c.call("PATCH", "/api/v1/groups/"+id, body, nil, nil); code != 200 {
			t.Fatalf("%s = %d %s", body, code, e)
		}
	}
	var list []auditView
	c.call("GET", "/api/v1/audit", "", &list, nil)
	var all []string
	for _, e := range list {
		all = append(all, e.Changes...)
		if e.TargetID != "" && (e.Target != "Kelas <b>A</b>" || e.Link != "grup") {
			t.Fatalf("target = %+v", e)
		}
	}
	for _, want := range []string{"Antitautan: mati menjadi hapus pesannya", "Unduh Otomatis dinyalakan"} {
		if !slices.Contains(all, want) {
			t.Errorf("no %q in %q", want, all)
		}
	}
	for text, want := range map[string]string{
		`cfg.public=null|cfg.public="grup"`:                  "Mode akses publik: bawaan menjadi grup",
		`cfg.prefixes=[".","!"]|cfg.prefixes=[".","/"]`:      "Awalan perintah: ditambah /; dihapus !",
		`BannedCmdsJSON=""|BannedCmdsJSON="[\"hd\"]"`:        "Perintah yang dimatikan: ditambah hd",
		`cfg.offline.time=null|cfg.offline.time=17000000000`: "Mode offline dinyalakan",
	} {
		was, now, _ := strings.Cut(text, "|")
		if got := changeSentences(store.AuditEntry{Action: "settings", Before: was, After: now}); len(got) != 1 || got[0] != want {
			t.Errorf("%s = %q, want %q", text, got, want)
		}
	}
	if got := changeSentences(store.AuditEntry{Action: "group.settings", Before: `AntilinkMode=""`, After: `AntilinkMode="off"`}); len(got) != 0 {
		t.Fatalf("no change reads %q", got)
	}
	// A list that was cut short is shown as it is.
	if got := changeSentences(store.AuditEntry{Action: "settings", Before: `a="x`, After: `a="y…`}); got != nil {
		t.Fatalf("broken list = %q", got)
	}
}

func picture(t *testing.T, bg, fg color.Color, spot image.Rectangle) image.Image {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 200, 200))
	draw.Draw(img, img.Bounds(), image.NewUniform(bg), image.Point{}, draw.Src)
	draw.Draw(img, spot, image.NewUniform(fg), image.Point{}, draw.Src)
	return img
}

func TestStickerBulkPreviewAndTwins(t *testing.T) {
	c := newPanel(t, nil).signIn()
	d := attachDeps(t, c, withStickers(t))
	blue, white := color.NRGBA{R: 20, G: 60, B: 200, A: 255}, color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	left, right := image.Rect(10, 10, 90, 190), image.Rect(110, 10, 190, 190)
	for i, img := range []image.Image{picture(t, blue, white, left), picture(t, color.NRGBA{R: 22, G: 62, B: 198, A: 255}, white, left), picture(t, blue, white, right)} {
		var buf bytes.Buffer
		if err := nativewebp.Encode(&buf, img, nil); err != nil {
			t.Fatal(err)
		}
		if err := d.PackStore.Capture(t.Context(), testGroup, buf.Bytes()); err != nil {
			t.Fatalf("sticker %d: %v", i, err)
		}
	}
	var twins twinView
	for deadline := time.Now().Add(10 * time.Second); !twins.Ready; time.Sleep(20 * time.Millisecond) {
		if code, e := c.call("GET", "/api/v1/sticker-twins", "", &twins, nil); code != 200 || time.Now().After(deadline) {
			t.Fatalf("twins = %d %s %+v", code, e, twins)
		}
	}
	if len(twins.Groups) != 1 || len(twins.Groups[0]) != 2 || twins.Total != 4 {
		t.Fatalf("twins = %+v", twins)
	}
	hash := twins.Groups[0][0].Hash
	res := c.request("GET", "/api/v1/stickers/"+hash+"/small", "", nil)
	raw, _ := io.ReadAll(res.Body)
	if small, err := nativewebp.DecodeConfig(bytes.NewReader(raw)); err != nil || small.Width != smallSide {
		t.Fatalf("small picture = %d %+v, %v", res.StatusCode, small, err)
	}
	var done struct{ Done []string }
	body := `{"hashes":["` + hash + `","` + strings.Repeat("0", 64) + `"]}`
	if code, e := c.call("POST", "/api/v1/sticker-bulk/delete", body, &done, nil); code != 200 || !slices.Equal(done.Done, []string{hash}) {
		t.Fatalf("bulk delete = %d %s %+v", code, e, done)
	}
	if res := c.request("GET", "/api/v1/stickers/"+hash, "", nil); res.StatusCode != 404 {
		t.Fatalf("deleted sticker = %d", res.StatusCode)
	}
}

func TestStickerUpload(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not installed")
	}
	c := newPanel(t, nil).signIn()
	attachDeps(t, c, withStickers(t))
	var pic bytes.Buffer
	if err := png.Encode(&pic, picture(t, color.Black, color.White, image.Rect(5, 5, 60, 60))); err != nil {
		t.Fatal(err)
	}
	send := func(body string, out any) (int, string) {
		form := "--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"x\"\r\n\r\n" + body + "\r\n--b--\r\n"
		return c.call("POST", "/api/v1/stickers", form, out, func(r *http.Request) { r.Header.Set("Content-Type", "multipart/form-data; boundary=b") })
	}
	if code, _ := send("<html>", nil); code != 400 {
		t.Fatalf("page as sticker = %d", code)
	}
	var added struct{ Hash string }
	if code, e := send(pic.String(), &added); code != 200 || c.request("GET", "/api/v1/stickers/"+added.Hash, "", nil).StatusCode != 200 {
		t.Fatalf("upload = %d %s", code, e)
	}
}

func TestUsersNoteAndBulk(t *testing.T) {
	c := newPanel(t, nil).signIn()
	attachDeps(t, c, nil)
	seedUsers(t, c)
	id, owner := c.s.auth.seal(testJID), c.s.auth.seal(ownerJID)
	if code, _ := c.call("PUT", "/api/v1/users/"+id+"/note", `{"note":" bayar tiap tanggal 5 "}`, nil, nil); code != 200 {
		t.Fatalf("note = %d", code)
	}
	var res []bulkResult
	c.call("POST", "/api/v1/users/bulk", `{"ids":["`+id+`","`+owner+`","ngawur"],"plan":"pro","days":2}`, &res, nil)
	if len(res) != 3 || !res[0].OK || res[1].OK || res[2].OK {
		t.Fatalf("bulk plan = %+v", res)
	}
	// The same user twice gets the credit once.
	c.call("POST", "/api/v1/users/bulk", `{"ids":["`+id+`","`+id+`"],"amount":25,"reason":"bonus"}`, &res, nil)
	var u userDetail
	c.call("GET", "/api/v1/users/"+id, "", &u, nil)
	if len(res) != 1 || u.Credits != 125 || u.Plan != "Pro" || u.Note != "bayar tiap tanggal 5" || time.Until(time.UnixMilli(u.PlanEnds)) < 47*time.Hour {
		t.Fatalf("user = %+v, results %+v", u, res)
	}
	var page struct{ Total int64 }
	if c.call("GET", "/api/v1/users?show=ending", "", &page, nil); page.Total != 1 {
		t.Fatalf("ending = %d", page.Total)
	}
	for _, bad := range []string{`{"ids":[],"plan":"pro"}`, `{"ids":["` + id + `"]}`, `{"ids":["` + id + `"],"plan":"pro","amount":5,"reason":"x"}`, `{"ids":["` + id + `"],"amount":-5,"reason":"x"}`} {
		if code, _ := c.call("POST", "/api/v1/users/bulk", bad, nil, nil); code != 400 {
			t.Errorf("%s = %d", bad, code)
		}
	}
	var changes []auditView
	ends := time.UnixMilli(u.PlanEnds).In(store.WIB).Format("02/01/2006 15.04")
	if c.call("GET", "/api/v1/audit?action=user.plan", "", &changes, nil); len(changes) != 1 || !strings.HasSuffix(changes[0].Changes[0], "menjadi Pro sampai "+ends+" WIB") {
		t.Fatalf("plan change = %+v, want %s", changes, ends)
	}
	c.call("POST", "/api/v1/users/"+id+"/ban", `{"hours":24}`, nil, nil)
	if c.call("GET", "/api/v1/audit?action=user.ban", "", &changes, nil); len(changes) != 1 || strings.Contains(changes[0].After, "*") {
		t.Fatalf("ban = %+v", changes)
	}
	list, err := c.s.opts.DB.ListAudit(t.Context(), store.AuditQuery{Action: "user.note"})
	if raw, _ := json.Marshal(list); err != nil || len(list) != 1 || strings.Contains(string(raw), "bayar") {
		t.Fatalf("the log holds the note: %s, %v", raw, err)
	}
}

func TestCopyGroupLeavesThePeopleOut(t *testing.T) {
	c := newPanel(t, withConfig(t)).signIn()
	d := attachDeps(t, c, withWhatsApp(&fakeWhatsApp{}))
	ctx := t.Context()
	if err := d.DB.SetGroupFeature(ctx, testGroup, func(f *store.GroupFeatures) {
		f.Mute, f.Blacklist, f.Badwords = true, []string{testJID}, []string{"kasar"}
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.DB.SetGroupFeature(ctx, otherGroup, func(f *store.GroupFeatures) { f.Links = []string{"tetap.example"} }); err != nil {
		t.Fatal(err)
	}
	from, to := c.s.auth.seal(testGroup), c.s.auth.seal(otherGroup)
	copyTo := func(parts, target string) (int, []bulkResult) {
		var res []bulkResult
		code, _ := c.call("POST", "/api/v1/groups/copy", `{"from":"`+from+`","ids":["`+target+`"],"parts":[`+parts+`]}`, &res, nil)
		return code, res
	}
	if code, res := copyTo(`"features"`, to); code != 200 || !res[0].OK {
		t.Fatalf("copy = %d %+v", code, res)
	}
	got, err := d.DB.GetGroupFeatures(ctx, otherGroup)
	if err != nil || !got.Mute || len(got.Blacklist) != 0 || len(got.Badwords) != 0 || !slices.Equal(got.Links, []string{"tetap.example"}) {
		t.Fatalf("features = %+v, %v", got, err)
	}
	if _, res := copyTo(`"words"`, to); !res[0].OK {
		t.Fatalf("words = %+v", res)
	}
	if got, err = d.DB.GetGroupFeatures(ctx, otherGroup); err != nil || !slices.Equal(got.Badwords, []string{"kasar"}) || len(got.Links) != 0 {
		t.Fatalf("words = %+v, %v", got, err)
	}
	for _, bad := range [][2]string{{`"blacklist"`, to}, {``, to}, {`"features"`, from}} {
		if _, res := copyTo(bad[0], bad[1]); len(res) != 1 || res[0].OK {
			t.Errorf("%v = %+v", bad, res)
		}
	}
}

func TestScheduledBroadcastGoesOutOnceAndNeverLate(t *testing.T) {
	c := newPanel(t, func(o *Options) {
		withConfig(t)(o)
		o.WhatsAppState = func() string { return "connected" }
	}).signIn()
	f := &fakeSender{sent: map[string]*waE2E.Message{}}
	attachDeps(t, c, withBroadcasts(t, f))
	db, a := c.s.opts.DB, c.s.auth.seal(testGroup)
	at := time.Now().Add(2 * time.Hour)
	save := func(sendAt int64) (int, string) {
		raw, _ := json.Marshal(map[string]any{"name": "Pagi", "text": "Halo", "targets": []string{a}, "sendAt": sendAt})
		var out struct{ ID string }
		code, _ := c.call("POST", "/api/v1/broadcast-plans", string(raw), &out, nil)
		return code, out.ID
	}
	if code, _ := save(time.Now().Add(-time.Hour).UnixMilli()); code != 400 {
		t.Fatalf("time in the past = %d", code)
	}
	code, first := save(at.UnixMilli())
	if code != 200 {
		t.Fatalf("schedule = %d", code)
	}
	_, late := save(at.UnixMilli())
	due := func(now time.Time) {
		t.Helper()
		if err := c.s.sendDue(t.Context(), now); err != nil {
			t.Fatal(err)
		}
	}
	status := func(id string) store.BroadcastPlan {
		t.Helper()
		p, err := db.GetBroadcastPlan(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if due(time.Now()); status(first).Status != store.PlanScheduled {
		t.Fatal("sent before its time")
	}
	if err := db.DeleteBroadcastPlan(t.Context(), late); err != nil {
		t.Fatal(err)
	}
	due(at.Add(time.Minute))
	due(at.Add(2 * time.Minute))
	c.s.wg.Wait()
	if p := status(first); p.Status != store.PlanSent || p.RunID == "" || f.sent[testGroup] == nil {
		t.Fatalf("plan = %+v, sent %v", p, f.sent)
	}
	runs, err := db.ListBroadcastRuns(t.Context(), 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
	_, late = save(at.UnixMilli())
	if due(at.Add(planLate + time.Minute)); status(late).Status != store.PlanMissed || len(f.sent) != 1 {
		t.Fatalf("late plan = %+v", status(late))
	}
}

func TestReportAgendaAndExport(t *testing.T) {
	c := newPanel(t, withConfig(t)).signIn()
	attachDeps(t, c, withWhatsApp(&fakeWhatsApp{}))
	seedUsers(t, c)
	c.s.stats.Add(store.MetricCommand, "hd", false, 100)
	c.s.stats.Add(store.MetricCommand, "hd", true, 300)
	var rep report
	if code, e := c.call("GET", "/api/v1/report?days=30", "", &rep, nil); code != 200 || len(rep.Days) != 30 || rep.Days[29].Commands != 2 || rep.Days[29].Failed != 1 || rep.Commands[0].Average != 200 {
		t.Fatalf("report = %d %s %+v", code, e, rep)
	}
	res := c.request("GET", "/api/v1/report.csv?days=7", "", nil)
	raw, _ := io.ReadAll(res.Body)
	rows, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
	if err != nil || len(rows) < 15 || strings.Contains(string(raw), "6281200000001") {
		t.Fatalf("csv = %v, %s", err, raw)
	}

	when := time.Now().Add(24 * time.Hour)
	s := store.GroupSchedule{ScheduleID: "s1", GroupJID: testGroup, Action: "open", Kind: "daily", TimeHHMM: "07:00", TimeZone: "Asia/Jakarta", NextRunAt: when.UnixMilli(), Status: "pending"}
	if err := c.s.opts.DB.UpsertGroupSchedule(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	var agenda struct {
		Schedules []agendaSchedule
		Reminders []agendaReminder
	}
	path := "/api/v1/groups/" + c.s.auth.seal(testGroup) + "/schedules/s1/"
	for _, step := range []string{"pause", "resume"} {
		if code, e := c.call("POST", path+step, "", nil, nil); code != 200 {
			t.Fatalf("%s = %d %s", step, code, e)
		}
		if c.call("GET", "/api/v1/agenda", "", &agenda, nil); len(agenda.Schedules) != 1 || agenda.Schedules[0].Paused != (step == "pause") {
			t.Fatalf("after %s: %+v", step, agenda)
		}
	}
}

func TestAlertsWaitAndDoNotRepeat(t *testing.T) {
	state, fail := "connected", false
	var told []string
	c := newPanel(t, func(o *Options) {
		withConfig(t)(o)
		o.WhatsAppState = func() string { return state }
		o.TellOwner = func(_ context.Context, text string) error {
			told = append(told, text)
			if fail {
				return errors.New("offline")
			}
			return nil
		}
	})
	attachDeps(t, c, withWhatsApp(&fakeWhatsApp{}))
	a, now := &alerts{}, time.Now()
	check := func(want int) {
		t.Helper()
		now = now.Add(time.Minute)
		if err := c.s.checkAlerts(t.Context(), a, now); err != nil || len(told) != want {
			t.Fatalf("told %q, %v, want %d", told, err, want)
		}
	}
	for range 5 {
		c.s.stats.Add(store.MetricService, "rhinapi", true, 10)
	}
	check(0) // one look is not enough
	check(1)
	check(1)
	if !strings.Contains(told[0], "RhinAPI gagal 5 dari 5") {
		t.Fatalf("told %q", told[0])
	}
	a = &alerts{} // a restart does not tell it again
	check(1)
	check(1)
	state = "disconnected"
	check(1)
	now = now.Add(10 * time.Minute)
	state = "connected"
	if check(2); !strings.Contains(told[1], "sempat putus 11 menit") {
		t.Fatalf("told %q", told[1])
	}
	off := false
	if err := c.s.opts.Config.Update(func(fc *config.FileConfig) error { fc.Cfg.OwnerAlerts = &off; return nil }); err != nil {
		t.Fatal(err)
	}
	if c.s.alertsOn() {
		t.Fatal("switched off but still on")
	}
}

func TestStickerChoicesFollowTheFilter(t *testing.T) {
	c := newPanel(t, nil).signIn()
	attachDeps(t, c, withStickers(t))
	var all, off map[string]bool
	if code, e := c.call("GET", "/api/v1/sticker-choices", "", &all, nil); code != 200 || len(all) == 0 {
		t.Fatalf("all = %d %s, %d", code, e, len(all))
	}
	for hash := range all {
		c.call("POST", "/api/v1/sticker-bulk/off", `{"hashes":["`+hash+`"]}`, nil, nil)
		if c.call("GET", "/api/v1/sticker-choices?kind=off", "", &off, nil); len(off) != 1 || !off[hash] {
			t.Fatalf("off = %v", off)
		}
		break
	}
	if code, _ := c.call("GET", "/api/v1/sticker-choices?kind=lain", "", nil, nil); code != 400 {
		t.Fatalf("unknown filter = %d", code)
	}
}

func TestPriceAndServerSettingChanges(t *testing.T) {
	t.Cleanup(func() { credits.SetPrices(nil) })
	c := newPanel(t, withConfig(t)).signIn()
	reg := dispatch.NewRegistry()
	for _, name := range []string{"txt2img", "menu"} {
		if err := reg.Register(dispatch.RouteSpec{Name: name, Handler: func(context.Context, *dispatch.CommandContext) error { return nil }}); err != nil {
			t.Fatal(err)
		}
	}
	d := &commands.Deps{DB: c.s.opts.DB, Config: c.s.opts.Config, Router: reg.Freeze()}
	c.s.Attach(Runtime{Deps: d})
	d.Config.SetOnChange(func(_ string, _, after *config.FileConfig) { credits.SetPrices(after.Cfg.Prices) })
	for body, want := range map[string]int{
		`{"kind":"command","key":"menu","cost":3}`:               400,
		`{"kind":"command","key":"txt2img","cost":-1}`:           400,
		`{"kind":"command","key":"tidakada","cost":1}`:           404,
		`{"kind":"plan","key":"owner","limit":5}`:                404,
		`{"kind":"plan","key":"lite","limit":0,"price":1}`:       400,
		`{"kind":"lain","key":"lite"}`:                           404,
		`{"kind":"command","key":"txt2img","cost":50}`:           200,
		`{"kind":"plan","key":"lite","limit":300,"price":12000}`: 200,
	} {
		if code, e := c.call("PUT", "/api/v1/prices", body, nil, nil); code != want {
			t.Fatalf("%s = %d %s, want %d", body, code, e, want)
		}
	}
	if credits.CommandCost("txt2img").Cost != 50 || credits.CurrentPlans()["lite"].CreditLimit != 300 {
		t.Fatal("the new prices are not in use")
	}
	if c.call("PUT", "/api/v1/prices", `{"kind":"command","key":"txt2img","reset":true}`, nil, nil); credits.CommandCost("txt2img").Cost != 35 {
		t.Fatal("the built-in price did not come back")
	}
	list, _ := c.s.opts.DB.ListAudit(t.Context(), store.AuditQuery{Action: "price.change"})
	if len(list) == 0 || list[0].Target != ".txt2img" || list[0].Before != "50 kredit" || list[0].After != "35 kredit" {
		t.Fatalf("log = %+v", list)
	}

	if code, e := c.call("PUT", "/api/v1/env/AI_MAX_TOKENS", `{"value":"8000"}`, nil, nil); code != 200 {
		t.Fatalf("setting = %d %s", code, e)
	}
	for name, value := range map[string]string{"PANEL_PASSWORD": "abc", "AI_MAX_TOKENS": "banyak"} {
		if code, _ := c.call("PUT", "/api/v1/env/"+name, `{"value":"`+value+`"}`, nil, nil); code != 400 {
			t.Fatalf("%s = %d", name, code)
		}
	}
	var env []config.EnvSetting
	c.call("GET", "/api/v1/env", "", &env, nil)
	i := slices.IndexFunc(env, func(e config.EnvSetting) bool { return e.Name == "AI_MAX_TOKENS" })
	if !env[i].Waiting || env[i].Own != "8000" {
		t.Fatalf("setting = %+v", env[i])
	}
}
