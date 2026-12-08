package migrate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/store"
	_ "modernc.org/sqlite"
)

// buildV1 creates a synthetic v1 document-store SQLite file (one table per
// collection, `_id` + JSON `doc` rows, mongo-style ISO/embedded timestamps).
func buildV1(t *testing.T, docs map[string][][2]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app-data.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for table, rows := range docs {
		if _, err := db.Exec(`CREATE TABLE "` + table + `" (_id TEXT PRIMARY KEY, doc TEXT NOT NULL)`); err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if _, err := db.Exec(`INSERT INTO "`+table+`" (_id, doc) VALUES (?, ?)`, row[0], row[1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	return path
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

const (
	profileA = `{"jid":"628111@s.whatsapp.net","lid":"111@lid","pushName":"Rin","plan":"plus","topupCreditBalance":4200,"periodCreditUsed":130,"creditWindowKey":"2026-11-11:00","xp":306,"aiUsageCount":102,"commandCount":57,"affinityTrust":"high","creditTransactions":[` +
		`{"id":"credit_1","command":"sticker","amount":5,"planAmount":5,"topupAmount":0,"status":"committed","createdAt":"2026-11-10T02:00:00.000Z","expiresAt":"2026-11-10T02:30:00.000Z"},` +
		`{"id":"credit_2","command":"ai","amount":3,"planAmount":3,"topupAmount":0,"status":"reserved","reason":"inflight","createdAt":"2026-11-10T03:00:00.000Z","expiresAt":"2026-11-10T03:30:00.000Z"}],` +
		`"createdAt":"2025-01-02T03:04:05.000Z","lastUpdated":"2026-11-10T03:00:00.000Z"}`
	profileB = `{"jid":"628222@s.whatsapp.net","name":"Budi","plan":"free","topupCreditBalance":7,"xp":0,"aiUsageCount":1,"banned":true,"createdAt":1700000000,"lastUpdated":"2026-11-09T00:00:00.000Z"}`
	conv1    = `{"chatId":"rhin_628111@s.whatsapp.net","summary":"ngobrol santai","messages":[` +
		`{"role":"user","content":"halo","senderJid":"628111@s.whatsapp.net","timestamp":"2026-11-10T01:00:00.000Z"},` +
		`{"role":"assistant","content":"halo juga","timestamp":"2026-11-10T01:00:05.000Z"}],"lastUpdated":"2026-11-10T01:00:05.000Z"}`
	group1 = `{"metadata":{"id":"120363000000000000@g.us","subject":"Unit Test Group"},"welcome":true,"antilink":true,"antibot":false,"antitoxic":true,"welcomeText":"welcome bro","bannedCommands":["spam"],"lastUpdated":"2026-11-10T00:00:00.000Z"}`
)

func seedV1(t *testing.T) string {
	return buildV1(t, map[string][][2]string{
		"user_profiles": {
			{"a1b2c3d4e5f6a1b2c3d4e5f6", profileA},
			{"b2c3d4e5f6a1b2c3d4e5f6a1", profileB},
			{"ownerjid0000000000000001", `{"jid":"628999@s.whatsapp.net","plan":"owner","affinityOverride":"soulbound","lastUpdated":"2026-11-10T00:00:00.000Z"}`},
		},
		"ai_conversations": {
			{"c1", conv1},
			{"c2", `{"chatId":"rhin_628222@s.whatsapp.net","messages":[],"lastUpdated":"2026-11-09T00:00:00.000Z"}`},
		},
		"groups": {
			{"g1", group1},
		},
	})
}

func TestMigrateParityAndRemodel(t *testing.T) {
	v1 := seedV1(t)
	before := sha256File(t, v1)
	ctx := context.Background()
	target, err := store.Open(ctx, store.Options{AppDataPath: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()

	report, err := Migrate(ctx, v1, target, Options{})
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if report.SourceProfiles != 3 || report.TargetProfiles != 3 {
		t.Fatalf("profiles src=%d tgt=%d want 3/3", report.SourceProfiles, report.TargetProfiles)
	}
	if report.SourceTransactions != 2 || report.TargetTransactions != 2 {
		t.Fatalf("transactions src=%d tgt=%d want 2/2", report.SourceTransactions, report.TargetTransactions)
	}
	if report.SourceCreditSum != 4207 || report.TargetCreditSum != 4207 {
		t.Fatalf("credit sum src=%d tgt=%d want 4207", report.SourceCreditSum, report.TargetCreditSum)
	}
	if report.SourceDailyCreditSum != 570 || report.TargetDailyCreditSum != 570 {
		t.Fatalf("daily credit sum src=%d tgt=%d want 570 (700 plus limit - 130 periodCreditUsed)", report.SourceDailyCreditSum, report.TargetDailyCreditSum)
	}
	if report.SourcePeriodUsedSum != 130 || report.TargetPeriodUsedSum != 130 {
		t.Fatalf("period used sum src=%d tgt=%d want 130 (explicit v1 periodCreditUsed)", report.SourcePeriodUsedSum, report.TargetPeriodUsedSum)
	}
	if report.SourceXPSum != 306 || report.TargetXPSum != 306 {
		t.Fatalf("xp sum src=%d tgt=%d want 306", report.SourceXPSum, report.TargetXPSum)
	}
	if report.SourceMessages != 2 || report.TargetMessages != 2 {
		t.Fatalf("messages src=%d tgt=%d want 2/2", report.SourceMessages, report.TargetMessages)
	}
	if report.SourceConversations != 2 || report.TargetConversations != 2 {
		t.Fatalf("conversations src=%d tgt=%d want 2/2", report.SourceConversations, report.TargetConversations)
	}
	if report.SourceGroups != 1 || report.TargetGroups != 1 {
		t.Fatalf("groups src=%d tgt=%d want 1/1", report.SourceGroups, report.TargetGroups)
	}
	if report.SourceDigest == "" || report.SourceDigest != report.TargetDigest {
		t.Fatalf("digest mismatch: %s vs %s", report.SourceDigest, report.TargetDigest)
	}

	// Exploded rows queryable through the v2 store API.
	p, err := target.GetProfile(ctx, "628111@s.whatsapp.net")
	if err != nil {
		t.Fatalf("GetProfile: %v", err)
	}
	if p.Plan != "plus" || p.PushName != "Rin" || p.LID != "111@lid" || p.Credits != 4200 ||
		p.DailyCredits != 570 || p.PeriodCreditUsed != 130 || p.XP != 306 || p.AIUsageCount != 102 || p.CommandCount != 57 {
		t.Fatalf("remodeled profile wrong: %+v", p)
	}
	if p.AffinityOverride.Valid && p.AffinityOverride.String != "soulbound" && p.ExtraJSON == "{}" {
		t.Fatalf("expected unknown fields in extra_json, got %s", p.ExtraJSON)
	}
	var extra map[string]any
	if err := json.Unmarshal([]byte(p.ExtraJSON), &extra); err != nil || extra["affinityTrust"] != "high" {
		t.Fatalf("extra_json must retain unknown fields, got %s (%v)", p.ExtraJSON, err)
	}

	// Reserved transaction exploded into the ledger.
	var command, status, reason string
	var cost, dailyUsed, balanceUsed int64
	if err := target.QueryRow(`SELECT command, cost, daily_used, balance_used, status, reason FROM credit_transactions WHERE tx_id = ?`, "credit_2").
		Scan(&command, &cost, &dailyUsed, &balanceUsed, &status, &reason); err != nil {
		t.Fatalf("reserved credit_transactions row not queryable: %v", err)
	}
	if command != "ai" || cost != 3 || dailyUsed != 3 || status != "reserved" || reason != "inflight" {
		t.Fatalf("ledger row wrong: %s cost=%d daily=%d bal=%d status=%s", command, cost, dailyUsed, balanceUsed, status)
	}
	var n int64
	if err := target.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE jid = ?`, "628111@s.whatsapp.net").Scan(&n); err != nil || n != 2 {
		t.Fatalf("expected 2 ledger rows for profile A, got %d (err %v)", n, err)
	}

	msgs, err := target.ListAIMessages(ctx, "rhin_628111@s.whatsapp.net", 0)
	if err != nil || len(msgs) != 2 || msgs[0].Role != "user" || msgs[0].Content != "halo" {
		t.Fatalf("ListAIMessages: %v %+v", err, msgs)
	}

	g, err := target.GetGroupSettings(ctx, "120363000000000000@g.us")
	if err != nil {
		t.Fatalf("GetGroupSettings: %v", err)
	}
	if !g.WelcomeEnabled || g.AntilinkMode != "on" || !g.AntitoxicEnabled || g.BannedCmdsJSON != `["spam"]` {
		t.Fatalf("group settings wrong: %+v", g)
	}

	// v1 source untouched, byte-for-byte.
	if after := sha256File(t, v1); after != before {
		t.Fatalf("v1 source file mutated during migration (read-only violated)")
	}
}

func TestMigrateIdempotentUpsert(t *testing.T) {
	v1 := seedV1(t)
	ctx := context.Background()
	target, err := store.Open(ctx, store.Options{AppDataPath: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()

	first, err := Migrate(ctx, v1, target, Options{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := Migrate(ctx, v1, target, Options{})
	if err != nil {
		t.Fatalf("second Migrate (idempotency): %v", err)
	}
	if second.TargetTransactions != first.TargetTransactions || second.TargetCreditSum != first.TargetCreditSum ||
		second.TargetProfiles != first.TargetProfiles || second.TargetDigest != first.TargetDigest {
		t.Fatalf("idempotency broken: %+v vs %+v", first, second)
	}
	var n int64
	if err := target.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE tx_id = 'credit_1'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("duplicate transaction rows after re-run: %d", n)
	}
}

func TestMigrateFailLoudCorruptDoc(t *testing.T) {
	v1 := buildV1(t, map[string][][2]string{
		"user_profiles": {
			{"ok1", `{"jid":"628111@s.whatsapp.net","topupCreditBalance":100}`},
			{"bad1", `{not valid json`},
		},
	})
	ctx := context.Background()
	target, err := store.Open(ctx, store.Options{AppDataPath: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()

	_, err = Migrate(ctx, v1, target, Options{})
	if !errors.Is(err, ErrCorruptV1Document) {
		t.Fatalf("want ErrCorruptV1Document, got %v", err)
	}
	// Rollback proof: no partial profile rows were committed.
	var n int64
	if err := target.QueryRow(`SELECT COUNT(*) FROM user_profiles`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rollback failed: %d profile rows visible after failed migration", n)
	}
}

func TestMigrateCorruptTransactionFailsLoud(t *testing.T) {
	v1 := buildV1(t, map[string][][2]string{
		"user_profiles": {
			{"p1", `{"jid":"628111@s.whatsapp.net","creditTransactions":[{"id":"t1","status":"weird"}]}`},
		},
	})
	ctx := context.Background()
	target, err := store.Open(ctx, store.Options{AppDataPath: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	if _, err := Migrate(ctx, v1, target, Options{}); !errors.Is(err, ErrCorruptV1Document) {
		t.Fatalf("want ErrCorruptV1Document for bad tx status, got %v", err)
	}
}

func TestMigrateDryRunLeavesTargetUntouched(t *testing.T) {
	v1 := seedV1(t)
	v2Path := filepath.Join(t.TempDir(), "v2.sqlite")
	ctx := context.Background()
	target, err := store.Open(ctx, store.Options{AppDataPath: v2Path})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()

	report, err := Migrate(ctx, v1, nil, Options{DryRun: true})
	if err != nil {
		t.Fatalf("dry-run Migrate: %v", err)
	}
	if report.TargetProfiles != 3 || report.SourceDigest != report.TargetDigest {
		t.Fatalf("dry-run parity broken: %+v", report)
	}
	if !report.DryRun {
		t.Fatal("report.DryRun must be true")
	}
	// Target file existed (opened via store.Open) but must contain zero rows.
	var n int64
	if err := target.QueryRow(`SELECT COUNT(*) FROM user_profiles`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("dry-run wrote to target: %d rows", n)
	}
	var msgs int64
	if err := target.QueryRow(`SELECT COUNT(*) FROM ai_messages`).Scan(&msgs); err != nil || msgs != 0 {
		t.Fatalf("dry-run wrote ai_messages: %d", msgs)
	}
}

func TestMigrateMissingOptionalTablesTolerated(t *testing.T) {
	v1 := buildV1(t, map[string][][2]string{
		"user_profiles": {{"p1", `{"jid":"628111@s.whatsapp.net","topupCreditBalance":5}`}},
	})
	ctx := context.Background()
	target, err := store.Open(ctx, store.Options{AppDataPath: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	report, err := Migrate(ctx, v1, target, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if report.SourceGroups != 0 || report.SourceConversations != 0 || report.TargetProfiles != 1 {
		t.Fatalf("optional table handling wrong: %+v", report)
	}
}

// TestMigrateCanonicalUsageImport proves the import preserves v1's explicit
// periodCreditUsed (including debt above the plan limit), derives a conservative
// used value when only the daily mirror exists, prefers v1's resolved
// "affinity" over "affinityOverride", and never lets a stored owner plan grant
// a larger billing basis than the v2 store actually bills.
func TestMigrateCanonicalUsageImport(t *testing.T) {
	v1 := buildV1(t, map[string][][2]string{
		"user_profiles": {
			{"p1", `{"jid":"628301@s.whatsapp.net","plan":"plus","periodCreditUsed":750,"dailyCredits":1,"affinity":"homie","lastUpdated":"2026-11-10T00:00:00.000Z"}`},
			{"p2", `{"jid":"628302@s.whatsapp.net","plan":"free","dailyCredits":25,"affinityOverride":"confidant"}`},
			{"p3", `{"jid":"628303@s.whatsapp.net","plan":"owner","dailyCredits":0}`},
			{"p4", `{"jid":"628304@s.whatsapp.net","plan":"free","dailyCredits":20,"affinity":"homie","affinityOverride":"stranger"}`},
		},
	})
	ctx := context.Background()
	target, err := store.Open(ctx, store.Options{AppDataPath: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()

	report, err := Migrate(ctx, v1, target, Options{})
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	// 750 explicit + (40+10-25) daily-only + (40-0 owner-basis) + (40+5-20).
	if report.SourcePeriodUsedSum != 840 || report.TargetPeriodUsedSum != 840 {
		t.Fatalf("period used sum src=%d tgt=%d want 840", report.SourcePeriodUsedSum, report.TargetPeriodUsedSum)
	}

	cases := []struct {
		jid      string
		used     int64
		mirror   int64
		override string
	}{
		{"628301@s.whatsapp.net", 750, 1, "homie"},
		{"628302@s.whatsapp.net", 25, 25, "confidant"},
		{"628303@s.whatsapp.net", 40, 0, ""},
		{"628304@s.whatsapp.net", 25, 20, "homie"},
	}
	for _, tc := range cases {
		p, err := target.GetProfile(ctx, tc.jid)
		if err != nil {
			t.Fatalf("%s: %v", tc.jid, err)
		}
		if p.PeriodCreditUsed != tc.used || p.DailyCredits != tc.mirror {
			t.Fatalf("%s used/mirror = %d/%d, want %d/%d", tc.jid, p.PeriodCreditUsed, p.DailyCredits, tc.used, tc.mirror)
		}
		gotOverride := ""
		if p.AffinityOverride.Valid {
			gotOverride = p.AffinityOverride.String
		}
		if gotOverride != tc.override {
			t.Fatalf("%s override = %q, want %q", tc.jid, gotOverride, tc.override)
		}
	}
}

// TestMigrateRejectsInvalidExplicitPeriodUsage proves the import validates the
// explicit periodCreditUsed at the trust boundary: a negative, mistyped or
// non-int64 value aborts the whole import (rollback, never a silent clamp to 0),
// while a valid debt above the plan limit is preserved exactly.
func TestMigrateRejectsInvalidExplicitPeriodUsage(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		doc  string
	}{
		{"negative", `{"jid":"628401@s.whatsapp.net","periodCreditUsed":-5}`},
		{"malformed-string", `{"jid":"628402@s.whatsapp.net","periodCreditUsed":"abc"}`},
		{"malformed-object", `{"jid":"628403@s.whatsapp.net","periodCreditUsed":{"used":1}}`},
		{"out-of-range", `{"jid":"628404@s.whatsapp.net","periodCreditUsed":99999999999999999999999999}`},
		{"trailing-garbage", `{"jid":"628406@s.whatsapp.net","periodCreditUsed":"75xyz"}`},
		{"daily-negative", `{"jid":"628407@s.whatsapp.net","dailyCredits":-5}`},
		{"daily-out-of-range", `{"jid":"628408@s.whatsapp.net","dailyCredits":99999999999999999999999999}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v1 := buildV1(t, map[string][][2]string{
				"user_profiles": {
					{"ok", `{"jid":"628400@s.whatsapp.net","plan":"plus","periodCreditUsed":750}`},
					{"bad", tc.doc},
				},
			})
			before := sha256File(t, v1)
			target, err := store.Open(ctx, store.Options{AppDataPath: ":memory:"})
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()

			if _, err := Migrate(ctx, v1, target, Options{}); !errors.Is(err, ErrCorruptV1Document) {
				t.Fatalf("%s: want ErrCorruptV1Document, got %v", tc.name, err)
			}
			var n int64
			if err := target.QueryRow(`SELECT COUNT(*) FROM user_profiles`).Scan(&n); err != nil || n != 0 {
				t.Fatalf("%s: rollback failed: %d profile rows after failed import", tc.name, n)
			}
			if after := sha256File(t, v1); after != before {
				t.Fatalf("%s: v1 source mutated during failed import", tc.name)
			}
		})
	}

	t.Run("valid-debt-over-limit-preserved", func(t *testing.T) {
		v1 := buildV1(t, map[string][][2]string{
			"user_profiles": {
				{"p", `{"jid":"628405@s.whatsapp.net","plan":"plus","periodCreditUsed":750}`},
			},
		})
		target, err := store.Open(ctx, store.Options{AppDataPath: ":memory:"})
		if err != nil {
			t.Fatal(err)
		}
		defer target.Close()
		if _, err := Migrate(ctx, v1, target, Options{}); err != nil {
			t.Fatalf("Migrate: %v", err)
		}
		p, err := target.GetProfile(ctx, "628405@s.whatsapp.net")
		if err != nil {
			t.Fatalf("profile: %v", err)
		}
		if p.PeriodCreditUsed != 750 {
			t.Fatalf("explicit debt = %d, want 750 preserved", p.PeriodCreditUsed)
		}
	})

	t.Run("null-explicit-is-absent", func(t *testing.T) {
		v1 := buildV1(t, map[string][][2]string{
			"user_profiles": {
				{"p", `{"jid":"628409@s.whatsapp.net","plan":"free","periodCreditUsed":null,"dailyCredits":25}`},
			},
		})
		target, err := store.Open(ctx, store.Options{AppDataPath: ":memory:"})
		if err != nil {
			t.Fatal(err)
		}
		defer target.Close()
		if _, err := Migrate(ctx, v1, target, Options{}); err != nil {
			t.Fatalf("Migrate: %v", err)
		}
		p, err := target.GetProfile(ctx, "628409@s.whatsapp.net")
		if err != nil {
			t.Fatalf("profile: %v", err)
		}
		// periodCreditUsed=null is absent → derived from free 40 - dailyCredits 25.
		if p.PeriodCreditUsed != 15 || p.DailyCredits != 25 {
			t.Fatalf("null-absent used/mirror = %d/%d, want 15/25", p.PeriodCreditUsed, p.DailyCredits)
		}
	})
}

// TestMigrateLenientSkipsInvalidFinancialDoc proves lenient mode drops a
// financially-corrupt profile from BOTH the source sums/digest and the target
// import (not only the sums loop), so the run succeeds with matching digests and
// no clamped row; the valid sibling imports and the source file is untouched.
func TestMigrateLenientSkipsInvalidFinancialDoc(t *testing.T) {
	lenient := false
	v1 := buildV1(t, map[string][][2]string{
		"user_profiles": {
			{"ok", `{"jid":"628501@s.whatsapp.net","plan":"plus","periodCreditUsed":750}`},
			{"bad", `{"jid":"628502@s.whatsapp.net","periodCreditUsed":-5}`},
		},
	})
	before := sha256File(t, v1)
	ctx := context.Background()
	target, err := store.Open(ctx, store.Options{AppDataPath: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()

	report, err := Migrate(ctx, v1, target, Options{Strict: &lenient})
	if err != nil {
		t.Fatalf("lenient Migrate: %v", err)
	}
	if report.SourceProfiles != 1 || report.TargetProfiles != 1 {
		t.Fatalf("profiles src=%d tgt=%d, want 1/1", report.SourceProfiles, report.TargetProfiles)
	}
	if report.SkippedCorruptDoc != 1 {
		t.Fatalf("skipped corrupt docs = %d, want 1", report.SkippedCorruptDoc)
	}
	if report.SourceDigest == "" || report.SourceDigest != report.TargetDigest {
		t.Fatalf("digest mismatch: %s vs %s", report.SourceDigest, report.TargetDigest)
	}
	if _, err := target.GetProfile(ctx, "628502@s.whatsapp.net"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("invalid doc imported (err %v), want absent", err)
	}
	if p, err := target.GetProfile(ctx, "628501@s.whatsapp.net"); err != nil || p.PeriodCreditUsed != 750 {
		t.Fatalf("valid profile = %+v, %v; want used 750", p, err)
	}
	if after := sha256File(t, v1); after != before {
		t.Fatalf("v1 source mutated during lenient import")
	}
}
