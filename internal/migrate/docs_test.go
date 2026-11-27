package migrate

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/store"
)

var testMediaHash = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))

const (
	docGroupA = "120363000000000001@g.us"
	docGroupB = "120363000000000002@g.us"
	docURLA   = "https://example.com/welcome.mp3"
	docURLB   = "https://example.com/leave.mp3"
	docText   = "welcome from v1"
)

func writeDocFixture(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, name+".json")
	if name == "users" {
		if err := os.MkdirAll(filepath.Join(dir, "user"), 0o755); err != nil {
			t.Fatal(err)
		}
		path = filepath.Join(dir, "user", "users.json")
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func docFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	prefs := `{
		"` + docGroupA + `":{"welcome":true,"leave":false,"unknown_future":"keep","wtype":"linkpreview",
			"ai_interactive":true,
			"links":["https://example.com/blocked"],"blacklist":["v1-black"],"cmdblocked":["spam","spam"],
			"wtxt":"` + docText + `","ltxt":"",
			"schedules":[{"time":"09:30","timeZone":"Asia/Jakarta","msg":"daily","action":"not_announcement"}],
			"opentime":{"weekly":{"monday":["08:00"]},"once":[{"time":"2099-01-02T03:04:05.000Z","action":"open"}]},
			"closetime":{"weekly":{"friday":["17:00"]},"once":[{"time":"2099-01-03T03:04:05.000Z","action":"announcement"}]}},
		"` + docGroupB + `":{"mute":true},
		"120363000000000003@g.us":{"antitoxic":true},
		"628111@s.whatsapp.net":{"welcome":true}
	}`
	writeDocFixture(t, dir, "preferences", prefs)
	writeDocFixture(t, dir, "audio", fmt.Sprintf(`{"welcome":[%q,"bad url"],"leave":[%q],"menu":["ignored"]}`, docURLA, docURLB))
	writeDocFixture(t, dir, "cmd", `{"total":0,"cmd":[]}`)
	writeDocFixture(t, dir, "badwords", `["bad"]`)
	writeDocFixture(t, dir, "links", `["link"]`)
	writeDocFixture(t, dir, "lids", `[{"lid":"999@lid","id":"628111"},{"lid":"222@lid","id":"628222"},{"lid":"333@lid","id":"628333"},{"lid":"x@lid","id":"12"}]`)
	writeDocFixture(t, dir, "users", `{"628111":{"chat":9,"autoai":{"use":7}},"628333":{"chat":1},"12":{"chat":1}}`)
	writeDocFixture(t, dir, "setCmd", fmt.Sprintf(`{%q:".cmd one two","short":".bad"}`, testMediaHash))
	writeDocFixture(t, dir, "fquoted", `{"welcome":{}}`)
	writeDocFixture(t, dir, "response", `{"tagownerresponse":{}}`)

	source := buildV1(t, map[string][][2]string{
		"user_profiles": {
			{"pA", `{"jid":"628111@s.whatsapp.net","lid":"111@lid","aiUsageCount":102,"affinityTrust":"high"}`},
			{"pB", `{"jid":"628222@s.whatsapp.net","plan":"free"}`},
		},
		"groups": {
			{"g1", fmt.Sprintf(`{"metadata":{"id":%q},"welcomeText":"go value"}`, docGroupA)},
			{"g2", fmt.Sprintf(`{"metadata":{"id":%q}}`, docGroupB)},
		},
	})
	return source, dir
}

func openDocTarget(t *testing.T) *store.DB {
	t.Helper()
	target, err := store.Open(context.Background(), store.Options{AppDataPath: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = target.Close() })
	return target
}

