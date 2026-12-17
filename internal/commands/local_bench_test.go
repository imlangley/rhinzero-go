package commands

// Local command/runtime benchmark inventory. Gated by BENCH_LOCAL=1 (inventory
// emits BENCH_OUT/command-inventory.json). These benchmarks exercise real
// local handlers, parsers, DB paths and image/PDF construction with synthetic
// fixtures and a fake outbound messenger; provider/network/WA/ffmpeg/host-tool
// boundaries stay explicit and are never timed as live command performance.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// Includes four manual warning commands and the hidden confirmation route.
const localExpectedRouteCount = 230

// localBenchHarness is the benchmark-side equivalent of newHarness: it uses
// testing.TB (the test harness helpers take *testing.T) and keeps every write in
// a b.TempDir SQLite file.
type localBenchHarness struct {
	fixture *localBenchFixture
	db      *store.DB
	deps    *Deps
	router  *dispatch.Router
	sink    *benchSink
}

// benchSink is a bounded outbound sink: counts + last payload only, never an
// append log, so a benchmark loop cannot grow RAM with every iteration.
type benchSink struct {
	replies, reacts, revokes, sends, media int
	lastText                               string
	lastProto                              *waE2E.Message
	lastMedia                              []byte
	lastKind                               string
}

func (s *benchSink) outputCount() int { return s.replies + s.reacts + s.revokes + s.sends + s.media }

func (s *benchSink) ReplyText(_ context.Context, _, _, _, text string) error {
	s.replies++
	s.lastText = text
	return nil
}
func (s *benchSink) React(context.Context, string, string, string) error { s.reacts++; return nil }
func (s *benchSink) RevokeMessage(context.Context, string, string, string) error {
	s.revokes++
	return nil
}
func (s *benchSink) Send(_ context.Context, _ string, msg *waE2E.Message) error {
	s.sends++
	s.lastProto = msg
	return nil
}
func (s *benchSink) SendSticker(_ context.Context, _, _ string, webp []byte) error {
	s.media++
	s.lastKind, s.lastMedia = "sticker", webp
	return nil
}
func (s *benchSink) SendImage(_ context.Context, _, _, caption string, img []byte) error {
	s.media++
	s.lastKind, s.lastMedia, s.lastText = "image", img, caption
	return nil
}
func (s *benchSink) SendVideo(_ context.Context, _, _, caption string, video []byte) error {
	s.media++
	s.lastKind, s.lastMedia, s.lastText = "video", video, caption
	return nil
}
func (s *benchSink) SendAudio(_ context.Context, _, _ string, audio []byte, ptt bool) error {
	s.media++
	s.lastKind, s.lastMedia = "audio", audio
	if ptt {
		s.lastKind = "ptt"
	}
	return nil
}

// benchLister is the bounded GroupLister fake: last send only.
type benchLister struct {
	members  []string
	groups   []GroupSummary
	detail   GroupDetail
	sentText string
	sentChat string
	mentions []string
	leaves   int
}

func (b *benchLister) ListGroups(context.Context) ([]GroupSummary, error) { return b.groups, nil }
func (b *benchLister) GroupInfo(context.Context, string, string) (GroupDetail, error) {
	return b.detail, nil
}
func (b *benchLister) GroupMembers(context.Context, string) ([]string, error) { return b.members, nil }
func (b *benchLister) LeaveGroup(context.Context, string) error               { b.leaves++; return nil }
func (b *benchLister) SendMentions(_ context.Context, chat, _, _, text string, mentions []string) error {
	b.sentChat, b.sentText, b.mentions = chat, text, append([]string(nil), mentions...)
	return nil
}

// localBenchFixture mirrors runtime.go: EVERY registrar is wired before Freeze
// against a temp store, config, fake search client and pack store. Both the
// inventory and the handler benchmarks use this same full table.
type localBenchFixture struct {
	dir       string
	db        *store.DB
	deps      *Deps
	router    *dispatch.Router
	packStore *pack.Store
}

func newLocalBenchFixture(tb testing.TB) *localBenchFixture {
	tb.Helper()
	dir := tb.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "app-data.sqlite")})
	if err != nil {
		tb.Fatalf("store open: %v", err)
	}
	tb.Cleanup(func() { _ = db.Close() })
	if _, err := db.GetOrCreateProfile(context.Background(), userJID, "Tester"); err != nil {
		tb.Fatalf("profile: %v", err)
	}
	cfgPath := filepath.Join(dir, "config.json")
	if err := config.SaveFileAtomic(cfgPath, &config.FileConfig{BotName: "TestBot"}); err != nil {
		tb.Fatalf("seed config: %v", err)
	}
	loaded, _, err := config.LoadFileWithRecovery(cfgPath)
	if err != nil {
		tb.Fatalf("load config: %v", err)
	}
	mgr := config.NewManager(cfgPath, loaded)
	deps := &Deps{
		Credits:   credits.NewService(db),
		DB:        db,
		Config:    mgr,
		StartedAt: time.Now().Add(-90 * time.Minute),
	}
	packStore, err := pack.Open(filepath.Join(dir, "pack"))
	if err != nil {
		tb.Fatalf("pack open: %v", err)
	}
	tb.Cleanup(func() { _ = packStore.Close() })
	verifier := func(senderJID, _ string) bool { return strings.HasPrefix(senderJID, ownerJID[:6]) }
	router := localFullRegistry(tb, deps, packStore, verifier)
	deps.Router = router
	return &localBenchFixture{dir: dir, db: db, deps: deps, router: router, packStore: packStore}
}

