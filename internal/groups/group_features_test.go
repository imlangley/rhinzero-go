// group_features_test.go — pure logic: feature table, apply/read, warn text,
// AFK validation, schedule next-run math.
package groups

import (
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

func TestKnownFeatureAndApply(t *testing.T) {
	if _, ok := KnownFeature("welcome"); !ok {
		t.Fatal("welcome should be known")
	}
	if _, ok := KnownFeature("bogus"); ok {
		t.Fatal("bogus should be unknown")
	}
	var f store.GroupFeatures
	ApplyGroupFeature(&f, "mute", true)
	ApplyGroupFeature(&f, "antitoxic", true)
	if !FeatureEnabled(f, "mute") || !FeatureEnabled(f, "antitoxic") || FeatureEnabled(f, "welcome") {
		t.Fatalf("apply/read mismatch: %+v", f)
	}
	ApplyGroupFeature(&f, "mute", false)
	if FeatureEnabled(f, "mute") {
		t.Fatal("mute should be off")
	}
	// ai_interactive is wired: the runtime reads AIInteractiveEnabled.
	if act, ok := KnownFeature("ai_interactive"); !ok || !act.Wired || !act.Group {
		t.Fatalf("ai_interactive must be a known wired group feature: %+v ok=%v", act, ok)
	}
	ApplyGroupFeature(&f, "ai_interactive", true)
	if !FeatureEnabled(f, "ai_interactive") || !f.AIInteractiveEnabled(false) {
		t.Fatal("ai_interactive on must persist and enable the group gate")
	}
	ApplyGroupFeature(&f, "ai_interactive", false)
	if FeatureEnabled(f, "ai_interactive") || f.AIInteractiveEnabled(true) {
		t.Fatal("ai_interactive off must override the global flag")
	}
}

func TestShouldModerateAdminBypass(t *testing.T) {
	f := store.GroupFeatures{AntiIMG: true, Antitoxic: true}
	msg := IncomingMessage{Media: MediaImage, Text: "tolol", SenderIsAdmin: true}
	if v := ShouldModerate(f, msg); v.Action != ActionNone {
		t.Fatalf("admin should bypass, got %+v", v)
	}
	msg.SenderIsAdmin = false
	msg.SenderIsOwner = true
	if v := ShouldModerate(f, msg); v.Action != ActionNone {
		t.Fatalf("owner should bypass, got %+v", v)
	}
}

func TestShouldModerateMediaAndToxic(t *testing.T) {
	f := store.GroupFeatures{Antitoxic: true}
	if v := ShouldModerate(f, IncomingMessage{Text: "dasar tolol", BotIsAdmin: true}); v.Action != ActionDelete {
		t.Fatalf("toxic not deleted: %+v", v)
	}
	// The delete/kick family fails closed when the bot is not an admin.
	if v := ShouldModerate(f, IncomingMessage{Text: "dasar tolol"}); v.Action != ActionNone {
		t.Fatalf("non-bot-admin must not enforce: %+v", v)
	}
	f = store.GroupFeatures{AntiVoice: true}
	if v := ShouldModerate(f, IncomingMessage{Media: MediaVoice, BotIsAdmin: true}); v.Reason != "antivoice" {
		t.Fatalf("voice not blocked: %+v", v)
	}
	if v := ShouldModerate(f, IncomingMessage{Media: MediaImage, BotIsAdmin: true}); v.Action != ActionNone {
		t.Fatalf("image should pass when only antiimg off: %+v", v)
	}
}

// TestShouldModeratePerGroupBadword proves group-owned literal words still fire
// after the default vocabulary was reduced to v1's checked-in local baseline.
func TestShouldModeratePerGroupBadword(t *testing.T) {
	f := store.GroupFeatures{Antitoxic: true, Badwords: []string{"budot"}}
	if v := ShouldModerate(f, IncomingMessage{Text: "dasar budot", BotIsAdmin: true}); v.Action != ActionDelete || v.Reason != "antitoxic" {
		t.Fatalf("per-group badword must delete: %+v", v)
	}
	if v := ShouldModerate(f, IncomingMessage{Text: "halo semua", BotIsAdmin: true}); v.Action != ActionNone {
		t.Fatalf("clean text must not fire: %+v", v)
	}
}

func TestDecideWarnText(t *testing.T) {
	d := DecideWarn(store.WarnVerdict{Count: 2}, 3, "jangan toxic", "bye")
	if d.Kick || !d.Warn || d.Text == "" {
		t.Fatalf("warn decision = %+v", d)
	}
	d = DecideWarn(store.WarnVerdict{Kick: true, Count: 4}, 3, "x", "keluar")
	if !d.Kick || d.Text != "keluar" {
		t.Fatalf("kick decision = %+v", d)
	}
}

func TestValidateAFKReason(t *testing.T) {
	if err := ValidateAFKReason("tidur", nil, nil); err != nil {
		t.Fatalf("valid reason rejected: %v", err)
	}
	if err := ValidateAFKReason("cek https://x.com", []string{"https://x.com"}, nil); err == nil {
		t.Fatal("link reason should be rejected")
	}
	long := make([]rune, 101)
	for i := range long {
		long[i] = 'a'
	}
	if err := ValidateAFKReason(string(long), nil, nil); err == nil {
		t.Fatal("over-length reason should be rejected")
	}
	if err := ValidateAFKReason("hey @6281", nil, []string{"6281"}); err == nil {
		t.Fatal("mention reason should be rejected")
	}
}

func TestAFKBackTextUsesSharedToken(t *testing.T) {
	if got := AFKBackText("@6281", "1 mnt"); got != "@6281 balik lagi abis afk selama 1 mnt" {
		t.Fatalf("token text = %q", got)
	}
	if got := AFKBackText("", "1 mnt"); got != "balik lagi abis afk selama 1 mnt" {
		t.Fatalf("plain text = %q", got)
	}
}

func TestScheduleActionAndHHMM(t *testing.T) {
	for in, want := range map[string]string{"open": "open", "buka": "open", "close": "close", "tutup": "close", "none": "none", "-": "none"} {
		if got, ok := ScheduleAction(in); !ok || got != want {
			t.Fatalf("ScheduleAction(%q) = %q,%v want %q", in, got, ok, want)
		}
	}
	if _, ok := ScheduleAction("bogus"); ok {
		t.Fatal("bogus action should fail")
	}
	if hh, mm, ok := ParseHHMM("22:05"); !ok || hh != 22 || mm != 5 {
		t.Fatalf("ParseHHMM = %d:%d,%v", hh, mm, ok)
	}
	if _, _, ok := ParseHHMM("25:00"); ok {
		t.Fatal("25:00 should fail")
	}
}

func TestNextDailyRunRolls(t *testing.T) {
	loc := time.FixedZone("WIB", 7*3600)
	now := time.Date(2026, 1, 1, 23, 0, 0, 0, loc)
	next := NextDailyRun(now, 22, 0, loc)
	if next.Day() != 2 || next.Hour() != 22 {
		t.Fatalf("daily roll = %v, want Jan 2 22:00", next)
	}
}

func TestNextWeeklyRun(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 1, 1, 10, 0, 0, 0, loc) // Thursday
	next := NextWeeklyRun(now, time.Monday, 9, 0, loc)
	if next.Weekday() != time.Monday || next.Hour() != 9 || !next.After(now) {
		t.Fatalf("weekly = %v", next)
	}
}

