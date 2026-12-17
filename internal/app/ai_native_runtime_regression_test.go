// ai_native_runtime_regression_test.go — native (non-bridged) AI tools proven
// through the real inbound path: WA frame → ingest → dispatcher → PEL engine →
// scripted model tool call → real native tool → second model round → one reply.
// The tool result text asserted here is what the model was actually handed.
package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

const nativeUser = "6281111111111@s.whatsapp.net"

// nativeApp boots the headless app and wires the persona cache the AI turns
// need. Provider/tool wiring is per test.
func nativeApp(t *testing.T) (*App, *captureReply) {
	t.Helper()
	a, replies := e2eApp(t)
	cache, err := composer.NewPersonaCache("../../persona")
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	deps.AI.Prompt.Cache = cache
	return a, replies
}

func nativeSeedUser(t *testing.T, a *App, jid string) {
	t.Helper()
	ctx := context.Background()
	if _, err := a.Store.GetOrCreateProfile(ctx, jid, "tester"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := a.Store.AddCredits(ctx, jid, 100); err != nil {
		t.Fatalf("credits: %v", err)
	}
}

// nativeTurn runs one explicit .rhin turn through the inbound pipeline.
func nativeTurn(t *testing.T, a *App, p *scriptedToolProvider, id, text string) {
	t.Helper()
	a.pending.cmdDeps.AI.Provider = p
	if got := a.HandleInboundMessage(context.Background(), dmEvent(id, nativeUser, nativeUser, text)); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v", got)
	}
}

func nativeAssertOneCharge(t *testing.T, a *App) {
	t.Helper()
	rows := passiveLedger(t, a)
	if len(rows) != 1 || rows[0].Cost != 1 || rows[0].Refunded != 0 || rows[0].Status != "committed" {
		t.Fatalf("outer AI ledger = %+v, want one committed cost-1 row (no child charge)", rows)
	}
}

// TestAINativeRuntimeWebSearchEngine proves web_search runs from the model's
// call against the gateway and the model receives the real SERP, not a stub.
func TestAINativeRuntimeWebSearchEngine(t *testing.T) {
	a, replies := nativeApp(t)
	nativeSeedUser(t, a, nativeUser)

	var paths, auths []string
	var bodies []map[string]any
	client := &http.Client{Transport: sourceURLRoundTrip(func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		paths = append(paths, r.URL.Path)
		auths = append(auths, r.Header.Get("Authorization"))
		bodies = append(bodies, body)
		return &http.Response{
			StatusCode: 200, Header: make(http.Header), Request: r,
			Body: io.NopCloser(strings.NewReader(
				`{"results":[{"title":"Go Contexts","url":"https://go.dev/blog/context","snippet":"context deadlines"}]}`)),
		}, nil
	})}
	a.pending.cmdDeps.AI.Tools = tools.NewCatalog(nil, tools.CatalogOptions{
		APIBaseURL: "http://gw.test", APIKey: "test-key", HTTPClient: client,
	})

	p := &scriptedToolProvider{tool: "web_search", args: `{"query":"golang context timeout"}`, reply: "context punya deadline."}
	nativeTurn(t, a, p, "native-search-1", ".rhin cari info golang context timeout")

	// planning → tool round → forced final synthesis (the nonterminal tool path).
	if len(p.reqs) != 3 || !offeredTool(p.reqs[0], "web_search") {
		t.Fatalf("provider rounds = %d, web_search offered = %v", len(p.reqs), offeredTool(p.reqs[0], "web_search"))
	}
	out := p.toolTexts()
	if len(out) != 1 || !strings.Contains(out[0], "Go Contexts") || !strings.Contains(out[0], "https://go.dev/blog/context") {
		t.Fatalf("model tool result = %v, want the real SERP", out)
	}
	if len(bodies) == 0 || bodies[0]["query"] != "golang context timeout" {
		t.Fatalf("gateway first query = %v", bodies)
	}
	for i := range paths {
		if paths[i] != "/search" || auths[i] != "Bearer test-key" {
			t.Fatalf("gateway request %d path=%q auth=%q", i, paths[i], auths[i])
		}
	}
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "context punya deadline") {
		t.Fatalf("replies = %v, want one synthesized reply", replies.texts)
	}
	nativeAssertOneCharge(t, a)

	// Redelivery is a duplicate: no second gateway call, no second charge.
	calls, rows := len(bodies), len(passiveLedger(t, a))
	if got := a.HandleInboundMessage(context.Background(), dmEvent("native-search-1", nativeUser, nativeUser, ".rhin cari info golang context timeout")); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if len(bodies) != calls || len(passiveLedger(t, a)) != rows {
		t.Fatalf("duplicate replayed network/ledger: calls %d→%d rows %d→%d", calls, len(bodies), rows, len(passiveLedger(t, a)))
	}
}

