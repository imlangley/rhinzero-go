// rhinapi_game_data_test.go — source-grounded R11 non-quiz game-data tests.
// All provider traffic is a fake transport; no WA, network, credits or quiz
// state is used.
package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

const rhinAPIGameFixture = `{"data":{"mode":"build","source":"pokemon","items":[{"id":"1","title":"Pikachu","subtitle":"Mouse Pokémon","poster":"https://93.184.216.34/p.png","url":"https://93.184.216.34/p","fields":{"types":"electric","height":"0.4","secret":"jangan tampil"}}]}}`

func gameDataDeps(t *testing.T, transport http.RoundTripper) (*Deps, *captureMessenger) {
	t.Helper()
	u, _, msgr := newTestUtilDeps(t)
	u.deps.RhinAPI = newRhinAPITestClient(t, transport)
	// Default text fallback: a body-only page renders through cc.Reply, which
	// the tests wire to msgr. Tests needing native buttons override the picker.
	u.deps.RhinAPIPicker = NewRhinAPIPicker(&Deps{})
	return u.deps, msgr
}

func gameDataCC(raw string, msgr dispatch.ReplyMessenger) *dispatch.CommandContext {
	return &dispatch.CommandContext{
		Envelope: ingest.Envelope{
			ChatJID: userJID, SenderJID: userJID, Command: "kataloggame", RawArgs: raw,
		},
		Reply: msgr,
	}
}

func TestRhinAPIGameDataRegistration(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := RegisterRhinAPIGameDataCommands(reg, &Deps{}); err != nil {
		t.Fatalf("register: %v", err)
	}
	router := reg.Freeze()
	for _, name := range []string{"mlbb", "kataloggame", "mlbbapi", "gameapi"} {
		route, ok := router.Lookup(name)
		if !ok || route.Spec.Handler == nil {
			t.Fatalf("route %q missing", name)
		}
		if name == "mlbb" || name == "kataloggame" {
			if len(route.Spec.FreeMenuArgs) != 1 || route.Spec.FreeMenuArgs[0] != "" {
				t.Fatalf("route %q FreeMenuArgs = %v, want only the no-fetch noarg", name, route.Spec.FreeMenuArgs)
			}
		}
	}
	if err := RegisterRhinAPIGameDataCommands(dispatch.NewRegistry(), &Deps{}); err != nil {
		t.Fatalf("register into fresh registry: %v", err)
	}
}

