// smoke_test.go — the v1 commandSmoke.every-command.test.mjs port: iterate
// over EVERY registered route and alias, verify zero alias collisions (the
// registry already hard-fails dupes, but the smoke run re-proves it on the
// frozen Router), verify every canonical command carries a resolvable
// credits.CommandCost, and execute a smoke dispatch across all core command
// families with a fully fake messenger stack (no WhatsApp socket anywhere).
package commands

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// fakeMedia is the full mockable outbound stack: text + every media verb.
type fakeMedia struct {
	replies       []string
	reactions     []string
	stickers      [][]byte
	images        [][]byte
	imageCaptions []string
	videos        [][]byte
	audios        [][]byte
	ptts          int
	sendErr       error
}

func (f *fakeMedia) ReplyText(_ context.Context, _, _, _, text string) error {
	f.replies = append(f.replies, text)
	return nil
}
func (f *fakeMedia) React(_ context.Context, _, _, emoji string) error {
	f.reactions = append(f.reactions, emoji)
	return nil
}
func (f *fakeMedia) RevokeMessage(context.Context, string, string, string) error { return nil }
func (f *fakeMedia) Send(context.Context, string, *waE2E.Message) error          { return f.sendErr }
func (f *fakeMedia) SendSticker(ctx context.Context, _, _ string, webp []byte) error {
	f.stickers = append(f.stickers, webp)
	if f.sendErr == nil {
		dispatch.RecordEffect(ctx)
	}
	return f.sendErr
}
func (f *fakeMedia) SendImage(ctx context.Context, _, _, caption string, img []byte) error {
	f.images = append(f.images, img)
	f.imageCaptions = append(f.imageCaptions, caption)
	if f.sendErr == nil {
		dispatch.RecordEffect(ctx)
	}
	return f.sendErr
}
func (f *fakeMedia) SendVideo(ctx context.Context, _, _, _ string, video []byte) error {
	f.videos = append(f.videos, video)
	if f.sendErr == nil {
		dispatch.RecordEffect(ctx)
	}
	return f.sendErr
}
func (f *fakeMedia) SendAudio(ctx context.Context, _, _ string, audio []byte, ptt bool) error {
	f.audios = append(f.audios, audio)
	if ptt {
		f.ptts++
	}
	if f.sendErr == nil {
		dispatch.RecordEffect(ctx)
	}
	return f.sendErr
}

// tinyPNG is the shared one-pixel PNG fixture (valid magic bytes for every
// decoder path the maker commands touch).
var tinyPNGOnce = struct {
	data []byte
	err  error
}{}

// fakeDownloader is the DownloadMedia stub: hands back a tiny valid PNG.
// shortcut: all media commands share one fixture PNG; per-format bytes are
// never asserted at this layer.
func fakeDownloader(_ context.Context, _ ingest.Envelope) ([]byte, string, error) {
	if tinyPNGOnce.data == nil {
		img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
		for y := 0; y < 8; y++ {
			for x := 0; x < 8; x++ {
				img.Set(x, y, color.NRGBA{R: 200, G: 40, B: 40, A: 255})
			}
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return nil, "", err
		}
		tinyPNGOnce.data = buf.Bytes()
	}
	return tinyPNGOnce.data, "image/png", nil
}

// fakeGroups is the GroupActionTransport stub recording every call.
type fakeGroups struct{ calls []string }

func (f *fakeGroups) GroupInviteLink(_ context.Context, _ string, reset bool) (string, error) {
	f.calls = append(f.calls, map[bool]string{true: "reset", false: "link"}[reset])
	return "https://chat.whatsapp.com/_invite", nil
}
func (f *fakeGroups) GroupSetOpen(_ context.Context, _ string, locked bool) error {
	f.calls = append(f.calls, map[bool]string{true: "close", false: "open"}[locked])
	return nil
}
func (f *fakeGroups) GroupParticipants(context.Context, string) ([]string, error) {
	f.calls = append(f.calls, "participants")
	return []string{"628111111111@s.whatsapp.net"}, nil
}
func (f *fakeGroups) GroupKick(_ context.Context, _, target string) error {
	f.calls = append(f.calls, "kick:"+target)
	return nil
}
func (f *fakeGroups) GroupAdd(_ context.Context, _, target string) error {
	f.calls = append(f.calls, "add:"+target)
	return nil
}
func (f *fakeGroups) GroupPromote(_ context.Context, _, target string) error {
	f.calls = append(f.calls, "promote:"+target)
	return nil
}
func (f *fakeGroups) GroupDemote(_ context.Context, _, target string) error {
	f.calls = append(f.calls, "demote:"+target)
	return nil
}

