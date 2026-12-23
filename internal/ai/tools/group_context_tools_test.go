package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/store"
)

const testGroupJID = "1203630@g.us"

func contextCatalog(t *testing.T) *Catalog {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(t.TempDir(), "app.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	c := NewCatalog(nil, CatalogOptions{DB: db})
	c.opts.GroupInfoBackend = func(context.Context, string, string) (ToolGroupInfo, error) {
		return ToolGroupInfo{
			JID: testGroupJID, Subject: "Rhin Test", Topic: "ai parity", Owner: "62811@s.whatsapp.net",
			Description: "testing group", MemberCount: 3, AdminCount: 1,
			Admins: []string{"62811@s.whatsapp.net"}, Members: []string{"62811@s.whatsapp.net", "62812@s.whatsapp.net"},
			Announce: true, BotFeatures: map[string]bool{"antilink": true},
		}, nil
	}
	c.opts.UserInfoBackend = func(_ context.Context, chatJID, viewerJID, target string, _ bool) (ToolUserInfo, error) {
		if chatJID == "" || viewerJID == "" || strings.HasPrefix(target, "999") {
			return ToolUserInfo{Allowed: false, Reason: "unverified_target"}, nil
		}
		return ToolUserInfo{Allowed: true, JID: target, Name: "Verified Name", About: "status text", Role: "member"}, nil
	}
	if err := db.FlushGroupMemberStats(context.Background(), []store.GroupMemberStat{
		{GroupJID: testGroupJID, MemberJID: "62811@s.whatsapp.net", MsgCount: 12, Commands: 3, Stickers: 1, LastSeenAt: 1764400000000},
		{GroupJID: testGroupJID, MemberJID: "62812@s.whatsapp.net", MsgCount: 4, Commands: 7, Stickers: 0, LastSeenAt: 1764400001000},
	}); err != nil {
		t.Fatalf("stats: %v", err)
	}
	return c
}

func runContextTool(t *testing.T, c *Catalog, name string, tc ai.ToolContext, args string) (ai.ToolResult, error) {
	t.Helper()
	return c.ExecuteCall(context.Background(), tc, NewTurnState(), ai.ToolCall{Name: name, Arguments: json.RawMessage(args)})
}

func TestAIParityInfoToolsRegistered(t *testing.T) {
	c := contextCatalog(t)
	for _, name := range []string{"get_group_info", "get_user_info", "get_user_stats", "get_group_stats", "get_group_leaderboard", "get_group_members"} {
		if _, ok := c.Get(name); !ok {
			t.Errorf("%s missing from catalog", name)
		}
	}
}

func TestAIParityGroupInfoPrivacy(t *testing.T) {
	c := contextCatalog(t)
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", IsGroup: true}
	res, err := runContextTool(t, c, "get_group_info", tc, `{}`)
	if err != nil || res.IsError {
		t.Fatalf("group info = %+v, err %v", res, err)
	}
	for _, want := range []string{"Rhin Test", "Admins:", "62811@s.whatsapp.net"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("group info missing %q: %q", want, res.Content)
		}
	}
	for _, leak := range []string{"invite", "plan", "credits", "balance", "62812@s.whatsapp.net"} {
		if strings.Contains(strings.ToLower(res.Content), leak) {
			t.Errorf("group info leaked %q: %q", leak, res.Content)
		}
	}
	dm, _ := runContextTool(t, c, "get_group_info", ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"}, `{}`)
	if !dm.IsError || !strings.Contains(dm.Content, "not a group chat") {
		t.Fatalf("DM group info must fail: %+v", dm)
	}
	// An admitted group frame is the membership proof; a roster that carries
	// only the other namespace form must not deny valid members.
	c.opts.GroupInfoBackend = func(context.Context, string, string) (ToolGroupInfo, error) {
		return ToolGroupInfo{JID: testGroupJID, Subject: "Rhin Test", Members: []string{"777@lid"}}, nil
	}
	paired, _ := runContextTool(t, c, "get_group_info", ai.ToolContext{
		ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", SenderLID: "777@lid", IsGroup: true,
	}, `{}`)
	if paired.IsError {
		t.Fatalf("verified PN/LID pair denied: %+v", paired)
	}
	// A model-supplied chat hint is ignored; the answer stays the trusted chat.
	hinted, _ := runContextTool(t, c, "get_group_info", tc, `{"chat":"other@g.us"}`)
	if hinted.IsError || !strings.Contains(hinted.Content, "Rhin Test") {
		t.Fatalf("chat hint changed or rejected info: %+v", hinted)
	}
}

func TestAIParityGroupStatsWhitelist(t *testing.T) {
	c := contextCatalog(t)
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", IsGroup: true}
	res, err := runContextTool(t, c, "get_group_stats", tc, `{}`)
	if err != nil || res.IsError {
		t.Fatalf("group stats = %+v, err %v", res, err)
	}
	for _, leak := range []string{"plan", "credits", "balance", "invite", "aiUsageCount"} {
		if strings.Contains(strings.ToLower(res.Content), leak) {
			t.Fatalf("group stats leaked %q: %q", leak, res.Content)
		}
	}
	var parsed struct {
		OK   bool `json:"ok"`
		Data struct {
			MemberCount int `json:"memberCount"`
			AdminCount  int `json:"adminCount"`
			Members     []struct {
				JID      string `json:"jid"`
				Messages int64  `json:"messages"`
				Commands int64  `json:"commands"`
				Stickers int64  `json:"stickers"`
				IsAdmin  bool   `json:"isAdmin"`
			} `json:"members"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(res.Content), &parsed); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !parsed.OK || parsed.Data.MemberCount != 3 || parsed.Data.AdminCount != 1 || len(parsed.Data.Members) != 2 {
		t.Fatalf("group summary = %+v", parsed)
	}
}

func TestAIParityLeaderboardBounded(t *testing.T) {
	c := contextCatalog(t)
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", IsGroup: true}
	res, err := runContextTool(t, c, "get_group_leaderboard", tc, `{"metric":"commands","limit":1}`)
	if err != nil || res.IsError {
		t.Fatalf("leaderboard = %+v, err %v", res, err)
	}
	if !strings.Contains(res.Content, `"metric":"commands"`) || strings.Count(res.Content, `"jid"`) != 1 {
		t.Fatalf("leaderboard limit/rank = %q", res.Content)
	}
	if !strings.Contains(res.Content, "62812@s.whatsapp.net") {
		t.Fatalf("top by commands wrong: %q", res.Content)
	}
	if bad, _ := runContextTool(t, c, "get_group_leaderboard", tc, `{"metric":"credits"}`); !bad.IsError {
		t.Fatalf("invalid metric must fail: %+v", bad)
	}
	if dm, _ := runContextTool(t, c, "get_group_leaderboard", ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"}, `{}`); !dm.IsError {
		t.Fatalf("DM leaderboard must fail: %+v", dm)
	}
}

// leaderboardCatalog builds an isolated catalog with one explicit roster and
// exactly the stats rows under test.
func leaderboardCatalog(t *testing.T, info ToolGroupInfo, stats []store.GroupMemberStat) *Catalog {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(t.TempDir(), "app.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	c := NewCatalog(nil, CatalogOptions{DB: db})
	c.opts.GroupInfoBackend = func(context.Context, string, string) (ToolGroupInfo, error) {
		return info, nil
	}
	if err := db.FlushGroupMemberStats(context.Background(), stats); err != nil {
		t.Fatalf("stats: %v", err)
	}
	return c
}

type leaderboardEntry struct {
	JID              string `json:"jid"`
	Name             string `json:"name"`
	Mention          string `json:"mention"`
	MentionAvailable bool   `json:"mentionAvailable"`
	Messages         int64  `json:"messages"`
	Commands         int64  `json:"commands"`
	Stickers         int64  `json:"stickers"`
	LastSeen         int64  `json:"lastSeen"`
}

type leaderboardPage struct {
	Entries       []leaderboardEntry `json:"entries"`
	TotalEntries  int                `json:"totalEntries"`
	MoreAvailable bool               `json:"moreAvailable"`
	NextOffset    *int               `json:"nextOffset"`
	HasData       bool               `json:"hasData"`
	Limited       bool               `json:"limited"`
	Offset        int                `json:"offset"`
}

func decodeLeaderboardPage(t *testing.T, content string) leaderboardPage {
	t.Helper()
	var parsed struct {
		Data leaderboardPage `json:"data"`
	}
	if err := json.Unmarshal([]byte(content), &parsed); err != nil {
		t.Fatalf("decode leaderboard: %v (%q)", err, content)
	}
	return parsed.Data
}

func decodeLeaderboard(t *testing.T, content string) []leaderboardEntry {
	t.Helper()
	return decodeLeaderboardPage(t, content).Entries
}

// TestAIParityLeaderboardListsEveryMemberInOrder is the production failure: the
// asker's own row was the only entry because the summary intersected the
// counters with a roster holding the other PN/LID form. Every member with
// group-local counters must now be listed, ordered by the requested metric,
// with a name and a mention handle for the reply.
func TestAIParityLeaderboardListsEveryMemberInOrder(t *testing.T) {
	info := ToolGroupInfo{
		JID: testGroupJID, Subject: "Rhin Test", MemberCount: 4,
		Members: []string{"62811@s.whatsapp.net", "62812@s.whatsapp.net", "62813@s.whatsapp.net", "62814@s.whatsapp.net"},
		MemberNames: map[string]string{
			"62812@s.whatsapp.net": "Siti", "62813@s.whatsapp.net": "Citra",
		},
	}
	c := leaderboardCatalog(t, info, []store.GroupMemberStat{
		{GroupJID: testGroupJID, MemberJID: "62811@s.whatsapp.net", MsgCount: 12, Commands: 3, Stickers: 1},
		{GroupJID: testGroupJID, MemberJID: "62812@s.whatsapp.net", MsgCount: 4, Commands: 7},
		{GroupJID: testGroupJID, MemberJID: "62813@s.whatsapp.net", MsgCount: 30},
		{GroupJID: testGroupJID, MemberJID: "62814@s.whatsapp.net", MsgCount: 1, Commands: 20},
	})
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", IsGroup: true}
	res, err := runContextTool(t, c, "get_group_leaderboard", tc, `{"metric":"messages","limit":3}`)
	if err != nil || res.IsError {
		t.Fatalf("leaderboard = %+v, err %v", res, err)
	}
	entries := decodeLeaderboard(t, res.Content)
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3: %+v", len(entries), entries)
	}
	wantJIDs := []string{"62813@s.whatsapp.net", "62811@s.whatsapp.net", "62812@s.whatsapp.net"}
	for i, want := range wantJIDs {
		if entries[i].JID != want {
			t.Fatalf("entry %d jid = %q, want %q (%+v)", i, entries[i].JID, want, entries)
		}
	}
	if entries[0].Name != "Citra" || entries[0].Mention != "@62813" || entries[0].Messages != 30 {
		t.Fatalf("top entry = %+v", entries[0])
	}
	if entries[2].Name != "Siti" || entries[2].Mention != "@62812" {
		t.Fatalf("third entry = %+v", entries[2])
	}
	// The asker's own counters stay exactly as recorded.
	if entries[1].Messages != 12 || entries[1].Commands != 3 || entries[1].Stickers != 1 {
		t.Fatalf("asker row changed: %+v", entries[1])
	}
	// Stickers ranking is independent of the messages order.
	sticky, err := runContextTool(t, c, "get_group_leaderboard", tc, `{"metric":"stickers","limit":1}`)
	if err != nil || sticky.IsError {
		t.Fatalf("sticker leaderboard = %+v, err %v", sticky, err)
	}
	if got := decodeLeaderboard(t, sticky.Content); len(got) != 1 || got[0].JID != "62811@s.whatsapp.net" {
		t.Fatalf("sticker leaderboard = %+v", got)
	}
}

// TestAIParityLeaderboardPairsPNStatsWithLIDPrimary covers the live namespace
// split: counters are stored under the phone form while the roster holds the
// LID primary form. The pair comes from the verified stanza forms, so the entry
// reports the sendable LID and its own mention handle.
func TestAIParityLeaderboardPairsPNStatsWithLIDPrimary(t *testing.T) {
	info := ToolGroupInfo{
		JID: testGroupJID, Subject: "LID group", MemberCount: 2,
		Members:     []string{"111111@lid", "222222@lid"},
		MemberNames: map[string]string{"111111@lid": "Budi"},
		MemberAlts:  map[string]string{"111111@lid": "62877@s.whatsapp.net"},
	}
	c := leaderboardCatalog(t, info, []store.GroupMemberStat{
		{GroupJID: testGroupJID, MemberJID: "62877@s.whatsapp.net", MsgCount: 9, Commands: 2},
		{GroupJID: testGroupJID, MemberJID: "222222@lid", MsgCount: 3},
	})
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "111111@lid", IsGroup: true}
	res, err := runContextTool(t, c, "get_group_leaderboard", tc, `{"metric":"messages","limit":5}`)
	if err != nil || res.IsError {
		t.Fatalf("leaderboard = %+v, err %v", res, err)
	}
	entries := decodeLeaderboard(t, res.Content)
	if len(entries) != 2 {
		t.Fatalf("entries = %+v, want both members", entries)
	}
	if entries[0].JID != "111111@lid" || entries[0].Mention != "@111111" ||
		entries[0].Name != "Budi" || entries[0].Messages != 9 {
		t.Fatalf("paired entry = %+v", entries[0])
	}
	if strings.Contains(res.Content, "62877@s.whatsapp.net") {
		t.Fatalf("phone form leaked instead of the primary JID: %q", res.Content)
	}
	// get_group_stats shares the same union-complete list.
	statsRes, err := runContextTool(t, c, "get_group_stats", tc, `{}`)
	if err != nil || statsRes.IsError {
		t.Fatalf("group stats = %+v, err %v", statsRes, err)
	}
	if !strings.Contains(statsRes.Content, `"jid":"111111@lid"`) || !strings.Contains(statsRes.Content, `"mention":"@111111"`) {
		t.Fatalf("group stats lost the paired member: %q", statsRes.Content)
	}
}

// TestAIParityLeaderboardMetricNotBiasedBySum seeds more rows than the old
// sum-ordered LIMIT 25 and puts the commands leader at the bottom by total, so
// only a full read can rank it first.
func TestAIParityLeaderboardMetricNotBiasedBySum(t *testing.T) {
	const leader = "628000000999@s.whatsapp.net"
	stats := make([]store.GroupMemberStat, 0, 31)
	for i := 0; i < 30; i++ {
		stats = append(stats, store.GroupMemberStat{
			GroupJID: testGroupJID, MemberJID: fmt.Sprintf("62%09d@s.whatsapp.net", i), MsgCount: int64(100 + i),
		})
	}
	stats = append(stats, store.GroupMemberStat{GroupJID: testGroupJID, MemberJID: leader, Commands: 5})
	c := leaderboardCatalog(t, ToolGroupInfo{JID: testGroupJID, Subject: "Busy", Members: []string{leader}}, stats)
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: leader, IsGroup: true}
	res, err := runContextTool(t, c, "get_group_leaderboard", tc, `{"metric":"commands","limit":3}`)
	if err != nil || res.IsError {
		t.Fatalf("leaderboard = %+v, err %v", res, err)
	}
	// Only the low-total row has commands; the old sum-ordered LIMIT 25 never
	// read it, so the ranking came back empty.
	entries := decodeLeaderboard(t, res.Content)
	if len(entries) != 1 || entries[0].JID != leader || entries[0].Commands != 5 {
		t.Fatalf("commands leader = %+v", entries)
	}
	// The same row stays last by total messages, so the read is genuinely full.
	msgs, err := runContextTool(t, c, "get_group_leaderboard", tc, `{"metric":"messages","limit":25}`)
	if err != nil || msgs.IsError {
		t.Fatalf("messages leaderboard = %+v, err %v", msgs, err)
	}
	ranked := decodeLeaderboard(t, msgs.Content)
	if len(ranked) != 25 || ranked[0].Messages != 129 {
		t.Fatalf("messages ranking = %d entries, top %+v", len(ranked), ranked[0])
	}
	for _, e := range ranked {
		if e.JID == leader {
			t.Fatalf("zero-message row ranked by messages: %+v", e)
		}
	}
}

// TestAIParityLeaderboardMergesVerifiedPair covers one person recorded under
// both namespace forms: the verified PN/LID pair must produce ONE primary
// roster entry with summed counters and the newest lastSeen, never two rows.
func TestAIParityLeaderboardMergesVerifiedPair(t *testing.T) {
	info := ToolGroupInfo{
		JID: testGroupJID, Subject: "Pair", MemberCount: 1,
		Members:     []string{"111111@lid"},
		MemberNames: map[string]string{"111111@lid": "Budi"},
		MemberAlts:  map[string]string{"111111@lid": "62877@s.whatsapp.net"},
	}
	c := leaderboardCatalog(t, info, []store.GroupMemberStat{
		{GroupJID: testGroupJID, MemberJID: "62877@s.whatsapp.net", MsgCount: 4, Commands: 2, Stickers: 1, LastSeenAt: 100},
		{GroupJID: testGroupJID, MemberJID: "111111@lid", MsgCount: 3, Commands: 1, LastSeenAt: 300},
	})
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "111111@lid", IsGroup: true}
	res, err := runContextTool(t, c, "get_group_leaderboard", tc, `{"metric":"messages","limit":5}`)
	if err != nil || res.IsError {
		t.Fatalf("leaderboard = %+v, err %v", res, err)
	}
	page := decodeLeaderboardPage(t, res.Content)
	if len(page.Entries) != 1 || page.TotalEntries != 1 {
		t.Fatalf("merged page = %+v, want one person", page)
	}
	got := page.Entries[0]
	if got.JID != "111111@lid" || got.Mention != "@111111" || got.Name != "Budi" {
		t.Fatalf("merged identity = %+v", got)
	}
	if got.Messages != 7 || got.Commands != 3 || got.Stickers != 1 || got.LastSeen != 300 {
		t.Fatalf("merged counters = %+v, want sums + max lastSeen", got)
	}
	if strings.Contains(res.Content, "62877@s.whatsapp.net") {
		t.Fatalf("alternate form leaked as its own person: %q", res.Content)
	}
}

// TestAIParityLeaderboardAmbiguousPairNoMerge proves fail-closed pairing: when
// two primaries claim the same alternate form, or the pair points at itself,
// nothing is merged into a guessed person.
func TestAIParityLeaderboardAmbiguousPairNoMerge(t *testing.T) {
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "111111@lid", IsGroup: true}
	run := func(t *testing.T, alts map[string]string, stats []store.GroupMemberStat) leaderboardPage {
		t.Helper()
		c := leaderboardCatalog(t, ToolGroupInfo{
			JID: testGroupJID, Subject: "Ambiguous", MemberCount: 2, MemberAlts: alts,
		}, stats)
		res, err := runContextTool(t, c, "get_group_leaderboard", tc, `{"metric":"messages","limit":10}`)
		if err != nil || res.IsError {
			t.Fatalf("leaderboard = %+v, err %v", res, err)
		}
		return decodeLeaderboardPage(t, res.Content)
	}

	t.Run("two primaries claim one alt", func(t *testing.T) {
		page := run(t,
			map[string]string{
				"111111@lid": "62877@s.whatsapp.net",
				"222222@lid": "62877@s.whatsapp.net",
			},
			[]store.GroupMemberStat{
				{GroupJID: testGroupJID, MemberJID: "62877@s.whatsapp.net", MsgCount: 5},
				{GroupJID: testGroupJID, MemberJID: "111111@lid", MsgCount: 4},
			})
		if len(page.Entries) != 2 {
			t.Fatalf("ambiguous alt merged rows: %+v", page.Entries)
		}
		for _, e := range page.Entries {
			if e.Messages == 9 {
				t.Fatalf("ambiguous rows were summed: %+v", e)
			}
		}
	})

	t.Run("cycle between two primaries", func(t *testing.T) {
		page := run(t,
			map[string]string{
				"111111@lid": "222222@lid",
				"222222@lid": "111111@lid",
			},
			[]store.GroupMemberStat{
				{GroupJID: testGroupJID, MemberJID: "111111@lid", MsgCount: 6},
				{GroupJID: testGroupJID, MemberJID: "222222@lid", MsgCount: 2},
			})
		if len(page.Entries) != 2 {
			t.Fatalf("cyclic pair merged rows: %+v", page.Entries)
		}
		for _, e := range page.Entries {
			if e.Messages == 8 {
				t.Fatalf("cyclic rows were summed: %+v", e)
			}
		}
	})
}

// TestAIParityLeaderboardStatOnlyRowHasNoMention keeps former/unverified
// counters ranked without advertising a tag, and never borrows another person's
// handle from equal digits.
func TestAIParityLeaderboardStatOnlyRowHasNoMention(t *testing.T) {
	info := ToolGroupInfo{
		JID: testGroupJID, Subject: "Former", MemberCount: 1,
		Members:     []string{"111111@lid"},
		MemberAlts:  map[string]string{"111111@lid": "62877@s.whatsapp.net"},
		MemberNames: map[string]string{"111111@lid": "Budi"},
	}
	c := leaderboardCatalog(t, info, []store.GroupMemberStat{
		{GroupJID: testGroupJID, MemberJID: "111111@lid", MsgCount: 5},
		{GroupJID: testGroupJID, MemberJID: "6288888888888@s.whatsapp.net", MsgCount: 9},
		{GroupJID: testGroupJID, MemberJID: "111111@s.whatsapp.net", MsgCount: 7},
	})
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "111111@lid", IsGroup: true}
	res, err := runContextTool(t, c, "get_group_leaderboard", tc, `{"metric":"messages","limit":10}`)
	if err != nil || res.IsError {
		t.Fatalf("leaderboard = %+v, err %v", res, err)
	}
	page := decodeLeaderboardPage(t, res.Content)
	if len(page.Entries) != 3 || page.Entries[0].JID != "6288888888888@s.whatsapp.net" {
		t.Fatalf("former row was dropped from the ranking: %+v", page.Entries)
	}
	byJID := make(map[string]leaderboardEntry, len(page.Entries))
	for _, e := range page.Entries {
		byJID[e.JID] = e
	}
	former := byJID["6288888888888@s.whatsapp.net"]
	if former.Messages != 9 || former.MentionAvailable || former.Mention != "" {
		t.Fatalf("former row advertises a tag: %+v", former)
	}
	budi := byJID["111111@lid"]
	if !budi.MentionAvailable || budi.Mention != "@111111" || budi.Name != "Budi" {
		t.Fatalf("roster row lost its tag: %+v", budi)
	}
	// Same digits in another namespace is a different, unpaired person.
	same := byJID["111111@s.whatsapp.net"]
	if same.MentionAvailable || same.Mention != "" {
		t.Fatalf("equal-digit outsider borrowed the roster handle: %+v", same)
	}
	if got := strings.Count(res.Content, `"mention":"`); got != 1 {
		t.Fatalf("mention handles emitted = %d, want only the roster member: %q", got, res.Content)
	}
}

// TestAIParityLeaderboardTieBreaksByJID pins the tie rule: equal metric counts
// order by JID ASC, never by the secondary total.
func TestAIParityLeaderboardTieBreaksByJID(t *testing.T) {
	c := leaderboardCatalog(t, ToolGroupInfo{JID: testGroupJID, Subject: "Tie"}, []store.GroupMemberStat{
		{GroupJID: testGroupJID, MemberJID: "628000000002@s.whatsapp.net", MsgCount: 5, Commands: 9},
		{GroupJID: testGroupJID, MemberJID: "628000000001@s.whatsapp.net", MsgCount: 5},
	})
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "628000000001@s.whatsapp.net", IsGroup: true}
	res, err := runContextTool(t, c, "get_group_leaderboard", tc, `{"metric":"messages","limit":5}`)
	if err != nil || res.IsError {
		t.Fatalf("leaderboard = %+v, err %v", res, err)
	}
	entries := decodeLeaderboard(t, res.Content)
	if len(entries) != 2 || entries[0].JID != "628000000001@s.whatsapp.net" || entries[1].JID != "628000000002@s.whatsapp.net" {
		t.Fatalf("message tie order = %+v, want JID ASC", entries)
	}
	// The metric still decides: commands rank the busier member first.
	cmd, err := runContextTool(t, c, "get_group_leaderboard", tc, `{"metric":"commands","limit":5}`)
	if err != nil || cmd.IsError {
		t.Fatalf("commands leaderboard = %+v, err %v", cmd, err)
	}
	if got := decodeLeaderboard(t, cmd.Content); len(got) != 1 || got[0].JID != "628000000002@s.whatsapp.net" {
		t.Fatalf("commands ranking = %+v", got)
	}
}

// TestAIParityLeaderboardPagination walks the whole tracked list across pages
// with no duplicates, keeps the requested top-5 stable, and reports the true
// total/more/next markers.
func TestAIParityLeaderboardPagination(t *testing.T) {
	const total = 30
	stats := make([]store.GroupMemberStat, 0, total)
	for i := 0; i < total; i++ {
		stats = append(stats, store.GroupMemberStat{
			GroupJID: testGroupJID, MemberJID: fmt.Sprintf("62%09d@s.whatsapp.net", i), MsgCount: int64(total - i),
		})
	}
	c := leaderboardCatalog(t, ToolGroupInfo{JID: testGroupJID, Subject: "Pages"}, stats)
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "628000000000@s.whatsapp.net", IsGroup: true}

	var seen []string
	offset := 0
	for pageNo := 0; pageNo < 3; pageNo++ {
		res, err := runContextTool(t, c, "get_group_leaderboard", tc,
			fmt.Sprintf(`{"metric":"messages","limit":10,"offset":%d}`, offset))
		if err != nil || res.IsError {
			t.Fatalf("page %d = %+v, err %v", pageNo, res, err)
		}
		page := decodeLeaderboardPage(t, res.Content)
		if page.TotalEntries != total || len(page.Entries) != 10 {
			t.Fatalf("page %d shape = %+v", pageNo, page)
		}
		wantMore := pageNo < 2
		if page.MoreAvailable != wantMore {
			t.Fatalf("page %d moreAvailable = %v, want %v", pageNo, page.MoreAvailable, wantMore)
		}
		if wantMore && (page.NextOffset == nil || *page.NextOffset != offset+10) {
			t.Fatalf("page %d nextOffset = %v, want %d", pageNo, page.NextOffset, offset+10)
		}
		if !wantMore && page.NextOffset != nil {
			t.Fatalf("last page carries nextOffset %d", *page.NextOffset)
		}
		for _, e := range page.Entries {
			seen = append(seen, e.JID)
		}
		offset += 10
	}
	if len(seen) != total {
		t.Fatalf("paged entries = %d, want %d", len(seen), total)
	}
	unique := make(map[string]struct{}, total)
	for i, jid := range seen {
		if _, dup := unique[jid]; dup {
			t.Fatalf("duplicate %q across pages", jid)
		}
		unique[jid] = struct{}{}
		if want := fmt.Sprintf("62%09d@s.whatsapp.net", i); jid != want {
			t.Fatalf("entry %d = %q, want %q (order must survive paging)", i, jid, want)
		}
	}

	// The requested top-5 is the first five of the same ranking.
	top, err := runContextTool(t, c, "get_group_leaderboard", tc, `{"metric":"messages","limit":5}`)
	if err != nil || top.IsError {
		t.Fatalf("top5 = %+v, err %v", top, err)
	}
	topPage := decodeLeaderboardPage(t, top.Content)
	if len(topPage.Entries) != 5 || topPage.TotalEntries != total || !topPage.MoreAvailable {
		t.Fatalf("top5 page = %+v", topPage)
	}
	for i, e := range topPage.Entries {
		if e.JID != seen[i] {
			t.Fatalf("top5 entry %d = %q, want %q", i, e.JID, seen[i])
		}
	}

	// An offset past the end is an honest empty page, not an error or a wrap.
	beyond, err := runContextTool(t, c, "get_group_leaderboard", tc, `{"metric":"messages","offset":100}`)
	if err != nil || beyond.IsError {
		t.Fatalf("beyond page = %+v, err %v", beyond, err)
	}
	empty := decodeLeaderboardPage(t, beyond.Content)
	if len(empty.Entries) != 0 || empty.HasData || empty.MoreAvailable || empty.TotalEntries != total {
		t.Fatalf("beyond page = %+v", empty)
	}
}

