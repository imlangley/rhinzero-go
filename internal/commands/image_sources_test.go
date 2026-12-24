package commands

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

const (
	imgGroup = "120363000000000001@g.us"
	imgAdmin = "10000000099@s.whatsapp.net"
	imgOther = "10000000098@s.whatsapp.net"
)

type imgLister struct{ GroupLister }

func (imgLister) GroupInfo(_ context.Context, jid, _ string) (GroupDetail, error) {
	return GroupDetail{JID: jid, Admins: []string{imgAdmin}}, nil
}

// imgHarness wires the real dispatcher, credits, ai_confirm and the nested
// executor, so approval and billing run as they do live.
type imgHarness struct {
	d      *dispatch.Dispatcher
	db     *store.DB
	client *fakeSearchClient
	media  *fakeMedia
	sent   []*waE2E.Message
	seq    int
}

func newImgHarness(t *testing.T) *imgHarness {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "app.sqlite")})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	cfgPath := filepath.Join(dir, "config.json")
	if err := config.SaveFileAtomic(cfgPath, &config.FileConfig{BotName: "SearchBot"}); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	loaded, _, err := config.LoadFileWithRecovery(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	result := []search.Result{{URL: "https://cdn.example/a.jpg", Source: "https://page.example/a"}}
	h := &imgHarness{db: db, media: &fakeMedia{}, client: &fakeSearchClient{
		results: result, pixivResults: result, imageBytes: tinySearchPNG(t),
		pinterest: []string{"https://cdn.example/p.jpg"}, google: []string{"https://cdn.example/g.jpg"},
	}}
	deps := &Deps{Credits: credits.NewService(db), DB: db, Config: config.NewManager(cfgPath, loaded),
		StartedAt: time.Now(), Media: h.media, GroupLister: imgLister{}}
	deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		h.sent = append(h.sent, msg)
		return nil
	})
	confirms := NewConfirms(deps)
	deps.Confirms = confirms
	reg := dispatch.NewRegistry()
	for _, err := range []error{
		RegisterSearchCommands(reg, deps, h.client),
		RegisterRhinAPIImageSearchCommands(reg, deps, h.client),
		confirms.Register(reg),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.GetOrCreateProfile(context.Background(), userJID, "asker"); err != nil {
		t.Fatal(err)
	}
	// Spend the daily grant up front so only the price moves the balance.
	if err := db.SetDailyCredits(context.Background(), userJID, 0, credits.WIBWindow(time.Now()).Key); err != nil {
		t.Fatal(err)
	}
	if err := db.AddCredits(context.Background(), userJID, 1_000); err != nil {
		t.Fatal(err)
	}
	h.d = &dispatch.Dispatcher{
		Router: reg.Freeze(), Credits: deps.Credits, DB: db,
		Deduper: ingest.NewDeduper(0, 0, 0), Reply: &captureMessenger{},
		Owner: func(string, string) bool { return false },
	}
	confirms.SetGroupExecutor(func(ctx context.Context, inv dispatch.NestedInvocation) error {
		res := h.d.ExecuteNested(ctx, inv, time.Now())
		if res.Err != nil {
			return res.Err
		}
		if !res.EffectDone {
			return errors.New("approved search had no effect")
		}
		return nil
	})
	return h
}

func (h *imgHarness) send(chat, sender, cmd, raw string, msg *waE2E.Message) dispatch.Result {
	h.seq++
	return h.d.Dispatch(context.Background(), ingest.Envelope{
		MessageID: "img-" + strconv.Itoa(h.seq), ChatJID: chat, SenderJID: sender,
		IsGroup: strings.HasSuffix(chat, "@g.us"), Raw: msg,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: cmd, RawArgs: raw, Args: strings.Fields(raw),
	}, time.Now())
}

func (h *imgHarness) balance(t *testing.T) int64 {
	t.Helper()
	var total int64
	if err := h.db.QueryRow(`SELECT credits + daily_credits FROM user_profiles WHERE jid = ?`, userJID).Scan(&total); err != nil {
		t.Fatalf("balance: %v", err)
	}
	return total
}

func (h *imgHarness) searches(name string) int {
	n := 0
	for _, c := range h.client.calls {
		if c == name {
			n++
		}
	}
	return n
}

