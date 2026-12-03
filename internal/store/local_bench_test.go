package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

const (
	localBenchUser  = "100000000001@s.whatsapp.net"
	localBenchGroup = "local-benchmark@g.us"
)

func localBenchDB(tb testing.TB, memory bool) *DB {
	tb.Helper()
	path := ":memory:"
	if !memory {
		path = filepath.Join(tb.TempDir(), "synthetic-app.sqlite")
	}
	db, err := Open(context.Background(), Options{AppDataPath: path, ReaderConns: 2})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := db.Close(); err != nil {
			tb.Error(err)
		}
	})
	return db
}

// One prepared transaction seeds the actual schema; no per-profile fsync loop.
func localBenchProfiles(tb testing.TB, db *DB, n int) []string {
	tb.Helper()
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("bench%08d@s.whatsapp.net", i)
	}
	err := db.WriteTx(context.Background(), func(tx *sql.Tx) error {
		stmt, err := tx.Prepare(`INSERT INTO user_profiles
			(jid, push_name, xp, extra_json, created_at, updated_at) VALUES (?, ?, ?, ?, 1, 1)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for i, id := range ids {
			if _, err := stmt.Exec(id, "Synthetic", i, `{"future":{"keep":true}}`); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		tb.Fatal(err)
	}
	return ids
}

func localBenchExec(tb testing.TB, db *DB, query string, args ...any) {
	tb.Helper()
	if err := db.WriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), query, args...)
		return err
	}); err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkLocalStorePointLookup(b *testing.B) {
	for _, memory := range []bool{true, false} {
		mode := "wal"
		if memory {
			mode = "memory"
		}
		for _, size := range []int{100, 10_000} {
			b.Run(fmt.Sprintf("%s/users%d", mode, size), func(b *testing.B) {
				db := localBenchDB(b, memory)
				ids := localBenchProfiles(b, db, size)
				ctx := context.Background()
				if p, err := db.GetProfile(ctx, ids[size-1]); err != nil || p.XP != int64(size-1) {
					b.Fatalf("warm lookup: %v, %v", p, err)
				}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					index := i % size
					p, err := db.GetProfile(ctx, ids[index])
					if err != nil || p.JID != ids[index] || p.XP != int64(index) || p.PushName != "Synthetic" {
						b.Fatalf("point lookup: %v, %v", p, err)
					}
				}
				b.ReportMetric(float64(size), "users")
			})
		}
	}
}

func TestLocalStoreProfileFixture(t *testing.T) {
	db := localBenchDB(t, false)
	ids := localBenchProfiles(t, db, 100)
	ctx := context.Background()
	count, err := db.CountProfiles(ctx)
	if err != nil || count != 100 {
		t.Fatalf("seed count: %d, %v", count, err)
	}
	for _, index := range []int{0, 49, 99} {
		p, err := db.GetProfile(ctx, ids[index])
		if err != nil || p.XP != int64(index) || p.PushName != "Synthetic" || p.ExtraJSON != `{"future":{"keep":true}}` {
			t.Fatalf("seed row %d: %v, %v", index, p, err)
		}
	}
}

func BenchmarkLocalStoreProfileUpdateRead(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	ids := localBenchProfiles(b, db, 100)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := db.RecordAITurn(ctx, ids[0], 3); err != nil {
			b.Fatal(err)
		}
		p, err := db.GetProfile(ctx, ids[0])
		if err != nil || p.AIUsageCount != int64(i+1) || p.XP != 3*int64(i+1) || !strings.Contains(p.ExtraJSON, "future") {
			b.Fatalf("profile update: %v, %v", p, err)
		}
	}
}

func BenchmarkLocalStoreProfilePreference(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	ids := localBenchProfiles(b, db, 100)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		on := i%2 == 0
		if err := db.SetAIInteractiveOverride(ctx, ids[0], on); err != nil {
			b.Fatal(err)
		}
		value, set, err := db.GetAIInteractiveOverride(ctx, ids[0])
		if err != nil || !set || value != on {
			b.Fatalf("preference: %v/%v, %v", value, set, err)
		}
	}
	b.StopTimer()
	p, err := db.GetProfile(ctx, ids[0])
	if err != nil || !strings.Contains(p.ExtraJSON, "future") {
		b.Fatalf("unknown profile field lost: %v, %v", p, err)
	}
}

func localBenchHistory(n int) []AIMessage {
	out := make([]AIMessage, n)
	for i := range out {
		out[i] = AIMessage{SenderJID: localBenchUser, Role: "user", Content: fmt.Sprintf("synthetic turn %d", i), TokenEst: 8, CreatedAt: int64(i + 1)}
	}
	return out
}

func BenchmarkLocalStoreHistoryRecent(b *testing.B) {
	for _, size := range []int{24, 256} {
		b.Run(fmt.Sprintf("history%d/recent24", size), func(b *testing.B) {
			db := localBenchDB(b, false)
			ctx := context.Background()
			seed := localBenchHistory(size)
			if err := db.ReplaceCompactedHistory(ctx, localBenchGroup, "summary", seed); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				rows, err := db.ListAIMessages(ctx, localBenchGroup, 24)
				if err != nil || len(rows) != 24 || rows[0].Content != seed[size-24].Content || rows[23].Content != seed[size-1].Content || rows[0].SenderJID != localBenchUser {
					b.Fatalf("recent history: %d, %v", len(rows), err)
				}
			}
			b.ReportMetric(float64(size), "turns")
		})
	}
}

func BenchmarkLocalStoreHistoryAppendReadResetExcluded(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// Keep at most 64 turns; chat reset is fixture work, not append latency.
		if i%64 == 0 {
			b.StopTimer()
			if err := db.ResetAIChat(ctx, localBenchGroup); err != nil {
				b.Fatal(err)
			}
			b.StartTimer()
		}
		if err := db.AppendAIMessage(ctx, localBenchGroup, localBenchUser, "user", "synthetic text", 8); err != nil {
			b.Fatal(err)
		}
		_, total, err := db.GetAIChatState(ctx, localBenchGroup)
		if err != nil || total != int64(i%64+1)*8 {
			b.Fatalf("append token total: %d, %v", total, err)
		}
	}
}

func BenchmarkLocalStoreHistoryReplaceRead(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	retained := localBenchHistory(24)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := db.ReplaceCompactedHistory(ctx, localBenchGroup, "synthetic summary", retained); err != nil {
			b.Fatal(err)
		}
		rows, err := db.ListAIMessages(ctx, localBenchGroup, 24)
		if err != nil || len(rows) != 24 || rows[23].Content != retained[23].Content {
			b.Fatalf("retained history: %d, %v", len(rows), err)
		}
		summary, total, err := db.GetAIChatState(ctx, localBenchGroup)
		if err != nil || summary != "synthetic summary" || total != 192 {
			b.Fatalf("compacted state: %q/%d, %v", summary, total, err)
		}
	}
}

func BenchmarkLocalStoreUserFacts(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	facts := make([]UserFact, MaxUserFacts)
	for i := range facts {
		facts[i] = UserFact{Key: fmt.Sprintf("hobby%d", i), Value: "synthetic painting"}
	}
	if _, err := db.UpsertUserFacts(ctx, localBenchGroup, localBenchUser, facts); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		facts[0].Value = "synthetic painting"
		if i%2 == 0 {
			facts[0].Value = "synthetic drawing"
		}
		result, err := db.UpsertUserFacts(ctx, localBenchGroup, localBenchUser, facts[:1])
		if err != nil || result.Updated != 1 || result.Rejected != 0 {
			b.Fatalf("fact update: %+v, %v", result, err)
		}
		rows, err := db.ListUserFacts(ctx, localBenchGroup, localBenchUser)
		if err != nil || len(rows) != MaxUserFacts {
			b.Fatalf("fact list: %d, %v", len(rows), err)
		}
		found := false
		for _, row := range rows {
			if row.Key == facts[0].Key && row.Value == facts[0].Value {
				found = true
			}
		}
		if !found {
			b.Fatal("updated fact missing")
		}
	}
}

func BenchmarkLocalStoreChecklistCreateTickListResetExcluded(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	items := []string{"synthetic first", "synthetic second", "synthetic third"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		localBenchExec(b, db, `DELETE FROM personal_checklists WHERE owner_jid = ?`, localBenchUser)
		b.StartTimer()
		c, err := db.CreateChecklist(ctx, localBenchUser, "synthetic list", items, 1000)
		if err != nil || !ValidChecklistID(c.ChecklistID) || len(c.Items) != 3 {
			b.Fatalf("create checklist: %+v, %v", c, err)
		}
		c, err = db.MarkChecklistItemDone(ctx, localBenchUser, c.ChecklistID, 2, 1001)
		if err != nil || !c.Items[1].Done || c.Items[1].DoneAt != 1001 || c.Status != ChecklistActive {
			b.Fatalf("tick checklist: %+v, %v", c, err)
		}
		rows, err := db.ListChecklists(ctx, localBenchUser, 10)
		if err != nil || len(rows) != 1 || len(rows[0].Items) != 3 || !rows[0].Items[1].Done || rows[0].Items[0].Done {
			b.Fatalf("list checklist: %d, %v", len(rows), err)
		}
	}
}

func BenchmarkLocalStoreReminderCreateClaimSentResetExcluded(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	in := CreateReminderInput{OwnerJID: localBenchUser, ChatJID: localBenchUser, SourceChatJID: localBenchGroup, Text: "synthetic reminder", DueAt: 999}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		localBenchExec(b, db, `DELETE FROM personal_reminders WHERE owner_jid = ?`, localBenchUser)
		b.StartTimer()
		r, err := db.CreateReminder(ctx, in, 1000)
		if err != nil || !ValidReminderID(r.ReminderID) || r.Text != in.Text {
			b.Fatalf("create reminder: %+v, %v", r, err)
		}
		due, err := db.DueReminders(ctx, 1000, 25)
		if err != nil || len(due) != 1 || due[0].ReminderID != r.ReminderID {
			b.Fatalf("due reminder: %d, %v", len(due), err)
		}
		claimed, ok, err := db.ClaimReminder(ctx, r.ReminderID, 1000)
		if err != nil || !ok || claimed.Status != ReminderSending {
			b.Fatalf("claim reminder: %+v/%v, %v", claimed, ok, err)
		}
		if err := db.MarkReminderSent(ctx, r.ReminderID, 1001); err != nil {
			b.Fatal(err)
		}
		var status string
		var sentAt int64
		if err := db.QueryRowContext(ctx, `SELECT status, sent_at FROM personal_reminders WHERE reminder_id = ?`, r.ReminderID).Scan(&status, &sentAt); err != nil || status != ReminderSent || sentAt != 1001 {
			b.Fatalf("sent state: %s/%d, %v", status, sentAt, err)
		}
	}
}

func BenchmarkLocalStoreCustomResponse(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	payload, err := proto.Marshal(&waE2E.Message{Conversation: proto.String("synthetic response")})
	if err != nil {
		b.Fatal(err)
	}
	if _, err := db.PutCustomResponse(ctx, localBenchGroup, "hello", "text", payload); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec, err := db.PutCustomResponse(ctx, localBenchGroup, "hello", "text", payload)
		if err != nil || !bytes.Equal(rec.Payload, payload) || rec.LeafKind != "text" {
			b.Fatalf("put custom response: %+v, %v", rec, err)
		}
		msg, found, err := db.TryCustomResponse(ctx, localBenchGroup, " H E L L O ")
		if err != nil || !found || msg.GetConversation() != "synthetic response" {
			b.Fatalf("custom response: %v/%v, %v", msg, found, err)
		}
	}
	b.ReportMetric(float64(len(payload)), "payload_bytes")
}

func BenchmarkLocalStoreCustomMediaCommand(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	digest := sha256.Sum256([]byte("synthetic media"))
	hash, err := NormalizeCustomMediaHash(digest[:])
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := db.PutCustomMediaCommand(ctx, localBenchGroup, hash, "brat", "synthetic caption"); err != nil {
			b.Fatal(err)
		}
		rec, found, err := db.TryCustomMediaCommand(ctx, localBenchGroup, digest[:])
		if err != nil || !found || rec.Command != "brat" || rec.Args != "synthetic caption" || rec.MediaHash != hash {
			b.Fatalf("media command: %+v/%v, %v", rec, found, err)
		}
	}
}

func BenchmarkLocalStoreGroupSettingsFeatures(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	g := GroupSettings{GroupJID: localBenchGroup, WelcomeText: "synthetic welcome", BannedCmdsJSON: "[]"}
	if err := db.UpsertGroupSettings(ctx, g); err != nil {
		b.Fatal(err)
	}
	localBenchExec(b, db, `UPDATE group_settings SET features_json = ? WHERE group_jid = ?`, `{"future":{"keep":true}}`, localBenchGroup)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		g.WelcomeEnabled = i%2 == 0
		if err := db.UpsertGroupSettings(ctx, g); err != nil {
			b.Fatal(err)
		}
		if err := db.SetGroupFeature(ctx, localBenchGroup, func(f *GroupFeatures) { f.Mute = g.WelcomeEnabled }); err != nil {
			b.Fatal(err)
		}
		settings, err := db.GetGroupSettings(ctx, localBenchGroup)
		if err != nil || settings.WelcomeEnabled != g.WelcomeEnabled || settings.WelcomeText != g.WelcomeText {
			b.Fatalf("group settings: %+v, %v", settings, err)
		}
		f, err := db.GetGroupFeatures(ctx, localBenchGroup)
		if err != nil || f.Mute != g.WelcomeEnabled || string(f.extras["future"]) != `{"keep":true}` {
			b.Fatalf("group features: %+v, %v", f, err)
		}
	}
}

func BenchmarkLocalStoreGroupScheduleUpsertDue(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	s := GroupSchedule{ScheduleID: "sch_00000001", GroupJID: localBenchGroup, Action: "close", Kind: "daily", TimeHHMM: "22:00", TimeZone: "Asia/Jakarta", DaysJSON: "[]", NextRunAt: 999, Status: GroupSchedulePending, CreatedAt: 1}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s.Message = "synthetic schedule"
		if i%2 == 0 {
			s.Message = "updated synthetic schedule"
		}
		if err := db.UpsertGroupSchedule(ctx, s); err != nil {
			b.Fatal(err)
		}
		due, err := db.DueGroupSchedules(ctx, 1000, 50)
		if err != nil || len(due) != 1 || due[0].Message != s.Message || due[0].Action != "close" || due[0].ScheduleID != s.ScheduleID {
			b.Fatalf("due schedule: %d, %v", len(due), err)
		}
	}
}

func BenchmarkLocalStoreBotActionsAppendGetListResetExcluded(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	ids := make([]string, MaxBotActionsPerRequester)
	for i := range ids {
		ids[i] = fmt.Sprintf("synthetic-outbound-%d", i)
		if err := db.AppendBotAction(ctx, BotAction{ChatJID: localBenchGroup, MessageID: ids[i], RequesterJID: localBenchUser, Command: "brat", Kind: "sticker"}); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		id := ids[i%len(ids)]
		// Reuse eight IDs, but remove the selected row so Append really inserts.
		b.StopTimer()
		localBenchExec(b, db, `DELETE FROM bot_actions WHERE chat_jid = ? AND message_id = ?`, localBenchGroup, id)
		b.StartTimer()
		if err := db.AppendBotAction(ctx, BotAction{ChatJID: localBenchGroup, MessageID: id, RequesterJID: localBenchUser, Command: "brat", Kind: "sticker", Detail: "must not persist"}); err != nil {
			b.Fatal(err)
		}
		rec, found, err := db.GetBotAction(ctx, localBenchGroup, id)
		if err != nil || !found || rec.Detail != "" || rec.Command != "brat" || rec.CreatedAt <= 0 {
			b.Fatalf("bot action: %+v/%v, %v", rec, found, err)
		}
		if err := db.AppendBotAction(ctx, BotAction{ChatJID: localBenchGroup, MessageID: id, RequesterJID: localBenchUser, Command: "duplicate", Kind: "sticker"}); err != nil {
			b.Fatalf("duplicate bot action: %v", err)
		}
		rows, err := db.ListBotActions(ctx, localBenchGroup, localBenchUser)
		if err != nil || len(rows) != MaxBotActionsPerRequester || rows[0].MessageID != id || rows[0].Command != "brat" {
			b.Fatalf("bot action list: %d, %v", len(rows), err)
		}
	}
}

func BenchmarkLocalStoreOwnerMutationRead(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	if _, err := db.GetOrCreateProfile(ctx, localBenchUser, "Synthetic"); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		plan := "lite"
		if i%2 == 0 {
			plan = "plus"
		}
		if err := db.SetPlan(ctx, localBenchUser, plan); err != nil {
			b.Fatal(err)
		}
		if err := db.SetAffinityOverride(ctx, localBenchUser, "homie"); err != nil {
			b.Fatal(err)
		}
		p, err := db.GetProfile(ctx, localBenchUser)
		if err != nil || p.Plan != plan || !p.AffinityOverride.Valid || p.AffinityOverride.String != "homie" || p.PushName != "Synthetic" {
			b.Fatalf("owner mutation: %v, %v", p, err)
		}
	}
}

func BenchmarkLocalStoreOwnerProfilePage(b *testing.B) {
	db := localBenchDB(b, false)
	ids := localBenchProfiles(b, db, 100)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rows, err := db.ListProfilesPage(ctx, 20, 40)
		if err != nil || len(rows) != 20 {
			b.Fatalf("profile page: %d, %v", len(rows), err)
		}
		for _, p := range rows {
			if p.XP < 0 || p.XP >= 100 || p.JID != ids[p.XP] {
				b.Fatalf("page row: %+v", p)
			}
		}
	}
}

func BenchmarkLocalStoreModerationState(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// Advance the virtual window to exercise a real warning/rate write each time.
		now := int64(i+1) * (WarnResetAfterMS + 1)
		v, err := db.WarnUpsert(ctx, localBenchGroup, localBenchUser, "link", 3, now)
		if err != nil || v.Count != 1 || v.Kick {
			b.Fatalf("warning: %+v, %v", v, err)
		}
		allowed, remaining, retry, err := db.CheckAndIncrementRateLimit(ctx, localBenchUser, 5, 1000, now)
		if err != nil || !allowed || remaining != 4 || retry != 0 {
			b.Fatalf("rate: %v/%d/%d, %v", allowed, remaining, retry, err)
		}
		if err := db.SetAFK(ctx, localBenchUser, "synthetic away", now); err != nil {
			b.Fatal(err)
		}
		elapsed, was, err := db.ClearAFK(ctx, localBenchUser, now+1000)
		if err != nil || !was || elapsed != 1000 {
			b.Fatalf("AFK: %d/%v, %v", elapsed, was, err)
		}
	}
}

func BenchmarkLocalStoreGroupStatsBatch(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	stats := make([]GroupMemberStat, 20)
	for i := range stats {
		stats[i] = GroupMemberStat{GroupJID: localBenchGroup, MemberJID: fmt.Sprintf("synthetic-member-%d@lid", i), MsgCount: 1, Commands: 1, Stickers: 1, LastSeenAt: 1000}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := db.FlushGroupMemberStats(ctx, stats); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	var count, messages, commands, stickers int64
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*), SUM(msg_count), SUM(commands), SUM(stickers) FROM group_member_stats WHERE group_jid = ?`, localBenchGroup).Scan(&count, &messages, &commands, &stickers); err != nil || count != 20 || messages != int64(b.N)*20 || commands != messages || stickers != messages {
		b.Fatalf("stats output: %d/%d/%d/%d, %v", count, messages, commands, stickers, err)
	}
	b.ReportMetric(20, "members")
}

func BenchmarkLocalStoreViewOnceRetention(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	payload := bytes.Repeat([]byte("synthetic proto bytes "), 64)
	now := time.Unix(1_800_000_000, 0)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := db.RememberViewOnce(ctx, localBenchGroup, "synthetic-viewonce", payload, now); err != nil {
			b.Fatal(err)
		}
		got, stamped, found, err := db.GetViewOnce(ctx, localBenchGroup, "synthetic-viewonce", now)
		if err != nil || !found || stamped != now.UnixMilli() || !bytes.Equal(got, payload) {
			b.Fatalf("viewonce SQL bytes: %d/%d/%v, %v", len(got), stamped, found, err)
		}
	}
	b.ReportMetric(float64(len(payload)), "payload_bytes")
}