func TestRhinAPIGameDataModesAndSources(t *testing.T) {
	cases := []struct {
		name    string
		command string
		raw     string
		route   string
		params  map[string]string
	}{
		{"mlbb build", "mlbb", "build fanny", "/v1/games/mlbb", map[string]string{"mode": "build", "q": "fanny"}},
		{"mlbb counter", "mlbb", "counter layla", "/v1/games/mlbb", map[string]string{"mode": "counter", "q": "layla"}},
		{"mlbb tier", "mlbb", "tier", "/v1/games/mlbb", map[string]string{"mode": "tier"}},
		{"mlbb equipment", "mlbb", "equipment", "/v1/games/mlbb", map[string]string{"mode": "equipment"}},
		{"mlbb synergy", "mlbb", "synergy layla", "/v1/games/mlbb", map[string]string{"mode": "synergy", "q": "layla"}},
		{"mlbb damage", "mlbb", "damage layla", "/v1/games/mlbb", map[string]string{"mode": "damage", "q": "layla"}},
		{"pokemon", "kataloggame", "pokemon pikachu", "/v1/games/catalog", map[string]string{"source": "pokemon", "q": "pikachu"}},
		{"dragonball", "kataloggame", "dragonball goku", "/v1/games/catalog", map[string]string{"source": "dragonball", "q": "goku"}},
		{"giveaway", "kataloggame", "giveaway", "/v1/games/catalog", map[string]string{"source": "giveaway"}},
		{"free game platform", "kataloggame", "free-game --platform epic", "/v1/games/catalog", map[string]string{"source": "free-game", "platform": "epic"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotURL string
			msgr := &pickerTestMessenger{}
			deps, _ := gameDataDeps(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				gotURL = r.URL.String()
				return rhinAPIJSONResponse(r, http.StatusOK, rhinAPIGameFixture), nil
			}))
			g := &rhinAPIGameData{deps: deps}
			handler := map[string]func(context.Context, *dispatch.CommandContext) error{
				"mlbb": g.mlbbCmd(), "kataloggame": g.gameCatalogCmd(),
			}[tc.command]
			if err := handler(context.Background(), gameDataCC(tc.raw, msgr)); err != nil {
				t.Fatalf("handler: %v", err)
			}
			if !strings.Contains(gotURL, tc.route) {
				t.Fatalf("url = %q, want route %q", gotURL, tc.route)
			}
			for key, want := range tc.params {
				if !strings.Contains(gotURL, key+"="+want) {
					t.Fatalf("url %q missing %s=%s", gotURL, key, want)
				}
			}
			body := msgr.result(t, []string{"Pikachu", "https://93.184.216.34/p", "https://93.184.216.34/p.png"})
			if len(msgr.native) != 1 || len(msgr.replies) != 0 || strings.Contains(body, "secret") || strings.Contains(body, "jangan tampil") {
				t.Fatalf("unexpected game result: %s", body)
			}
			var payload struct {
				Data gameDataResponse `json:"data"`
			}
			if err := json.Unmarshal([]byte(rhinAPIGameFixture), &payload); err != nil {
				t.Fatal(err)
			}
			pages := gameDataPages("Game", payload.Data, "", "build")
			if len(pages) != 1 || len(pages[0].CTAs) == 0 || pages[0].CTAs[0].URL != "https://93.184.216.34/p" {
				t.Fatal("missing item CTA")
			}
		})
	}
}

func TestRhinAPIGameDataNoArgPickerFree(t *testing.T) {
	for _, tc := range []struct{ command, raw, want string }{
		{"mlbb", "", "Mobile Legends"},
		{"kataloggame", "", "Katalog Game"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			deps, _ := gameDataDeps(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				t.Fatal("noarg picker must not call RhinAPI")
				return nil, nil
			}))
			sender := &pickerTestSender{}
			deps.RhinAPIPicker = NewRhinAPIPicker(&Deps{InteractiveSender: sender})
			g := &rhinAPIGameData{deps: deps}
			handler := map[string]func(context.Context, *dispatch.CommandContext) error{
				"mlbb": g.mlbbCmd(), "kataloggame": g.gameCatalogCmd(),
			}[tc.command]
			cc := pickerCC(userJID, userJID, &pickerTestMessenger{})
			// Empty UsageError is the dispatcher's silent-skip signal: the menu
			// was sent, but must not be treated as billed usage or a refund.
			err := handler(context.Background(), cc)
			var usage *dispatch.UsageError
			if !errors.As(err, &usage) || usage.Message != "" {
				t.Fatalf("noarg picker err = %v, want empty UsageError", err)
			}
			if len(sender.sent) != 1 || !strings.Contains(sender.sent[0].msg.String(), tc.want) || !strings.Contains(nativeBody(t, sender.sent[0].msg), "Pilih data") {
				t.Fatalf("picker sends = %d", len(sender.sent))
			}
		})
	}
}