// TestAutoDownloadCommand proves the v1 autodownload allow-list: only SUPPORTED
// platforms map to a command; custom-only (spotify/mediafire/github) and
// unknown hosts do not, and a lookalike domain never matches.
func TestAutoDownloadCommand(t *testing.T) {
	cases := map[string]string{
		"https://youtu.be/dQw4w9WgXcQ":        "yt",
		"https://www.youtube.com/watch?v=x":   "yt",
		"https://music.youtube.com/watch?v=x": "yt",
		"https://vt.tiktok.com/abc":           "tt", // real share subdomain of tiktok.com
		"https://www.tiktok.com/@x/video/1":   "tt",
		"https://twitter.com/x/status/1":      "x",
		"https://x.com/x/status/1":            "x",
		"https://redd.it/abc":                 "rd",
		"https://pin.it/abc":                  "pinterestdl",
		"https://artist.bandcamp.com/album/x": "bandcamp", // canonical name, NOT bc (owner broadcast alias)
		"https://open.spotify.com/track/1":    "",         // custom-only
		"https://www.mediafire.com/file/1":    "",         // custom-only
		"https://github.com/a/b":              "",         // custom-only
		"https://vimeo.com/1":                 "",         // support removed
		"https://www.dailymotion.com/video/x": "",         // support removed
		"https://dai.ly/x":                    "",         // support removed
		"https://www.twitch.tv/videos/1":      "",         // support removed
		"https://notyoutube.com/watch?v=x":    "",         // lookalike
		"https://evil.com/youtube.com/watch":  "",         // host is evil.com
		"not a url":                           "",
		"":                                    "",
	}
	for in, want := range cases {
		if got := AutoDownloadCommand(in); got != want {
			t.Errorf("AutoDownloadCommand(%q) = %q, want %q", in, got, want)
		}
	}
	// A real TikTok subdomain still matches.
	if got := AutoDownloadCommand("https://www.tiktok.com/@a/video/1"); got != "tt" {
		t.Errorf("tiktok subdomain = %q, want tt", got)
	}
}

// TestAutoStickerEligible proves only images/videos are autosticker-eligible.
func TestAutoStickerEligible(t *testing.T) {
	for _, m := range []MediaClass{MediaImage, MediaVideo} {
		if !AutoStickerEligible(m) {
			t.Errorf("%q should be autosticker-eligible", m)
		}
	}
	for _, m := range []MediaClass{MediaNone, MediaSticker, MediaVoice, MediaDoc, MediaAudio, MediaStkPack} {
		if AutoStickerEligible(m) {
			t.Errorf("%q must not be autosticker-eligible", m)
		}
	}
}

// TestAntitagswVerdict proves the status-mention guard fires only for a group
// status mention from a non-owner/non-admin member with the bot able to act.
func TestAntitagswVerdict(t *testing.T) {
	on := store.GroupFeatures{Antitagsw: true}
	statusMsg := IncomingMessage{IsGroupStatusMention: true, BotIsAdmin: true}
	if v := AntitagswVerdict(on, statusMsg); v.Action != ActionDelete || v.Reason != "antitagsw" {
		t.Fatalf("antitagsw should delete: %+v", v)
	}
	// Off toggle, non-status frame, admin/owner/from-me, and non-bot-admin all
	// fail closed.
	if v := AntitagswVerdict(store.GroupFeatures{}, statusMsg); v.Action != ActionNone {
		t.Fatalf("off toggle must not fire: %+v", v)
	}
	if v := AntitagswVerdict(on, IncomingMessage{BotIsAdmin: true}); v.Action != ActionNone {
		t.Fatalf("non-status frame must not fire: %+v", v)
	}
	if v := AntitagswVerdict(on, IncomingMessage{IsGroupStatusMention: true, BotIsAdmin: true, SenderIsAdmin: true}); v.Action != ActionNone {
		t.Fatalf("admin must bypass: %+v", v)
	}
	if v := AntitagswVerdict(on, IncomingMessage{IsGroupStatusMention: true}); v.Action != ActionNone {
		t.Fatalf("non-bot-admin must not enforce: %+v", v)
	}
}