func BenchmarkLocalStoreOwnerLists(b *testing.B) {
	b.Run("badword_add_list_delete", func(b *testing.B) {
		db := localBenchDB(b, false)
		ctx := context.Background()
		words := []string{"synthetic-alpha", "synthetic-beta", "synthetic-gamma"}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			added, err := db.AddBadwords(ctx, words)
			if err != nil || len(added) != 3 {
				b.Fatalf("add badwords: %d, %v", len(added), err)
			}
			rows, err := db.ListBadwords(ctx)
			if err != nil || len(rows) != 3 || rows[0] != words[0] {
				b.Fatalf("badword list: %v, %v", rows, err)
			}
			n, err := db.DeleteBadwords(ctx, words)
			if err != nil || n != 3 {
				b.Fatalf("delete badwords: %d, %v", n, err)
			}
		}
	})
	b.Run("audio_append_list_delete", func(b *testing.B) {
		db := localBenchDB(b, false)
		ctx := context.Background()
		const url = "https://example.invalid/synthetic.ogg"
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if err := db.AppendAudioURL(ctx, WelcomeAudioList, url); err != nil {
				b.Fatal(err)
			}
			rows, err := db.ListAudioURLs(ctx, WelcomeAudioList)
			if err != nil || len(rows) != 1 || rows[0] != url {
				b.Fatalf("audio list: %v, %v", rows, err)
			}
			n, err := db.DeleteAudioURLs(ctx, WelcomeAudioList, url)
			if err != nil || n != 1 {
				b.Fatalf("delete audio: %d, %v", n, err)
			}
		}
	})
}

