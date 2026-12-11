package tools

// Local-only benchmarks for the AI tool registry plus the gated production
// inventory dump. Execution paths use fake parent callbacks and deterministic
// store rows; no real socket, provider, credential or operator data is touched.

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// ── helpers ────────────────────────────────────────────────────────────────

func localBenchCommandBackend(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
	return ai.ToolResult{Content: "ok"}, nil
}

func localBenchProductionCatalog() *Catalog {
	return NewCatalog(NewCommandTools(localBenchCommandBackend), CatalogOptions{
		LyricsBackend: func(context.Context, string) (string, error) { return "synthetic lyrics", nil },
	})
}

func localBenchOpenMemory(b *testing.B) *store.DB {
	b.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: ":memory:"})
	if err != nil {
		b.Fatalf("store: %v", err)
	}
	b.Cleanup(func() { _ = db.Close() })
	return db
}

type localBenchLongTool struct{}

func (localBenchLongTool) Spec() ai.ToolSpec {
	return ai.ToolSpec{Name: "local_bench_echo", Description: "local benchmark echo", SafeBroadly: true}
}

func (localBenchLongTool) Execute(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
	return ai.ToolResult{Content: strings.Repeat("synthetic evidence line\n", 900)}, nil
}

var localBenchGroupJID = "120363000000000001@g.us"
var localBenchSender = "628111111111@s.whatsapp.net"
var localBenchOther = "628222222222@s.whatsapp.net"

func localBenchGroupInfo(_ context.Context, groupJID, _ string) (ToolGroupInfo, error) {
	return ToolGroupInfo{
		JID: groupJID, Subject: "Bench Group", Description: "synthetic group description",
		Owner: localBenchSender, MemberCount: 3, AdminCount: 1,
		Admins:      []string{localBenchSender},
		Members:     []string{localBenchSender, localBenchOther, "628333333333@s.whatsapp.net"},
		BotFeatures: map[string]bool{"welcome": true, "antilink": false},
	}, nil
}

func localBenchSelfStats(_ context.Context, senderJID string, isOwner bool) (ToolSelfStats, error) {
	return ToolSelfStats{
		HasProfile: true, JID: senderJID, Plan: "free", Affinity: "homie",
		XP: 120, AIUsageCount: 8, CommandCount: 20,
		WindowKey: "2026-12-03", WindowCurrent: true,
	}, nil
}

func localBenchUserInfo(_ context.Context, _, _, targetJID string, _ bool) (ToolUserInfo, error) {
	return ToolUserInfo{Allowed: true, JID: targetJID, Name: "Synthetic User", About: "synthetic status", Role: "member"}, nil
}

func localBenchGroupMembers(_ context.Context, groupJID string) ([]ToolGroupMember, error) {
	return []ToolGroupMember{
		{JID: localBenchSender, Name: "Synthetic One", Admin: true},
		{JID: localBenchOther, Name: "Synthetic Two"},
		{JID: "628333333333@s.whatsapp.net", Name: "Synthetic Three"},
	}, nil
}

func localBenchSeedGroup(b *testing.B, db *store.DB) {
	b.Helper()
	err := db.FlushGroupMemberStats(context.Background(), []store.GroupMemberStat{
		{GroupJID: localBenchGroupJID, MemberJID: localBenchSender, MsgCount: 30, Commands: 5, Stickers: 2, LastSeenAt: 1_700_000_000_000},
		{GroupJID: localBenchGroupJID, MemberJID: localBenchOther, MsgCount: 12, Commands: 1, Stickers: 0, LastSeenAt: 1_700_000_100_000},
	})
	if err != nil {
		b.Fatalf("seed group stats: %v", err)
	}
}

// ── catalog availability and executor ──────────────────────────────────────

func BenchmarkLocalToolAvailableTools(b *testing.B) {
	c := localBenchProductionCatalog()
	contexts := map[string]ai.ToolContext{
		"dm":          {ChatJID: localBenchSender, SenderJID: localBenchSender},
		"dm_consent":  {ChatJID: localBenchSender, SenderJID: localBenchSender, MemoryConsent: true},
		"owner_media": {ChatJID: localBenchSender, SenderJID: localBenchSender, IsOwner: true, HasMedia: true, MediaKind: "image", HasURL: true},
		"group_admin": {ChatJID: localBenchGroupJID, SenderJID: localBenchSender, IsGroup: true, IsAdmin: true, IsBotAdmin: true, HasMedia: true, HasURL: true, MediaKind: "video"},
		"voice_limit": {ChatJID: localBenchSender, SenderJID: localBenchSender, VoiceLimitHit: true},
	}
	for name, tc := range contexts {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if len(c.AvailableTools(tc)) == 0 {
					b.Fatal("no tools offered")
				}
			}
		})
	}
}