// localFullRegistry is the single registration table shared by inventory and
// benchmarks. It mirrors runtime.go exactly: every registrar runs BEFORE Freeze.
func localFullRegistry(tb testing.TB, deps *Deps, packStore *pack.Store, verifier OwnerVerifier) *dispatch.Router {
	tb.Helper()
	reg := dispatch.NewRegistry()
	if err := RegisterAll(reg, deps); err != nil {
		tb.Fatalf("RegisterAll: %v", err)
	}
	if err := RegisterOwnerCommands(reg, deps, verifier); err != nil {
		tb.Fatalf("RegisterOwnerCommands: %v", err)
	}
	if err := RegisterSearchCommands(reg, deps, &fakeSearchClient{}); err != nil {
		tb.Fatalf("RegisterSearchCommands: %v", err)
	}
	if err := RegisterPackCommands(reg, &PackDeps{Store: packStore}); err != nil {
		tb.Fatalf("RegisterPackCommands: %v", err)
	}
	if err := RegisterModerationCommands(reg, deps, verifier); err != nil {
		tb.Fatalf("RegisterModerationCommands: %v", err)
	}
	if outputs := NewAIOutputs(deps); outputs != nil {
		if err := outputs.Register(reg); err != nil {
			tb.Fatalf("AIOutputs.Register: %v", err)
		}
	}
	if confirms := NewConfirms(deps); confirms != nil {
		if err := confirms.Register(reg); err != nil {
			tb.Fatalf("Confirms.Register: %v", err)
		}
	}
	if err := NewPayloadRelay().Register(reg); err != nil {
		tb.Fatalf("PayloadRelay.Register: %v", err)
	}
	return reg.Freeze()
}

func newLocalBenchHarness(b testing.TB) *localBenchHarness {
	b.Helper()
	f := newLocalBenchFixture(b)
	sink := &benchSink{}
	f.deps.Media = sink
	return &localBenchHarness{fixture: f, db: f.db, deps: f.deps, router: f.router, sink: sink}
}

func (h *localBenchHarness) handler(b testing.TB, cmd string) dispatch.HandlerFunc {
	b.Helper()
	route, ok := h.router.Lookup(cmd)
	if !ok {
		b.Fatalf("command %q not registered", cmd)
	}
	return route.Spec.Handler
}

func (h *localBenchHarness) env(cmd, rawArgs string, group bool) ingest.Envelope {
	return ingest.Envelope{
		MessageID: "bench-" + cmd, ChatJID: userJID, SenderJID: ownerJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, IsGroup: group,
		Prefix: ".", Command: cmd, RawArgs: rawArgs, Args: strings.Fields(rawArgs),
	}
}

func (h *localBenchHarness) runEnv(b testing.TB, env ingest.Envelope) {
	b.Helper()
	before := h.sink.outputCount()
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming(env.Command, observability.ChatDM),
		IsOwner:  true,
		Reply:    h.sink,
	}
	if env.IsGroup {
		cc.IsGroupAdmin, cc.IsBotGroupAdmin = true, true
	}
	if err := h.handler(b, env.Command)(context.Background(), cc); err != nil {
		b.Fatalf("handler %s: %v", env.Command, err)
	}
	if got := h.sink.outputCount() - before; got != 1 {
		b.Fatalf("handler %s outputs = %d, want exactly one nonempty deliverable", env.Command, got)
	}
	if h.sink.lastText == "" && len(h.sink.lastMedia) == 0 && h.sink.lastProto == nil {
		b.Fatalf("handler %s produced no nonempty output", env.Command)
	}
}

func (h *localBenchHarness) run(b testing.TB, cmd, rawArgs string, group bool) {
	b.Helper()
	h.runEnv(b, h.env(cmd, rawArgs, group))
}

func localTinyPNG(b testing.TB) []byte {
	b.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.NRGBA{R: byte(x * 16), G: byte(y * 16), B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		b.Fatalf("png: %v", err)
	}
	return buf.Bytes()
}

// ── benchmarks ─────────────────────────────────────────────────────────────

func BenchmarkLocalRegistryBuildAndLookup(b *testing.B) {
	b.Run("build-full-router", func(b *testing.B) {
		f := newLocalBenchFixture(b)
		verifier := func(senderJID, _ string) bool { return strings.HasPrefix(senderJID, ownerJID[:6]) }
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			router := localFullRegistry(b, f.deps, f.packStore, verifier)
			if got := len(router.Routes()); got != localExpectedRouteCount {
				b.Fatalf("canonical routes = %d, want %d", got, localExpectedRouteCount)
			}
		}
	})
	b.Run("lookup-all-keys", func(b *testing.B) {
		h := newLocalBenchHarness(b)
		keys := make([]string, 0, len(h.router.Routes())*2)
		for _, route := range h.router.Routes() {
			keys = append(keys, route.Spec.Name)
			keys = append(keys, route.Spec.Aliases...)
		}
		if got := len(h.router.Routes()); got != localExpectedRouteCount {
			b.Fatalf("canonical routes = %d, want %d", got, localExpectedRouteCount)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			for _, key := range keys {
				if _, ok := h.router.Lookup(key); !ok {
					b.Fatalf("lookup %q failed", key)
				}
			}
		}
	})
}

func BenchmarkLocalCoreCommandHandlers(b *testing.B) {
	h := newLocalBenchHarness(b)
	cases := []struct {
		name, cmd, args string
	}{
		{"menu", "menu", ""},
		{"allmenu", "allmenu", ""},
		{"about", "about", ""},
		{"profile", "profile", ""},
		{"pricing", "pricing", ""},
		{"affinity", "affinity", ""},
		{"set-hub", "set", ""},
		{"set-mutation", "set", "menu default"},
		{"game-help", "game", ""},
		{"listuser", "listuser", "1"},
		{"affinitylist", "affinitylist", ""},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				h.run(b, c.cmd, c.args, false)
			}
		})
	}
}