// TestAINativeRuntimeWebSearchUnconfigured keeps the honest error: no gateway
// URL means the model is told so, never handed a fabricated SERP.
func TestAINativeRuntimeWebSearchUnconfigured(t *testing.T) {
	a, replies := nativeApp(t)
	nativeSeedUser(t, a, nativeUser)
	a.pending.cmdDeps.AI.Tools = tools.NewCatalog(nil, tools.CatalogOptions{})

	p := &scriptedToolProvider{tool: "web_search", args: `{"query":"golang context timeout"}`, reply: "maaf, pencarian web belum aktif."}
	nativeTurn(t, a, p, "native-search-off", ".rhin cari info golang context timeout")

	out := p.toolTexts()
	if len(out) != 1 || !strings.Contains(out[0], "API belum di set") {
		t.Fatalf("unconfigured tool result = %v, want the honest config error", out)
	}
	if strings.Contains(out[0], "Go Contexts") {
		t.Fatalf("unconfigured search fabricated results: %v", out)
	}
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "belum aktif") {
		t.Fatalf("replies = %v", replies.texts)
	}
	nativeAssertOneCharge(t, a)
}

func TestAINativeRuntimeTimeToolsEngine(t *testing.T) {
	jakarta, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Fatalf("load jakarta: %v", err)
	}
	fixed := time.Date(2026, 12, 1, 9, 30, 0, 0, jakarta)

	t.Run("time_current_time", func(t *testing.T) {
		a, replies := nativeApp(t)
		nativeSeedUser(t, a, nativeUser)
		a.pending.cmdDeps.AI.Tools = tools.NewCatalog(nil, tools.CatalogOptions{
			Now: func() time.Time { return fixed },
		})
		p := &scriptedToolProvider{tool: "time_current_time", args: `{"timezone":"Asia/Jakarta"}`, reply: "sekarang Selasa pagi."}
		nativeTurn(t, a, p, "native-time-1", ".rhin jam berapa sekarang di Jakarta")

		out := p.toolTexts()
		if len(out) != 1 || out[0] != "2026-12-01 09:30:00 (Selasa, Asia/Jakarta)" {
			t.Fatalf("time_current_time result = %v", out)
		}
		if len(replies.texts) != 1 {
			t.Fatalf("replies = %v", replies.texts)
		}
		nativeAssertOneCharge(t, a)
	})

	t.Run("get_time_wib", func(t *testing.T) {
		a, replies := nativeApp(t)
		nativeSeedUser(t, a, nativeUser)
		a.pending.cmdDeps.AI.Tools = tools.NewCatalog(nil, tools.CatalogOptions{})
		p := &scriptedToolProvider{tool: "get_time_wib", args: `{}`, reply: "ini waktu WIB."}
		nativeTurn(t, a, p, "native-time-2", ".rhin jam berapa sekarang WIB")

		out := p.toolTexts()
		if len(out) != 1 {
			t.Fatalf("get_time_wib result = %v", out)
		}
		const prefix, suffix = "Current time: ", " (WIB / Asia/Jakarta)"
		if !strings.HasPrefix(out[0], prefix) || !strings.HasSuffix(out[0], suffix) {
			t.Fatalf("get_time_wib shape = %q", out[0])
		}
		stamp := strings.TrimSuffix(strings.TrimPrefix(out[0], prefix), suffix)
		ts, err := time.ParseInLocation("2006-01-02 15:04:05 Monday", stamp, jakarta)
		if err != nil || time.Since(ts).Abs() > 3*time.Minute {
			t.Fatalf("get_time_wib stamp = %q err=%v (not current WIB)", stamp, err)
		}
		if len(replies.texts) != 1 {
			t.Fatalf("replies = %v", replies.texts)
		}
		nativeAssertOneCharge(t, a)
	})
}