func TestRhinAPIGameDataBadInputAndTypedErrors(t *testing.T) {
	cases := []struct {
		name   string
		raw    string
		client bool
		check  func(*testing.T, error)
	}{
		{"nil client", "build", false, func(t *testing.T, err error) {
			var usage *dispatch.UsageError
			if !errors.As(err, &usage) {
				t.Fatalf("nil client err = %v, want UsageError", err)
			}
		}},
		{"bad mode", "hack", true, func(t *testing.T, err error) {
			var usage *dispatch.UsageError
			if !errors.As(err, &usage) || !strings.Contains(usage.Message, "mlbb` buat lihat semua pilihannya") {
				t.Fatalf("bad mode err = %v", err)
			}
		}},
		{"bad platform", "free-game --platform nope", true, func(t *testing.T, err error) {
			var usage *dispatch.UsageError
			if !errors.As(err, &usage) {
				t.Fatalf("bad platform err = %v", err)
			}
		}},
		{"long query", "build " + strings.Repeat("q", 65), true, func(t *testing.T, err error) {
			var usage *dispatch.UsageError
			if !errors.As(err, &usage) || !strings.Contains(usage.Message, "64") {
				t.Fatalf("long query err = %v", err)
			}
		}},
		{"rate limited", "build layla", true, func(t *testing.T, err error) {
			var apiErr *rhinapi.Error
			if !errors.As(err, &apiErr) || apiErr.Code != "rate_limited" || apiErr.Status != http.StatusTooManyRequests {
				t.Fatalf("typed rate limit not preserved: %v", err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var transport http.RoundTripper = rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if tc.name == "rate limited" {
					return rhinAPIJSONResponse(r, http.StatusTooManyRequests, `{"error":{"code":"rate_limited","retryable":true,"outcome_unknown":false}}`), nil
				}
				return rhinAPIJSONResponse(r, http.StatusOK, rhinAPIGameFixture), nil
			})
			deps, msgr := gameDataDeps(t, transport)
			if !tc.client {
				deps.RhinAPI = nil
			}
			g := &rhinAPIGameData{deps: deps}
			err := g.mlbbCmd()(context.Background(), gameDataCC(tc.raw, msgr))
			if tc.name == "bad platform" {
				err = g.gameCatalogCmd()(context.Background(), gameDataCC(tc.raw, msgr))
			}
			if err == nil {
				t.Fatal("expected error")
			}
			tc.check(t, err)
		})
	}
}