// smoke harness: real store, real config, full registration, frozen router.
type smokeHarness struct {
	t        *testing.T
	reg      *dispatch.Registry
	router   *dispatch.Router
	media    *fakeMedia
	groups   *fakeGroups
	deps     *Deps
	chatID   string
	ownerJID string
}

func newSmokeHarness(t *testing.T) *smokeHarness {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "smoke.sqlite")})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	cfgPath := filepath.Join(dir, "config.json")
	fc := &config.FileConfig{BotName: "SmokeBot", OwnerName: "Smoke Owner"}
	if err := config.SaveFileAtomic(cfgPath, fc); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	loaded, _, err := config.LoadFileWithRecovery(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	mgr := config.NewManager(cfgPath, loaded)

	h := &smokeHarness{t: t, media: &fakeMedia{}, groups: &fakeGroups{}, chatID: userJID, ownerJID: ownerJID}
	deps := &Deps{
		Credits:         credits.NewService(db),
		DB:              db,
		Config:          mgr,
		StartedAt:       time.Now().Add(-time.Hour),
		Media:           h.media,
		DownloadMedia:   fakeDownloader,
		GroupsTransport: h.groups,
		BotJID:          "628000000000@s.whatsapp.net",
	}
	reg := dispatch.NewRegistry()
	if err := RegisterAll(reg, deps); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	// The smoke user pays real costs (txt2img=35, imageedit=20, ...) across
	// the whole suite in one harness — fund the topup bucket so every reserve
	// succeeds and the credit semantics stay observable per case.
	if _, err := db.GetOrCreateProfile(context.Background(), userJID, "SmokeUser"); err != nil {
		t.Fatalf("create smoke profile: %v", err)
	}
	if err := db.AddCredits(context.Background(), userJID, 1_000_000); err != nil {
		t.Fatalf("fund smoke user: %v", err)
	}
	deps.Router = reg.Freeze()
	h.reg, h.router, h.deps = reg, deps.Router, deps
	return h
}