func BenchmarkLocalPersonalCommandHandlers(b *testing.B) {
	h := newLocalBenchHarness(b)
	ctx := context.Background()
	b.Run("remind-add-cycle", func(b *testing.B) {
		b.ReportAllocs()
		ownerKey := credits.CanonicalUserJID(ownerJID)
		for i := 0; i < b.N; i++ {
			h.run(b, "remind", "add 10 menit|minum obat", false)
			// Cleanup is outside the measured add: the active-row cap is a real
			// guard, so state stays bounded and is asserted empty again.
			b.StopTimer()
			rows, err := h.db.ListReminders(ctx, ownerKey, 20)
			if err != nil {
				b.Fatal(err)
			}
			for _, row := range rows {
				if err := h.db.CancelReminder(ctx, ownerKey, row.ReminderID, time.Now().UnixMilli()); err != nil {
					b.Fatal(err)
				}
			}
			if rows, err := h.db.ListReminders(ctx, ownerKey, 20); err != nil || len(rows) != 0 {
				b.Fatalf("reminder cleanup left rows=%d err=%v", len(rows), err)
			}
			b.StartTimer()
		}
	})
	// Seed once; list/done/delete are read/mutation paths over a bounded row.
	if _, err := h.db.CreateReminder(ctx, store.CreateReminderInput{
		OwnerJID: credits.CanonicalUserJID(ownerJID), ChatJID: ownerJID,
		SourceChatJID: userJID, Text: "cek", DueAt: time.Now().Add(time.Hour).UnixMilli(),
	}, time.Now().UnixMilli()); err != nil {
		b.Fatal(err)
	}
	b.Run("remind-list", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			h.run(b, "remind", "list", false)
		}
	})
	b.Run("checklist-add-cycle", func(b *testing.B) {
		b.ReportAllocs()
		ownerKey := credits.CanonicalUserJID(ownerJID)
		for i := 0; i < b.N; i++ {
			h.run(b, "checklist", "add Belanja|susu, telur", false)
			b.StopTimer()
			rows, err := h.db.ListChecklists(ctx, ownerKey, 10)
			if err != nil {
				b.Fatal(err)
			}
			for _, row := range rows {
				if err := h.db.ArchiveChecklist(ctx, ownerKey, row.ChecklistID, time.Now().UnixMilli()); err != nil {
					b.Fatal(err)
				}
			}
			if rows, err := h.db.ListChecklists(ctx, ownerKey, 10); err != nil || len(rows) != 0 {
				b.Fatalf("checklist cleanup left rows=%d err=%v", len(rows), err)
			}
			b.StartTimer()
		}
	})
	if _, err := h.db.CreateChecklist(ctx, credits.CanonicalUserJID(ownerJID), "Belanja", []string{"susu", "telur"}, time.Now().UnixMilli()); err != nil {
		b.Fatal(err)
	}
	b.Run("checklist-list", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			h.run(b, "checklist", "list", false)
		}
	})
}

func BenchmarkLocalMemoryCommandHandlers(b *testing.B) {
	h := newLocalBenchHarness(b)
	ctx := context.Background()
	if _, err := h.db.UpsertUserFacts(ctx, ownerJID, ownerJID, []store.UserFact{{Key: "nama", Value: "Budi"}}); err != nil {
		b.Fatalf("seed memory: %v", err)
	}
	env := h.env("memory", "", false)
	env.ChatJID, env.SenderJID = ownerJID, ownerJID
	b.Run("memory-list", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			h.runEnv(b, env)
		}
	})
}

func BenchmarkLocalCustomCommandHandlers(b *testing.B) {
	h := newLocalBenchHarness(b)
	ctx := context.Background()
	set := h.handler(b, "setrespon")
	env := h.env("setrespon", "halo semua", false)
	env.Quoted = &ingest.QuotedMessage{StanzaID: "q1", RawQuoted: &waE2E.Message{Conversation: proto.String("pesan balasan")}}
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming(env.Command, observability.ChatDM), IsOwner: true, Reply: h.sink}
	if err := set(ctx, cc); err != nil {
		b.Fatalf("setrespon seed: %v", err)
	}
	b.Run("listrespon", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			h.run(b, "listrespon", "", false)
		}
	})
	b.Run("delrespon", func(b *testing.B) {
		b.ReportAllocs()
		b.StopTimer()
		for i := 0; i < b.N; i++ {
			// Re-seed outside the timed path so each iteration deletes one row.
			if err := set(ctx, cc); err != nil {
				b.Fatalf("setrespon reseed: %v", err)
			}
			b.StartTimer()
			h.run(b, "delrespon", "halo semua", false)
			b.StopTimer()
		}
		b.StartTimer()
	})
}

func BenchmarkLocalOwnerCommandHandlers(b *testing.B) {
	h := newLocalBenchHarness(b)
	ctx := context.Background()
	cases := []struct {
		name, cmd, args string
	}{
		{"setplan", "setplan", ownerJID + " pro"},
		{"addcredit", "addcredit", ownerJID + " 5"},
		{"setaffinity", "setaffinity", ownerJID + " homie"},
		{"resetcredit", "resetcredit", ownerJID},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				h.run(b, c.cmd, c.args, false)
				// addcredit journals a real ledger row each call; reset outside
				// the measured handler so the temp DB stays bounded.
				b.StopTimer()
				if err := h.db.WriteTx(ctx, func(tx *sql.Tx) error {
					_, err := tx.Exec(`DELETE FROM credit_transactions`)
					return err
				}); err != nil {
					b.Fatalf("clear ledger: %v", err)
				}
				b.StartTimer()
			}
		})
	}
}

