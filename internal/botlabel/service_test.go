package botlabel

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

const group = "120363000000000001@g.us"

type fixture struct {
	*Service
	about  []string
	tags   map[string][]string
	reply  string
	asked  int
	broken error
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(t.TempDir(), "labels.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	f := &fixture{tags: map[string][]string{}, reply: "masih melek kok"}
	f.Service = &Service{DB: db,
		SetAbout: func(_ context.Context, s string) error { f.about = append(f.about, s); return f.broken },
		SetTag:   func(_ context.Context, g, s string) error { f.tags[g] = append(f.tags[g], s); return f.broken },
		Write: func(context.Context, string) (string, error) {
			f.asked++
			if f.reply == "" {
				return "", errors.New("model down")
			}
			return f.reply, nil
		},
	}
	return f
}

func wib(day, hour, minute int) time.Time {
	return time.Date(2026, 1, day, hour, minute, 0, 0, store.WIB)
}

func (f *fixture) chat(t *testing.T, g string, at time.Time, members, each int) {
	t.Helper()
	var stats []store.GroupMemberStat
	for i := range members {
		stats = append(stats, store.GroupMemberStat{GroupJID: g, MemberJID: fmt.Sprintf("m%d@lid", i), MsgCount: int64(each), LastSeenAt: at.UnixMilli()})
	}
	if err := f.DB.FlushGroupMemberStats(context.Background(), stats); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) tick(t *testing.T, at time.Time) {
	t.Helper()
	if err := f.Tick(context.Background(), at); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) mode(t *testing.T, scope, mode string) {
	t.Helper()
	if err := f.DB.SaveBotLabel(context.Background(), store.BotLabel{Scope: scope, Mode: mode}); err != nil {
		t.Fatal(err)
	}
}

func last(s []string) string {
	if len(s) == 0 {
		return "<none>"
	}
	return s[len(s)-1]
}

func TestTagIsOnInEveryJoinedGroupUnlessOwnerTurnsItOff(t *testing.T) {
	f, ctx := newFixture(t), context.Background()
	const silent, muted = "120363000000000002@g.us", "120363000000000003@g.us"
	f.Joined = func(context.Context) ([]string, error) { return []string{silent, muted}, nil }
	if err := f.SetMode(ctx, muted, "off"); err != nil {
		t.Fatal(err)
	}
	f.tick(t, wib(5, 10, 1))
	if last(f.tags[silent]) != DefaultTag || last(f.tags[muted]) != "" {
		t.Fatalf("tags = %v", f.tags)
	}
	f.Joined = func(context.Context) ([]string, error) { return []string{silent, muted, group}, nil }
	f.tick(t, wib(5, 10, 12))
	if last(f.tags[group]) != DefaultTag {
		t.Fatalf("newly joined group = %v", f.tags)
	}
	if err := f.SetMode(ctx, store.BotLabelAllGroups, "off"); err != nil {
		t.Fatal(err)
	}
	f.tick(t, wib(5, 10, 13))
	if last(f.tags[silent]) != "" || last(f.tags[group]) != "" {
		t.Fatalf("all groups off = %v", f.tags)
	}
}

func TestTagSkipsGroupsOutsideTheJoinedList(t *testing.T) {
	f := newFixture(t)
	f.mode(t, group, "on") // e.g. a community parent tagged before it was known
	f.Joined = func(context.Context) ([]string, error) { return []string{}, nil }
	f.tick(t, wib(5, 10, 1))
	if len(f.tags) != 0 {
		t.Fatalf("tags = %v", f.tags)
	}
}

func TestTagRecapStartsAfterOneFullDayAtSeven(t *testing.T) {
	f := newFixture(t)
	f.mode(t, store.BotLabelAllGroups, "on")
	f.chat(t, group, wib(5, 10, 0), 5, 100) // Monday, partial day
	f.tick(t, wib(5, 10, 1))
	f.tick(t, wib(6, 7, 0))
	if got := f.tags[group]; len(got) != 1 || got[0] != DefaultTag {
		t.Fatalf("before the first full day = %v", got)
	}
	f.chat(t, group, wib(6, 0, 0), 31, 40)
	f.chat(t, group, wib(6, 23, 59), 4, 11)
	f.chat(t, group, wib(7, 0, 1), 50, 9) // belongs to the next day
	f.tick(t, wib(7, 6, 59))
	if len(f.tags[group]) != 1 {
		t.Fatalf("recap before 07.00 = %v", f.tags[group])
	}
	f.tick(t, wib(7, 7, 0))
	f.tick(t, wib(7, 12, 0))
	if got := f.tags[group]; len(got) != 2 || got[1] != "kemarin 1.284 chat, 31 aktif" {
		t.Fatalf("recap = %v", got)
	}
	f.chat(t, group, wib(8, 9, 0), 2, 5) // quiet day
	f.tick(t, wib(9, 7, 0))
	if got := last(f.tags[group]); got != DefaultTag {
		t.Fatalf("quiet day = %q", got)
	}
}

func TestRecapText(t *testing.T) {
	for _, tc := range []struct {
		chats, members, before, after int64
		record                        bool
		want                          string
	}{
		{19, 5, 0, 0, false, DefaultTag},
		{20, 5, 0, 0, false, "kemarin 20 chat, 5 aktif"},
		{3020, 40, 0, 0, true, "rekor! 3.020 chat sehari"},
		{3020, 40, 50_000, 100_000, true, "tembus 100.000 chat!"},
		{112_840, 1031, 0, 0, false, "112.840 chat kemarin"},
	} {
		got := recap(tc.chats, tc.members, tc.before, tc.after, tc.record)
		if got != tc.want || len(got) > MaxTagRunes {
			t.Errorf("recap(%+v) = %q", tc, got)
		}
	}
}

func TestTagSettingsPrecedenceExpiryAndOff(t *testing.T) {
	f, ctx := newFixture(t), context.Background()
	f.mode(t, store.BotLabelAllGroups, "on")
	now := time.Now()
	if err := f.SetText(ctx, group, "lagi ujian", time.Hour); err != nil {
		t.Fatal(err)
	}
	f.tick(t, now)
	if got := last(f.tags[group]); got != "lagi ujian" {
		t.Fatalf("group text must win = %q", got)
	}
	f.tick(t, now.Add(2*time.Hour))
	if got := last(f.tags[group]); got != DefaultTag {
		t.Fatalf("after expiry = %q", got)
	}
	if err := f.SetMode(ctx, group, "off"); err != nil {
		t.Fatal(err)
	}
	n := len(f.tags[group])
	f.tick(t, now.Add(3*time.Hour))
	if got := last(f.tags[group]); got != "" || len(f.tags[group]) != n {
		t.Fatalf("off group = %q, sends %d -> %d", got, n, len(f.tags[group]))
	}
}

func TestTagSendsAreSpreadAndFailuresWait(t *testing.T) {
	f := newFixture(t)
	f.mode(t, store.BotLabelAbout, "off")
	f.mode(t, store.BotLabelAllGroups, "on")
	for i := range 5 {
		f.chat(t, fmt.Sprintf("12036300000000000%d@g.us", i), wib(5, 10, 0), 1, 1)
	}
	f.tick(t, wib(5, 10, 1))
	if len(f.tags) != maxTagsPerTick {
		t.Fatalf("first tick reached %d groups", len(f.tags))
	}
	f.broken = errors.New("refused")
	if err := f.Tick(context.Background(), wib(5, 10, 2)); err == nil {
		t.Fatal("failure must be reported")
	}
	f.broken = nil
	f.tick(t, wib(5, 10, 3))
	if len(f.tags) != 5 || len(f.tags["120363000000000004@g.us"]) != 1 {
		t.Fatalf("retried too early: %v", f.tags)
	}
	f.tick(t, wib(5, 11, 5))
	if len(f.tags["120363000000000004@g.us"]) != 2 {
		t.Fatalf("failed send never retried: %v", f.tags)
	}
}

func TestAboutChangesOncePerSlotAndNeverAtNight(t *testing.T) {
	f := newFixture(t)
	f.tick(t, wib(5, 3, 0))
	if f.asked != 0 {
		t.Fatal("About changed in the middle of the night")
	}
	replies := []string{"masih melek kok", "sini kalo mau bikin stiker", "sepi amat hari ini", "santai dulu gais"}
	for minute := 0; minute < 24*60; minute += 5 {
		f.reply = replies[min(len(f.about), len(replies)-1)]
		f.tick(t, wib(6, 0, minute))
	}
	if len(f.about) != 4 && len(f.about) != 3 {
		t.Fatalf("changes in one day = %v", f.about)
	}
}

func TestAboutKeepsOldTextWhenModelFailsOrRepeats(t *testing.T) {
	f := newFixture(t)
	f.tick(t, wib(5, 8, 0))
	for day, reply := range []string{"", "Masih melek kok!", "ditag @seseorang", "baris satu\nbaris dua"} {
		f.reply = reply
		f.tick(t, wib(6+day, 14, 0))
	}
	if len(f.about) != 1 || f.about[0] != "masih melek kok" {
		t.Fatalf("About = %v", f.about)
	}
}

func TestAboutOwnerActions(t *testing.T) {
	f, ctx := newFixture(t), context.Background()
	if err := f.SetText(ctx, store.BotLabelAbout, "lagi liburan", 0); err != nil {
		t.Fatal(err)
	}
	f.tick(t, time.Now().AddDate(0, 0, 40))
	if len(f.about) != 1 || f.asked != 0 {
		t.Fatalf("owner text must stay: %v", f.about)
	}
	if err := f.SetMode(ctx, store.BotLabelAbout, "off"); err != nil || last(f.about) != "" {
		t.Fatalf("off = %v, %v", f.about, err)
	}
	f.broken = errors.New("refused")
	var notApplied *ApplyError
	if err := f.SetText(ctx, store.BotLabelAbout, "halo", 0); !errors.As(err, &notApplied) {
		t.Fatalf("refused send = %v", err)
	}
	if v, err := f.View(ctx, store.BotLabelAbout); err != nil || v.Text != "halo" || v.Shown != "" {
		t.Fatalf("view = %+v, %v", v, err)
	}
}

func TestAboutStatePriority(t *testing.T) {
	f, ctx := newFixture(t), context.Background()
	f.Build = "new"
	offline := true
	f.Offline = func() bool { return offline }
	l := store.BotLabel{Period: "old"}
	if got := f.aboutState(ctx, l, wib(5, 10, 0)); got != "lagi offline, belum bisa bales" {
		t.Fatalf("offline = %q", got)
	}
	offline = false
	if got := f.aboutState(ctx, l, wib(5, 10, 0)); got != "baru aja diperbarui" {
		t.Fatalf("updated = %q", got)
	}
	l.Period = "new"
	if got := f.aboutState(ctx, l, wib(5, 10, 0)); got != "lagi sepi, dikit yang chat" {
		t.Fatalf("quiet = %q", got)
	}
	f.chat(t, group, wib(5, 9, 0), 1, 5000)
	if got := f.aboutState(ctx, l, wib(5, 10, 0)); got != "lagi rame, banyak chat masuk" {
		t.Fatalf("busy = %q", got)
	}
}

func TestDailyCountersArePrunedAndForgotten(t *testing.T) {
	f, ctx := newFixture(t), context.Background()
	f.mode(t, store.BotLabelAbout, "off")
	f.chat(t, group, wib(1, 9, 0), 1, 30)
	f.chat(t, group, wib(5, 9, 0), 1, 30)
	f.tick(t, wib(10, 10, 0))
	if old, _, err := f.DB.GroupDayActivity(ctx, group, "2026-01-01"); err != nil || old != 0 {
		t.Fatalf("old day kept: %d, %v", old, err)
	}
	f.mode(t, group, "on")
	if err := f.DB.ForgetChat(ctx, group); err != nil {
		t.Fatal(err)
	}
	if left, err := f.DB.BotLabelGroups(ctx, true); err != nil || len(left) != 0 {
		t.Fatalf("group data left: %v, %v", left, err)
	}
}
