// group_activity_test.go - the live writer behind the AI group stats tools:
// a real admitted inbound frame must move group_member_stats, and frames that
// never were a fresh admitted group message must not.
package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

type groupStatRow struct {
	messages, commands, stickers, lastSeen int64
	found                                  bool
}

func readGroupStat(t *testing.T, a *App, chat, member string) groupStatRow {
	t.Helper()
	var r groupStatRow
	err := a.Store.QueryRowContext(context.Background(),
		`SELECT msg_count, commands, stickers, last_seen_at FROM group_member_stats WHERE group_jid = ? AND member_jid = ?`,
		chat, member).Scan(&r.messages, &r.commands, &r.stickers, &r.lastSeen)
	if err == sql.ErrNoRows {
		return r
	}
	if err != nil {
		t.Fatalf("read group stat: %v", err)
	}
	r.found = true
	return r
}

// countChatGroupStats is the whole-chat assertion a per-member query cannot
// make: it also catches a write under any other namespace form of the sender.
func countChatGroupStats(t *testing.T, a *App, chat string) int {
	t.Helper()
	var n int
	if err := a.Store.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM group_member_stats WHERE group_jid = ?`, chat).Scan(&n); err != nil {
		t.Fatalf("count group stats: %v", err)
	}
	return n
}

func TestGroupActivityCountsFreshAdmittedFrames(t *testing.T) {
	a, _ := moderationTestApp(t)
	ctx := context.Background()
	chat := "120363021212121230@g.us"
	member := "6281111111111@s.whatsapp.net"

	if got := a.HandleInboundMessage(ctx, groupEvent("GACT1", chat, member, "halo semua")); got != dispatch.ResultOK {
		t.Fatalf("prose frame = %v", got)
	}
	r := readGroupStat(t, a, chat, member)
	if !r.found || r.messages != 1 || r.commands != 0 || r.stickers != 0 {
		t.Fatalf("prose stat = %+v, want 1 message / 0 command / 0 sticker", r)
	}
	if r.lastSeen != time.Unix(1700000000, 0).UnixMilli() {
		t.Fatalf("last_seen = %d, want the event timestamp", r.lastSeen)
	}

	_ = a.HandleInboundMessage(ctx, groupEvent("GACT2", chat, member, ".about"))
	if r = readGroupStat(t, a, chat, member); r.messages != 2 || r.commands != 1 {
		t.Fatalf("command stat = %+v, want 2 messages / 1 command", r)
	}

	if got := a.HandleInboundMessage(ctx, stickerEvent("GACT3", chat, member, true, nil)); got != dispatch.ResultOK {
		t.Fatalf("sticker frame = %v", got)
	}
	if r = readGroupStat(t, a, chat, member); r.messages != 3 || r.stickers != 1 {
		t.Fatalf("sticker stat = %+v, want 3 messages / 1 sticker", r)
	}

	// Same message id redelivered: duplicate admission must not count again.
	if got := a.HandleInboundMessage(ctx, groupEvent("GACT1", chat, member, "halo semua")); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want duplicate", got)
	}
	if r = readGroupStat(t, a, chat, member); r.messages != 3 {
		t.Fatalf("duplicate changed counters: %+v", r)
	}
}

// TestGroupActivityRetryDoesNotDoubleCount drives the real path: a first
// delivery is counted, then FAILS at dispatch (journal = FailedRetryOnce); the
// one allowed redelivery must not write the same message twice.
func TestGroupActivityRetryDoesNotDoubleCount(t *testing.T) {
	a, _ := moderationTestApp(t)
	a.Dispatcher.Reply = alwaysFailReply{} // real send failure, no manual DB seed
	ctx := context.Background()
	chat := "120363021212121231@g.us"
	member := "6281111111111@s.whatsapp.net"

	evt := groupEvent("GACT-RETRY", chat, member, ".menu")
	if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultFailed {
		t.Fatalf("first attempt = %v, want a failed dispatch", got)
	}
	if r := readGroupStat(t, a, chat, member); !r.found || r.messages != 1 || r.commands != 1 {
		t.Fatalf("failed first attempt stat = %+v, want 1 message / 1 command", r)
	}

	// The dispatcher journaled FailedRetryOnce, so this is the real AcquireRetry.
	if got := a.HandleInboundMessage(ctx, evt); got == dispatch.ResultDuplicate {
		t.Fatalf("redelivery was refused; the retry path was not exercised")
	}
	if r := readGroupStat(t, a, chat, member); r.messages != 1 || r.commands != 1 || r.stickers != 0 {
		t.Fatalf("AcquireRetry double-counted: %+v, want 1 message / 1 command", r)
	}
}

func TestGroupActivitySkipsNonFramesAndGuards(t *testing.T) {
	a, _ := moderationTestApp(t)
	ctx := context.Background()
	chat := "120363021212121232@g.us"
	member := "6281111111111@s.whatsapp.net"

	// DM: never a group activity row.
	dmChat := "628999000111@s.whatsapp.net"
	if got := a.HandleInboundMessage(ctx, dmEvent("GACT-DM", dmChat, dmChat, "halo")); got != dispatch.ResultOK {
		t.Fatalf("dm frame = %v", got)
	}
	if r := readGroupStat(t, a, dmChat, dmChat); r.found {
		t.Fatalf("DM wrote a group stat: %+v", r)
	}

	// Own (fromMe) group frame. ownEvent's sender is the bot itself, not the
	// member queried below, so assert the whole chat stayed empty.
	before := countChatGroupStats(t, a, chat)
	if got := a.HandleInboundMessage(ctx, ownEvent("GACT-ME", chat, "halo")); got != dispatch.ResultOK {
		t.Fatalf("fromMe frame = %v", got)
	}
	if n := countChatGroupStats(t, a, chat); n != before {
		t.Fatalf("fromMe wrote %d group stat rows, want no change", n-before)
	}

	// Protocol REVOKE frame: KindRevoke, never a message activity.
	if got := a.HandleInboundMessage(ctx, groupRevokeEvent("GACT-REVOKE", chat, member, "target-msg")); got != dispatch.ResultOK {
		t.Fatalf("revoke frame = %v", got)
	}
	if n := countChatGroupStats(t, a, chat); n != before {
		t.Fatalf("revoke wrote %d group stat rows, want no change", n-before)
	}

	// Group reaction (mapped to .menu, so it reaches the group branch).
	now := time.Now()
	targetAuthor := "6282222222222@s.whatsapp.net"
	if a.pending.reactionTargets == nil {
		a.pending.reactionTargets = newReactionTargetCache()
	}
	a.pending.reactionTargets.remember(chat, chat, "react-target", targetAuthor, false,
		&waE2E.Message{Conversation: proto.String("target")}, now)
	// The mapped command still dispatches (headless reply transport absent), so
	// only duplicate admission would prove the frame never reached the branch.
	if got := a.HandleInboundMessage(ctx, reactionKeyEvent("GACT-RX", chat, member, "react-target", "📋", chat, targetAuthor, false)); got == dispatch.ResultDuplicate {
		t.Fatalf("reaction frame was refused as a duplicate")
	}
	if n := countChatGroupStats(t, a, chat); n != before {
		t.Fatalf("reaction wrote %d group stat rows, want no change", n-before)
	}

	// Banned sender: the ingress guard blocks the frame before any effect.
	banned := "6283333333333@s.whatsapp.net"
	if _, err := a.Store.ExtendBan(ctx, banned, time.Hour, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if got := a.HandleInboundMessage(ctx, groupEvent("GACT-BAN", chat, banned, "halo")); got != dispatch.ResultOK {
		t.Fatalf("banned frame = %v", got)
	}
	if n := countChatGroupStats(t, a, chat); n != before {
		t.Fatalf("banned frame wrote %d group stat rows, want no change", n-before)
	}
}

// TestGroupActivityAutoAIProseIsNotACommand proves the count uses the text the
// user typed: the auto-AI rewrite turns prose into a synthetic `rhin` command,
// which must not be billed as a user command.
func TestGroupActivityAutoAIProseIsNotACommand(t *testing.T) {
	a, _ := moderationTestApp(t)
	ctx := context.Background()
	if err := a.ConfigMgr.Update(func(c *config.FileConfig) error {
		c.Cfg.AIInteractive.Group = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	chat := "120363021212121233@g.us"
	member := "6281111111111@s.whatsapp.net"
	// The nickname prefix is the real group AI trigger.
	_ = a.HandleInboundMessage(ctx, groupEvent("GACT-AI", chat, member, "rhin halo semua"))
	r := readGroupStat(t, a, chat, member)
	if !r.found || r.messages != 1 || r.commands != 0 {
		t.Fatalf("auto-AI prose stat = %+v, want 1 message / 0 command", r)
	}
}

// TestGroupActivityFeedsAIGroupTools reads the counters back through the real
// tool catalog the AI uses, not just raw SQL.
func TestGroupActivityFeedsAIGroupTools(t *testing.T) {
	a, _ := moderationTestApp(t)
	ctx := context.Background()
	chat := "120363021212121234@g.us"
	member := "6281111111111@s.whatsapp.net"
	for _, evt := range []*events.Message{
		groupEvent("GTOOL1", chat, member, "halo"),
		groupEvent("GTOOL2", chat, member, ".about"),
	} {
		// Admission is what matters here; the reply transport is absent headless.
		if got := a.HandleInboundMessage(ctx, evt); got == dispatch.ResultDuplicate {
			t.Fatalf("frame was refused as a duplicate")
		}
	}
	c := tools.NewCatalog(nil, tools.CatalogOptions{
		DB: a.Store,
		GroupInfoBackend: func(context.Context, string, string) (tools.ToolGroupInfo, error) {
			return tools.ToolGroupInfo{JID: chat, Subject: "Rhin", MemberCount: 1, AdminCount: 1,
				Admins: []string{member}, Members: []string{member}}, nil
		},
	})
	tc := ai.ToolContext{ChatJID: chat, SenderJID: member, IsGroup: true}
	for _, call := range []ai.ToolCall{
		{Name: "get_group_stats", Arguments: json.RawMessage(`{}`)},
		{Name: "get_group_leaderboard", Arguments: json.RawMessage(`{"metric":"messages","limit":5}`)},
	} {
		res, err := c.ExecuteCall(ctx, tc, tools.NewTurnState(), call)
		if err != nil || res.IsError {
			t.Fatalf("%s = %+v, err %v", call.Name, res, err)
		}
		if !strings.Contains(res.Content, `"messages":2`) || !strings.Contains(res.Content, `"commands":1`) {
			t.Fatalf("%s did not read the live counters: %s", call.Name, res.Content)
		}
	}
}

// TestGroupActivityFullCoverageCanonicalAndLID proves every admitted member
// message (text, command, sticker) reaches one canonical row per person: a
// device-suffixed wire sender is merged into the canonical row, a LID member
// keeps its own row, and the leaderboard reads the full set.
func TestGroupActivityFullCoverageCanonicalAndLID(t *testing.T) {
	a, _ := moderationTestApp(t)
	ctx := context.Background()
	chat := "120363021212121237@g.us"
	pn := "6281111111111@s.whatsapp.net"
	pnDevice := "6281111111111:53@s.whatsapp.net"
	other := "6282222222222@s.whatsapp.net"
	lid := "99000000000001@lid"

	// Direct writer call with a device-suffixed sender: the row must land on
	// the canonical JID, never a second ":53" row.
	a.countGroupActivity(ctx, ingest.Envelope{
		MessageID: "GACT-DEV", ChatJID: chat, SenderJID: pnDevice,
		IsGroup: true, Kind: ingest.KindMessage, Timestamp: time.Unix(1700000000, 0),
	}, false)

	for _, evt := range []*events.Message{
		groupEvent("GACT-F1", chat, pn, "halo"),
		groupEvent("GACT-F2", chat, other, ".about"),
		stickerEvent("GACT-F3", chat, other, true, nil),
		groupEvent("GACT-F4", chat, lid, "halo lid"),
		stickerEvent("GACT-F5", chat, lid, true, nil),
	} {
		if got := a.HandleInboundMessage(ctx, evt); got == dispatch.ResultDuplicate {
			t.Fatalf("%s refused as duplicate", evt.Info.ID)
		}
	}
	if r := readGroupStat(t, a, chat, pn); !r.found || r.messages != 2 {
		t.Fatalf("canonical PN row = %+v, want 2 messages (device merged)", r)
	}
	if r := readGroupStat(t, a, chat, pnDevice); r.found {
		t.Fatalf("device-suffixed row still exists: %+v", r)
	}
	if r := readGroupStat(t, a, chat, other); r.messages != 2 || r.commands != 1 || r.stickers != 1 {
		t.Fatalf("other row = %+v, want 2/1/1", r)
	}
	if r := readGroupStat(t, a, chat, lid); r.messages != 2 || r.stickers != 1 {
		t.Fatalf("LID row = %+v, want 2/0/1", r)
	}
	if n := countChatGroupStats(t, a, chat); n != 3 {
		t.Fatalf("rows = %d, want 3 people", n)
	}

	c := tools.NewCatalog(nil, tools.CatalogOptions{
		DB: a.Store,
		GroupInfoBackend: func(context.Context, string, string) (tools.ToolGroupInfo, error) {
			return tools.ToolGroupInfo{JID: chat, Subject: "Rhin", MemberCount: 3,
				Members: []string{pn, other, lid}}, nil
		},
	})
	res, err := c.ExecuteCall(ctx, ai.ToolContext{ChatJID: chat, SenderJID: pn, IsGroup: true},
		tools.NewTurnState(), ai.ToolCall{Name: "get_group_leaderboard",
			Arguments: json.RawMessage(`{"metric":"messages","limit":10}`)})
	if err != nil || res.IsError {
		t.Fatalf("leaderboard = %+v, err %v", res, err)
	}
	if strings.Contains(res.Content, ":53") {
		t.Fatalf("leaderboard leaked a device-suffixed row: %s", res.Content)
	}
	for _, want := range []string{`"jid":"` + pn + `"`, `"jid":"` + other + `"`, `"jid":"` + lid + `"`} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("leaderboard missing %s: %s", want, res.Content)
		}
	}
}

// TestPrivateActivityCountsCanonicalAndLID proves DM activity lands on one
// canonical profile row per person: a device-suffixed wire sender merges into
// the phone row, a LID keeps its own row, and the DM stats tool answers from
// those rows instead of invented numbers.
func TestPrivateActivityCountsCanonicalAndLID(t *testing.T) {
	a, _ := moderationTestApp(t)
	ctx := context.Background()
	pn := "6281111111111@s.whatsapp.net"
	pnDevice := "6281111111111:53@s.whatsapp.net"
	other := "6282222222222@s.whatsapp.net"
	lid := "99000000000001@lid"

	// Direct writer calls cover the leaf kinds a full frame would need extra
	// plumbing for: a device-suffixed sender and a sticker from a LID chat.
	a.countPrivateActivity(ctx, ingest.Envelope{
		MessageID: "PC-DEV", ChatJID: pn, SenderJID: pnDevice,
		Kind: ingest.KindMessage, Timestamp: time.Unix(1700000000, 0),
	}, false)
	a.countPrivateActivity(ctx, ingest.Envelope{
		MessageID: "PC-STICK", ChatJID: lid, SenderJID: lid,
		Kind: ingest.KindMessage, Timestamp: time.Unix(1700000001, 0),
		Media: ingest.MediaInfo{Kind: ingest.MediaSticker},
	}, false)

	// Real admitted DM frames go through the runtime hook: plain text and a
	// command both count once.
	for _, evt := range []*events.Message{
		dmEvent("PC-1", pn, pn, "halo"),
		dmEvent("PC-2", other, other, ".about"),
	} {
		if got := a.HandleInboundMessage(ctx, evt); got == dispatch.ResultDuplicate {
			t.Fatalf("%s refused as duplicate", evt.Info.ID)
		}
	}

	read := func(jid string) *store.Profile {
		t.Helper()
		p, err := a.Store.GetProfile(ctx, jid)
		if err != nil {
			t.Fatalf("profile %s: %v", jid, err)
		}
		return p
	}
	if p := read(pn); p.PCMessages != 2 {
		t.Fatalf("phone row messages = %d, want 2 (device suffix merged)", p.PCMessages)
	}
	if _, err := a.Store.GetProfile(ctx, pnDevice); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("device-suffixed profile row exists: %v", err)
	}
	if p := read(lid); p.PCMessages != 1 || p.PCStickers != 1 {
		t.Fatalf("lid row = %d messages/%d stickers, want 1/1", p.PCMessages, p.PCStickers)
	}
	if p := read(other); p.PCMessages != 1 || p.PCCommands != 1 {
		t.Fatalf("other row = %d messages/%d commands, want 1/1", p.PCMessages, p.PCCommands)
	}

	c := tools.NewCatalog(nil, tools.CatalogOptions{
		SelfStatsBackend: func(ctx context.Context, sender string, isOwner bool) (tools.ToolSelfStats, error) {
			return a.aiSelfStatsBackend(ctx, a.pending.cmdDeps, sender, isOwner)
		},
	})
	res, err := c.ExecuteCall(ctx, ai.ToolContext{ChatJID: pn, SenderJID: pn},
		tools.NewTurnState(), ai.ToolCall{Name: "get_user_stats", Arguments: json.RawMessage(`{}`)})
	if err != nil || res.IsError {
		t.Fatalf("DM stats = %+v, err %v", res, err)
	}
	for _, want := range []string{`"scope":"private_self"`, `"privateMessages":2`} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("DM stats missing %s: %s", want, res.Content)
		}
	}
}

func TestGroupActivityConcurrentChatsStaySeparate(t *testing.T) {
	a, _ := moderationTestApp(t)
	ctx := context.Background()
	chats := []string{"120363021212121235@g.us", "120363021212121236@g.us"}
	var wg sync.WaitGroup
	for i, chat := range chats {
		for n := 0; n < 3; n++ {
			wg.Add(1)
			go func(chat string, i, n int) {
				defer wg.Done()
				id := "GACT-CONC-" + string(rune('A'+i)) + string(rune('0'+n))
				_ = a.HandleInboundMessage(ctx, groupEvent(id, chat, "6281111111111@s.whatsapp.net", "halo"))
			}(chat, i, n)
		}
	}
	wg.Wait()
	for _, chat := range chats {
		if r := readGroupStat(t, a, chat, "6281111111111@s.whatsapp.net"); r.messages != 3 || r.commands != 0 {
			t.Fatalf("chat %s stat = %+v, want 3 messages", chat, r)
		}
	}
}