// newLocalOwnerAdminHarness is the shared TB setup for the owner/contact, ban,
// unban and setthumb cases: temp config with one owner contact, a temp auth dir
// for the menu-media record, and a bounded fake DownloadMedia seam (no WA).
func newLocalOwnerAdminHarness(tb testing.TB) *localBenchHarness {
	tb.Helper()
	h := newLocalBenchHarness(tb)
	if err := h.deps.Config.Update(func(cfg *config.FileConfig) error {
		cfg.OwnerName = "Owner Bench"
		cfg.Owner = []string{"628111111111"}
		cfg.Cfg.Menu.OwnerContactsDisplayName = "Owner Bench"
		cfg.Cfg.Menu.OwnerContactDefaults = map[string]string{"url": "https://example.invalid/owner"}
		cfg.Cfg.Menu.OwnerContacts = []json.RawMessage{
			json.RawMessage(`{"number":"628123456789","displayName":"Bench Owner","email":"bench@example.invalid"}`),
		}
		return nil
	}); err != nil {
		tb.Fatalf("seed owner contacts config: %v", err)
	}
	dir := filepath.Join(h.fixture.dir, "auth")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		tb.Fatalf("auth dir: %v", err)
	}
	h.deps.Env = &config.Env{AuthDir: dir}
	pngBytes := localTinyPNG(tb)
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return pngBytes, "image/png", nil
	}
	return h
}

// localOwnerCard asserts the handler actually sent a contacts card with a real
// vCard body, not just one opaque reply.
func localOwnerCard(tb testing.TB, h *localBenchHarness) {
	tb.Helper()
	if h.sink.lastProto == nil || h.sink.lastProto.GetContactsArrayMessage() == nil {
		tb.Fatal("owner did not send a contacts card")
	}
	cards := h.sink.lastProto.GetContactsArrayMessage().GetContacts()
	if len(cards) == 0 || !strings.Contains(cards[0].GetVcard(), "BEGIN:VCARD") || !strings.Contains(cards[0].GetVcard(), "TEL;") {
		tb.Fatalf("owner vCard payload invalid: %+v", cards)
	}
}

// TestLocalOwnerAdminBenchScenarios is the focused preflight for the four new
// benchmark cases: owner guard metadata, a real vCard send, real ban/unban SQL
// state and a real persisted menu-media JPEG.
func TestLocalOwnerAdminBenchScenarios(t *testing.T) {
	h := newLocalOwnerAdminHarness(t)
	ctx := context.Background()
	target := userJID

	if route, ok := h.router.Lookup("owner"); !ok || route.Spec.OwnerOnly {
		t.Fatal("owner route must be public (not OwnerOnly)")
	}
	for _, cmd := range []string{"banned", "unbanned", "setthumb"} {
		route, ok := h.router.Lookup(cmd)
		if !ok || !route.Spec.OwnerOnly {
			t.Fatalf("%s route must be OwnerOnly", cmd)
		}
	}

	h.sink.lastProto, h.sink.lastText = nil, ""
	h.run(t, "owner", "", false)
	localOwnerCard(t, h)

	h.run(t, "banned", target+" 1m", false)
	p, err := h.db.GetProfile(ctx, target)
	if err != nil || p == nil || !p.Banned {
		t.Fatalf("banned state not stored: %+v %v", p, err)
	}
	h.run(t, "unbanned", target, false)
	p, err = h.db.GetProfile(ctx, target)
	if err != nil || p == nil || p.Banned {
		t.Fatalf("unbanned state not cleared: %+v %v", p, err)
	}

	h.run(t, "setthumb", "", false)
	kind, data, ok := h.deps.menuMedia()
	if !ok || kind != menuMediaImage || len(data) < 3 || data[0] != 0xFF || data[1] != 0xD8 || data[2] != 0xFF {
		t.Fatalf("setthumb did not persist a JPEG: kind=%q ok=%v bytes=%d", kind, ok, len(data))
	}
}

func BenchmarkLocalOwnerAdminHandlers(b *testing.B) {
	h := newLocalOwnerAdminHarness(b)
	ctx := context.Background()
	target := userJID
	dir := h.deps.Env.AuthDir

	b.Run("contact-vcard", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			h.sink.lastProto, h.sink.lastText = nil, ""
			b.StartTimer()
			h.run(b, "owner", "", false)
			b.StopTimer()
			localOwnerCard(b, h)
			b.StartTimer()
		}
	})
	b.Run("ban-store", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			// Clear outside the timer: each measured ExtendBan must insert a
			// genuinely unbanned row, never extend its own previous deadline.
			b.StopTimer()
			if err := h.db.ClearBanned(ctx, target); err != nil {
				b.Fatalf("reset ban: %v", err)
			}
			b.StartTimer()
			h.run(b, "banned", target+" 1m", false)
			b.StopTimer()
			p, err := h.db.GetProfile(ctx, target)
			if err != nil || p == nil || !p.Banned {
				b.Fatalf("ban not stored: %+v %v", p, err)
			}
			b.StartTimer()
		}
	})
	b.Run("unban-store", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			// Re-seed a real active ban outside the timer so each measured
			// ClearBanned actually lifts one.
			b.StopTimer()
			if _, err := h.db.ExtendBan(ctx, target, time.Minute, 0); err != nil {
				b.Fatalf("seed ban: %v", err)
			}
			b.StartTimer()
			h.run(b, "unbanned", target, false)
			b.StopTimer()
			p, err := h.db.GetProfile(ctx, target)
			if err != nil || p == nil || p.Banned {
				b.Fatalf("ban not cleared: %+v %v", p, err)
			}
			b.StartTimer()
		}
	})
	b.Run("setthumb-store", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			// The record is a single file; remove it outside the timer so every
			// measured handler writes and re-encodes from scratch.
			b.StopTimer()
			_ = os.Remove(menuMediaPath(dir))
			b.StartTimer()
			h.run(b, "setthumb", "", false)
			b.StopTimer()
			kind, data, ok := h.deps.menuMedia()
			if !ok || kind != menuMediaImage || len(data) < 3 || data[0] != 0xFF || data[1] != 0xD8 || data[2] != 0xFF {
				b.Fatalf("setthumb did not persist a JPEG: kind=%q ok=%v bytes=%d", kind, ok, len(data))
			}
			b.StartTimer()
		}
	})
}