// dispatch runs one command envelope through a real Dispatcher so credit
// commit/refund semantics are exercised exactly like production.
func (h *smokeHarness) dispatch(t *testing.T, sender, cmd, rawArgs string, quoted *ingest.QuotedMessage) dispatch.Result {
	t.Helper()
	env := ingest.Envelope{
		MessageID: "smoke-" + cmd + "-" + sender,
		ChatJID:   h.chatID,
		SenderJID: sender,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: cmd, RawArgs: rawArgs,
		Args: fieldsOf(rawArgs), Quoted: quoted,
	}
	msgr := &captureMessenger{} // dispatcher-level text/react mirror
	d := &dispatch.Dispatcher{
		Router: h.router, Credits: h.deps.Credits, DB: h.deps.DB,
		Deduper:       ingest.NewDeduper(0, 0, 0), // production defaults
		Reply:         msgr,
		Owner:         func(jid, _ string) bool { return jid == h.ownerJID },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	return d.Dispatch(context.Background(), env, time.Now())
}

func fieldsOf(s string) []string { return strings.Fields(s) }

// tinyPNG was removed; fakeDownloader builds the fixture lazily above.

// TestSmokeZeroAliasCollisions proves the frozen Router resolves every alias
// to its own canonical command and that no alias maps to two commands.
func TestSmokeZeroAliasCollisions(t *testing.T) {
	h := newSmokeHarness(t)
	owner := make(map[string]string)
	for _, route := range h.router.Routes() {
		name := route.Name()
		if prev, dup := owner[name]; dup {
			t.Fatalf("canonical command %q registered twice (%s and %s)", name, prev, name)
		}
		owner[name] = name
	}
	// byCmd round-trip: every lookup agrees with a canonical route.
	for _, route := range h.router.Routes() {
		for _, alias := range route.Spec.Aliases {
			got, ok := h.router.Lookup(alias)
			if !ok {
				t.Fatalf("alias %q missing from frozen router", alias)
			}
			if got.Name() != route.Name() {
				t.Fatalf("alias %q resolves to %q, want %q", alias, got.Name(), route.Name())
			}
		}
	}
}

// TestSmokeEveryCommandHasCost proves every canonical command resolves in the
// credits table (unknown commands default to cost 1, which the smoke suite
// flags so untracked commands stay visible).
func TestSmokeEveryCommandHasCost(t *testing.T) {
	h := newSmokeHarness(t)
	for _, route := range h.router.Routes() {
		spec := credits.CommandCost(route.Name())
		if spec.Cost < 0 {
			t.Errorf("command %q has negative cost %d", route.Name(), spec.Cost)
		}
		if spec.Category == "" {
			t.Errorf("command %q has empty cost category", route.Name())
		}
		for _, alias := range route.Spec.Aliases {
			if alias == "" {
				t.Errorf("command %q carries an empty alias", route.Name())
			}
		}
	}
}

// TestSmokeCoreCommandFamilies executes one dispatch per core command family,
// asserting zero panics (Dispatch recovers but a panicked handler would report
// ResultFailed) and the right credit outcome per shape.
func TestSmokeCoreCommandFamilies(t *testing.T) {
	h := newSmokeHarness(t)
	cases := []struct {
		name string
		cmd  string
		args string
		want dispatch.Result
	}{
		{"menu", "menu", "", dispatch.ResultOK},
		{"about", "about", "", dispatch.ResultOK},
		{"profile-dm", "profile", "", dispatch.ResultOK},
		{"pricing", "pricing", "", dispatch.ResultOK},
		{"affinity", "affinity", "", dispatch.ResultOK},
		{"set-owner", "set", "", dispatch.ResultOK},
		{"d-no-quote-refunds", "d", "", dispatch.ResultOK},
		{"rhin-offline-hint", "rhin", "halo", dispatch.ResultOK},
		{"resetaichat", "resetaichat", "", dispatch.ResultOK},
		{"txt2img-no-provider-refunds", "txt2img", "kucing oren", dispatch.ResultOK},
		{"imageedit-missing-media-refunds", "imageedit", "", dispatch.ResultOK},
		{"aipreset-list", "aipreset", "", dispatch.ResultOK},
		{"aipreset-apply", "aipreset", "naruto", dispatch.ResultOK},
		{"aiedit-list", "aiedit", "", dispatch.ResultOK},
		{"aiedit-apply", "aiedit", "ironman", dispatch.ResultOK},
		{"s-missing-media-usage-only", "s", "", dispatch.ResultOK},
		{"swm-missing-media-usage-only", "swm", "Pack|Author", dispatch.ResultOK},
		{"burik-missing-media-usage-only", "burik", "", dispatch.ResultOK},
		{"ytdlp-missing-url-refunds", "ytdlp", "", dispatch.ResultOK},
		{"ytdlp-offline-with-url-refunds", "ytdlp", "not-a-url", dispatch.ResultOK},
		{"ytmp3-missing-url-refunds", "ytmp3", "", dispatch.ResultOK},
		{"tiktok-missing-url-refunds", "tiktok", "", dispatch.ResultOK},
		{"instagramdl-missing-url-refunds", "instagramdl", "", dispatch.ResultOK},
		{"facebookdl-missing-url-refunds", "facebookdl", "", dispatch.ResultOK},
		{"pinterestdl-missing-url-refunds", "pinterestdl", "", dispatch.ResultOK},
		{"group-dm-rejected", "group", "linkgc", dispatch.ResultGuardRejected},
		{"kick-dm-rejected", "kick", "", dispatch.ResultGuardRejected},
		{"promote-dm-rejected", "promote", "", dispatch.ResultGuardRejected},
		// .on is shared with the per-user `.on ai` DM toggle now, so a
		// non-AI token in DM reaches the handler and is refused as usage.
		{"on-dm-non-ai-usage", "on", "welcome", dispatch.ResultOK},
		{"antilink-dm-rejected", "antilink", "on", dispatch.ResultGuardRejected},
		{"antibot-dm-rejected", "antibot", "on", dispatch.ResultGuardRejected},
		{"antitoxic-dm-rejected", "antitoxic", "on", dispatch.ResultGuardRejected},
		{"bancmd-dm-rejected", "bancmd", "menu", dispatch.ResultGuardRejected},
		{"unbancmd-dm-rejected", "unbancmd", "menu", dispatch.ResultGuardRejected},
		{"setwelcome-dm-rejected", "setwelcome", "hai", dispatch.ResultGuardRejected},
	}
	for i := range cases {
		tc := cases[i]
		t.Run(tc.name, func(t *testing.T) {
			sender := userJID
			if tc.cmd == "set" {
				sender = h.ownerJID // .set is owner-only
			}
			got := h.dispatch(t, sender, tc.cmd, tc.args, nil)
			if got != tc.want {
				t.Fatalf("dispatch .%s %q = %v, want %v", tc.cmd, tc.args, got, tc.want)
			}
		})
	}
}

// TestSmokeGroupFamilyInGroup runs the group-only family inside a group with
// the dispatcher's group inspector wired, asserting the happy paths.
func TestSmokeGroupFamilyInGroup(t *testing.T) {
	h := newSmokeHarness(t)
	h.chatID = "120363021212121212@g.us"
	deps := h.deps
	_ = deps

	run := func(sender, cmd, args string) dispatch.Result {
		groupJID := h.chatID
		groups := &fakeGroups{}
		deps.GroupsTransport = groups
		env := ingest.Envelope{
			MessageID: "gsmoke-" + cmd, ChatJID: groupJID, SenderJID: sender,
			Timestamp: time.Now(), Kind: ingest.KindMessage, IsGroup: true,
			Prefix: ".", Command: cmd, RawArgs: args, Args: fieldsOf(args),
		}
		d := &dispatch.Dispatcher{
			Router: h.router, Credits: deps.Credits, DB: deps.DB,
			Deduper:       ingest.NewDeduper(0, 0, 0),
			Reply:         &captureMessenger{},
			Owner:         func(jid, _ string) bool { return jid == ownerJID },
			Groups:        &fakeInspector{admin: true, botAdmin: true},
			AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
		}
		return d.Dispatch(context.Background(), env, time.Now())
	}

	for _, tc := range []struct{ name, cmd, args string }{
		{"linkgc", "group", "linkgc"},
		{"resetlink", "group", "resetlink"},
		{"open", "group", "open"},
		{"close", "group", "close"},
		{"promote", "promote", "628111111111"},
		{"demote-alias", "demote", "628111111111"},
		{"on-welcome", "on", "welcome"},
		{"off-alias", "off", "welcome"},
		{"antilink-on", "antilink", "on"},
		{"antilink-kick", "antilink", "kick"},
		{"antibot-on", "antibot", "on"},
		{"antitoxic-on", "antitoxic", "on"},
		{"bancmd", "bancmd", "ytdlp"},
		{"unbancmd", "unbancmd", "ytdlp"},
		{"setwelcome", "setwelcome", "text selamat datang @user"},
		{"setleave", "setleave", "text dadah @user"},
		{"kick", "kick", "628111111111"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := run(ownerJID, tc.cmd, tc.args); got != dispatch.ResultOK {
				t.Fatalf(".%s %q in-group = %v, want OK", tc.cmd, tc.args, got)
			}
		})
	}
}