func BenchmarkLocalToolExecuteCallNormalizeDedupeTruncate(b *testing.B) {
	c := NewCatalog([]ai.Tool{localBenchLongTool{}}, CatalogOptions{ResultBudget: 512})
	ctx := context.Background()
	tc := ai.ToolContext{ChatJID: localBenchSender, SenderJID: localBenchSender}
	call := ai.ToolCall{Name: "local_bench_echo", Arguments: json.RawMessage(`{"query":"  synthetic   spaced   topic "}`)}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		state := NewTurnState()
		res, err := c.ExecuteCall(ctx, tc, state, call)
		if err != nil || res.IsError || len(res.Content) != 512 {
			b.Fatalf("first call: len=%d err=%v result=%+v", len(res.Content), err, res)
		}
		if _, err := c.ExecuteCall(ctx, tc, state, call); err != ErrDuplicateToolCall {
			b.Fatalf("duplicate not blocked: %v", err)
		}
	}
}

// ── native tool execution with trusted in-memory rows ──────────────────────

func BenchmarkLocalToolMemorySaveNative(b *testing.B) {
	db := localBenchOpenMemory(b)
	c := NewCatalog(nil, CatalogOptions{DB: db})
	ctx := context.Background()
	tc := ai.ToolContext{ChatJID: localBenchSender, SenderJID: localBenchSender, MemoryConsent: true}
	call := ai.ToolCall{Name: "memory_save", Arguments: json.RawMessage(`{"facts":[{"key":"benchmark_synthetic","value":"synthetic"}]}`)}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := c.ExecuteCall(ctx, tc, NewTurnState(), call)
		if err != nil || res.IsError {
			b.Fatalf("memory_save: %v %+v", err, res)
		}
	}
}

func BenchmarkLocalToolUserStatsBackend(b *testing.B) {
	c := NewCatalog(nil, CatalogOptions{SelfStatsBackend: localBenchSelfStats})
	ctx := context.Background()
	tc := ai.ToolContext{ChatJID: localBenchSender, SenderJID: localBenchSender}
	call := ai.ToolCall{Name: "get_user_stats", Arguments: json.RawMessage(`{}`)}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := c.ExecuteCall(ctx, tc, NewTurnState(), call)
		if err != nil || res.IsError {
			b.Fatalf("get_user_stats: %v %+v", err, res)
		}
	}
}

func BenchmarkLocalToolContextTools(b *testing.B) {
	db := localBenchOpenMemory(b)
	localBenchSeedGroup(b, db)
	c := NewCatalog(nil, CatalogOptions{
		DB:                  db,
		GroupInfoBackend:    localBenchGroupInfo,
		GroupMembersBackend: localBenchGroupMembers,
		UserInfoBackend:     localBenchUserInfo,
	})
	ctx := context.Background()
	tc := ai.ToolContext{ChatJID: localBenchGroupJID, SenderJID: localBenchSender, IsGroup: true, IsAdmin: true, IsBotAdmin: true}
	cases := []struct {
		name string
		raw  string
	}{
		{"get_group_info", `{}`},
		{"get_user_info", `{"user_tag":"628222222222"}`},
		{"get_group_stats", `{}`},
		{"get_group_leaderboard", `{"metric":"messages","limit":10}`},
		{"get_group_members", `{"limit":10}`},
	}
	for _, bc := range cases {
		b.Run(bc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				res, err := c.ExecuteCall(ctx, tc, NewTurnState(), ai.ToolCall{Name: bc.name, Arguments: json.RawMessage(bc.raw)})
				if err != nil || res.IsError {
					b.Fatalf("%s: %v %+v", bc.name, err, res)
				}
			}
		})
	}
}