func BenchmarkLocalGroupLocalHandlers(b *testing.B) {
	h := newLocalBenchHarness(b)
	lister := &benchLister{members: []string{"628111@s.whatsapp.net", "628222@s.whatsapp.net"}}
	h.deps.GroupLister = lister
	tag := h.handler(b, "tagall")
	list := h.handler(b, "listgc")
	env := h.env("tagall", "", true)
	env.ChatJID = "1203630212223333@g.us"
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming(env.Command, observability.ChatGroup), IsOwner: true, IsGroupAdmin: true, IsBotGroupAdmin: true, Reply: h.sink}
	b.Run("tagall", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			lister.sentText = ""
			if err := tag(context.Background(), cc); err != nil {
				b.Fatalf("tagall: %v", err)
			}
			if lister.sentText == "" || len(lister.mentions) != 2 {
				b.Fatalf("tagall mentions=%d text=%q, want one real mention send", len(lister.mentions), lister.sentText)
			}
		}
	})
	b.Run("listgc", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			before := h.sink.outputCount()
			if err := list(context.Background(), cc); err != nil {
				b.Fatalf("listgc: %v", err)
			}
			if got := h.sink.outputCount() - before; got != 1 || h.sink.lastText == "" {
				b.Fatalf("listgc outputs=%d text=%q, want one nonempty reply", got, h.sink.lastText)
			}
		}
	})
}

func BenchmarkLocalCommandParsers(b *testing.B) {
	b.Run("personal-duration", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, ok := parsePersonalDuration("1 hari 2 jam 30 menit"); !ok {
				b.Fatal("parsePersonalDuration failed")
			}
		}
	})
	b.Run("badword-list", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			words := parseBadwordList("kata1\nkata2, kata3")
			if got := renderBadwordList(words); !strings.Contains(got, "kata2") {
				b.Fatalf("badword render = %q", got)
			}
		}
	})
	b.Run("hex-rgba", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if got, err := hexToRgba("#ff5733"); err != nil || !strings.Contains(got, "255") {
				b.Fatalf("hexToRgba = %q %v", got, err)
			}
		}
	})
	b.Run("channel-url", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if parts, ok := parseChannelURL("https://whatsapp.com/channel/abc123"); !ok || len(parts) != 2 {
				b.Fatalf("parseChannelURL = %v %v", parts, ok)
			}
		}
	})
	b.Run("enhance-mode", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if mode, err := parseEnhanceMode("phox4"); err != nil || mode != "phox4" {
				b.Fatalf("parseEnhanceMode = %q %v", mode, err)
			}
		}
	})
	b.Run("transcribe-depth", func(b *testing.B) {
		body := []byte(`{"status":true,"result":"halo dunia"}`)
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if got, err := parseTranscribeDepth(body, 0); err != nil || !strings.Contains(got, "halo") {
				b.Fatalf("parseTranscribeDepth = %q %v", got, err)
			}
		}
	})
	b.Run("github-repo", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			owner, repo, err := parseGitHubRepo("https://github.com/owner/repo")
			if err != nil || owner != "owner" || repo != "repo" {
				b.Fatalf("parseGitHubRepo = %q %q %v", owner, repo, err)
			}
		}
	})
	b.Run("youtube-url", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if got, ok := parseYouTubeURL("https://youtu.be/dQw4w9WgXcQ"); !ok || got != "https://youtu.be/dQw4w9WgXcQ" {
				b.Fatalf("parseYouTubeURL = %q %v", got, ok)
			}
		}
	})
	b.Run("meme-split", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			top, bottom := splitMemeText("atas|bawah")
			if top != "atas" || bottom != "bawah" {
				b.Fatalf("splitMemeText = %q %q", top, bottom)
			}
		}
	})
	b.Run("broadcast-selection", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if mode, idx := parseBroadcastSelection("1,2,4", 5); mode != "indexes" || len(idx) != 3 {
				b.Fatalf("parseBroadcastSelection = %q %v", mode, idx)
			}
		}
	})
	b.Run("payload-validation", func(b *testing.B) {
		msg := &waE2E.Message{Conversation: proto.String("halo")}
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if !relayPayloadSupported(msg) {
				b.Fatal("text payload should be relay-supported")
			}
		}
	})
	b.Run("ngl-args", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if text, _, _, err := parseNGLArgs("halo --emoji=whatsapp"); err != nil || text != "halo" {
				b.Fatalf("parseNGLArgs = %q %v", text, err)
			}
		}
	})
}

func BenchmarkLocalTextPDFBuild(b *testing.B) {
	text := strings.Repeat("Halo dunia benchmark PDF lokal. ", 200)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		pdf := buildTextPDF(text)
		if !bytes.HasPrefix(pdf, []byte("%PDF-1.4")) || !bytes.HasSuffix(pdf, []byte("%%EOF\n")) {
			b.Fatal("buildTextPDF did not return a complete PDF")
		}
	}
}

func BenchmarkLocalImageTransforms(b *testing.B) {
	pngBytes := localTinyPNG(b)
	small, _, err := image.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		b.Fatalf("decode: %v", err)
	}
	// Actual command canvas: 512x512 after ResizeFit512, not the 16px source.
	img := mediaimage.ResizeFit512(small)
	if img.Bounds().Dx() != 512 || img.Bounds().Dy() != 512 {
		b.Fatalf("canvas = %v, want 512x512", img.Bounds())
	}
	b.Run("wrap-meme-lines", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if lines := wrapMemeLines("satu dua tiga empat lima enam tujuh"); len(lines) == 0 {
				b.Fatal("wrapMemeLines empty")
			}
		}
	})
	b.Run("draw-meme-text-512", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			out := drawMemeText(img, "atas", "bawah")
			if out == nil || out.Bounds().Dx() != 512 || out.Bounds().Dy() != 512 {
				b.Fatal("drawMemeText bad 512 canvas")
			}
		}
	})
	b.Run("triggered-512", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			out := renderTriggered(img)
			if !bytes.HasPrefix(out, []byte("\x89PNG")) {
				b.Fatal("renderTriggered not PNG")
			}
			decoded, _, err := image.Decode(bytes.NewReader(out))
			if err != nil || decoded.Bounds().Dx() < 512 || decoded.Bounds().Dy() < 512 {
				b.Fatalf("renderTriggered bounds invalid: %v %v", decoded, err)
			}
		}
	})
}