// TestAINativeRuntimeAnimeEngine drives both anime tools. SSRF validation
// resolves the fixed public provider host before the request; the fake
// RoundTripper then answers it, so no provider HTTP leaves the process.
func TestAINativeRuntimeAnimeEngine(t *testing.T) {
	if _, err := net.LookupHost("graphql.anilist.co"); err != nil {
		t.Skipf("offline: SSRF validation cannot resolve the fixed AniList host: %v", err)
	}

	const fixture = `{"id":1,"idMal":21,"type":"ANIME","format":"TV","status":"FINISHED","seasonYear":1999,"averageScore":87,"siteUrl":"https://anilist.co/anime/1","title":{"romaji":"One Piece","english":"One Piece"}}`
	var bodies []map[string]any
	client := &http.Client{Transport: sourceURLRoundTrip(func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		bodies = append(bodies, body)
		query, _ := body["query"].(string)
		payload := `{"data":{"Page":{"media":[` + fixture + `]}}}`
		if strings.Contains(query, "anime: Page") {
			payload = `{"data":{"anime":{"media":[` + fixture + `]},"manga":{"media":[]}}}`
		}
		return &http.Response{
			StatusCode: 200, Header: make(http.Header), Request: r,
			Body: io.NopCloser(strings.NewReader(payload)),
		}, nil
	})}

	t.Run("anime_search", func(t *testing.T) {
		a, replies := nativeApp(t)
		nativeSeedUser(t, a, nativeUser)
		bodies = nil
		a.pending.cmdDeps.AI.Tools = tools.NewCatalog(nil, tools.CatalogOptions{HTTPClient: client})
		p := &scriptedToolProvider{tool: "anime_search", args: `{"query":"One Piece"}`, reply: "ketemu One Piece."}
		nativeTurn(t, a, p, "native-anime-1", ".rhin cari anime One Piece")

		out := p.toolTexts()
		if len(out) != 1 || !strings.Contains(out[0], "One Piece") {
			t.Fatalf("anime_search result = %v", out)
		}
		if len(bodies) == 0 {
			t.Fatal("anime_search made no provider request")
		}
		vars, _ := bodies[0]["variables"].(map[string]any)
		if vars["search"] != "One Piece" {
			t.Fatalf("anilist variables = %v", vars)
		}
		if len(replies.texts) != 1 {
			t.Fatalf("replies = %v", replies.texts)
		}
		nativeAssertOneCharge(t, a)
	})

	t.Run("anime_manga_lookup", func(t *testing.T) {
		a, replies := nativeApp(t)
		nativeSeedUser(t, a, nativeUser)
		bodies = nil
		a.pending.cmdDeps.AI.Tools = tools.NewCatalog(nil, tools.CatalogOptions{HTTPClient: client})
		p := &scriptedToolProvider{tool: "anime_manga_lookup", args: `{"action":"search","query":"One Piece"}`, reply: "ini hasilnya."}
		nativeTurn(t, a, p, "native-anime-2", ".rhin lookup anime One Piece")

		out := p.toolTexts()
		if len(out) != 1 || !strings.Contains(out[0], "[ANIME SEARCH") || !strings.Contains(out[0], "One Piece") {
			t.Fatalf("anime_manga_lookup result = %v", out)
		}
		if len(bodies) == 0 {
			t.Fatal("anime_manga_lookup made no provider request")
		}
		vars, _ := bodies[0]["variables"].(map[string]any)
		if vars["search"] != "One Piece" {
			t.Fatalf("anilist variables = %v", vars)
		}
		if len(replies.texts) != 1 {
			t.Fatalf("replies = %v", replies.texts)
		}
		nativeAssertOneCharge(t, a)
	})
}