func BenchmarkLocalToolLyricsBackend(b *testing.B) {
	c := NewCatalog(nil, CatalogOptions{LyricsBackend: func(context.Context, string) (string, error) {
		return "synthetic lyric line", nil
	}})
	ctx := context.Background()
	tc := ai.ToolContext{ChatJID: localBenchSender, SenderJID: localBenchSender}
	call := ai.ToolCall{Name: "search_lyrics", Arguments: json.RawMessage(`{"title":"synthetic song"}`)}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := c.ExecuteCall(ctx, tc, NewTurnState(), call)
		if err != nil || res.IsError {
			b.Fatalf("search_lyrics: %v %+v", err, res)
		}
	}
}

func BenchmarkLocalToolTimeTool(b *testing.B) {
	fixed := time.Date(2026, 12, 3, 10, 30, 0, 0, time.UTC)
	c := NewCatalog(nil, CatalogOptions{Now: func() time.Time { return fixed }})
	ctx := context.Background()
	tc := ai.ToolContext{ChatJID: localBenchSender, SenderJID: localBenchSender}
	cases := []ai.ToolCall{
		{Name: "get_time_wib", Arguments: json.RawMessage(`{}`)},
		{Name: "time_current_time", Arguments: json.RawMessage(`{"timezone":"Asia/Jakarta","format":"YYYY-MM-DD HH:mm:ss"}`)},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, call := range cases {
			res, err := c.ExecuteCall(ctx, tc, NewTurnState(), call)
			if err != nil || res.IsError {
				b.Fatalf("%s: %v %+v", call.Name, err, res)
			}
		}
	}
}

// ── local pure normalization / parsing ─────────────────────────────────────

func BenchmarkLocalToolNormalizeSearchArgs(b *testing.B) {
	raw := json.RawMessage(`{
		"query":"  latest   jadwal piala dunia 2026  ",
		"search_type":"news","max_results":"8","search_depth":"advanced",
		"include_answer":"basic","time_range":"week","start_date":"2026-11-01",
		"end_date":"2026-12-03","country":"indonesia",
		"include_domains":["https://Example.com/path","www.fifa.com/x"],
		"exclude_domains":["spam.example"],
		"include_raw_content":"markdown","chunks_per_source":2,"language":"id"
	}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := normalizeSearchArgs(raw); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkLocalToolSearchQueryVariants covers the query rewrite pipeline
// (filler/entity normalization, date hints, person variants) with static
// precompiled patterns; no provider call is made.
func BenchmarkLocalToolSearchQueryVariants(b *testing.B) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	queries := []string{
		"  cek harga   emas hari ini dong  ",
		"jadwal piala dunia argentina vs spanyol",
		"berita terbaru gempa kemarin",
		"siapa profil Budi Santoso alumni SMK",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, q := range queries {
			if len(buildSearchQueryVariants(q, now)) == 0 {
				b.Fatalf("no variants for %q", q)
			}
		}
	}
}

func BenchmarkLocalToolNormalizeWebFetchArgs(b *testing.B) {
	raw := json.RawMessage(`{
		"urls":["https://example.com/a","https://example.com/a","https://example.com/b"],
		"url":"https://example.com/c","format":"text","extract_depth":"advanced",
		"query":"ringkas halaman","chunks_per_source":3,"max_characters":5000
	}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := normalizeWebFetchArgs(raw, 5); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLocalToolNormalizeWebFetchURL(b *testing.B) {
	inputs := []string{
		"  https://Example.com/path?q=1  ",
		"https://ex\u2010ample.com/a",
		"http://localhost/blocked",
		"file:///etc/passwd",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, in := range inputs {
			_ = normalizeWebFetchURL(in)
		}
	}
}

func BenchmarkLocalToolExtractHTMLText(b *testing.B) {
	page := `<html><head><title>Bench</title><script>alert(1)</script></head><body>` +
		strings.Repeat(`<p>Kalimat sintetis <b>tebal</b> &amp; aman.</p>`, 200) + `</body></html>`
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if extractHTMLText(page) == "" {
			b.Fatal("empty extraction")
		}
	}
}

func BenchmarkLocalToolReadableHTML(b *testing.B) {
	page := `<html><body>` + strings.Repeat(`<p>Artikel sintetis dengan fakta dan angka 2026.</p>`, 60) + `</body></html>`
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if text, ok := readableHTML(page); !ok || text == "" {
			b.Fatal("page not readable")
		}
	}
}

