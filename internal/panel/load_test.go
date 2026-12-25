package panel

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/HugoSmits86/nativewebp"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// Limits from section 11 of plans/WEBUI-PRD.md.
const (
	idleMemory = 5 << 20
	usedMemory = 20 << 20
	slowest95  = 200 * time.Millisecond
)

// heapLive is what stays after a collection; heapNow also counts garbage.
func heapLive() int64 {
	runtime.GC()
	runtime.GC()
	return heapNow()
}

func heapNow() int64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapInuse + m.StackInuse)
}

// seedChats fills the chat log as 90 busy days would.
func seedChats(t *testing.T, s *Server) {
	t.Helper()
	log, err := store.OpenChatLog(t.Context(), s.path("data/chats/chats.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	s.opts.Chats = log
	start := time.Now()
	const kept = 40_000
	for i := range kept {
		m := ChatMessage{ID: fmt.Sprint(i), Name: "Sari", Kind: "text", Text: "pesan biasa di grup yang panjangnya kira-kira segini saja", At: start}
		if _, err := log.Add(t.Context(), fmt.Sprintf("1203630000%08d@g.us", i%300+1), m); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("chat log: %v for one message", time.Since(start)/kept)
}

// TestLoadLimits measures the panel against its limits with data the size of
// the real bot: PANEL_LOAD=1 GOMAXPROCS=2 go test -run TestLoadLimits -v ./internal/panel
func TestLoadLimits(t *testing.T) {
	if os.Getenv("PANEL_LOAD") == "" {
		t.Skip("set PANEL_LOAD=1 to measure")
	}
	var before int64
	deps := &commands.Deps{OwnerCheck: func(jid, _ string) bool { return jid == ownerJID }, BotJID: botJID,
		GroupLister: demoGroups{&fakeWhatsApp{botAdmin: true}}, GroupsTransport: &fakeWhatsApp{botAdmin: true}}
	c := newPanel(t, func(o *Options) {
		withConfig(t)(o)
		deps.DB, deps.Config, deps.Env = o.DB, o.Config, &config.Env{AuthDir: o.Root}
		withStickers(t)(deps)
		seedLoad(t, o.DB, deps)
		reg := dispatch.NewRegistry()
		if err := commands.RegisterAll(reg, deps); err != nil {
			t.Fatal(err)
		}
		deps.Router = reg.Freeze()
		before = heapLive()
	})
	c.s.Attach(Runtime{Deps: deps, Tools: fakeTools{}})
	seedChats(t, c.s)
	idle := heapLive() - before
	c.signIn()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = testHost // stands in for Tailscale Serve
		r.Header.Set(userHeader, testUser)
		c.s.Handler().ServeHTTP(w, r)
	}))
	defer srv.Close()
	get := func(ctx context.Context, path string) (*http.Response, error) {
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1"+path, nil)
		if err != nil {
			return nil, err
		}
		r.AddCookie(c.cookie)
		return http.DefaultClient.Do(r)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	for range 3 { // the most open pages allowed
		res, err := get(ctx, "/events")
		if err != nil || res.StatusCode != 200 {
			t.Fatalf("stream = %v, %v", res, err)
		}
		defer func() { _ = res.Body.Close() }()
		go func() { _, _ = io.Copy(io.Discard, res.Body) }()
	}
	peak := int64(0)
	user, group := c.s.auth.seal(testJID), c.s.auth.seal("120363000000000001@g.us")
	for _, path := range []string{"/overview", "/users", "/users?q=sari", "/users/" + user, "/transactions", "/groups", "/groups/" + group,
		"/commands", "/settings", "/stickers", "/answers", "/broadcasts", "/audit", "/logs", "/queues", "/about", "/ai", "/ai/chats", "/storage", "/downloads", "/env",
		"/report?days=90", "/agenda", "/health-history?hours=720", "/broadcast-plans", "/inbox", "/inbox?text=tidak+ada", "/inbox/" + c.s.auth.seal("120363000000000001@g.us"), "/pricing", "/sticker-choices"} {
		took := make([]time.Duration, 60)
		var wg sync.WaitGroup
		for worker := range 3 {
			wg.Go(func() {
				for i := worker; i < len(took); i += 3 {
					start := time.Now()
					res, err := get(ctx, path)
					if err != nil {
						t.Error(err)
						return
					}
					if _, err = io.Copy(io.Discard, res.Body); err != nil || res.StatusCode != 200 {
						t.Errorf("%s = %d, %v", path, res.StatusCode, err)
					}
					_ = res.Body.Close()
					took[i] = time.Since(start)
					if worker == 0 {
						peak = max(peak, heapNow()-before)
					}
				}
			})
		}
		wg.Wait()
		slices.Sort(took)
		p95 := took[len(took)*95/100]
		t.Logf("%-28.28s median %-10s p95 %s", path, took[len(took)/2].Round(10*time.Microsecond), p95.Round(10*time.Microsecond))
		if p95 > slowest95 {
			t.Errorf("%s is too slow: %s", path, p95)
		}
	}
	t.Logf("memory: idle %+.1f MB, in use %+.1f MB at most (garbage included), %+.1f MB kept", float64(idle)/(1<<20), float64(peak)/(1<<20), float64(heapLive()-before)/(1<<20))
	if idle > idleMemory || peak > usedMemory {
		t.Error("over the memory limit")
	}
}

func seedLoad(t *testing.T, db *store.DB, d *commands.Deps) {
	t.Helper()
	check := func(err error) {
		if err != nil {
			t.Helper()
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	for i := range 2000 {
		jid := fmt.Sprintf("62812%08d@s.whatsapp.net", i)
		if i == 0 {
			jid = testJID
		}
		_, err := db.GetOrCreateProfile(ctx, jid, []string{"Sari", "Dewi", "Agus", "Rina"}[i%4])
		check(err)
		_, err = db.ReserveCredits(ctx, store.ReserveRequest{JID: jid, Command: []string{"hd", "play", "brat"}[i%3], Cost: 1})
		check(err)
		check(db.AppendAIMessage(ctx, fmt.Sprintf("1203630000000%05d@g.us", i%60+1), jid, "user", "contoh", 40))
		check(db.AppendAudit(ctx, store.AuditEntry{Origin: store.OriginPanel, Action: "settings", Target: "contoh", After: "contoh"}))
	}
	for i := range 760 {
		var buf bytes.Buffer
		check(nativewebp.Encode(&buf, variantPicture(i), nil))
		check(d.PackStore.Capture(ctx, testGroup, buf.Bytes()))
	}
	// 90 days of 60 groups, and a month of health samples.
	check(db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < 60 * 90 * 24 - 1)
			INSERT INTO group_hours SELECT printf('1203630000000%05d@g.us', i / 2160 + 1), date('now', '+7 hours', -(i % 2160 / 24) || ' days'), i % 24, 7 FROM n`); err != nil {
			return err
		}
		_, err := tx.Exec(`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < 8639)
			INSERT INTO health_samples SELECT ? - i * 300000, 200000000, 9000000000, 0, 1 FROM n`, time.Now().UnixMilli())
		return err
	}))
}