func TestRhinAPIGameDataEmptyAndOversize(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		deps, msgr := gameDataDeps(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"mode":"tier","items":[]},"meta":{"request_id":"req","provider":"jere","attempts":1}}`), nil
		}))
		g := &rhinAPIGameData{deps: deps}
		err := g.mlbbCmd()(context.Background(), gameDataCC("tier", msgr))
		var usage *dispatch.UsageError
		if !errors.As(err, &usage) || !strings.Contains(usage.Message, "ga ada data") {
			t.Fatalf("empty result err = %v", err)
		}
		if len(msgr.replies) != 0 {
			t.Fatalf("empty result sent reply: %v", msgr.replies)
		}
	})
	t.Run("oversize", func(t *testing.T) {
		big := strings.Repeat("x", (2<<20)+1)
		deps, msgr := gameDataDeps(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			body := `{"data":{"mode":"tier","items":[{"id":"` + big + `"}]},"meta":{"request_id":"req","provider":"jere","attempts":1}}`
			return rhinAPIJSONResponse(r, http.StatusOK, body), nil
		}))
		g := &rhinAPIGameData{deps: deps}
		err := g.mlbbCmd()(context.Background(), gameDataCC("tier", msgr))
		var apiErr *rhinapi.Error
		if !errors.As(err, &apiErr) || apiErr.Code != "response_too_large" {
			t.Fatalf("oversize err = %v, want typed response_too_large", err)
		}
	})
}

// failingGameDataMessenger answers one ambiguous send and records every call;
// the handler must wrap the cause exactly once and never send again.
type failingGameDataMessenger struct {
	calls int
	err   error
}

func (m *failingGameDataMessenger) ReplyText(_ context.Context, _, _, _, _ string) error {
	m.calls++
	return m.err
}
func (m *failingGameDataMessenger) React(context.Context, string, string, string) error { return nil }
func (m *failingGameDataMessenger) RevokeMessage(context.Context, string, string, string) error {
	return nil
}
func (m *failingGameDataMessenger) Send(context.Context, string, *waE2E.Message) error {
	m.calls++
	return m.err
}

func TestRhinAPIGameDataAmbiguousSendNoReplay(t *testing.T) {
	deps, _ := gameDataDeps(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusOK, rhinAPIGameFixture), nil
	}))
	ambiguous := errors.New("ambiguous send")
	msgr := &failingGameDataMessenger{err: ambiguous}
	g := &rhinAPIGameData{deps: deps}
	cc := gameDataCC("build layla", &captureMessenger{})
	cc.Reply = msgr
	err := g.mlbbCmd()(context.Background(), cc)
	if !errors.Is(err, ambiguous) {
		t.Fatalf("ambiguous cause not preserved: %v", err)
	}
	if msgr.calls != 1 {
		t.Fatalf("reply calls = %d, want 1 (no replay after ambiguous send)", msgr.calls)
	}
}

func TestRhinAPIGameDataPrivateURLNotDisplayed(t *testing.T) {
	deps, msgr := gameDataDeps(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `{"data":{"source":"pokemon","items":[{"id":"1","title":"Internal","url":"https://127.0.0.1/private","poster":"http://example.com/p.png","fields":{}}]},"meta":{"request_id":"req","provider":"pokeapi","attempts":1}}`
		return rhinAPIJSONResponse(r, http.StatusOK, body), nil
	}))
	g := &rhinAPIGameData{deps: deps}
	if err := g.gameCatalogCmd()(context.Background(), gameDataCC("pokemon", msgr)); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if len(msgr.replies) != 1 || strings.Contains(msgr.replies[0], "127.0.0.1") ||
		strings.Contains(msgr.replies[0], "http://example.com/p.png") {
		t.Fatalf("private/http link leaked: %v", msgr.replies)
	}
}

func TestRhinAPIGameDataNoRawJSONDump(t *testing.T) {
	deps, msgr := gameDataDeps(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `{"data":{"mode":"build","items":[{"title":"Hero","fields":{"win_rate":0.53,"pick_rate":12,"ban_rate":true,"api_key":"rahasia"}}]},"meta":{"request_id":"req","provider":"jere","attempts":1}}`
		return rhinAPIJSONResponse(r, http.StatusOK, body), nil
	}))
	g := &rhinAPIGameData{deps: deps}
	if err := g.mlbbCmd()(context.Background(), gameDataCC("build layla", msgr)); err != nil {
		t.Fatalf("handler: %v", err)
	}
	got := msgr.replies[0]
	if strings.Contains(got, "rahasia") || strings.Contains(got, "{") || strings.Contains(got, `"win_rate"`) {
		t.Fatalf("raw/unknown field dumped: %s", got)
	}
	if !strings.Contains(got, "*Tingkat kemenangan*: 0,5%") || !strings.Contains(got, "*Tingkat pemilihan*: 12%") {
		t.Fatalf("typed provider fields missing: %s", got)
	}
	for _, banned := range []string{"Sumber:", "Penyedia:", "jere", "provider:"} {
		if strings.Contains(got, banned) {
			t.Fatalf("provider attribution leaked %q: %s", banned, got)
		}
	}
}

// Query max_len follows the API contract's character count; command flags must
// be explicit and --platform is single-use.
func TestRhinAPIGameDataQueryParser(t *testing.T) {
	q, _, err := gameDataQuery([]string{strings.Repeat("é", gameDataMaxQ)}, gameDataPlatforms)
	if err != nil || utf8.RuneCountInString(q) != gameDataMaxQ {
		t.Fatalf("64-rune query: q-runes=%d err=%v", utf8.RuneCountInString(q), err)
	}
	if _, _, err := gameDataQuery([]string{strings.Repeat("é", gameDataMaxQ+1)}, gameDataPlatforms); err == nil {
		t.Fatal("65-rune query should be rejected")
	}
	for _, args := range [][]string{
		{"--platform", "epic", "--platform", "pc"},
		{"--unknown", "value"},
		{"--platform", "epic"},
	} {
		platforms := gameDataPlatforms
		if len(args) == 2 && args[0] == "--platform" {
			platforms = nil // MLBB does not accept a platform option.
		}
		if _, _, err := gameDataQuery(args, platforms); err == nil {
			t.Fatalf("query args %v should be rejected", args)
		}
	}
}

func gameDataLongItemsJSON(n int) string {
	fields := []string{"roles", "lanes", "win_rate", "pick_rate", "ban_rate", "damage", "category", "score"}
	entries := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		parts := make([]string, 0, len(fields))
		for _, key := range fields {
			// Distinct per item+field so the renderer cannot dedupe them away;
			// this fixture must really overflow the picker's 8000-rune body.
			val := fmt.Sprintf("%d-%s-", i, key)
			val += strings.Repeat("f", 160-len(val))
			parts = append(parts, fmt.Sprintf(`"%s":"%s"`, key, val))
		}
		entries = append(entries, fmt.Sprintf(`{"id":"%d","title":"Hero %d","subtitle":"%s","fields":{%s}}`,
			i, i, strings.Repeat("s", 180), strings.Join(parts, ",")))
	}
	return `{"data":{"mode":"build","items":[` + strings.Join(entries, ",") + `]},"meta":{"request_id":"req","provider":"jere","attempts":1}}`
}

func gameDataLongFixtureOverflows(t *testing.T, body string) {
	t.Helper()
	var payload struct {
		Data gameDataResponse `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("decode game fixture: %v", err)
	}
	pages := gameDataPages("MLBB · build", payload.Data, "jere", "build")
	if len(pages) != 1 || len(pages[0].Choices) != len(payload.Data.Items) {
		t.Fatal("expected one full list of game details")
	}
	total := 0
	for _, choice := range pages[0].Choices {
		total += utf8.RuneCountInString(choice.Detail.Body)
	}
	if total <= rhinapiPickMaxBody {
		t.Fatalf("game fixture joined body = %d runes, want > %d to prove overflow", total, rhinapiPickMaxBody)
	}
}