func BenchmarkLocalStoreHistoryPrefixAIChatIDs(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	seed := localBenchHistory(256)
	if err := db.ReplaceCompactedHistory(ctx, localBenchGroup, "synthetic summary", seed); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		prefix, err := db.ListAIPrefix(ctx, localBenchGroup, 32)
		if err != nil || len(prefix) != 32 || prefix[0].Content != seed[0].Content || prefix[31].Content != seed[31].Content {
			b.Fatalf("ai prefix: %d, %v", len(prefix), err)
		}
		count, err := db.CountAIMessages(ctx, localBenchGroup)
		if err != nil || count != 256 {
			b.Fatalf("ai count: %d, %v", count, err)
		}
		ids, err := db.AIChatIDs(ctx, true)
		if err != nil || len(ids) != 1 || ids[0] != localBenchGroup {
			b.Fatalf("ai chat ids: %v, %v", ids, err)
		}
		summary, total, err := db.GetAIChatState(ctx, localBenchGroup)
		if err != nil || summary != "synthetic summary" || total != 256*8 {
			b.Fatalf("ai state: %q/%d, %v", summary, total, err)
		}
	}
}

func BenchmarkLocalStoreCompactPrefixResetExcluded(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	const total = 64
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		seed := localBenchHistory(total)
		if err := db.ReplaceCompactedHistory(ctx, localBenchGroup, "old summary", seed); err != nil {
			b.Fatal(err)
		}
		prefix, err := db.ListAIPrefix(ctx, localBenchGroup, 10)
		if err != nil || len(prefix) != 10 {
			b.Fatalf("compact prefix fixture: %d, %v", len(prefix), err)
		}
		summary, _, err := db.GetAIChatState(ctx, localBenchGroup)
		if err != nil || summary != "old summary" {
			b.Fatalf("compact summary fixture: %q, %v", summary, err)
		}
		b.StartTimer()
		removed, err := db.CompactAIPrefix(ctx, localBenchGroup, summary,
			prefix[0].ID, prefix[len(prefix)-1].ID, len(prefix), "new summary")
		b.StopTimer()
		if err != nil || removed != int64(len(prefix)) {
			b.Fatalf("compact removed: %d, %v", removed, err)
		}
		rows, err := db.ListAIMessages(ctx, localBenchGroup, total)
		if err != nil || len(rows) != total-len(prefix) || rows[0].Content != seed[len(prefix)].Content {
			b.Fatalf("compact survivors: %d, %v", len(rows), err)
		}
		summary, totalTokens, err := db.GetAIChatState(ctx, localBenchGroup)
		if err != nil || summary != "new summary" || totalTokens != int64(total-len(prefix))*8 {
			b.Fatalf("compact state: %q/%d, %v", summary, totalTokens, err)
		}
	}
}

