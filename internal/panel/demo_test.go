package panel

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/HugoSmits86/nativewebp"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/health"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// TestDemoServer serves the built panel with invented data for a look in a
// browser: PANEL_DEMO=10m go test -run TestDemoServer -timeout 0 ./internal/panel
// The password is the test password in panel_test.go.
func TestDemoServer(t *testing.T) {
	length, err := time.ParseDuration(os.Getenv("PANEL_DEMO"))
	if err != nil {
		t.Skip("set PANEL_DEMO to a duration to serve the demo")
	}
	logs := NewLogRing()
	c := newPanel(t, func(o *Options) {
		withConfig(t)(o)
		o.Env.ToolBinDir = filepath.Join(o.Root, ".bin")
		o.Session = func() Session { return &fakeSession{code: "DEMO-1234", qr: "contoh QR, bukan kode asli"} }
		o.Restart = func() {}
		o.Logs = logs
		o.WhatsAppState = func() string { return "connected" }
		o.Queues = func() []health.QueueStatus {
			return []health.QueueStatus{{Name: "yt-dlp", Active: 2, Queued: 41, Max: 50, NearCapacity: true}, {Name: "gallery-dl", Max: 50}}
		}
	})
	c.s.opts.Logger = logs.Tee(c.s.opts.Logger, "info")
	demoData(t, c.s)
	go func() {
		names := []string{"hd", "brat", "play", "sticker", "tiktok", "menu"}
		for i := 0; ; i++ {
			res := dispatch.ResultOK
			if i%5 == 0 {
				res = dispatch.ResultFailed
				c.s.opts.Logger.Warn("provider_failed", "cmd", names[i%len(names)], "err", "timeout")
			}
			c.s.stats.Command(dispatch.Observation{Command: names[i%len(names)], Result: res, Group: i%2 == 0, Elapsed: time.Duration(i%40+1) * 350 * time.Millisecond})
			c.s.opts.Logger.Info("command_latency", "cmd", names[i%len(names)], "elapsed_ms", i*7)
			time.Sleep(time.Duration(min(i*50, 4000)) * time.Millisecond)
		}
	}()
	// Stands in for Tailscale Serve.
	srv := &http.Server{Addr: "127.0.0.1:4180", ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = testHost
		r.Header.Set(userHeader, testUser)
		c.s.Handler().ServeHTTP(w, r)
	})}
	time.AfterFunc(length, func() { _ = srv.Close() })
	t.Log(srv.ListenAndServe())
}