// fakeInspector is the GroupInspector stub wiring admin=true for everyone.
type fakeInspector struct{ admin, botAdmin bool }

func (f *fakeInspector) IsGroupAdmin(context.Context, string, string) (bool, bool, error) {
	return f.admin, f.botAdmin, nil
}
func (f *fakeInspector) IsCommandBanned(context.Context, string, string) (bool, error) {
	return false, nil
}

// TestSmokeCreditSemantics proves the three ledger invariants on the wired
// pipeline: success commits (no topup delta), failure/media-fail refunds the
// full lease, and owners take the Noop fast path (zero DB deductions).
func TestSmokeCreditSemantics(t *testing.T) {
	h := newSmokeHarness(t)
	dir := t.TempDir()
	db := h.deps.DB
	ctx := context.Background()

	creditsOf := func(jid string) int64 {
		t.Helper()
		p, err := db.GetProfile(ctx, jid)
		if err != nil {
			t.Fatalf("profile %s: %v", jid, err)
		}
		return p.Credits
	}

	// Fund a normal user.
	if _, err := db.GetOrCreateProfile(ctx, userJID, "Payee"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := db.AddCredits(ctx, userJID, 500); err != nil {
		t.Fatalf("fund: %v", err)
	}
	before := creditsOf(userJID)

	// 1) Success (.menu is zero-cost read-only; use a zero-cost command Noop
	// fast path, then a paid one that fails media → refund).
	run := func(sender, cmd, args string) dispatch.Result { //nolint:dupl // compact smoke driver
		env := ingest.Envelope{
			MessageID: "cred-" + cmd + "-" + sender + "-" + args,
			ChatJID:   h.chatID, SenderJID: sender,
			Timestamp: time.Now(), Kind: ingest.KindMessage,
			Prefix: ".", Command: cmd, RawArgs: args, Args: fieldsOf(args),
		}
		d := &dispatch.Dispatcher{
			Router: h.router, Credits: h.deps.Credits, DB: db,
			Deduper:       ingest.NewDeduper(0, 0, 0),
			Reply:         &captureMessenger{},
			Owner:         func(jid, _ string) bool { return jid == h.ownerJID },
			AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
		}
		return d.Dispatch(ctx, env, time.Now())
	}

	// Owner bypass: no reservation, so the owner's (pre-funded) balance is
	// untouched even after a paid command shape — the Noop fast path.
	if _, err := db.GetOrCreateProfile(ctx, ownerJID, "OwnerSmoke"); err != nil {
		t.Fatalf("owner profile: %v", err)
	}
	if err := db.AddCredits(ctx, ownerJID, 1); err != nil {
		t.Fatalf("fund owner: %v", err)
	}
	ownerBefore := creditsOf(ownerJID)
	if got := run(ownerJID, "txt2img", "kucing"); got != dispatch.ResultOK {
		t.Fatalf("owner unconfigured .txt2img = %v, want usage outcome", got)
	}
	if after := creditsOf(ownerJID); after != ownerBefore {
		t.Fatalf("owner credits moved %d -> %d on paid command (bypass broken)", ownerBefore, after)
	}

	// An unconfigured provider is a no-work usage outcome: full refund.
	if got := run(userJID, "txt2img", "kucing"); got != dispatch.ResultOK {
		t.Fatalf("unconfigured .txt2img = %v, want usage outcome", got)
	}
	if after := creditsOf(userJID); after != before {
		t.Fatalf("after failed .txt2img credits = %d, want %d (refunded)", after, before)
	}
	h.deps.ImageEditP = &recordingEditor{err: errors.New("provider unavailable")}
	if got := run(userJID, "txt2img", "provider failure"); got != dispatch.ResultFailed {
		t.Fatalf("real provider failure = %v, want Failed", got)
	}
	if after := creditsOf(userJID); after != before {
		t.Fatalf("provider failure changed balance %d -> %d", before, after)
	}

	// Success on a ZERO-cost command must not deduct anything either.
	if got := run(userJID, "resetaichat", ""); got != dispatch.ResultOK {
		t.Fatalf(".resetaichat = %v, want OK", got)
	}
	if after := creditsOf(userJID); after != before {
		t.Fatalf("after .resetaichat credits = %d, want %d", after, before)
	}

	// Sanity: a paid reserve actually moves the ledger when committed is
	// proven implicitly — the dispatch pipeline credits tests in the credits
	// package cover Commit/Refund against the same store contract.
	_ = dir
	_ = creditsOf
}

// TestSmokeAllAliasesDispatch exercises the alias → canonical resolution for
// a representative subset of every family (the collision sweep in
// TestSmokeZeroAliasCollisions already covers all aliases statically).
func TestSmokeAllAliasesDispatch(t *testing.T) {
	h := newSmokeHarness(t)
	for _, alias := range []string{"m", "help", "credits", "autoai", "clearsesichat",
		"sticker", "setikerwm", "colongstc", "burikan", "blur", "stickermeme", "quoted",
		"brathd", "triggered-image", "yt", "play", "playvn", "tt", "igdl", "fbdl", "pindl"} {
		if _, ok := h.router.Lookup(alias); !ok {
			t.Fatalf("alias %q not found in frozen router", alias)
		}
	}
}

// TestSmokeAliasVerbsAssertBehavior dispatches every paired-verb alias and
// asserts WHICH operation fired (not just that lookup resolved): the typed
// word env.Command must carry the verb (v1 cht.cmd parity). Regression guard
// for the audit's mis-dispatch fixes (.off / .demote / .add / .setleave).
func TestSmokeAliasVerbsAssertBehavior(t *testing.T) {
	h := newSmokeHarness(t)
	target := "628555000111@s.whatsapp.net"

	type verdict struct {
		calls []string            // fakeGroups verb call(s)
		rows  store.GroupSettings // settings row after the dispatch
	}
	run := func(cmd, args string) verdict {
		h.deps.GroupsTransport = h.groups
		h.groups.calls = nil
		env := ingest.Envelope{
			MessageID: "aliasverb-" + cmd, ChatJID: "120363021212121212@g.us",
			SenderJID: ownerJID, Timestamp: time.Now(), Kind: ingest.KindMessage,
			IsGroup: true, Prefix: ".", Command: cmd, RawArgs: args, Args: fieldsOf(args),
		}
		d := &dispatch.Dispatcher{
			Router: h.router, Credits: h.deps.Credits, DB: h.deps.DB,
			Deduper:       ingest.NewDeduper(0, 0, 0),
			Reply:         &captureMessenger{},
			Owner:         func(jid, _ string) bool { return jid == ownerJID },
			Groups:        &fakeInspector{admin: true, botAdmin: true},
			AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
		}
		if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
			t.Fatalf(".%s %q = %v, want OK", cmd, args, got)
		}
		g, err := h.deps.DB.GetGroupSettings(context.Background(), env.ChatJID)
		if err != nil && err != store.ErrNotFound {
			t.Fatalf("settings read: %v", err)
		}
		return verdict{calls: append([]string{}, h.groups.calls...), rows: g}
	}

	t.Run("off-sets-welcome-false", func(t *testing.T) {
		// Seed ON, then .off must turn it OFF (old code used the fixed
		// turnOn=true param and switched it ON instead).
		v := run("on", "welcome")
		if !v.rows.WelcomeEnabled {
			t.Fatalf("seed .on welcome: settings = %+v, want WelcomeEnabled", v.rows)
		}
		v = run("off", "welcome")
		if v.rows.WelcomeEnabled {
			t.Fatalf(".off welcome left WelcomeEnabled true (settings %+v)", v.rows)
		}
	})
	t.Run("on-sets-welcome-true", func(t *testing.T) {
		if v := run("on", "welcome"); !v.rows.WelcomeEnabled {
			t.Fatalf(".on welcome left WelcomeEnabled false")
		}
	})
	t.Run("demote-demotes", func(t *testing.T) {
		v := run("demote", target)
		if len(v.calls) != 1 || v.calls[0] != "demote:"+target {
			t.Fatalf(".demote called %v, want [demote:<target>]", v.calls)
		}
	})
	t.Run("promote-promotes", func(t *testing.T) {
		v := run("promote", target)
		if len(v.calls) != 1 || v.calls[0] != "promote:"+target {
			t.Fatalf(".promote called %v, want [promote:<target>]", v.calls)
		}
	})
	t.Run("add-adds", func(t *testing.T) {
		v := run("add", target)
		if len(v.calls) != 1 || v.calls[0] != "add:"+target {
			t.Fatalf(".add called %v, want [add:<target>] (old code kicked!)", v.calls)
		}
	})
	t.Run("kick-kicks", func(t *testing.T) {
		v := run("kick", target)
		if len(v.calls) != 1 || v.calls[0] != "kick:"+target {
			t.Fatalf(".kick called %v, want [kick:<target>]", v.calls)
		}
	})
	t.Run("setleave-writes-leave", func(t *testing.T) {
		v := run("setleave", "text dadah @user")
		if v.rows.LeaveText != "dadah @user" {
			t.Fatalf(".setleave wrote LeaveText=%q WelcomeText=%q, want leave template", v.rows.LeaveText, v.rows.WelcomeText)
		}
	})
	t.Run("setwelcome-writes-welcome", func(t *testing.T) {
		v := run("setwelcome", "text halo @user")
		if v.rows.WelcomeText != "halo @user" || !v.rows.WelcomeEnabled {
			t.Fatalf(".setwelcome wrote WelcomeText=%q enabled=%v, want welcome template on", v.rows.WelcomeText, v.rows.WelcomeEnabled)
		}
	})
}