func BenchmarkLocalStoreBulkAIInteractive(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	ids := localBenchProfiles(b, db, 16)
	if err := db.SetGroupFeature(ctx, localBenchGroup, func(f *GroupFeatures) { f.Welcome = true }); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		on := i%2 == 0
		if err := db.SetAllAIInteractive(ctx, on); err != nil {
			b.Fatal(err)
		}
		value, set, err := db.GetAIInteractiveOverride(ctx, ids[0])
		if err != nil || !set || value != on {
			b.Fatalf("bulk profile override: %v/%v, %v", value, set, err)
		}
		features, err := db.GetGroupFeatures(ctx, localBenchGroup)
		if err != nil || features.AIInteractive == nil || *features.AIInteractive != on {
			b.Fatalf("bulk group override: %+v, %v", features, err)
		}
	}
}

func BenchmarkLocalStoreResetAIAllChatsResetExcluded(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	const chats = 8
	ids := make([]string, chats)
	for i := range ids {
		ids[i] = fmt.Sprintf("local-bench-chat-%d@s.whatsapp.net", i)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		for _, chat := range ids {
			if err := db.ReplaceCompactedHistory(ctx, chat, "synthetic summary", localBenchHistory(2)); err != nil {
				b.Fatal(err)
			}
		}
		b.StartTimer()
		removed, err := db.ResetAIAllChats(ctx, false)
		if err != nil || removed != chats*2 {
			b.Fatalf("bulk reset removed: %d, %v", removed, err)
		}
		remaining, err := db.AIChatIDs(ctx, false)
		if err != nil || len(remaining) != 0 {
			b.Fatalf("bulk reset survivors: %v, %v", remaining, err)
		}
	}
}