func TestMigrateDocDefaults(t *testing.T) {
	source, dir := docFixture(t)
	target := openDocTarget(t)
	ctx := context.Background()
	// Pre-existing Go state must survive the later features_json merge.
	if err := target.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, jid := range []string{docGroupA, docGroupB} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO group_settings (group_jid, features_json, updated_at) VALUES (?, ?, 1)`,
				jid, `{"go_unknown":true}`); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	report, err := Migrate(ctx, source, target, Options{V1DataDir: dir})
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if report.SourcePrefChats != 4 || report.SourcePrefToggles != 10 || report.SourcePrefSchedules != 5 {
		t.Fatalf("preference source counts wrong: %+v", report)
	}
	if report.SourceAudioLists != 3 || report.SourceAudioURLs != 4 || report.SourceSetCmd != 2 || report.SourceUsers != 3 || report.SourceLids != 4 {
		t.Fatalf("collection source counts wrong: %+v", report)
	}
	if report.TargetPrefFeatures != 2 || report.TargetPrefSchedules != 5 || report.TargetBannedCmdMerged != 1 {
		t.Fatalf("preference target counts wrong: %+v", report)
	}
	if report.TargetAudioURLs != 2 || report.SkippedInvalidURL != 1 || report.SkippedUnknownList != 1 {
		t.Fatalf("audio target counts wrong: %+v", report)
	}
	if report.SkippedPrivatePref != 1 || report.SkippedTextConflict != 1 || report.SkippedPrefNoGroup != 1 {
		t.Fatalf("skip counts wrong: %+v", report)
	}
	if report.SourceCmdDocs != 1 || report.SkippedCmd != 1 || report.TargetBadwords != 1 || report.SkippedBadwords != 0 || report.SkippedLinksGlobal != 1 ||
		report.SkippedFquoted != 1 || report.SkippedResponse != 1 || report.TargetCustomResponses != 0 {
		t.Fatalf("always-skip counters wrong: %+v", report)
	}
	if report.SkippedSetCmd != 2 || report.SkippedLIDs != 4 || report.SkippedUsers != 3 {
		t.Fatalf("consent gates wrong: %+v", report)
	}
	if report.DocSourceDigest == "" || report.DocTargetDigest == "" {
		t.Fatal("document digests missing")
	}

	var features, welcomeText, banned string
	if err := target.QueryRowContext(ctx, `SELECT features_json, welcome_text, banned_cmds_json FROM group_settings WHERE group_jid=?`, docGroupA).
		Scan(&features, &welcomeText, &banned); err != nil {
		t.Fatalf("group settings row: %v", err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal([]byte(features), &decoded); err != nil {
		t.Fatalf("features_json: %v", err)
	}
	if string(decoded["go_unknown"]) != `true` || string(decoded["blacklist"]) != `["v1-black"]` {
		t.Fatal("features_json lost existing or blacklist keys")
	}
	if string(decoded["ai_interactive"]) != `true` || decoded["ai_interactive_unrecognized"] != nil {
		t.Fatal("v1 boolean ai_interactive was not stored as typed, or object extra leaked")
	}
	if welcomeText != "go value" || banned != `["spam"]` {
		t.Fatalf("text conflict not kept or banned merge wrong: banned=%s", banned)
	}

	rows, err := target.QueryContext(ctx, `SELECT next_run_at, kind FROM group_schedules`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var schedules int
	for rows.Next() {
		var next int64
		var kind string
		if err := rows.Scan(&next, &kind); err != nil {
			t.Fatal(err)
		}
		if next <= 0 {
			t.Fatal("schedule next_run_at must never be zero")
		}
		schedules++
	}
	if err := rows.Err(); err != nil || schedules != 5 {
		t.Fatalf("schedule rows=%d err=%v", schedules, err)
	}

	var audioRows int
	if err := target.QueryRowContext(ctx, `SELECT COUNT(*) FROM welcome_audio`).Scan(&audioRows); err != nil || audioRows != 2 {
		t.Fatalf("audio rows=%d err=%v", audioRows, err)
	}
}

func TestMigrateDocConsentFlags(t *testing.T) {
	source, dir := docFixture(t)
	target := openDocTarget(t)
	ctx := context.Background()

	report, err := Migrate(ctx, source, target, Options{
		V1DataDir: dir, ImportLIDs: true, ImportUsers: true, SetCmdChat: docGroupA,
	})
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if report.TargetLidsMapped != 2 || report.SkippedUnmappedLID != 1 || report.SkippedLIDNoProfile != 1 {
		t.Fatalf("lid counters wrong: %+v", report)
	}
	if report.TargetUsersLegacyMerged != 1 || report.SkippedUsers != 1 || report.SkippedUserNoProfile != 1 || report.SkippedUserConflict != 0 {
		t.Fatalf("user counters wrong: %+v", report)
	}
	if report.TargetCustomMediaCmds != 1 || report.SkippedSetCmd != 1 {
		t.Fatalf("setcmd counters wrong: %+v", report)
	}

	var aLid, bLid string
	if err := target.QueryRowContext(ctx, `SELECT lid FROM user_profiles WHERE jid=?`, "628111@s.whatsapp.net").Scan(&aLid); err != nil {
		t.Fatal(err)
	}
	if err := target.QueryRowContext(ctx, `SELECT lid FROM user_profiles WHERE jid=?`, "628222@s.whatsapp.net").Scan(&bLid); err != nil {
		t.Fatal(err)
	}
	if aLid != "111@lid" || bLid != "222@lid" {
		t.Fatal("existing lid overwritten or empty lid not filled")
	}

	var extra string
	var usage int64
	if err := target.QueryRowContext(ctx, `SELECT extra_json, ai_usage_count FROM user_profiles WHERE jid=?`, "628111@s.whatsapp.net").
		Scan(&extra, &usage); err != nil {
		t.Fatal(err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal([]byte(extra), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["affinityTrust"] == nil || decoded["legacy_users"] == nil {
		t.Fatal("legacy user merge dropped existing extra_json keys")
	}
	var legacy map[string]json.RawMessage
	if err := json.Unmarshal(decoded["legacy_users"], &legacy); err != nil || legacy["628111"] == nil {
		t.Fatal("legacy_users missing source doc")
	}
	if usage != 102 {
		t.Fatalf("ai_usage_count changed: %d", usage)
	}

	var command, args string
	if err := target.QueryRowContext(ctx, `SELECT command, args FROM custom_media_cmds WHERE chat_jid=? AND media_hash=?`, docGroupA, testMediaHash).
		Scan(&command, &args); err != nil {
		t.Fatal(err)
	}
	if command != ".cmd" || args != "one two" {
		t.Fatal("setcmd caption split wrong")
	}
}

func TestMigrateDocIdempotent(t *testing.T) {
	source, dir := docFixture(t)
	target := openDocTarget(t)
	ctx := context.Background()
	opts := Options{V1DataDir: dir, ImportLIDs: true, ImportUsers: true, SetCmdChat: docGroupA}

	first, err := Migrate(ctx, source, target, opts)
	if err != nil {
		t.Fatalf("first Migrate: %v", err)
	}
	second, err := Migrate(ctx, source, target, opts)
	if err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatal("second run changed report counters or digests")
	}
}

func TestMigrateDocStrictVsLenientCorrupt(t *testing.T) {
	dir := t.TempDir()
	writeDocFixture(t, dir, "preferences", `{not json`)
	writeDocFixture(t, dir, "audio", `[]bad`)
	source := buildV1(t, map[string][][2]string{
		"user_profiles": {{"p1", `{"jid":"628111@s.whatsapp.net","topupCreditBalance":5}`}},
	})

	strictTarget := openDocTarget(t)
	if _, err := Migrate(context.Background(), source, strictTarget, Options{V1DataDir: dir}); !errors.Is(err, ErrCorruptV1Document) {
		t.Fatalf("strict mode: want ErrCorruptV1Document, got %v", err)
	}
	var n int64
	if err := strictTarget.QueryRow(`SELECT COUNT(*) FROM user_profiles`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("strict corruption committed rows: %d", n)
	}

	lenient := false
	lenientTarget := openDocTarget(t)
	report, err := Migrate(context.Background(), source, lenientTarget, Options{V1DataDir: dir, Strict: &lenient})
	if err != nil {
		t.Fatalf("lenient mode: %v", err)
	}
	if report.SkippedCorruptDoc < 2 {
		t.Fatalf("lenient corruption not counted: %+v", report)
	}
	if report.TargetPrefFeatures != 0 || report.TargetAudioURLs != 0 {
		t.Fatalf("corrupt docs wrote rows: %+v", report)
	}
}

func TestMigrateDocReportRedaction(t *testing.T) {
	source, dir := docFixture(t)
	target := openDocTarget(t)
	report, err := Migrate(context.Background(), source, target, Options{
		V1DataDir: dir, ImportLIDs: true, ImportUsers: true, SetCmdChat: docGroupA,
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{docGroupA, docURLA, docURLB, docText, "628111", "one two"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatal("report JSON leaked a source value")
		}
	}
}

func TestMigrateDocDryRun(t *testing.T) {
	source, dir := docFixture(t)
	v2Path := filepath.Join(t.TempDir(), "v2.sqlite")
	target, err := store.Open(context.Background(), store.Options{AppDataPath: v2Path})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()

	report, err := Migrate(context.Background(), source, nil, Options{
		DryRun: true, V1DataDir: dir, ImportLIDs: true, ImportUsers: true, SetCmdChat: docGroupA,
	})
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if !report.DryRun || report.TargetPrefFeatures == 0 || report.TargetAudioURLs == 0 {
		t.Fatalf("dry-run report missing counts: %+v", report)
	}
	var profiles, schedules, audio, badwords int64
	for query, dst := range map[string]*int64{
		`SELECT COUNT(*) FROM user_profiles`:   &profiles,
		`SELECT COUNT(*) FROM group_schedules`: &schedules,
		`SELECT COUNT(*) FROM welcome_audio`:   &audio,
		`SELECT COUNT(*) FROM global_badwords`: &badwords,
	} {
		if err := target.QueryRow(query).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	if profiles != 0 || schedules != 0 || audio != 0 || badwords != 0 {
		t.Fatalf("dry-run wrote to target: profiles=%d schedules=%d audio=%d badwords=%d", profiles, schedules, audio, badwords)
	}
}

func TestMigrateDocLegacySQLiteTable(t *testing.T) {
	source := buildV1(t, map[string][][2]string{
		"audio": {{"a1b2c3d4e5f6a1b2c3d4e5f6", fmt.Sprintf(`{"welcome":[%q]}`, docURLA)}},
	})
	target := openDocTarget(t)
	report, err := Migrate(context.Background(), source, target, Options{})
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if report.SourceAudioLists != 1 || report.SourceAudioURLs != 1 || report.TargetAudioURLs != 1 {
		t.Fatalf("legacy doc table counters wrong: %+v", report)
	}
	var n int64
	if err := target.QueryRow(`SELECT COUNT(*) FROM welcome_audio`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("legacy audio rows=%d err=%v", n, err)
	}
}

func TestMigrateDocAudioCap(t *testing.T) {
	dir := t.TempDir()
	urls := make([]string, 0, store.MaxAudioListEntries+1)
	for i := 0; i <= store.MaxAudioListEntries; i++ {
		urls = append(urls, fmt.Sprintf("https://example.com/%d.mp3", i))
	}
	parts := make([]string, len(urls))
	for i, url := range urls {
		parts[i] = fmt.Sprintf("%q", url)
	}
	writeDocFixture(t, dir, "audio", `{"welcome":[`+strings.Join(parts, ",")+`]}`)
	source := buildV1(t, map[string][][2]string{
		"user_profiles": {{"p1", `{"jid":"628111@s.whatsapp.net","topupCreditBalance":5}`}},
	})
	target := openDocTarget(t)

	report, err := Migrate(context.Background(), source, target, Options{V1DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if report.SkippedCap != 1 || report.TargetAudioURLs != store.MaxAudioListEntries {
		t.Fatalf("cap counters wrong: cap=%d urls=%d", report.SkippedCap, report.TargetAudioURLs)
	}
}

func TestMigrateDocVerificationRejectsSameLengthMismatch(t *testing.T) {
	source, dir := docFixture(t)
	target := openDocTarget(t)
	ctx := context.Background()
	if _, err := Migrate(ctx, source, target, Options{V1DataDir: dir}); err != nil {
		t.Fatal(err)
	}
	expected := []digestEntry{{
		collection: "audio", key: "welcome\x00" + docURLA, payloadLen: len(docURLA),
		value: []byte(strings.Repeat("x", len(docURLA))),
	}}
	err := target.WriteTx(ctx, func(tx *sql.Tx) error {
		return verifyDocEntries(ctx, tx, nil, Options{}, expected, &Report{})
	})
	if !errors.Is(err, ErrDocMigrationIntegrityMismatch) {
		t.Fatalf("same-length mismatch not rejected: %v", err)
	}
}

func TestMigrateDocFileOverridesLegacyTable(t *testing.T) {
	dir := t.TempDir()
	writeDocFixture(t, dir, "preferences", fmt.Sprintf(`{%q:{"welcome":true}}`, docGroupA))
	source := buildV1(t, map[string][][2]string{
		"preferences": {{"legacy", fmt.Sprintf(`{%q:{"welcome":false}}`, docGroupA)}},
		"groups":      {{"g1", fmt.Sprintf(`{"metadata":{"id":%q}}`, docGroupA)}},
	})
	target := openDocTarget(t)
	report, err := Migrate(context.Background(), source, target, Options{V1DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if report.SourcePrefChats != 1 || report.TargetPrefFeatures != 1 {
		t.Fatalf("merged preference chat count wrong: %+v", report)
	}
	var features string
	if err := target.QueryRow(`SELECT features_json FROM group_settings WHERE group_jid=?`, docGroupA).Scan(&features); err != nil {
		t.Fatal(err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal([]byte(features), &decoded); err != nil {
		t.Fatal(err)
	}
	if string(decoded["welcome"]) != `true` {
		t.Fatal("file did not win over legacy table")
	}
}

func TestMigrateDocAIFeatureObjectDoesNotEnable(t *testing.T) {
	dir := t.TempDir()
	writeDocFixture(t, dir, "preferences", fmt.Sprintf(`{%q:{"ai_interactive":{"group":false,"private":true,"partResponse":true}}}`, docGroupA))
	source := buildV1(t, map[string][][2]string{
		"groups": {{"g1", fmt.Sprintf(`{"metadata":{"id":%q}}`, docGroupA)}},
	})
	target := openDocTarget(t)
	ctx := context.Background()
	report, err := Migrate(ctx, source, target, Options{V1DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if report.TargetPrefFeatures != 1 {
		t.Fatalf("object preference not processed: %+v", report)
	}
	var features string
	if err := target.QueryRow(`SELECT features_json FROM group_settings WHERE group_jid=?`, docGroupA).Scan(&features); err != nil {
		t.Fatal(err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal([]byte(features), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["ai_interactive"] != nil {
		t.Fatal("unrecognized object set typed ai_interactive")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(decoded["ai_interactive_unrecognized"], &raw); err != nil ||
		string(raw["private"]) != `true` || string(raw["partResponse"]) != `true` {
		t.Fatal("unrecognized object not preserved verbatim")
	}
	f, err := target.GetGroupFeatures(ctx, docGroupA)
	if err != nil {
		t.Fatal(err)
	}
	if f.AIInteractiveEnabled(false) {
		t.Fatal("unrecognized object enabled group AI")
	}
}

func TestMigrateDocOpenCloseStrictVsLenient(t *testing.T) {
	dir := t.TempDir()
	writeDocFixture(t, dir, "preferences", fmt.Sprintf(`{%q:{"opentime":{"weekly":["bad"],"once":[]}}}`, docGroupA))
	source := buildV1(t, map[string][][2]string{
		"groups": {{"g1", fmt.Sprintf(`{"metadata":{"id":%q}}`, docGroupA)}},
	})

	strictTarget := openDocTarget(t)
	if _, err := Migrate(context.Background(), source, strictTarget, Options{V1DataDir: dir}); !errors.Is(err, ErrCorruptV1Document) {
		t.Fatalf("strict nested opentime: want ErrCorruptV1Document, got %v", err)
	}

	lenient := false
	lenientTarget := openDocTarget(t)
	report, err := Migrate(context.Background(), source, lenientTarget, Options{V1DataDir: dir, Strict: &lenient})
	if err != nil {
		t.Fatalf("lenient nested opentime: %v", err)
	}
	if report.SkippedCorruptDoc != 1 || report.TargetPrefSchedules != 0 || report.TargetPrefFeatures != 1 {
		t.Fatalf("lenient nested opentime counts wrong: %+v", report)
	}
}

func TestMigrateDocBadwordsStrictLenient(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("x", store.MaxBadwordRunes+1)
	writeDocFixture(t, dir, "badwords", fmt.Sprintf(`["ok",123,%q]`, long))
	source := buildV1(t, map[string][][2]string{
		"user_profiles": {{"p1", `{"jid":"628100000009@s.whatsapp.net"}`}},
	})

	strict := openDocTarget(t)
	if _, err := Migrate(context.Background(), source, strict, Options{V1DataDir: dir}); !errors.Is(err, ErrCorruptV1Document) {
		t.Fatalf("strict overlong/non-string: want ErrCorruptV1Document, got %v", err)
	}

	lenient := false
	target := openDocTarget(t)
	report, err := Migrate(context.Background(), source, target, Options{V1DataDir: dir, Strict: &lenient})
	if err != nil {
		t.Fatalf("lenient: %v", err)
	}
	if report.TargetBadwords != 1 || report.SkippedCorruptDoc < 1 {
		t.Fatalf("lenient counters wrong: %+v", report)
	}
}

func TestMigrateDocBadwordsUnionCap(t *testing.T) {
	dir := t.TempDir()
	writeDocFixture(t, dir, "badwords", `["newone","newtwo"]`)
	source := buildV1(t, map[string][][2]string{
		"user_profiles": {{"p1", `{"jid":"628100000009@s.whatsapp.net"}`}},
	})
	target := openDocTarget(t)
	ctx := context.Background()

	// Pre-fill one under the cap: the import must union, not overwrite.
	if err := target.WriteTx(ctx, func(tx *sql.Tx) error {
		for i := 0; i < store.MaxBadwords-1; i++ {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO global_badwords (word, created_at) VALUES (?, 0)`, fmt.Sprintf("old%04d", i)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	report, err := Migrate(ctx, source, target, Options{V1DataDir: dir})
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if report.TargetBadwords != 1 || report.SkippedCap != 1 {
		t.Fatalf("union-cap counters wrong: %+v", report)
	}
	var n int
	if err := target.QueryRow(`SELECT COUNT(*) FROM global_badwords`).Scan(&n); err != nil || n != store.MaxBadwords {
		t.Fatalf("cap total=%d err=%v, want %d", n, err, store.MaxBadwords)
	}
	var old string
	if err := target.QueryRow(`SELECT word FROM global_badwords WHERE word=?`, "old0000").Scan(&old); err != nil {
		t.Fatalf("pre-existing row lost: %v", err)
	}
}

func TestMigrateDocLegacyUserConflictPreserved(t *testing.T) {
	dir := t.TempDir()
	writeDocFixture(t, dir, "users", `{"628111":{"chat":9}}`)
	source := buildV1(t, map[string][][2]string{
		"user_profiles": {{"p1", `{"jid":"628111@s.whatsapp.net","legacy_users":{"628111":{"origin":"go"}}}`}},
	})
	target := openDocTarget(t)

	report, err := Migrate(context.Background(), source, target, Options{V1DataDir: dir, ImportUsers: true})
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if report.SkippedUserConflict != 1 || report.TargetUsersLegacyMerged != 0 {
		t.Fatalf("legacy user conflict counters wrong: %+v", report)
	}
	var extra string
	if err := target.QueryRow(`SELECT extra_json FROM user_profiles WHERE jid=?`, "628111@s.whatsapp.net").Scan(&extra); err != nil {
		t.Fatal(err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal([]byte(extra), &decoded); err != nil {
		t.Fatal(err)
	}
	var legacy map[string]json.RawMessage
	if err := json.Unmarshal(decoded["legacy_users"], &legacy); err != nil {
		t.Fatal(err)
	}
	if !jsonSemanticEqual(legacy["628111"], []byte(`{"origin":"go"}`)) {
		t.Fatal("existing legacy_users value was overwritten")
	}
}