func demoData(t *testing.T, s *Server) {
	t.Helper()
	lanes := func() []health.QueueStatus {
		return []health.QueueStatus{{Name: "control", Max: 64}, {Name: "ordinary", Queued: 2, Max: 16}, {Name: "heavy", Queued: 16, Max: 16, Saturated: true, NearCapacity: true}, {Name: "ai", Active: 1, Queued: 3, Max: 32}}
	}
	c := &client{t: t, s: s}
	deps := &commands.Deps{DB: s.opts.DB, Config: s.opts.Config, Env: &config.Env{AuthDir: s.path(".auth"), PanelEnabled: true}, OwnerCheck: func(jid, _ string) bool { return jid == ownerJID }, BotJID: botJID}
	withStickers(t)(deps)
	sender := &fakeSender{sent: map[string]*waE2E.Message{}}
	deps.GroupLister, deps.GroupsTransport = demoGroups{&fakeWhatsApp{botAdmin: true}}, &fakeWhatsApp{botAdmin: true}
	deps.Media, deps.PrepareMedia, deps.OnBroadcast = sender, sender.prepare, s.BroadcastMoved
	reg := dispatch.NewRegistry()
	if err := commands.RegisterAll(reg, deps); err != nil {
		t.Fatal(err)
	}
	deps.Router = reg.Freeze()
	send := func(_ context.Context, m ChatSend) error {
		quote := ""
		if m.Quote != nil {
			quote = m.Quote.ID
		}
		s.Heard(m.Chat, ChatMessage{ID: newID("x"), Quote: quote, Mine: true, Name: "Bot", Kind: map[bool]string{true: "image", false: "text"}[len(m.Media) > 0], Text: m.Text, At: time.Now()})
		return nil
	}
	s.Attach(Runtime{Deps: deps, Lanes: lanes, Tools: fakeTools{}, Send: send, Older: func(ctx context.Context, chat string, first ChatMessage) error {
		time.AfterFunc(3*time.Second, func() {
			_, err := s.HeardOlder(context.WithoutCancel(ctx), chat, []ChatMessage{{ID: newID("p"), Name: "Sari", Kind: "text", Text: "pesan lama dari HP", At: first.At.Add(-time.Hour)}})
			t.Log("older", err)
		})
		return nil
	}})
	s.opts.Config.SetOnChange(func(_ string, _, after *config.FileConfig) { credits.SetPrices(after.Cfg.Prices) })
	var drawing bytes.Buffer
	if err := png.Encode(&drawing, image.NewNRGBA(image.Rect(0, 0, 480, 300))); err != nil {
		t.Fatal(err)
	}
	deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) { return drawing.Bytes(), "", nil }
	note, err := proto.Marshal(&waE2E.Message{ImageMessage: &waE2E.ImageMessage{DirectPath: proto.String("/v/a")}})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 400 {
		chat := []string{testJID, "120363000000000001@g.us", "120363000000000002@g.us", "6281234007919@s.whatsapp.net"}[i%4]
		s.Heard(chat, ChatMessage{ID: fmt.Sprint("d", i), Sender: testJID, Name: []string{"Sari", "Dewi Lestari", "Agus"}[i%3], Quote: map[bool]string{true: fmt.Sprint("d", i-8)}[i%9 == 0], Mine: i%5 == 4, Kind: []string{"text", "text", "image", "text", "view_once", "text", "sticker"}[i%7],
			Text: []string{"halo bot", "tolong bikinin stiker dari foto ini ya, yang tulisannya di bawah", "", "ok makasih\nnanti gue coba lagi", "", "https://contoh.example/alamat-yang-panjang-sekali-tanpa-spasi-supaya-kelihatan-terpotong-atau-tidak", ""}[i%7], At: time.Now().Add(time.Duration(i-400) * 20 * time.Minute), Media: map[bool][]byte{true: note}[i%7 == 2 || i%7 == 6]})
	}
	seedUsers(t, c)
	demoContent(t, s, deps)
	for i := range 60 {
		jid := fmt.Sprintf("62812%08d@s.whatsapp.net", 34000000+i*7919)
		if _, err := s.opts.DB.GetOrCreateProfile(t.Context(), jid, []string{"Sari", "Dewi Lestari", "Agus", "Rina", "Nama yang sangat panjang sekali sampai tidak muat"}[i%5]); err != nil {
			t.Fatal(err)
		}
		if _, err := s.opts.DB.ReserveCredits(t.Context(), store.ReserveRequest{JID: jid, Command: []string{"hd", "play", "brat"}[i%3], Cost: int64(i%4 + 1)}); err != nil {
			t.Log(err)
		}
	}
	demoHistory(t, s)
}

