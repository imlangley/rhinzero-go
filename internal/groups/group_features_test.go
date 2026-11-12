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
	if v := ShouldModerate(f, IncomingMessage{Text: "dasar tolol"}); v.Action != ActionDelete {
		t.Fatalf("toxic not deleted: %+v", v)
	}
	f = store.GroupFeatures{AntiVoice: true}
	if v := ShouldModerate(f, IncomingMessage{Media: MediaVoice}); v.Reason != "antivoice" {
		t.Fatalf("voice not blocked: %+v", v)
	}
	if v := ShouldModerate(f, IncomingMessage{Media: MediaImage}); v.Action != ActionNone {
		t.Fatalf("image should pass when only antiimg off: %+v", v)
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