func TestAINativeRuntimeLyricsEngine(t *testing.T) {
	a, replies := nativeApp(t)
	nativeSeedUser(t, a, nativeUser)
	var queries []string
	a.pending.cmdDeps.AI.Tools = tools.NewCatalog(nil, tools.CatalogOptions{
		LyricsBackend: func(_ context.Context, q string) (string, error) {
			queries = append(queries, q)
			return "Judul: Lagu\nPenyanyi: Artis\nLirik: la la la", nil
		},
	})
	p := &scriptedToolProvider{tool: "search_lyrics", args: `{"title":"Lagu Artis"}`, reply: "ini liriknya."}
	nativeTurn(t, a, p, "native-lyrics-1", ".rhin carikan lirik Lagu Artis")

	out := p.toolTexts()
	if len(out) != 1 || !strings.Contains(out[0], "Penyanyi: Artis") || !strings.Contains(out[0], "la la la") {
		t.Fatalf("search_lyrics result = %v", out)
	}
	if len(queries) != 1 || queries[0] != "Lagu Artis" {
		t.Fatalf("lyrics backend queries = %v", queries)
	}
	if len(replies.texts) != 1 {
		t.Fatalf("replies = %v", replies.texts)
	}
	nativeAssertOneCharge(t, a)
}

// TestAINativeRuntimeToolUnavailableHonest: with no lyrics backend the tool is
// not offered at all, and a model call for it is refused instead of answered.
func TestAINativeRuntimeToolUnavailableHonest(t *testing.T) {
	a, replies := nativeApp(t)
	nativeSeedUser(t, a, nativeUser)
	a.pending.cmdDeps.AI.Tools = tools.NewCatalog(nil, tools.CatalogOptions{})

	p := &scriptedToolProvider{tool: "search_lyrics", args: `{"title":"Lagu"}`, reply: "maaf, tool lirik tidak tersedia."}
	nativeTurn(t, a, p, "native-lyrics-off", ".rhin carikan lirik Lagu")

	if offeredTool(p.reqs[0], "search_lyrics") {
		t.Fatal("search_lyrics offered without a lyrics backend")
	}
	out := p.toolTexts()
	if len(out) != 1 || !strings.Contains(out[0], "unknown tool") {
		t.Fatalf("unavailable tool result = %v, want an honest refusal", out)
	}
	if strings.Contains(out[0], "la la") {
		t.Fatalf("unavailable lyrics tool fabricated lyrics: %v", out)
	}
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "tidak tersedia") {
		t.Fatalf("replies = %v", replies.texts)
	}
	nativeAssertOneCharge(t, a)
}