// A real dispatcher/store proves static noarg menus cost no credits (and don't
// count usage), fetched data costs one credit, and cached detail taps cost zero
// credits while keeping every item reachable.
func TestRhinAPIGameDataRealDispatcherCosts(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, store.Options{AppDataPath: filepath.Join(t.TempDir(), "game.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.GetOrCreateProfile(ctx, userJID, "Tester"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := db.SetDailyCredits(ctx, userJID, 0, credits.WIBWindow(time.Now()).Key); err != nil {
		t.Fatalf("drain daily: %v", err)
	}
	body := gameDataLongItemsJSON(12)
	gameDataLongFixtureOverflows(t, body)
	fetches := 0
	client := newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		fetches++
		return rhinAPIJSONResponse(r, http.StatusOK, body), nil
	}))
	deps := &Deps{DB: db, Credits: credits.NewService(db)}
	sender := &pickerTestSender{}
	picker := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	deps.RhinAPIPicker = picker
	reg := dispatch.NewRegistry()
	if err := RegisterRhinAPIGameDataCommands(reg, deps); err != nil {
		t.Fatalf("register game routes: %v", err)
	}
	if err := picker.Register(reg); err != nil {
		t.Fatalf("register picker: %v", err)
	}
	router := reg.Freeze()
	reply := &captureMessenger{}
	d := &dispatch.Dispatcher{
		Router: router, Credits: deps.Credits, DB: db,
		Deduper: ingest.NewDeduper(0, 0, 0), Reply: reply,
		Owner:         func(string, string) bool { return false },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	dispatchOne := func(id, command, raw string, args []string) dispatch.Result {
		return d.Dispatch(ctx, ingest.Envelope{
			MessageID: id, ChatJID: userJID, SenderJID: userJID,
			Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: ".",
			Command: command, RawArgs: raw, Args: args,
		}, time.Now())
	}
	balance := func() int64 {
		p, err := db.GetProfile(ctx, credits.CanonicalUserJID(userJID))
		if err != nil {
			t.Fatalf("profile read: %v", err)
		}
		return p.Credits
	}
	transactions := func() int {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM credit_transactions`).Scan(&n); err != nil {
			t.Fatalf("transaction count: %v", err)
		}
		return n
	}

	// No provider and zero balance: static menu is still sent, with no ledger
	// row or usage increment because the handler returns empty UsageError.
	deps.RhinAPI = nil
	if got := dispatchOne("game-menu", "mlbb", "", nil); got != dispatch.ResultOK {
		t.Fatalf("MLBB menu result = %v", got)
	}
	if got := dispatchOne("catalog-menu", "kataloggame", "", nil); got != dispatch.ResultOK {
		t.Fatalf("catalog menu result = %v", got)
	}
	profile, err := db.GetProfile(ctx, credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatalf("menu profile: %v", err)
	}
	if balance() != 0 || transactions() != 0 || profile.CommandCount != 0 || len(sender.sent) != 2 || fetches != 0 {
		t.Fatalf("menus billed/counted/fetched: balance=%d tx=%d commands=%d sends=%d fetches=%d", balance(), transactions(), profile.CommandCount, len(sender.sent), fetches)
	}

	// Exactly one real fetch consumes the approved one-credit feature cost.
	deps.RhinAPI = client
	if err := db.AddCredits(ctx, userJID, 1); err != nil {
		t.Fatalf("grant fetch credit: %v", err)
	}
	if got := dispatchOne("game-fetch", "mlbb", "build fanny", []string{"build", "fanny"}); got != dispatch.ResultOK {
		t.Fatalf("fetch result = %v", got)
	}
	profile, err = db.GetProfile(ctx, credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatalf("fetch profile: %v", err)
	}
	if balance() != 0 || transactions() != 1 || profile.CommandCount != 1 || fetches != 1 {
		t.Fatalf("fetch accounting: balance=%d tx=%d commands=%d fetches=%d", balance(), transactions(), profile.CommandCount, fetches)
	}

	// Overflowed game data must expose every page as a cached detail row on the
	// real picker root; tapping all of them costs no extra fetch/credit.
	var detailIDs []string
	for _, row := range pickerListRows(t, sender.sent[len(sender.sent)-1].msg) {
		detailIDs = append(detailIDs, row.ID)
	}
	if len(detailIDs) != 12 {
		t.Fatalf("overflow game data cached detail rows = %d, want 12", len(detailIDs))
	}
	for n, detailID := range detailIDs {
		parts := strings.Fields(detailID)
		if len(parts) != 2 {
			t.Fatalf("detail id = %q", detailID)
		}
		if got := dispatchOne(fmt.Sprintf("game-detail-%d", n), "rhinapi_pick", parts[1], []string{parts[1]}); got != dispatch.ResultOK {
			t.Fatalf("cached detail %d result = %v", n, got)
		}
	}
	profile, err = db.GetProfile(ctx, credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatalf("detail profile: %v", err)
	}
	wantCommands := int64(1 + len(detailIDs))
	if balance() != 0 || transactions() != 1 || profile.CommandCount != wantCommands || fetches != 1 {
		t.Fatalf("detail accounting: balance=%d tx=%d commands=%d want=%d fetches=%d", balance(), transactions(), profile.CommandCount, wantCommands, fetches)
	}
	lines := map[string]bool{}
	for _, text := range reply.replies {
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			line = strings.TrimPrefix(line, "- ")
			lines[line] = true
		}
	}
	for i := 1; i <= 12; i++ {
		want := fmt.Sprintf("*Hero %d*", i)
		if !lines[want] {
			t.Fatalf("cached detail replies missing item %q: %v", want, reply.replies)
		}
	}
}

// gameDataPages must carry EVERY item across bounded pages — no drop after 10
// and no silent >50 cap. Bodies stay under the picker's 8000-rune hard limit.
func TestRhinAPIGameDataPagesAllItems(t *testing.T) {
	items := make([]gameDataItem, 55)
	for i := range items {
		items[i] = gameDataItem{ID: strconv.Itoa(i + 1), Title: fmt.Sprintf("Hero %d", i+1)}
	}
	pages := gameDataPages("MLBB", gameDataResponse{Items: items}, "jere", "build")
	if len(pages) != 1 || len(pages[0].Choices) != 55 {
		t.Fatalf("pages = %d, want one full list of 55 items", len(pages))
	}
	var joined strings.Builder
	for _, page := range pages {
		if utf8.RuneCountInString(page.Body) > 8000 {
			t.Fatalf("page body too large: %d runes", utf8.RuneCountInString(page.Body))
		}
		for i, choice := range page.Choices {
			if choice.Title != items[i].Title || choice.Detail == nil || utf8.RuneCountInString(choice.Detail.Body) > rhinapiPickMaxBody {
				t.Fatalf("missing or oversized result %d", i)
			}
			joined.WriteString(choice.Detail.Body)
		}
	}
	for i := 1; i <= len(items); i++ {
		if !strings.Contains(joined.String(), fmt.Sprintf("Hero %d", i)) {
			t.Fatalf("item %d dropped from pagination", i)
		}
	}
	if strings.Contains(joined.String(), "hasil lagi") {
		t.Fatal("items truncated with a '+N hasil lagi' marker")
	}
}

// Cached details reuse the picker's frozen chunks: one upstream fetch, then
// every item stays reachable via opaque detail IDs without a second call.
func TestRhinAPIGameDataCachedPagingOneFetch(t *testing.T) {
	body := gameDataLongItemsJSON(12)
	gameDataLongFixtureOverflows(t, body)
	fetches := 0
	deps, _ := gameDataDeps(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		fetches++
		return rhinAPIJSONResponse(r, http.StatusOK, body), nil
	}))
	sender := &pickerTestSender{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	deps.RhinAPIPicker = p
	router := pickerRouter(t, p)
	msgr := &pickerTestMessenger{}
	cc := pickerCC(userJID, userJID, msgr)
	cc.Envelope.Command = "mlbb"
	cc.Envelope.RawArgs = "build layla"
	g := &rhinAPIGameData{deps: deps}
	if err := g.mlbbCmd()(context.Background(), cc); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if fetches != 1 || len(sender.sent) != 1 {
		t.Fatalf("fetches=%d sends=%d, want 1/1", fetches, len(sender.sent))
	}
	if body := nativeBody(t, sender.sent[0].msg); strings.Contains(body, strings.Repeat("f", 160)) {
		t.Fatal("root body joined overflow details instead of concise overview")
	}
	if quick := pickerQuickIDs(t, sender.sent[0].msg); len(quick) != 0 {
		t.Fatalf("root quick replies = %v, want no navigation", quick)
	}
	var detailIDs []string
	for _, row := range pickerListRows(t, sender.sent[0].msg) {
		detailIDs = append(detailIDs, row.ID)
	}
	if len(detailIDs) != 12 {
		t.Fatalf("cached detail rows = %d, want 12", len(detailIDs))
	}
	if _, err := pickerTap(t, router, msgr, cc.Envelope, detailIDs[len(detailIDs)-1]); err != nil {
		t.Fatalf("tap cached detail: %v", err)
	}
	if fetches != 1 {
		t.Fatalf("cached detail refetched: fetches = %d", fetches)
	}
	if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[len(msgr.replies)-1], "Hero 12") {
		t.Fatalf("last cached detail missing final item: %v", msgr.replies)
	}
}

func TestRhinAPIGameDataSourceEnums(t *testing.T) {
	if got := strings.Join(gameDataMLBBModes, ","); got != "build,counter,tier,equipment,synergy,damage" {
		t.Fatalf("modes = %q", got)
	}
	if got := strings.Join(gameDataCatalogSources, ","); got != "pokemon,dragonball,giveaway,free-game" {
		t.Fatalf("sources = %q", got)
	}
	if got := strings.Join(gameDataPlatforms, ","); got != "steam,pc,epic,all" {
		t.Fatalf("platforms = %q", got)
	}
}