// TestAIParityLeaderboardTrimMarksLimited forces the output budget to trim the
// page: the result must say limited and advertise the real next offset instead
// of implying a complete ranking.
func TestAIParityLeaderboardTrimMarksLimited(t *testing.T) {
	const total = 25
	longName := strings.Repeat("a", groupMemberNameMax)
	stats := make([]store.GroupMemberStat, 0, total)
	names := make(map[string]string, total)
	for i := 0; i < total; i++ {
		jid := fmt.Sprintf("62%09d@s.whatsapp.net", i)
		stats = append(stats, store.GroupMemberStat{GroupJID: testGroupJID, MemberJID: jid, MsgCount: int64(total - i)})
		names[jid] = longName
	}
	c := leaderboardCatalog(t, ToolGroupInfo{JID: testGroupJID, Subject: "Trim", MemberNames: names}, stats)
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "628000000000@s.whatsapp.net", IsGroup: true}
	res, err := runContextTool(t, c, "get_group_leaderboard", tc, `{"metric":"messages","limit":25}`)
	if err != nil || res.IsError {
		t.Fatalf("leaderboard = %+v, err %v", res, err)
	}
	page := decodeLeaderboardPage(t, res.Content)
	if len(page.Entries) >= total {
		t.Fatalf("budget did not trim: %d entries", len(page.Entries))
	}
	if !page.Limited || !page.MoreAvailable || page.NextOffset == nil {
		t.Fatalf("trimmed page hides incompleteness: %+v", page)
	}
	if *page.NextOffset != len(page.Entries) {
		t.Fatalf("nextOffset = %d, want the actual shown count %d", *page.NextOffset, len(page.Entries))
	}
}