// demoHistory fills the charts, the agenda and the saved broadcasts.
func demoHistory(t *testing.T, s *Server) {
	t.Helper()
	db, ctx, now := s.opts.DB, t.Context(), time.Now()
	check := func(err error) {
		if err != nil {
			t.Helper()
			t.Fatal(err)
		}
	}
	check(db.SetPlanUntil(ctx, testJID, "pro", now.Add(50*time.Hour).UnixMilli()))
	check(db.SetUserNote(ctx, testJID, "Bayar tiap tanggal 5.\nMinta diingatkan sehari sebelumnya."))
	check(db.WriteTx(ctx, func(tx *sql.Tx) error {
		for d := range 90 {
			day := store.WIBDay(now.AddDate(0, 0, -d))
			for i, name := range []string{"hd", "brat", "play", "sticker", "tiktok"} {
				if _, err := tx.Exec(`INSERT OR REPLACE INTO daily_metrics (day, kind, name, count, failed, total_ms) VALUES (?, 'command', ?, ?, ?, ?)`, day, name, 20+(d*7+i*13)%60, (d+i)%5, 90000*(i+1)); err != nil {
					return err
				}
			}
			for g := range 4 {
				for h := range 24 {
					if _, err := tx.Exec(`INSERT INTO group_hours (group_jid, day, hour, msg_count) VALUES (?, ?, ?, ?)`, fmt.Sprintf("1203630000000%05d@g.us", g+1), day, h, max(0, 30-(h-20)*(h-20)/2+(d+g)%9)); err != nil {
						return err
					}
				}
			}
		}
		_, err := tx.Exec(`UPDATE credit_transactions SET status = 'committed', daily_used = cost`)
		return err
	}))
	for i := range 2000 {
		check(db.AddHealthSample(ctx, store.HealthSample{At: now.Add(-time.Duration(i) * 5 * time.Minute).UnixMilli(), Memory: int64(180+(i*7)%90) << 20, DiskFree: int64(12000+i) << 20, Waiting: int64(max(0, i%37-28)), Online: i%180 > 2}))
	}
	for i, action := range []string{"open", "close", "none"} {
		check(db.UpsertGroupSchedule(ctx, store.GroupSchedule{ScheduleID: fmt.Sprint("s", i), GroupJID: fmt.Sprintf("1203630000000%05d@g.us", i+1), Action: action, Kind: "daily", TimeHHMM: fmt.Sprintf("0%d:00", i+5), TimeZone: "Asia/Jakarta", Message: "Selamat pagi", NextRunAt: now.Add(time.Duration(i+1) * time.Hour).UnixMilli(), Status: "pending"}))
	}
	for i := range 8 {
		_, err := db.CreateReminder(ctx, store.CreateReminderInput{OwnerJID: testJID, ChatJID: testJID, SourceChatJID: testJID, Text: "isi rahasia", TimeZone: "Asia/Jakarta", DueAt: now.Add(time.Duration(i+1) * 7 * time.Hour).UnixMilli()}, now.UnixMilli())
		check(err)
	}
	for _, p := range []store.BroadcastPlan{
		{ID: "p1", Name: "Promo akhir tahun", Status: store.PlanScheduled, SendAt: now.Add(5 * time.Hour).UnixMilli(), Text: "Promo akhir tahun dimulai"},
		{ID: "p2", Name: "Draf libur", Status: store.PlanDraft, Text: "Bot libur"},
		{ID: "p3", Name: "Info kemarin", Status: store.PlanMissed, Problem: "Bot atau WhatsApp tidak siap waktu jadwalnya, jadi tidak dikirim.", Text: "Info"},
		{ID: "p4", Name: "Pengumuman", Status: store.PlanSent, RunID: "contoh0", Text: "Halo semua"},
	} {
		p.Mode, p.Targets = "chat", []string{"120363000000000001@g.us", "120363000000000002@g.us"}
		check(db.SaveBroadcastPlan(ctx, p))
	}
	check(db.SaveTargetList(ctx, store.TargetList{ID: "l1", Name: "Grup jualan", Targets: []string{"120363000000000003@g.us", "120363000000000009@g.us"}}))
	for i := range 12 {
		s.stats.Add(store.MetricService, []string{"rhinai", "rhinapi"}[i%2], i%2 == 1, int64(400+i*90))
	}
}

// demoGroups lists enough groups to scroll.
type demoGroups struct{ *fakeWhatsApp }

func (demoGroups) ListGroups(context.Context) ([]commands.GroupSummary, error) {
	var out []commands.GroupSummary
	for i := range 64 {
		name := []string{"Kelas Pemrograman", "Arisan RT 05", "Jual Beli Gadget", "Futsal Kamis", "Grup dengan nama yang panjang sekali supaya kelihatan kalau terpotong", "Komik & Anime"}[i%6]
		out = append(out, commands.GroupSummary{JID: fmt.Sprintf("1203630000000%05d@g.us", i+1), Subject: fmt.Sprintf("%s %d", name, i/6+1), Members: 8 + i*13%900, IsBotAdmin: i%3 != 0})
	}
	return out, nil
}