func BenchmarkLocalStoreAFKTags(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	const target = "100000000010@lid"
	const tagger = "100000000011@s.whatsapp.net"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		localBenchExec(b, db, `DELETE FROM group_afk_tags WHERE target_jid = ? AND tagger_jid = ?`, target, tagger)
		b.StartTimer()
		n, err := db.IncrementAFKTag(ctx, target, tagger, 1000)
		if err != nil || n != 1 {
			b.Fatalf("first afk tag: %d, %v", n, err)
		}
		n, err = db.IncrementAFKTag(ctx, target, tagger, 1001)
		if err != nil || n != 2 {
			b.Fatalf("second afk tag: %d, %v", n, err)
		}
		if err := db.ClearAFKTag(ctx, target, tagger); err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		var count int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM group_afk_tags WHERE target_jid = ? AND tagger_jid = ?`, target, tagger).Scan(&count); err != nil || count != 0 {
			b.Fatalf("cleared afk tag rows: %d, %v", count, err)
		}
	}
}

func BenchmarkLocalStoreRateLimitDenied(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	const scope = "local-bench-scope"
	const now = int64(1000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		localBenchExec(b, db, `DELETE FROM rate_limits WHERE scope_key = ?`, scope)
		b.StartTimer()
		allowed, remaining, retryAfter, err := db.CheckAndIncrementRateLimit(ctx, scope, 1, 1000, now)
		if err != nil || !allowed || remaining != 0 || retryAfter != 0 {
			b.Fatalf("rate allow: %v/%d/%d, %v", allowed, remaining, retryAfter, err)
		}
		allowed, remaining, retryAfter, err = db.CheckAndIncrementRateLimit(ctx, scope, 1, 1000, now)
		if err != nil || allowed || remaining != 0 || retryAfter != 1000 {
			b.Fatalf("rate deny: %v/%d/%d, %v", allowed, remaining, retryAfter, err)
		}
	}
}

func BenchmarkLocalStoreReservationExpiry(b *testing.B) {
	db := localBenchDB(b, false)
	ctx := context.Background()
	ids := localBenchProfiles(b, db, 1)
	const initial = int64(1 << 40)
	if err := db.AddCredits(ctx, ids[0], initial); err != nil {
		b.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if err := db.SetDailyCredits(ctx, ids[0], 0, wibWindow(now).Key); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		localBenchExec(b, db, `DELETE FROM credit_transactions WHERE jid = ?`, ids[0])
		res, err := db.ReserveCredits(ctx, ReserveRequest{
			JID: ids[0], Command: "hd", Cost: 35, Reason: "synthetic", NowMS: now,
		})
		if err != nil || res.TxID == "" {
			b.Fatalf("expiry reserve: %+v, %v", res, err)
		}
		localBenchExec(b, db, `UPDATE credit_transactions SET expires_at = ? WHERE tx_id = ?`, now-1, res.TxID)
		b.StartTimer()
		expired, err := db.ExpireStaleReservations(ctx, now)
		b.StopTimer()
		if err != nil || expired != 1 {
			b.Fatalf("expiry sweep: %d, %v", expired, err)
		}
		tx, err := db.GetTransaction(ctx, res.TxID)
		if err != nil || tx.Status != "expired" || tx.Cost != 35 || tx.Command != "hd" {
			b.Fatalf("expired ledger: %+v, %v", tx, err)
		}
		p, err := db.GetProfile(ctx, ids[0])
		if err != nil || p.Credits != initial || p.DailyCredits != 0 {
			b.Fatalf("expired balance: %+v, %v", p, err)
		}
		var count int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM credit_transactions WHERE jid = ?`, ids[0]).Scan(&count); err != nil || count != 1 {
			b.Fatalf("expired ledger rows: %d, %v", count, err)
		}
	}
}

func TestLocalStoreUnknownFieldsFixture(t *testing.T) {
	db := localBenchDB(t, false)
	ids := localBenchProfiles(t, db, 1)
	ctx := context.Background()
	if err := db.SetAIInteractiveOverride(ctx, ids[0], true); err != nil {
		t.Fatal(err)
	}
	p, err := db.GetProfile(ctx, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(p.ExtraJSON), &fields); err != nil || string(fields["future"]) != `{"keep":true}` || string(fields[AIInteractiveExtraKey]) != "true" {
		t.Fatalf("unknown field preservation: %s, %v", p.ExtraJSON, err)
	}
}
