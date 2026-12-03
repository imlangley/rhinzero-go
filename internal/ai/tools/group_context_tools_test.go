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
	// 30 local rows must be bounded to the leaderboard limit.
	stats := make([]store.GroupMemberStat, 0, 30)
	for i := 0; i < 30; i++ {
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
	if utf16Len(res.Content) > chatToolOutputMax {
		t.Fatalf("budget overrun: %d", utf16Len(res.Content))
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(res.Content), &parsed); err != nil {
		t.Fatalf("bounded JSON invalid: %v (%q)", err, res.Content)
	}
}