func BenchmarkLocalSearchMemoryPagination(b *testing.B) {
	key := "chat\x00sender\x00gis\x00kucing"
	urls := make([]string, 40)
	for i := range urls {
		urls[i] = fmt.Sprintf("https://example.com/%d.jpg", i)
	}
	b.Run("store-list", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			m := newSearchMemory()
			m.storeListShown(key, urls, 10, 2)
			if got, shown, page, ok := m.listShown(key); !ok || len(got) != len(urls) || shown != 10 || page != 2 {
				b.Fatalf("listShown = %d %d %d %v", len(got), shown, page, ok)
			}
		}
	})
	b.Run("unseen-mark-seen", func(b *testing.B) {
		m := newSearchMemory()
		m.markSeen(key, urls[:20])
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if fresh := m.unseen(key, urls); len(fresh) != 20 {
				b.Fatalf("unseen = %d, want 20", len(fresh))
			}
		}
	})
}

// ── inventory ──────────────────────────────────────────────────────────────

type inventoryRoute struct {
	Name        string   `json:"name"`
	Aliases     []string `json:"aliases,omitempty"`
	Category    string   `json:"category"`
	Hidden      bool     `json:"hidden,omitempty"`
	Handler     string   `json:"handler,omitempty"`
	Coverage    string   `json:"coverage"`
	Boundary    bool     `json:"boundary,omitempty"`
	Component   bool     `json:"component,omitempty"`
	HandlerExec bool     `json:"handler_measured,omitempty"`
	Description string   `json:"description,omitempty"`
}

type inventoryDoc struct {
	GeneratedAt     string           `json:"generated_at"`
	Host            string           `json:"host"`
	GoVersion       string           `json:"go_version"`
	RouteCount      int              `json:"route_count"`
	LookupKeys      int              `json:"lookup_keys"`
	AliasCount      int              `json:"alias_count"`
	DefaultMenuType string           `json:"default_menu_type"`
	DefaultPrefix   string           `json:"default_prefix"`
	DynamicAliases  map[string]int   `json:"dynamic_aliases"`
	DefaultAlias    string           `json:"default_menu_alias_source"`
	Fixture         string           `json:"fixture"`
	Routes          []inventoryRoute `json:"routes"`
}

func TestBenchCommandInventory(t *testing.T) {
	if os.Getenv("BENCH_LOCAL") == "" {
		t.Skip("set BENCH_LOCAL=1 to emit the local command inventory")
	}
	out := os.Getenv("BENCH_OUT")
	if out == "" {
		t.Fatal("BENCH_OUT is required")
	}
	f := newLocalBenchFixture(t)
	deps := f.deps
	router := f.router
	if got := len(router.Routes()); got != localExpectedRouteCount {
		t.Fatalf("canonical routes = %d, want strict %d", got, localExpectedRouteCount)
	}
	routes := router.Routes()
	sort.Slice(routes, func(i, j int) bool { return routes[i].Spec.Name < routes[j].Spec.Name })
	doc := inventoryDoc{
		GeneratedAt:     time.Now().UTC().Format(time.RFC3339Nano),
		GoVersion:       runtime.Version(),
		RouteCount:      len(routes),
		DefaultMenuType: deps.activeMenuType(),
		DefaultPrefix:   ".",
		DynamicAliases:  make(map[string]int),
		DefaultAlias:    "menu category list from Router.Categories()",
		Fixture:         "synthetic: tiny PNG, synthetic command args, temp SQLite; no downloads/WA/provider calls",
	}
	doc.Host, _ = os.Hostname()
	seen := make(map[string]bool)
	for _, route := range routes {
		spec := route.Spec
		coverage, boundary := localRouteCoverage(spec.Name)
		component, handlerMeasured := localRouteKind(spec.Name)
		if strings.HasPrefix(coverage, "UNMAPPED") {
			t.Errorf("route %q has no benchmark coverage or boundary reason", spec.Name)
		}
		rec := inventoryRoute{
			Name: spec.Name, Aliases: spec.Aliases, Category: spec.Category,
			Hidden: spec.Hidden, Coverage: coverage, Boundary: boundary,
			Component: component, HandlerExec: handlerMeasured, Description: spec.Description,
		}
		if spec.Handler != nil {
			if fn := runtime.FuncForPC(reflect.ValueOf(spec.Handler).Pointer()); fn != nil {
				rec.Handler = fn.Name()
			}
		}
		doc.Routes = append(doc.Routes, rec)
		seen[spec.Name] = true
		if spec.Name == "aipreset" || spec.Name == "voice" {
			doc.DynamicAliases[spec.Name] = len(spec.Aliases)
		}
		for _, a := range spec.Aliases {
			seen[a] = true
			doc.AliasCount++
		}
	}
	doc.LookupKeys = len(seen)
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "command-inventory.json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if doc.RouteCount == 0 {
		t.Fatal("inventory is empty")
	}
}

