// local_bench_test.go — local groups benchmarks: pure moderation verdicts,
// feature toggles, persisted feature/policy parsers, and an in-memory SQLite
// read. No live group, WA state, or operator data is touched.
package groups

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

func BenchmarkLocalGroupsShouldModerate(b *testing.B) {
	cases := []struct {
		name     string
		features store.GroupFeatures
		msg      IncomingMessage
		action   ModerationAction
	}{
		{"admin-bypass", store.GroupFeatures{AntiIMG: true, Antitoxic: true}, IncomingMessage{Media: MediaImage, Text: "tolol", SenderIsAdmin: true}, ActionNone},
		{"antilink", store.GroupFeatures{}, IncomingMessage{Text: "see https://example.com/x", BotIsAdmin: true, AntilinkMode: AntilinkDelete}, ActionDelete},
		{"antibot", store.GroupFeatures{Antibot: true}, IncomingMessage{SenderJID: "13105551234@lid", BotIsAdmin: true}, ActionKick},
		{"antitoxic-badword", store.GroupFeatures{Antitoxic: true, Badwords: []string{"budot"}}, IncomingMessage{Text: "dasar budot", BotIsAdmin: true}, ActionDelete},
		{"antiimg", store.GroupFeatures{AntiIMG: true}, IncomingMessage{Media: MediaImage, BotIsAdmin: true}, ActionDelete},
		{"mute", store.GroupFeatures{Mute: true}, IncomingMessage{Text: "halo"}, ActionIgnore},
		{"clean", store.GroupFeatures{}, IncomingMessage{Text: "halo semua"}, ActionNone},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, tc := range cases {
			if got := ShouldModerate(tc.features, tc.msg).Action; got != tc.action {
				b.Fatalf("%s: action = %q, want %q", tc.name, got, tc.action)
			}
		}
	}
}

func BenchmarkLocalGroupsApplyFeature(b *testing.B) {
	var f store.GroupFeatures
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ApplyGroupFeature(&f, "welcome", true)
		ApplyGroupFeature(&f, "mute", true)
		ApplyGroupFeature(&f, "ai_interactive", true)
		if !FeatureEnabled(f, "welcome") || !FeatureEnabled(f, "mute") || !FeatureEnabled(f, "ai_interactive") {
			b.Fatalf("features not enabled: %+v", f)
		}
		ApplyGroupFeature(&f, "mute", false)
		if FeatureEnabled(f, "mute") {
			b.Fatal("mute stayed enabled")
		}
	}
}

func BenchmarkLocalGroupsFeatureParsers(b *testing.B) {
	raw := `{"welcome":true,"antitoxic":true,"badwords":["budot"],"future_key":{"keep":true}}`
	settings := store.GroupSettings{BannedCmdsJSON: SetBannedCmds([]string{"download", "sticker"})}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var f store.GroupFeatures
		if err := json.Unmarshal([]byte(raw), &f); err != nil {
			b.Fatalf("json.Unmarshal group features: %v", err)
		}
		if !f.Welcome || !f.Antitoxic || len(f.Badwords) != 1 || f.Badwords[0] != "budot" {
			b.Fatalf("unmarshaled features = %+v", f)
		}
		// Unknown-key preservation is observable through the exported
		// marshaller, not the store-private extras map.
		encoded, err := json.Marshal(f)
		if err != nil || !strings.Contains(string(encoded), "future_key") {
			b.Fatalf("unknown key not preserved in marshal: %s, %v", encoded, err)
		}
		cmds := BannedCmds(settings)
		if len(cmds) != 2 || cmds[0] != "download" || cmds[1] != "sticker" {
			b.Fatalf("BannedCmds = %v", cmds)
		}
		if _, ok := KnownFeature("antilink"); !ok {
			b.Fatal("antilink feature must be known")
		}
		if hh, mm, ok := ParseHHMM("22:05"); !ok || hh != 22 || mm != 5 {
			b.Fatalf("ParseHHMM = %d:%d,%v", hh, mm, ok)
		}
		if day, ok := ParseWeekday("senin"); !ok || day != time.Monday {
			b.Fatalf("ParseWeekday = %v,%v", day, ok)
		}
		if action, ok := ScheduleAction("buka"); !ok || action != "open" {
			b.Fatalf("ScheduleAction = %q,%v", action, ok)
		}
		if got := AutoDownloadCommand("https://www.youtube.com/watch?v=x"); got != "yt" {
			b.Fatalf("AutoDownloadCommand = %q", got)
		}
	}
}

func BenchmarkLocalGroupsPersistedFeatureRead(b *testing.B) {
	ctx := context.Background()
	db, err := store.Open(ctx, store.Options{AppDataPath: ":memory:"})
	if err != nil {
		b.Fatalf("store.Open: %v", err)
	}
	defer db.Close()
	const jid = "120363000000000000@g.us"
	if err := db.SetGroupFeature(ctx, jid, func(f *store.GroupFeatures) {
		f.Antitoxic = true
		f.Badwords = []string{"budot"}
	}); err != nil {
		b.Fatalf("SetGroupFeature: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f, err := db.GetGroupFeatures(ctx, jid)
		if err != nil || !f.Antitoxic || len(f.Badwords) != 1 || f.Badwords[0] != "budot" {
			b.Fatalf("GetGroupFeatures = %+v, %v", f, err)
		}
	}
}