func BenchmarkLocalToolCapFetchContent(b *testing.B) {
	text := strings.Repeat("kalimat sintetis panjang ", 2000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := capFetchContent(text, 12000); len(got) == 0 || len(got) > 12000 {
			b.Fatalf("cap length = %d", len(got))
		}
	}
}

func BenchmarkLocalToolValidatePublicURL(b *testing.B) {
	lookup := func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := ValidatePublicURL(context.Background(), "https://example.com/bench?q=1", lookup); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLocalToolDecodeChatArgs(b *testing.B) {
	raw := json.RawMessage(`{"user_tag":"628222222222","limit":10,"metric":"messages"}`)
	type benchArgs struct {
		UserTag string          `json:"user_tag"`
		Limit   json.RawMessage `json:"limit"`
		Metric  string          `json:"metric"`
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var dst benchArgs
		if err := decodeChatArgs(raw, &dst); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLocalToolSanitizeGroupInfo(b *testing.B) {
	info := ToolGroupInfo{
		JID: localBenchGroupJID, Subject: "  Bench\nGroup  ", Description: strings.Repeat("deskripsi ", 40),
		Owner: localBenchSender, Created: "2026-12-03",
		Members: []string{localBenchSender, localBenchOther},
		Admins:  []string{localBenchSender}, BotFeatures: map[string]bool{"welcome": true},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := sanitizeGroupInfo(info); got.JID != localBenchGroupJID {
			b.Fatalf("jid = %q", got.JID)
		}
	}
}

func BenchmarkLocalToolFormatAnimeResults(b *testing.B) {
	results := make([]animeResult, 0, 10)
	for i := 0; i < 10; i++ {
		results = append(results, animeResult{
			title: fmt.Sprintf("Synthetic Anime %d", i+1), kind: "TV",
			year: "2026", score: "8.7", url: fmt.Sprintf("https://example.com/anime/%d", i+1),
		})
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if formatAnimeResults(results) == "" {
			b.Fatal("empty output")
		}
	}
}

// ── gated inventory dump ───────────────────────────────────────────────────

type localBenchToolPermissions struct {
	SafeBroadly       bool `json:"safe_broadly"`
	OwnerOnly         bool `json:"owner_only"`
	AdminOnly         bool `json:"admin_only"`
	RequiresMedia     bool `json:"requires_media"`
	MaxSuccessPerTurn int  `json:"max_success_per_turn"`
}

type localBenchToolEntry struct {
	Name        string                    `json:"name"`
	Source      string                    `json:"source"`
	Kind        string                    `json:"kind"`
	Description string                    `json:"description"`
	Command     string                    `json:"command,omitempty"`
	Output      bool                      `json:"output"`
	Native      bool                      `json:"native"`
	Permissions localBenchToolPermissions `json:"permissions"`
	Benchmark   string                    `json:"benchmark"`
}

type localBenchExcludedTool struct {
	Source string `json:"source"`
	Reason string `json:"reason"`
}

type localBenchInventory struct {
	GeneratedBy string `json:"generated_by"`
	Mode        string `json:"mode"`
	Counts      struct {
		Total  int `json:"total"`
		Bridge int `json:"bridge"`
		Base   int `json:"base"`
		Lyrics int `json:"lyrics"`
	} `json:"counts"`
	Tools    []localBenchToolEntry    `json:"tools"`
	Excluded []localBenchExcludedTool `json:"excluded"`
}

func localBenchToolBenchmark(name, kind, source string) string {
	if kind == "bridge" {
		return "BenchmarkLocalActionBuild/" + source
	}
	switch name {
	case "web_search":
		return "BenchmarkLocalToolNormalizeSearchArgs"
	case "web_fetch":
		return "BenchmarkLocalToolNormalizeWebFetchArgs"
	case "get_time_wib", "time_current_time":
		return "BenchmarkLocalToolTimeTool"
	case "anime_manga_lookup", "anime_search":
		return "BenchmarkLocalToolFormatAnimeResults"
	case "get_user_stats":
		return "BenchmarkLocalToolUserStatsBackend"
	case "get_group_info", "get_user_info", "get_group_stats", "get_group_leaderboard", "get_group_members":
		return "BenchmarkLocalToolContextTools/" + name
	case "memory_save":
		return "BenchmarkLocalToolMemorySaveNative"
	case "search_lyrics":
		return "BenchmarkLocalToolLyricsBackend"
	default:
		return "BenchmarkLocalToolAvailableTools"
	}
}

// TestBenchToolInventory is gated: BENCH_LOCAL=1 requires BENCH_OUT to name an
// output directory. It writes tool-inventory.json for the production-style
// catalog (64 bridge + 13 base + lyrics = 78) with permissions and honest
// local benchmark references, and records every conditional/no-crawl exclusion.
func TestBenchToolInventory(t *testing.T) {
	if os.Getenv("BENCH_LOCAL") != "1" {
		t.Skip("local benchmark inventory: set BENCH_LOCAL=1 and BENCH_OUT")
	}
	outDir := strings.TrimSpace(os.Getenv("BENCH_OUT"))
	if outDir == "" {
		t.Skip("benchmark inventory: BENCH_OUT is not set")
	}

	bridge := NewCommandTools(localBenchCommandBackend)
	bridgeNames := make(map[string]bool, len(bridge))
	for _, tool := range bridge {
		bridgeNames[tool.Spec().Name] = true
	}
	c := NewCatalog(bridge, CatalogOptions{
		LyricsBackend: func(context.Context, string) (string, error) { return "synthetic lyrics", nil },
	})

	specs := make([]ai.ToolSpec, 0, len(c.List()))
	for _, tool := range c.List() {
		specs = append(specs, tool.Spec())
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })

	inv := localBenchInventory{GeneratedBy: "TestBenchToolInventory", Mode: "production_style_catalog"}
	descriptors := make(map[string]actions.Descriptor)
	for _, d := range actions.All() {
		descriptors[d.Source] = d
	}
	for _, spec := range specs {
		kind := "base"
		source := spec.Name
		entry := localBenchToolEntry{
			Name: spec.Name, Source: source, Kind: kind, Description: spec.Description,
			Permissions: localBenchToolPermissions{
				SafeBroadly: spec.SafeBroadly, OwnerOnly: spec.OwnerOnly, AdminOnly: spec.AdminOnly,
				RequiresMedia: spec.RequiresMedia, MaxSuccessPerTurn: spec.MaxSuccessPerTurn,
			},
		}
		if bridgeNames[spec.Name] {
			entry.Kind = "bridge"
			entry.Source = strings.TrimPrefix(spec.Name, "action_")
			if d, ok := descriptors[entry.Source]; ok {
				entry.Command = d.Command
				entry.Output = d.Output
				entry.Native = d.Native
			}
		} else if spec.Name == "search_lyrics" {
			entry.Kind = "lyrics"
		}
		entry.Benchmark = localBenchToolBenchmark(spec.Name, entry.Kind, entry.Source)
		inv.Tools = append(inv.Tools, entry)
		switch entry.Kind {
		case "bridge":
			inv.Counts.Bridge++
		case "lyrics":
			inv.Counts.Lyrics++
		default:
			inv.Counts.Base++
		}
	}
	inv.Counts.Total = len(inv.Tools)
	if inv.Counts.Total != 78 || inv.Counts.Bridge != 64 || inv.Counts.Base != 13 || inv.Counts.Lyrics != 1 {
		t.Fatalf("inventory counts = %+v, want total 78 (64 bridge + 13 base + 1 lyrics)", inv.Counts)
	}

	for _, d := range actions.All() {
		if d.NotOffered {
			inv.Excluded = append(inv.Excluded, localBenchExcludedTool{
				Source: d.Source, Reason: "inventory-only declaration; not in the v1 offered union",
			})
		}
	}
	inv.Excluded = append(inv.Excluded,
		localBenchExcludedTool{Source: "checklist", Reason: "native fallback omitted because action_checklist bridge is present"},
		localBenchExcludedTool{Source: "web_crawl", Reason: "no crawl capability; operator excluded crawl"},
	)
	sort.Slice(inv.Excluded, func(i, j int) bool { return inv.Excluded[i].Source < inv.Excluded[j].Source })

	b, err := json.MarshalIndent(inv, "", "  ")
	if err != nil {
		t.Fatalf("marshal inventory: %v", err)
	}
	b = append(b, '\n')
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("create BENCH_OUT: %v", err)
	}
	path := filepath.Join(outDir, "tool-inventory.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatalf("write inventory: %v", err)
	}
	t.Logf("wrote %s (%d tools)", path, len(inv.Tools))
}