// TestLocalBenchHarnessSafety is the focused, non-gated sanity check: full
// runtime registration count, inventory mapping completeness and a bounded sink
// that records exactly one nonempty menu deliverable.
func TestLocalBenchHarnessSafety(t *testing.T) {
	f := newLocalBenchFixture(t)
	routes := f.router.Routes()
	if len(routes) != localExpectedRouteCount {
		t.Fatalf("canonical routes = %d, want %d", len(routes), localExpectedRouteCount)
	}
	for _, route := range routes {
		if cov, _ := localRouteCoverage(route.Spec.Name); strings.HasPrefix(cov, "UNMAPPED") {
			t.Fatalf("route %q unmapped: %s", route.Spec.Name, cov)
		}
	}
	sink := &benchSink{}
	f.deps.Media = sink
	route, ok := f.router.Lookup("menu")
	if !ok {
		t.Fatal("menu missing")
	}
	env := ingest.Envelope{
		MessageID: "safety-menu", ChatJID: userJID, SenderJID: ownerJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: ".", Command: "menu",
	}
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming(env.Command, observability.ChatDM), IsOwner: true, Reply: sink}
	if err := route.Spec.Handler(context.Background(), cc); err != nil {
		t.Fatalf("menu: %v", err)
	}
	if got := sink.outputCount(); got != 1 || sink.lastText == "" {
		t.Fatalf("bounded sink outputs=%d text=%q, want one nonempty reply", got, sink.lastText)
	}
}

// localRouteKind marks whether the evidence is a measured handler, a measured
// local component (parser/store/render/validate) or neither (explicit boundary).
func localRouteKind(name string) (component, handlerMeasured bool) {
	switch name {
	case "menu", "allmenu", "menuall", "about", "profile", "pricing", "affinity", "set", "game", "remind", "checklist", "memory", "listrespon", "delrespon", "setplan", "addcredit", "setaffinity", "resetcredit", "tagall", "listgc", "affinitylist", "listuser", "owner", "banned", "unbanned", "setthumb":
		return true, true
	case "hextorgba", "getchid", "textdoc", "smeme", "s", "soundsticker", "swm", "qc", "iqc", "triggered", "broadcast", "colong", "colongplay", "blacklist", "unblacklist", "badword", "pack", "packmeta", "docinfo", "pdftext", "docask", "setcmd", "delcmd", "setdata", "getdata", "deldata", "rhin", "resetaichat", "txt2img", "imageedit", "aipreset", "aiedit", "ai_choice", "ai_continue", "ai_confirm", "pin", "pinstik", "gis", "pinvid", "animesearch", "safebooru", "danbooru", "waifu", "neko", "openimg", "pixiv", "pixiv_nsfw":
		return true, false
	}
	return false, false
}