// TestAINativeRuntimeGroupStatsSeeded proves the group tools read the real
// group_member_stats rows for the current chat and keep absent members absent.
func TestAINativeRuntimeGroupStatsSeeded(t *testing.T) {
	const group = "120363000000000321@g.us"
	const lid = "99000000000021@lid"
	const member2 = "6282222222222@s.whatsapp.net"
	const member3 = "6283333333333@s.whatsapp.net"

	seed := func(t *testing.T, a *App) {
		t.Helper()
		nativeSeedUser(t, a, nativeUser)
		a.pending.cmdDeps.GroupLister = fakeToolGroupLister{
			info:    commands.GroupDetail{JID: group, Subject: "Regresi", Size: 3, Admins: []string{lid}},
			members: []string{lid, member2, member3},
		}
		err := a.Store.WriteTx(context.Background(), func(tx *sql.Tx) error {
			if _, err := tx.Exec(`INSERT INTO group_member_stats
				(group_jid, member_jid, msg_count, commands, stickers, last_seen_at)
				VALUES (?, ?, ?, ?, ?, ?)`, group, nativeUser, 9, 2, 1, int64(1700000000000)); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO group_member_stats
				(group_jid, member_jid, msg_count, commands, stickers, last_seen_at)
				VALUES (?, ?, ?, ?, ?, ?)`, group, member2, 3, 0, 0, int64(1700000000000))
			return err
		})
		if err != nil {
			t.Fatalf("seed group stats: %v", err)
		}
	}

	t.Run("get_group_stats", func(t *testing.T) {
		a, replies := nativeApp(t)
		seed(t, a)
		p := &scriptedToolProvider{tool: "get_group_stats", args: `{}`, reply: "grup aktif."}
		a.pending.cmdDeps.AI.Provider = p
		if got := a.HandleInboundMessage(context.Background(),
			groupFrame("native-gs-1", group, nativeUser, lid, ".rhin ringkas aktivitas grup")); got != dispatch.ResultOK {
			t.Fatalf("dispatch = %v", got)
		}

		out := p.toolTexts()
		if len(out) != 1 {
			t.Fatalf("get_group_stats result = %v", out)
		}
		// The querying command is an admitted group frame and counts too.
		for _, want := range []string{`"ok":true`, `"memberCount":3`, `"messages":10`, `"commands":3`, `"hasData":true`} {
			if !strings.Contains(out[0], want) {
				t.Fatalf("group stats missing %s: %s", want, out[0])
			}
		}
		if strings.Contains(out[0], member3) {
			t.Fatalf("group stats invented a member without activity rows: %s", out[0])
		}
		if len(replies.texts) != 1 {
			t.Fatalf("replies = %v", replies.texts)
		}
		nativeAssertOneCharge(t, a)
	})

	t.Run("get_group_leaderboard", func(t *testing.T) {
		a, replies := nativeApp(t)
		seed(t, a)
		p := &scriptedToolProvider{tool: "get_group_leaderboard", args: `{"metric":"messages","limit":1}`, reply: "juara chat."}
		a.pending.cmdDeps.AI.Provider = p
		if got := a.HandleInboundMessage(context.Background(),
			groupFrame("native-gs-2", group, nativeUser, lid, ".rhin siapa paling aktif di grup")); got != dispatch.ResultOK {
			t.Fatalf("dispatch = %v", got)
		}

		out := p.toolTexts()
		if len(out) != 1 {
			t.Fatalf("leaderboard result = %v", out)
		}
		for _, want := range []string{`"ok":true`, `"metric":"messages"`, `"limit":1`, `"messages":10`, nativeUser} {
			if !strings.Contains(out[0], want) {
				t.Fatalf("leaderboard missing %s: %s", want, out[0])
			}
		}
		if strings.Contains(out[0], member2) {
			t.Fatalf("leaderboard limit 1 returned the runner-up: %s", out[0])
		}
		if len(replies.texts) != 1 {
			t.Fatalf("replies = %v", replies.texts)
		}
		nativeAssertOneCharge(t, a)
	})
}

// TestAINativeRuntimeCatalogExposure checks the boot catalog itself: every
// native tool present, no native checklist next to the bridged action.
func TestAINativeRuntimeCatalogExposure(t *testing.T) {
	a, _ := e2eApp(t)
	cat := a.pending.cmdDeps.AI.Tools
	for _, name := range []string{
		"web_search", "web_fetch", "time_current_time", "get_time_wib",
		"anime_manga_lookup", "anime_search",
		"get_user_stats", "get_group_info", "get_user_info",
		"get_group_stats", "get_group_leaderboard", "get_group_members", "memory_save", "action_checklist",
	} {
		if _, ok := cat.Get(name); !ok {
			t.Fatalf("boot catalog missing %s", name)
		}
	}
	if _, ok := cat.Get("search_lyrics"); ok {
		t.Fatal("search_lyrics offered without configured RhinAPI backend")
	}
	if _, ok := cat.Get("checklist"); ok {
		t.Fatal("native checklist registered alongside the action_checklist bridge")
	}
	seen := make(map[string]bool)
	for _, tl := range cat.List() {
		name := tl.Spec().Name
		if seen[name] {
			t.Fatalf("duplicate tool name in catalog: %s", name)
		}
		seen[name] = true
	}
	// memory_save stays withheld without explicit private consent.
	for _, spec := range cat.AvailableTools(ai.ToolContext{ChatJID: nativeUser, SenderJID: nativeUser}) {
		if spec.Name == "memory_save" {
			t.Fatal("memory_save offered without memory consent")
		}
	}
}