// A risky source in a group waits for an admin, and the asker pays.
func TestGroupRiskySourceNeedsAdminApproval(t *testing.T) {
	h := newImgHarness(t)
	before := h.balance(t)
	h.send(imgGroup, userJID, "pixiv", "sakura --geser 1", nil)
	if len(h.sent) != 1 || h.searches("ImageSearch:pixiv") != 0 || h.balance(t) != before {
		t.Fatalf("offer: sent=%d calls=%v charged=%d", len(h.sent), h.client.calls, before-h.balance(t))
	}
	confirm, _ := confirmButtonIDs(t, h.sent[0])

	// The asker and another member cannot approve, and do not use the prompt up.
	for _, member := range []string{userJID, imgOther} {
		h.send(imgGroup, member, "ai_confirm", confirm, nil)
	}
	if h.searches("ImageSearch:pixiv") != 0 {
		t.Fatal("a non-admin approved the search")
	}

	h.send(imgGroup, imgAdmin, "ai_confirm", confirm, nil)
	if h.searches("ImageSearch:pixiv") != 1 || len(h.media.images) != 1 {
		t.Fatalf("approved run: calls=%v images=%d", h.client.calls, len(h.media.images))
	}
	if got := before - h.balance(t); got != 3 {
		t.Fatalf("asker charged %d, want 3", got)
	}

	// "Lagi" of the approved query runs; a typed query asks again.
	tap := &waE2E.Message{ButtonsResponseMessage: &waE2E.ButtonsResponseMessage{}}
	offers := len(h.sent)
	h.send(imgGroup, userJID, "pixiv", "sakura --geser 1 --page 2", tap)
	if h.searches("ImageSearch:pixiv") != 2 {
		t.Fatalf("Lagi did not run: calls=%v sent=%d", h.client.calls, len(h.sent)-offers)
	}
	h.send(imgGroup, userJID, "pixiv", "sakura --geser 1 --page 2", nil)
	h.send(imgGroup, userJID, "pixiv", "miku --geser 1", tap)
	if h.searches("ImageSearch:pixiv") != 2 {
		t.Fatalf("a new request ran without approval: %v", h.client.calls)
	}
}

// A query RhinAPI refuses gets a clear message, not a provider failure.
func TestBlockedQueryIsExplained(t *testing.T) {
	err := failProvider(&dispatch.CommandContext{}, "pixiv", "", &rhinapi.Error{Code: "blocked"})
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || !strings.Contains(usage.Message, "diblokir") {
		t.Fatalf("err = %v", err)
	}
}

// Private chats and ordinary sources never ask.
func TestRiskySourceRunsDirectlyInPrivate(t *testing.T) {
	h := newImgHarness(t)
	h.send(userJID, userJID, "pixiv", "sakura --geser 1", nil)
	h.send(imgGroup, userJID, "safebooru", "sakura --geser 1", nil)
	if h.searches("ImageSearch:pixiv") != 1 || h.searches("Safebooru") != 1 {
		t.Fatalf("calls = %v", h.client.calls)
	}
}

// .carigambar -source is the source command: same provider, default and price.
func TestCarigambarMatchesDirectCommand(t *testing.T) {
	provider := map[string]string{
		"pinterest": "Pinterest", "google": "GoogleImages", "pixiv": "ImageSearch:pixiv",
		"danbooru": "Danbooru", "yande": "ImageSearch:yande",
		"bing": "ImageSearch:bing", "konachan": "ImageSearch:konachan", "safebooru": "Safebooru",
		"openverse": "Openverse", "wikimedia": "ImageSearch:wikimedia",
		"wallpaper": "ImageSearch:wallpaper", "waifu": "WaifuIm",
	}
	for _, s := range imageSources {
		h := newImgHarness(t)
		before := h.balance(t)
		query := "sakura -" + s.name
		if s.name == "waifu" { // random only
			query = "-waifu"
		}
		h.send(userJID, userJID, "carigambar", query, nil)
		if !slices.Contains(h.client.calls, provider[s.name]) {
			t.Errorf("%s: calls = %v, want %s", s.name, h.client.calls, provider[s.name])
		}
		if got, want := before-h.balance(t), int64(credits.CommandCost(s.command).Cost); got != want {
			t.Errorf("%s: charged %d, want %d", s.name, got, want)
		}
		if args := h.client.argsLog[strings.TrimPrefix(provider[s.name], "ImageSearch:")]; len(args) > 0 && args[0].Amount != search.DefaultAmount {
			t.Errorf("%s: amount = %d, want %d", s.name, args[0].Amount, search.DefaultAmount)
		}
	}
}

// waifu fetches without a query, so its bare word is never a free menu.
func TestCarigambarBareWaifuIsCharged(t *testing.T) {
	for _, raw := range []string{"waifu", "WAIFU", "-waifu"} {
		h := newImgHarness(t)
		before := h.balance(t)
		h.send(userJID, userJID, "carigambar", raw, nil)
		if got, want := before-h.balance(t), int64(credits.CommandCost("waifu").Cost); got != want {
			t.Errorf("%q: charged %d, want %d", raw, got, want)
		}
	}
}