// localRouteCoverage maps every registered canonical route to a scenario this
// suite truly exercises, or to its explicit boundary. A route missing here is
// reported honestly as unmapped instead of being sold as feature-tested.
func localRouteCoverage(name string) (string, bool) {
	switch name {
	case "menu", "allmenu", "menuall":
		return "BenchmarkLocalCoreCommandHandlers/menu|allmenu (real catalog render)", false
	case "about", "profile", "pricing", "affinity":
		return "BenchmarkLocalCoreCommandHandlers (real handler + temp SQLite/config)", false
	case "set":
		return "BenchmarkLocalCoreCommandHandlers/set-hub|set-mutation (real set hub/config mutation)", false
	case "game":
		return "BenchmarkLocalCoreCommandHandlers/game-help (real help render)", false
	case "remind", "checklist":
		return "BenchmarkLocalPersonalCommandHandlers (real SQLite add/list)", false
	case "memory":
		return "BenchmarkLocalMemoryCommandHandlers/memory-list (real SQLite private fact list)", false
	case "setrespon", "delrespon", "listrespon":
		return "BenchmarkLocalCustomCommandHandlers (real SQLite write/list/delete)", false
	case "setplan", "addcredit", "setaffinity", "resetcredit":
		return "BenchmarkLocalOwnerCommandHandlers (real owner guards + SQLite)", false
	case "tagall", "listgc":
		return "BenchmarkLocalGroupLocalHandlers (bounded GroupLister fake, no WA)", false
	case "hextorgba", "getchid":
		return "BenchmarkLocalCommandParsers/hex-rgba|channel-url", false
	case "textdoc":
		return "BenchmarkLocalTextPDFBuild (actual PDF bytes)", false
	case "smeme":
		return "BenchmarkLocalImageTransforms (512px real pixel transforms; ffmpeg encode is boundary)", false
	case "burik":
		return "unmeasured: corrected v1 FFmpeg pipeline supersedes old burik-level/burik-512 samples; TestBurikIntegration is functional, not latency evidence", true
	case "gis", "pin", "pinstik", "pinvid", "animesearch", "safebooru", "danbooru", "waifu", "neko", "openimg", "pixiv", "pixiv_nsfw":
		return "BenchmarkLocalSearchMemoryPagination (parser/cache/pagination; provider fetch is network boundary)", false
	case "blacklist", "unblacklist", "badword":
		return "BenchmarkLocalCommandParsers/badword-list (local parser/render; group WA mutation is boundary)", false
	case "affinitylist", "listuser":
		return "BenchmarkLocalCoreCommandHandlers/affinitylist|listuser (real owner handler + temp SQLite)", false
	case "owner":
		return "BenchmarkLocalOwnerAdminHandlers/contact-vcard (real buildOwnerContacts vCard via captured Send)", false
	case "banned", "unbanned":
		return "BenchmarkLocalOwnerAdminHandlers/ban-store|unban-store (real ExtendBan/ClearBanned SQL + reply; OwnerOnly guard asserted in TestLocalOwnerAdminBenchScenarios)", false
	case "d":
		return "WA boundary: revoke/delete of the replied bot message is not invoked; quoted-target parse is local but unmeasured", true
	case "setthumb":
		return "BenchmarkLocalOwnerAdminHandlers/setthumb-store (fake DownloadMedia seam, real JPEG re-encode + atomic menu-media.bin persistence; WA boundary)", true
	case "broadcast":
		return "BenchmarkLocalCommandParsers/broadcast-selection (local target/selection parser; WA fan-out boundary)", true
	case "pack", "packmeta":
		return "component: BenchmarkLocalPackValidateWebP|CaptureListPerChat|BuildBundleZIP (real pack store/list/ZIP); provider upload/native send boundary", true
	case "rhin":
		return "component: BenchmarkLocalProviderComplete|ComposePaths (provider wire + composer seams); live model inference boundary", true
	case "resetaichat":
		return "component: BenchmarkLocalStoreResetAIAllChatsResetExcluded (real cross-chat reset SQL); command wrapper not measured", false
	case "txt2img", "imageedit":
		return "component: BenchmarkLocalNormalizeImageGeneration|ImageGenerationContext + BenchmarkLocalVisionValidateImage (prompt/image validation seams); provider image call boundary", true
	case "aipreset", "aiedit":
		return "component: BenchmarkLocalVisionFindPreset|PresetList|FindEdit|EditList (real preset/edit catalog); provider boundary", true
	case "ai_choice", "ai_continue":
		return "component: BenchmarkLocalStoreBulkAIInteractive + BenchmarkLocalActionLookup (stored interactive choice state + action catalog seam); provider continuation boundary", true
	case "ai_confirm":
		return "component: BenchmarkLocalStoreBulkAIInteractive + BenchmarkLocalActionBuildRejects (confirm/action guard seam); no real group mutation", true
	case "warn", "warnlist", "unwarn", "resetwarn", "warn_confirm":
		return "unmeasured: manual warning counts, live roster and group confirmation; TestManualWarn covers correctness only", true
	case "docinfo", "pdftext", "docask":
		return "component: BenchmarkLocalDocumentValidatePDF|ExtractRealPoppler|ParsePageRange|FormatInfoAndTextOutput (real Poppler/pdf metadata); docask model inference boundary", true
	case "setcmd", "delcmd":
		return "component: BenchmarkLocalStoreCustomMediaCommand (real custom-media map SQL); quoted-media replay/send boundary; command handler not measured", true
	case "toimage", "tomp4", "webp2jpg", "tomp3":
		return "provider/network/host-tool boundary; ffmpeg conversion not invoked", true
	case "ytdlp", "ytmp4", "ytmp3", "ytm4a", "playvn", "tiktok", "facebookdl", "instagramdl", "pinterestdl", "mediafire", "spotify", "gitclone", "ytdl", "ytdlpstatus":
		return "provider/network/host-tool boundary; downloader/yt-dlp/git not invoked", true
	case "setdata", "getdata", "deldata":
		return "component: BenchmarkLocalStoreOwnerLists/audio_append_list_delete (real audio store SQL); WA download/send boundary; command handler not measured", true
	case "group", "setppgc", "setname", "setdesc", "kick", "promote", "on", "antilink", "antibot", "antitoxic", "bancmd", "unbancmd", "setwelcome", "infogc", "closetime", "leave", "schedule", "afk":
		return "provider/network/host-tool boundary; group WA mutation/list requires adapter", true
	case "getpp", "getppgc", "inviteinfo", "upswgc":
		return "provider/network/host-tool boundary; WA profile/invite fetch not invoked", true
	case "remini", "enhance", "vhd", "removebg", "objectdetection", "img2prompt", "whatmusic", "transcribe", "ngl", "brat", "bratv", "pinkgreen":
		return "provider/network/host-tool boundary; provider/ffmpeg media call not invoked", true
	case "qc", "iqc":
		return "shared quote.RenderImage + image-to-sticker; previous qc media timing predates dynamic crop; focused framing tests pass, new timing not measured; WA send boundary", true
	case "s", "soundsticker", "swm":
		return "separate VPS media dataset: sticker-static|sticker-animated|sound-sticker; WebP fast path and ladder revisions documented separately; WA send boundary", true
	case "triggered":
		return "BenchmarkLocalImageTransforms covers local pixels; ffmpeg/provider media encode is boundary", false
	case "cekapikey", "update", "reloadevents", "getcmd", "setpp", "addowner", "delowner", "statistic", "offline", "online", "addlinkgc", "listlinkgc", "masuk", "reaction", "rch":
		return "provider/network/host-tool boundary; operator host/WA action not invoked", true
	case "aidiag":
		return "unmeasured: owner-only private diagnostic handler covered by the focused TestAIDiag* suite; WA send boundary", true
	case "voice", "elevenlabs":
		return "provider/network/host-tool boundary; TTS/ffmpeg not invoked", true
	case "ssweb", "tourl", "catbox", "tmpfile", "emojimix", "gtts", "lyrics", "getviewonce":
		return "provider/network/host-tool boundary; HTTP/media provider not invoked", true
	case "colong", "colongplay":
		return "component: BenchmarkLocalCommandParsers/payload-validation (real relayPayloadSupported validation; WA send boundary); one-shot quote handler not measured", true
	case "rhinapi_pick":
		return "shared picker token dispatch; provider fetch is network boundary; runtime tap covered by focused picker tests", true
	case "threadsdl", "stalk", "cari", "carivideo", "kbbi", "carigambar",
		"cektiktok", "cekinstagram", "cektwitter", "cekgithub", "cekyoutube",
		"cekdiscord", "cekmlbb", "cekfacebook", "cekroblox", "cekfreefire",
		"cekpinterest", "cekthreads", "cekspotify", "cekgenshin", "cekhok",
		"cekcoc", "cek8ballpool", "cekstumbleguys",
		"anime", "komik", "film", "drama", "mlbb", "kataloggame",
		"kuis", "jawab", "batalkuis",
		"cuaca", "gempa", "libur", "krl", "tv", "berita", "shalat", "quran",
		"hadis", "islami", "kitab", "lokasi", "bola", "kripto", "primbon",
		"radio", "random", "whois", "aksara", "qr",
		"ocr", "deskripsikan", "terjemahkan", "deteksi", "colorize",
		"unblur", "clay", "zombie", "baby", "editfilter", "kompresvideo",
		"subtitleyt", "canvas", "igqc", "ttqc", "textpro", "photooxy", "ephoto360":
		return "provider/network/host-tool boundary; RhinAPI fetch/render requires live service; handlers exercised by focused offline tests", true
	}
	return "UNMAPPED: inventory gap (no local benchmark and no boundary reason recorded)", true
}