func demoContent(t *testing.T, s *Server, d *commands.Deps) {
	t.Helper()
	check := func(err error) {
		if err != nil {
			t.Helper()
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	for i := range 150 {
		var buf bytes.Buffer
		check(nativewebp.Encode(&buf, variantPicture(i), nil))
		check(d.PackStore.Capture(ctx, testGroup, buf.Bytes()))
	}
	for i := range 6 {
		group := fmt.Sprintf("1203630000000%05d@g.us", i+1)
		_, err := d.AddTextResponse(ctx, group, []string{"assalamualaikum", "jadwal", "harga berapa", "link grup", "admin mana", "halo"}[i], "Balasan contoh yang cukup panjang supaya kelihatan bagaimana teksnya dipotong kalau lebih dari dua baris di layar kecil. Isi ini hanya contoh.")
		check(err)
		for j := range 8 {
			check(s.opts.DB.AppendAIMessage(ctx, group, testJID, []string{"user", "assistant"}[j%2], "Pesan contoh <b>bukan HTML</b> nomor "+itoa(uint64(j)), 40))
		}
	}
	_, err := s.opts.DB.AddBadwords(ctx, []string{"contoh", "kata", "terlarang", "panjangsekalikatanya"})
	check(err)
	check(s.opts.DB.AppendAudioURL(ctx, store.WelcomeAudioList, "https://example.com/audio/selamat-datang.mp3"))
	check(d.AddOwnerContact(store.OriginPanel, "Admin Bot", "6280000001234"))
	check(d.ChangeGroupLinks(store.OriginPanel, "https://chat.whatsapp.com/ContohTautanGrupSaja12", true))
	for i, status := range []string{store.BroadcastDone, store.BroadcastStopped, store.BroadcastDone} {
		run := store.BroadcastRun{ID: fmt.Sprint("contoh", i), Origin: []string{store.OriginPanel, store.OriginWhatsApp, store.OriginPanel}[i], Mode: "chat", Kind: []string{"text", "image", "video"}[i]}
		var targets []store.BroadcastTarget
		for j := range 5 {
			targets = append(targets, store.BroadcastTarget{JID: fmt.Sprint(j, "@g.us"), Subject: fmt.Sprint("Grup ", j+1)})
		}
		check(s.opts.DB.CreateBroadcastRun(ctx, run, targets))
		for j, st := range []string{store.TargetSent, store.TargetSent, store.TargetFailed, store.TargetUnknown, store.TargetSent}[:5-2*(i%2)] {
			check(s.opts.DB.SetBroadcastTarget(ctx, run.ID, targets[j].JID, st))
		}
		check(s.opts.DB.FinishBroadcastRun(ctx, run.ID, status))
	}
	for site, n := range map[string]int{"tiktok": 40, "instagram": 22, "youtube": 13, "x": 4} {
		for i := range n {
			s.stats.Add(store.MetricDownload, site, i%7 == 0 || (site == "x" && i%2 == 0), int64(900+i*130))
		}
	}
	for i := range 6 {
		write(t, s.path(fmt.Sprintf(".backups/update-2026120%dT120000Z/files.tar.gz", i+1)), 3<<20, time.Duration(20-i)*24*time.Hour)
	}
	write(t, s.path(".tmp/rhin-dl-contoh/video.mp4"), 2<<20, 3*24*time.Hour)
	write(t, s.path(".auth/app-data.sqlite"), 5<<20, 0)
	write(t, s.path(".bin/yt-dlp"), 1<<20, 48*time.Hour)
	write(t, s.path("misteri/apa.bin"), 1<<10, 0)
	write(t, s.path("config.json"), 900, 0)
	check(os.MkdirAll(s.path(".cookies"), 0o700))
	row := ".instagram.com\tTRUE\t/\tTRUE\t0\tcontoh\tcontoh\n"
	check(os.WriteFile(s.path(".cookies/instagram-cookies.txt"), []byte(row+row), 0o600))
	old := time.Now().Add(-41 * 24 * time.Hour)
	check(os.Chtimes(s.path(".cookies/instagram-cookies.txt"), old, old))
}

// variantPicture draws a dot whose colour and size differ per i.
func variantPicture(i int) image.Image {
	img := image.NewNRGBA(image.Rect(0, 0, 96, 96))
	c := color.NRGBA{R: uint8(60 + i*37), G: uint8(90 + i*53), B: uint8(120 + i*71), A: 255}
	img.SetNRGBA(0, 0, color.NRGBA{R: uint8(i), G: uint8(i >> 8), A: 255})
	for y := range 96 {
		for x := range 96 {
			if dx, dy := x-48, y-48; dx*dx+dy*dy < (26+i%20)*(26+i%20) {
				img.SetNRGBA(x, y, c)
			}
		}
	}
	return img
}