func TestAIParityUserStatsBoundary(t *testing.T) {
	c := contextCatalog(t)
	if _, err := c.opts.DB.GetOrCreateProfile(context.Background(), "62811@s.whatsapp.net", "Rhin"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	dm := ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"}
	self, err := runContextTool(t, c, "get_user_stats", dm, `{}`)
	if err != nil || self.IsError || !strings.Contains(self.Content, `"scope":"private_self"`) {
		t.Fatalf("DM self stats = %+v, err %v", self, err)
	}
	foreignDM, _ := runContextTool(t, c, "get_user_stats", dm, `{"user_tag":"62899@s.whatsapp.net"}`)
	if !foreignDM.IsError {
		t.Fatalf("DM foreign stats must fail: %+v", foreignDM)
	}
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", IsGroup: true}
	group, err := runContextTool(t, c, "get_user_stats", tc, `{"user_tag":"62812@s.whatsapp.net"}`)
	if err != nil || group.IsError || !strings.Contains(group.Content, `"scope":"group_local"`) {
		t.Fatalf("group member stats = %+v, err %v", group, err)
	}
	for _, leak := range []string{"plan", "credits", "xp", "balance"} {
		if strings.Contains(strings.ToLower(group.Content), leak) {
			t.Fatalf("group stats leaked %q: %q", leak, group.Content)
		}
	}
	foreign, _ := runContextTool(t, c, "get_user_stats", tc, `{"user_tag":"62813@s.whatsapp.net"}`)
	if !foreign.IsError {
		t.Fatalf("foreign group member must fail: %+v", foreign)
	}
	cross, _ := runContextTool(t, c, "get_user_stats", tc, `{"user_tag":"62811@lid"}`)
	if !cross.IsError {
		t.Fatalf("same digit PN/LID must fail: %+v", cross)
	}
}

func TestAIParityUserStatsSelfNeedsNoRosterNamespace(t *testing.T) {
	c := contextCatalog(t)
	if _, err := c.opts.DB.GetOrCreateProfile(context.Background(), "62811@s.whatsapp.net", "Rhin"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := c.opts.DB.RecordAITurn(context.Background(), "62811@s.whatsapp.net", 7); err != nil {
		t.Fatalf("seed xp: %v", err)
	}
	// LID-addressed roster: the sender's phone form is not listed, which is the
	// device failure ("not a member") for the same person.
	c.opts.GroupInfoBackend = func(context.Context, string, string) (ToolGroupInfo, error) {
		return ToolGroupInfo{
			JID: testGroupJID, Subject: "Rhin Test", MemberCount: 2, AdminCount: 1,
			Admins: []string{"62811@lid"}, Members: []string{"62811@lid", "62812@s.whatsapp.net"},
		}, nil
	}
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", IsGroup: true}
	self, err := runContextTool(t, c, "get_user_stats", tc, `{}`)
	if err != nil || self.IsError {
		t.Fatalf("group self stats = %+v, err %v", self, err)
	}
	for _, want := range []string{`"scope":"group_self"`, `"jid":"62811@s.whatsapp.net"`, `"xp":7`, `"aiUsageCount":1`} {
		if !strings.Contains(self.Content, want) {
			t.Fatalf("group self stats missing %s: %q", want, self.Content)
		}
	}
	if strings.Contains(self.Content, "62811@lid") || strings.Contains(strings.ToLower(self.Content), "credit") {
		t.Fatalf("group self stats leaked namespace/credit: %q", self.Content)
	}
	// A foreign target stays fail-closed with the same roster, and an
	// unverifiable tag is reported as unverified, not as a proven outsider.
	foreign, _ := runContextTool(t, c, "get_user_stats", tc, `{"user_tag":"62813@s.whatsapp.net"}`)
	if !foreign.IsError || !strings.Contains(foreign.Content, "not verified") {
		t.Fatalf("foreign group target must stay denied: %+v", foreign)
	}
	// With the viewer verified in the roster, the denial comes from the target
	// check and same-digit PN/LID tags still never resolve to each other.
	c.opts.GroupInfoBackend = func(context.Context, string, string) (ToolGroupInfo, error) {
		return ToolGroupInfo{
			JID: testGroupJID, Subject: "Rhin Test", MemberCount: 3, AdminCount: 1,
			Admins: []string{"62811@s.whatsapp.net"}, Members: []string{"62811@s.whatsapp.net", "62812@s.whatsapp.net", "62811@lid"},
		}, nil
	}
	foreign, _ = runContextTool(t, c, "get_user_stats", tc, `{"user_tag":"62813@s.whatsapp.net"}`)
	if !foreign.IsError || !strings.Contains(foreign.Content, "target identity not verified") {
		t.Fatalf("foreign target must fail on the target check: %+v", foreign)
	}
	cross, _ := runContextTool(t, c, "get_user_stats", tc, `{"user_tag":"62811@lid"}`)
	if !cross.IsError {
		t.Fatalf("same-digit PN/LID tag must stay denied: %+v", cross)
	}
	if strings.Contains(cross.Content, `"jid"`) {
		t.Fatalf("cross-namespace tag returned stats: %+v", cross)
	}
}

func TestAIParityUserInfoVerified(t *testing.T) {
	c := contextCatalog(t)
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", IsGroup: true}
	res, err := runContextTool(t, c, "get_user_info", tc, `{"user_tag":"62812@s.whatsapp.net"}`)
	if err != nil || res.IsError || !strings.Contains(res.Content, "status text") {
		t.Fatalf("user info = %+v, err %v", res, err)
	}
	denied, _ := runContextTool(t, c, "get_user_info", tc, `{"user_tag":"999@s.whatsapp.net"}`)
	if !denied.IsError || !strings.Contains(denied.Content, "not verified") {
		t.Fatalf("unverified/nonmember user must fail: %+v", denied)
	}
	c.opts.UserInfoBackend = func(context.Context, string, string, string, bool) (ToolUserInfo, error) {
		return ToolUserInfo{Allowed: false, Reason: "unverified_target"}, nil
	}
	backendDenied, _ := runContextTool(t, c, "get_user_info", tc, `{"user_tag":"62812@s.whatsapp.net"}`)
	if !backendDenied.IsError || !strings.Contains(backendDenied.Content, "unverified target") {
		t.Fatalf("backend denial must surface: %+v", backendDenied)
	}
	cross, _ := runContextTool(t, c, "get_user_info", tc, `{"user_tag":"62811@lid"}`)
	if !cross.IsError {
		t.Fatalf("same digit PN/LID must fail: %+v", cross)
	}
	if missing, _ := runContextTool(t, c, "get_user_info", tc, `{}`); !missing.IsError {
		t.Fatalf("missing user_tag must fail")
	}
}

func TestAIParityContextUnavailableAndCancel(t *testing.T) {
	bare := NewCatalog(nil, CatalogOptions{DB: nil})
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", IsGroup: true}
	for _, name := range []string{"get_group_info", "get_group_stats", "get_user_info", "get_user_stats", "get_group_leaderboard"} {
		res, _ := runContextTool(t, bare, name, tc, `{}`)
		if !res.IsError {
			t.Errorf("%s must fail without trusted source/store", name)
		}
	}
	c := contextCatalog(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tool, _ := c.Get("get_group_stats")
	res, _ := tool.Execute(ctx, tc, json.RawMessage(`{}`))
	if !res.IsError || !strings.Contains(res.Content, "context canceled") {
		t.Fatalf("cancel must win: %+v", res)
	}
}

func TestAIParityContextWrongChatAndEmptyMembers(t *testing.T) {
	c := contextCatalog(t)
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", IsGroup: true}
	c.opts.GroupInfoBackend = func(context.Context, string, string) (ToolGroupInfo, error) {
		return ToolGroupInfo{JID: "999@g.us", Subject: "Wrong", Members: []string{"62811@s.whatsapp.net"}}, nil
	}
	if res, _ := runContextTool(t, c, "get_group_info", tc, `{}`); !res.IsError || !strings.Contains(res.Content, "wrong chat") {
		t.Fatalf("wrong-chat metadata accepted: %+v", res)
	}

	c.opts.GroupInfoBackend = func(context.Context, string, string) (ToolGroupInfo, error) {
		return ToolGroupInfo{JID: testGroupJID, Subject: "No roster", Members: nil}, nil
	}
	if res, _ := runContextTool(t, c, "get_user_info", tc, `{"user_tag":"62812@s.whatsapp.net"}`); !res.IsError {
		t.Fatalf("foreign lookup with empty membership must fail: %+v", res)
	}
	if res, _ := runContextTool(t, c, "get_user_info", tc, `{"user_tag":"62811@s.whatsapp.net"}`); !res.IsError {
		t.Fatalf("self lookup with empty membership must fail: %+v", res)
	}
}

func TestAIParityContextStrictArgs(t *testing.T) {
	c := contextCatalog(t)
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", IsGroup: true}
	bad := []struct{ name, args string }{
		{"get_group_stats", `[]`},
		{"get_group_leaderboard", `{"metric":"messages","limit":"5"}`},
		{"get_group_leaderboard", `{"metric":"messages","limit":null}`},
		{"get_group_leaderboard", `{"metric":"messages","offset":"5"}`},
		{"get_group_leaderboard", `{"metric":"messages","offset":null}`},
		{"get_group_leaderboard", `{"metric":"messages","offset":-1}`},
		{"get_user_info", `{"user_tag":123}`},
		{"get_user_stats", `{"user_tag":[]}`},
	}
	for _, tcse := range bad {
		res, _ := runContextTool(t, c, tcse.name, tc, tcse.args)
		if !res.IsError || !strings.Contains(strings.ToLower(res.Content), "invalid") {
			t.Errorf("%s %s accepted: %+v", tcse.name, tcse.args, res)
		}
	}
}

func TestAIParityUserInfoMismatchAndDmForeign(t *testing.T) {
	c := contextCatalog(t)
	c.opts.UserInfoBackend = func(context.Context, string, string, string, bool) (ToolUserInfo, error) {
		return ToolUserInfo{Allowed: true, JID: "999@s.whatsapp.net", Name: "Mismatch", About: "x"}, nil
	}
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", IsGroup: true}
	res, _ := runContextTool(t, c, "get_user_info", tc, `{"user_tag":"62812@s.whatsapp.net"}`)
	if !res.IsError || !strings.Contains(res.Content, "unverified target") {
		t.Fatalf("mismatched user info JID accepted: %+v", res)
	}
	dm := ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"}
	if res, _ := runContextTool(t, c, "get_user_info", dm, `{"user_tag":"62812@s.whatsapp.net"}`); !res.IsError {
		t.Fatalf("DM third-party About lookup accepted: %+v", res)
	}
	if res, _ := runContextTool(t, c, "get_user_stats", dm, `{"user_tag":"62812@s.whatsapp.net"}`); !res.IsError {
		t.Fatalf("DM third-party stats accepted: %+v", res)
	}
}

func TestAIParityContextCancelCauseAndBoundedRows(t *testing.T) {
	c := contextCatalog(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := queryGroupActivity(ctx, c, testGroupJID); !errors.Is(err, context.Canceled) {
		t.Fatalf("query cancel cause = %v", err)
	}
	// One more row than the activity read cap must stay bounded and mark it.
	stats := make([]store.GroupMemberStat, 0, groupActivityMax+1)
	for i := 0; i < groupActivityMax+1; i++ {
		stats = append(stats, store.GroupMemberStat{
			GroupJID: testGroupJID, MemberJID: fmt.Sprintf("62%09d@s.whatsapp.net", i),
			MsgCount: int64(i + 1), LastSeenAt: 1764400000000,
		})
	}
	if err := c.opts.DB.FlushGroupMemberStats(context.Background(), stats); err != nil {
		t.Fatalf("flush: %v", err)
	}
	// Members whitelist stays short; the SQL summary itself is bounded.
	res, err := runContextTool(t, c, "get_group_leaderboard", ai.ToolContext{ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", IsGroup: true}, `{"metric":"messages","limit":25}`)
	if err != nil || res.IsError {
		t.Fatalf("bounded leaderboard = %+v, err %v", res, err)
	}
	var parsed struct {
		Data struct {
			Limited bool `json:"limited"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(res.Content), &parsed); err != nil || !parsed.Data.Limited {
		t.Fatalf("limit marker missing: %q err %v", res.Content, err)
	}
}

func TestAIParityGroupMembersTool(t *testing.T) {
	c := contextCatalog(t)
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", IsGroup: true}

	// No trusted roster: honest failure, no fabricated list.
	if res, _ := runContextTool(t, c, "get_group_members", tc, `{}`); !res.IsError || !strings.Contains(res.Content, "unavailable") {
		t.Fatalf("missing backend must fail honestly: %+v", res)
	}

	// Group-only eligibility: offered and executable in a group, denied in a DM.
	offered := func(want bool, ctx ai.ToolContext) {
		t.Helper()
		found := false
		for _, s := range c.AvailableTools(ctx) {
			if s.Name == "get_group_members" {
				found = true
			}
		}
		if found != want {
			t.Fatalf("get_group_members offered=%v want %v", found, want)
		}
	}
	offered(true, tc)
	dm := ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"}
	offered(false, dm)
	if res, _ := runContextTool(t, c, "get_group_members", dm, `{}`); !res.IsError {
		t.Fatalf("DM execution must be denied: %+v", res)
	}

	var seenChat string
	roster := []ToolGroupMember{
		{JID: "62811:3@s.whatsapp.net", Name: "  Budi [admin]\n\x07", Admin: true},
		{JID: "62812@s.whatsapp.net", Name: "Siti"},
		{JID: "999000:2@lid", Name: "Lid User"},
	}
	c.opts.GroupMembersBackend = func(_ context.Context, groupJID string) ([]ToolGroupMember, error) {
		seenChat = groupJID
		return roster, nil
	}

	res, err := runContextTool(t, c, "get_group_members", tc, `{}`)
	if err != nil || res.IsError {
		t.Fatalf("group members = %+v, err %v", res, err)
	}
	if seenChat != testGroupJID {
		t.Fatalf("backend chat = %q, want the trusted context chat", seenChat)
	}
	// Device suffix stripped, mention handle from the visible userpart, admin
	// marker present, untrusted name sanitized (no brackets/controls).
	for _, want := range []string{"Budi admin (@62811) (admin)", "@62812", "@999000"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("group members missing %q: %q", want, res.Content)
		}
	}
	for _, leak := range []string{"[", "]", "\x07", "62811:3", "999000:2"} {
		if strings.Contains(res.Content, leak) {
			t.Errorf("group members leaked raw form %q: %q", leak, res.Content)
		}
	}

	// Model cannot pick another chat; unknown fields are rejected.
	if bad, _ := runContextTool(t, c, "get_group_members", tc, `{"chat":"999@g.us"}`); !bad.IsError {
		t.Fatalf("model-supplied chat must be rejected: %+v", bad)
	}

	// Query filters by name and by userpart, case-insensitively.
	if q, _ := runContextTool(t, c, "get_group_members", tc, `{"query":"SITI"}`); q.IsError || !strings.Contains(q.Content, "Siti") || strings.Contains(q.Content, "Budi") {
		t.Fatalf("name query = %+v", q)
	}
	if q, _ := runContextTool(t, c, "get_group_members", tc, `{"query":"62812"}`); q.IsError || !strings.Contains(q.Content, "Siti") || strings.Contains(q.Content, "Budi") {
		t.Fatalf("userpart query = %+v", q)
	}

	// Limit bounds: 0 clamps to 1, huge clamps to 50, strings are invalid.
	many := make([]ToolGroupMember, 0, 60)
	for i := 0; i < 60; i++ {
		many = append(many, ToolGroupMember{JID: fmt.Sprintf("62%09d@s.whatsapp.net", i), Name: fmt.Sprintf("User %02d", i)})
	}
	c.opts.GroupMembersBackend = func(context.Context, string) ([]ToolGroupMember, error) { return many, nil }
	one, _ := runContextTool(t, c, "get_group_members", tc, `{"limit":0}`)
	if one.IsError || strings.Count(one.Content, "User ") != 1 {
		t.Fatalf("limit 0 must clamp to 1: %+v", one)
	}
	fifty, _ := runContextTool(t, c, "get_group_members", tc, `{"limit":100}`)
	if fifty.IsError || strings.Count(fifty.Content, "User ") != groupMemberListMax {
		t.Fatalf("limit 100 must clamp to %d: count=%d", groupMemberListMax, strings.Count(fifty.Content, "User "))
	}
	if bad, _ := runContextTool(t, c, "get_group_members", tc, `{"limit":"5"}`); !bad.IsError || !strings.Contains(bad.Content, "invalid") {
		t.Fatalf("string limit must be rejected: %+v", bad)
	}
}

func int64Ptr(v int64) *int64 { return &v }

// TestAIParityMentionHandlesUseCanonicalToken pins the shared mention helper on
// every tool handle: a device suffix never reaches the model, a roster JID that
// is not a person never becomes a tag, and a nameless member keeps a usable one.
func TestAIParityMentionHandlesUseCanonicalToken(t *testing.T) {
	c := contextCatalog(t)
	c.opts.GroupMembersBackend = func(context.Context, string) ([]ToolGroupMember, error) {
		return []ToolGroupMember{
			{JID: "62811:7@s.whatsapp.net", Name: "Budi"},
			{JID: "62812@s.whatsapp.net"},
			{JID: "120363000000000999@g.us", Name: "Not a person"},
		}, nil
	}
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", IsGroup: true}
	res, err := runContextTool(t, c, "get_group_members", tc, `{}`)
	if err != nil || res.IsError {
		t.Fatalf("group members = %+v err %v", res, err)
	}
	for _, want := range []string{"Budi (@62811)", "@62812"} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("group members missing %q: %q", want, res.Content)
		}
	}
	for _, leak := range []string{"62811:7", "120363000000000999"} {
		if strings.Contains(res.Content, leak) {
			t.Fatalf("group members leaked %q: %q", leak, res.Content)
		}
	}

	// get_user_info renders the same canonical token for a verified target.
	info, err := runContextTool(t, c, "get_user_info", tc, `{"user_tag":"62812@s.whatsapp.net"}`)
	if err != nil || info.IsError || !strings.Contains(info.Content, "User: @62812") {
		t.Fatalf("user info = %+v err %v", info, err)
	}

	// The leaderboard handle is built from the stats JID, so a device-suffixed
	// roster row still advertises the one canonical primary.
	rows := groupSummaryMembers(
		ToolGroupInfo{JID: testGroupJID, Members: []string{"62811:7@s.whatsapp.net"}},
		map[string]groupCounts{"62811@s.whatsapp.net": {Messages: 3}},
	)
	if len(rows) != 1 || rows[0]["mention"] != "@62811" || rows[0]["mentionAvailable"] != true {
		t.Fatalf("leaderboard handle = %+v", rows)
	}
}

func TestAIParityDMSelfStatsBackendRich(t *testing.T) {
	c := contextCatalog(t)
	calls := 0
	var gotSender string
	var gotOwner bool
	c.opts.SelfStatsBackend = func(_ context.Context, sender string, isOwner bool) (ToolSelfStats, error) {
		calls++
		gotSender, gotOwner = sender, isOwner
		return ToolSelfStats{
			HasProfile: true, JID: sender, Plan: "plus", Affinity: "homie", StoredAffinity: "confidant",
			XP: 450, AIUsageCount: 9, CommandCount: 7,
			PCMessages: 120, PCCommands: 7, PCStickers: 3, PCMedia: 12, PCLastSeenAt: 1764400000000,
			MemberSince: "2026-11-01T00:00:00Z", ProfileUpdatedAt: "2026-12-01T10:00:00.123Z",
			TopupCreditBalance: 100, PeriodCreditUsed: int64Ptr(15),
			PlanRemaining: int64Ptr(25), TotalRemaining: int64Ptr(125),
			WindowKey: "2026-12-03:00", WindowCurrent: true,
		}, nil
	}
	dm := ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", IsOwner: true}
	res, err := runContextTool(t, c, "get_user_stats", dm, `{}`)
	if err != nil || res.IsError {
		t.Fatalf("DM self stats = %+v, err %v", res, err)
	}
	for _, want := range []string{
		`"scope":"private_self"`, `"plan":"plus"`, `"affinity":"homie"`, `"storedAffinity":"confidant"`,
		`"xp":450`, `"commandCount":7`, `"topupCreditBalance":100`, `"periodCreditUsed":15`,
		`"planRemaining":25`, `"totalRemaining":125`, `"profileUpdatedAt":"2026-12-01T10:00:00.123Z"`,
		`"windowKey":"2026-12-03:00"`, `"windowCurrent":true`,
		`"privateMessages":120`, `"privateCommands":7`, `"privateStickers":3`, `"privateMedia":12`,
		`"privateLastMessageAt":"2025-11-29T07:06:40Z"`,
		`"lastActiveApproximate":true`, `"lastActiveSource":"profile_updated_at"`,
	} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("DM self stats missing %s: %q", want, res.Content)
		}
	}
	if calls != 1 || gotSender != "62811@s.whatsapp.net" || !gotOwner {
		t.Fatalf("backend args = calls %d sender %q owner %v", calls, gotSender, gotOwner)
	}
	// A foreign tag is denied before the authoritative self lookup.
	if foreign, _ := runContextTool(t, c, "get_user_stats", dm, `{"user_tag":"62899@s.whatsapp.net"}`); !foreign.IsError || calls != 1 {
		t.Fatalf("foreign DM tag reached backend: %+v calls=%d", foreign, calls)
	}
}

func TestAIParityDMSelfStatsBackendIdentityMismatch(t *testing.T) {
	c := contextCatalog(t)
	c.opts.SelfStatsBackend = func(context.Context, string, bool) (ToolSelfStats, error) {
		return ToolSelfStats{HasProfile: true, JID: "62899@s.whatsapp.net", TopupCreditBalance: 999}, nil
	}
	dm := ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"}
	res, _ := runContextTool(t, c, "get_user_stats", dm, `{}`)
	if !res.IsError || !strings.Contains(res.Content, "identity mismatch") {
		t.Fatalf("mismatched self JID accepted: %+v", res)
	}
	for _, leak := range []string{"topupCreditBalance", "62899@s.whatsapp.net", `"xp"`} {
		if strings.Contains(res.Content, leak) {
			t.Fatalf("mismatch emitted %q: %q", leak, res.Content)
		}
	}
}

func TestAIParityDMSelfStatsGroupNeverCallsBackend(t *testing.T) {
	c := contextCatalog(t)
	if _, err := c.opts.DB.GetOrCreateProfile(context.Background(), "62811@s.whatsapp.net", "Rhin"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	calls := 0
	c.opts.SelfStatsBackend = func(context.Context, string, bool) (ToolSelfStats, error) {
		calls++
		return ToolSelfStats{HasProfile: true, TopupCreditBalance: 999, PeriodCreditUsed: int64Ptr(1)}, nil
	}
	tc := ai.ToolContext{ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", IsGroup: true, IsOwner: true}
	self, err := runContextTool(t, c, "get_user_stats", tc, `{}`)
	if err != nil || self.IsError || !strings.Contains(self.Content, `"scope":"group_self"`) {
		t.Fatalf("group self = %+v, err %v", self, err)
	}
	other, err := runContextTool(t, c, "get_user_stats", tc, `{"user_tag":"62812@s.whatsapp.net"}`)
	if err != nil || other.IsError || !strings.Contains(other.Content, `"scope":"group_local"`) {
		t.Fatalf("group other = %+v, err %v", other, err)
	}
	if calls != 0 {
		t.Fatalf("group turn called the private self backend %d times", calls)
	}
	for _, leak := range []string{"topupCreditBalance", "periodCreditUsed", "planRemaining", "totalRemaining", "unlimited", "storedAffinity", "windowKey", "windowCurrent"} {
		if strings.Contains(self.Content, leak) || strings.Contains(other.Content, leak) {
			t.Fatalf("group stats leaked %q: self=%q other=%q", leak, self.Content, other.Content)
		}
	}
}

func TestAIParityDMSelfStatsNoProfileNoZeros(t *testing.T) {
	c := contextCatalog(t)
	dm := ai.ToolContext{ChatJID: "62877@s.whatsapp.net", SenderJID: "62877@s.whatsapp.net"}
	for _, name := range []string{"fallback", "backend"} {
		if name == "backend" {
			c.opts.SelfStatsBackend = func(context.Context, string, bool) (ToolSelfStats, error) {
				return ToolSelfStats{}, nil
			}
		}
		res, err := runContextTool(t, c, "get_user_stats", dm, `{}`)
		if err != nil || res.IsError {
			t.Fatalf("%s no-profile = %+v, err %v", name, res, err)
		}
		var parsed struct {
			OK     bool   `json:"ok"`
			Reason string `json:"reason"`
			Data   any    `json:"data"`
		}
		if err := json.Unmarshal([]byte(res.Content), &parsed); err != nil {
			t.Fatalf("%s decode: %v", name, err)
		}
		if parsed.OK || parsed.Reason != "no_user_profile" || parsed.Data != nil {
			t.Fatalf("%s no-profile shape = %+v (%q)", name, parsed, res.Content)
		}
		for _, invented := range []string{"topupCreditBalance", `"xp"`, `"plan"`} {
			if strings.Contains(res.Content, invented) {
				t.Fatalf("%s invented %q: %q", name, invented, res.Content)
			}
		}
	}
	if _, err := c.opts.DB.GetProfile(context.Background(), "62877@s.whatsapp.net"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("no-profile lookup created a row: %v", err)
	}
}

func TestAIParityDMSelfStatsFallbackHasNoMoney(t *testing.T) {
	c := contextCatalog(t)
	jid := "62811@s.whatsapp.net"
	if _, err := c.opts.DB.GetOrCreateProfile(context.Background(), jid, "Rhin"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := c.opts.DB.RecordAITurn(context.Background(), jid, 3); err != nil {
		t.Fatalf("ai turn: %v", err)
	}
	dm := ai.ToolContext{ChatJID: jid, SenderJID: jid}
	res, err := runContextTool(t, c, "get_user_stats", dm, `{}`)
	if err != nil || res.IsError {
		t.Fatalf("fallback self stats = %+v, err %v", res, err)
	}
	for _, want := range []string{`"scope":"private_self"`, `"plan":"free"`, `"affinity":"stranger"`, `"xp":3`} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("fallback missing %s: %q", want, res.Content)
		}
	}
	for _, leak := range []string{"topupCreditBalance", "periodCreditUsed", "planRemaining", "totalRemaining", `"unlimited"`, "windowKey", "windowCurrent"} {
		if strings.Contains(res.Content, leak) {
			t.Fatalf("fallback invented %q: %q", leak, res.Content)
		}
	}
}

func TestAIParityDMSelfStatsUnlimitedUsesNulls(t *testing.T) {
	c := contextCatalog(t)
	c.opts.SelfStatsBackend = func(_ context.Context, sender string, _ bool) (ToolSelfStats, error) {
		return ToolSelfStats{HasProfile: true, JID: sender, Plan: "owner", Affinity: "soulbound",
			Unlimited: true, TopupCreditBalance: 50, WindowKey: "2026-12-03:00", WindowCurrent: true}, nil
	}
	dm := ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", IsOwner: true}
	res, err := runContextTool(t, c, "get_user_stats", dm, `{}`)
	if err != nil || res.IsError {
		t.Fatalf("unlimited self stats = %+v, err %v", res, err)
	}
	for _, want := range []string{`"unlimited":true`, `"topupCreditBalance":50`,
		`"periodCreditUsed":null`, `"planRemaining":null`, `"totalRemaining":null`} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("unlimited missing %s: %q", want, res.Content)
		}
	}
}

func TestAIParityDMSelfStatsCancel(t *testing.T) {
	c := contextCatalog(t)
	tool, ok := c.Get("get_user_stats")
	if !ok {
		t.Fatal("get_user_stats missing")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dm := ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"}
	res, _ := tool.Execute(ctx, dm, json.RawMessage(`{}`))
	if !res.IsError || !strings.Contains(res.Content, "context canceled") {
		t.Fatalf("cancel must win: %+v", res)
	}
}

// TestAIParityLeaderboardSumsCanonicalDuplicateRows proves historical rows for
// the same person (a device-suffixed write beside the canonical one) are summed,
// not overwritten: the screenshot group showed 12 instead of 1942 because the
// later duplicate replaced the heavy row in the map.
func TestAIParityLeaderboardSumsCanonicalDuplicateRows(t *testing.T) {
	c := contextCatalog(t)
	if err := c.opts.DB.FlushGroupMemberStats(context.Background(), []store.GroupMemberStat{
		{GroupJID: testGroupJID, MemberJID: "62811:53@s.whatsapp.net", MsgCount: 30, LastSeenAt: 1764400002000},
		{GroupJID: testGroupJID, MemberJID: "62813@s.whatsapp.net", MsgCount: 5, LastSeenAt: 1764400003000},
	}); err != nil {
		t.Fatalf("seed duplicate: %v", err)
	}
	res, err := runContextTool(t, c, "get_group_leaderboard",
		ai.ToolContext{ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", IsGroup: true},
		`{"metric":"messages","limit":5}`)
	if err != nil || res.IsError {
		t.Fatalf("leaderboard = %+v, err %v", res, err)
	}
	if strings.Contains(res.Content, ":53") {
		t.Fatalf("device-suffixed row leaked: %s", res.Content)
	}
	if got := strings.Count(res.Content, `"jid":"62811@s.whatsapp.net"`); got != 1 {
		t.Fatalf("canonical member rows = %d, want 1: %s", got, res.Content)
	}
	// 62811: seeded 12 + duplicate 30 = 42 (first); 62813: 5 (second);
	// 62812: 4 (third).
	first := strings.Index(res.Content, `"jid":"62811@s.whatsapp.net"`)
	second := strings.Index(res.Content, `"jid":"62813@s.whatsapp.net"`)
	third := strings.Index(res.Content, `"jid":"62812@s.whatsapp.net"`)
	if first < 0 || second < first || third < second {
		t.Fatalf("order = %d/%d/%d, want 62811 > 62813 > 62812: %s", first, second, third, res.Content)
	}
	if !strings.Contains(res.Content, `"messages":42`) {
		t.Fatalf("duplicate counters not summed: %s", res.Content)
	}
}

func TestAIParityContextLongCJKStillValidJSON(t *testing.T) {
	c := contextCatalog(t)
	long := strings.Repeat("漢", 20000)
	c.opts.GroupInfoBackend = func(context.Context, string, string) (ToolGroupInfo, error) {
		return ToolGroupInfo{
			JID: testGroupJID, Subject: long, Description: long, Owner: "62811@s.whatsapp.net",
			MemberCount: 1, AdminCount: 1, Admins: []string{long}, Members: []string{"62811@s.whatsapp.net"},
		}, nil
	}
	res, err := runContextTool(t, c, "get_group_stats", ai.ToolContext{ChatJID: testGroupJID, SenderJID: "62811@s.whatsapp.net", IsGroup: true}, `{}`)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if ai.UTF16Len(res.Content) > chatToolOutputMax {
		t.Fatalf("budget overrun: %d", ai.UTF16Len(res.Content))
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(res.Content), &parsed); err != nil {
		t.Fatalf("bounded JSON invalid: %v (%q)", err, res.Content)
	}
}
