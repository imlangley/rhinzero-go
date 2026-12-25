package store

import (
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"
)

func TestPlanWithEndDateFallsBackOnce(t *testing.T) {
	db := newTestDB(t)
	ctx, now := t.Context(), time.Now()
	for _, jid := range []string{"1@s.whatsapp.net", "2@s.whatsapp.net", "3@s.whatsapp.net"} {
		if _, err := db.GetOrCreateProfile(ctx, jid, ""); err != nil {
			t.Fatal(err)
		}
	}
	past := now.Add(-time.Minute).UnixMilli()
	for jid, end := range map[string]int64{"1@s.whatsapp.net": past, "2@s.whatsapp.net": now.Add(time.Hour).UnixMilli(), "3@s.whatsapp.net": past} {
		if err := db.SetPlanUntil(ctx, jid, "pro", end); err != nil {
			t.Fatal(err)
		}
	}
	// A plan set again without an end keeps no old date.
	if err := db.SetPlan(ctx, "3@s.whatsapp.net", "vip"); err != nil {
		t.Fatal(err)
	}
	if n, err := db.CountPlansEnding(ctx, now.Add(2*time.Hour).UnixMilli()); err != nil || n != 2 {
		t.Fatalf("ending = %d, %v", n, err)
	}
	for _, want := range []int{1, 0} {
		if n, err := db.EndPlans(ctx, now); err != nil || n != want {
			t.Fatalf("ended = %d, %v, want %d", n, err, want)
		}
	}
	for jid, want := range map[string]string{"1@s.whatsapp.net": PlanFree, "2@s.whatsapp.net": "pro", "3@s.whatsapp.net": "vip"} {
		if p, err := db.GetOrCreateProfile(ctx, jid, ""); err != nil || p.Plan != want {
			t.Fatalf("%s = %s, %v, want %s", jid, p.Plan, err, want)
		}
	}
	list, err := db.ListAudit(ctx, AuditQuery{Origin: OriginSystem, Action: "user.plan"})
	if err != nil || len(list) != 1 || list[0].After != PlanFree {
		t.Fatalf("audit = %+v, %v", list, err)
	}
}

func TestBroadcastPlanIsClaimedOnceAndBounded(t *testing.T) {
	db := newTestDB(t)
	ctx, now := t.Context(), time.Now().UnixMilli()
	p := BroadcastPlan{ID: "a", Name: "Pagi", Mode: "chat", Text: "halo", Mime: "image/png", Media: []byte{1, 2}, Targets: []string{"g@g.us"}, Status: PlanScheduled, SendAt: now + 5000}
	if err := db.SaveBroadcastPlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.ClaimBroadcastPlan(ctx, "a", now); ok || err != nil {
		t.Fatalf("too early = %v, %v", ok, err)
	}
	for _, want := range []bool{true, false} {
		if ok, err := db.ClaimBroadcastPlan(ctx, "a", now+6000); ok != want || err != nil {
			t.Fatalf("claim = %v, %v, want %v", ok, err, want)
		}
	}
	// While it is being sent nothing may change or remove it.
	if err := db.SaveBroadcastPlan(ctx, p); !errors.Is(err, ErrNotFound) {
		t.Fatalf("edit while sending = %v", err)
	}
	if err := db.DeleteBroadcastPlan(ctx, "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete while sending = %v", err)
	}
	if err := db.InterruptPlans(ctx, "mati"); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetBroadcastPlan(ctx, "a")
	if err != nil || got.Status != PlanFailed || got.Problem != "mati" || !slices.Equal(got.Media, p.Media) || !slices.Equal(got.Targets, p.Targets) {
		t.Fatalf("plan = %+v, %v", got, err)
	}
	// Finished ones make room, waiting ones never do.
	for i := range MaxBroadcastPlans {
		if err := db.SaveBroadcastPlan(ctx, BroadcastPlan{ID: strconv.Itoa(i), Status: PlanDraft}); err != nil {
			t.Fatalf("plan %d: %v", i, err)
		}
	}
	if err := db.SaveBroadcastPlan(ctx, BroadcastPlan{ID: "extra", Status: PlanDraft}); !errors.Is(err, ErrPlansFull) {
		t.Fatalf("one too many = %v", err)
	}
	if _, err := db.GetBroadcastPlan(ctx, "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the finished plan stayed: %v", err)
	}
}

func TestPausedScheduleIsNotDue(t *testing.T) {
	db := newTestDB(t)
	ctx, now := t.Context(), time.Now().UnixMilli()
	s := GroupSchedule{ScheduleID: "s1", GroupJID: "g@g.us", Action: "open", Kind: "daily", TimeHHMM: "07:00", TimeZone: "Asia/Jakarta", NextRunAt: now - 1000, Status: "pending"}
	if err := db.UpsertGroupSchedule(ctx, s); err != nil {
		t.Fatal(err)
	}
	for _, paused := range []bool{true, false} {
		if err := db.PauseGroupSchedule(ctx, "g@g.us", "s1", paused, now-1000); err != nil {
			t.Fatal(err)
		}
		due, err := db.DueGroupSchedules(ctx, now, 10)
		if err != nil || (len(due) == 0) != paused {
			t.Fatalf("paused %v: due = %+v, %v", paused, due, err)
		}
		if all, err := db.ListAllGroupSchedules(ctx); err != nil || len(all) != 1 || all[0].Paused != paused {
			t.Fatalf("list = %+v, %v", all, err)
		}
	}
	if err := db.PauseGroupSchedule(ctx, "lain@g.us", "s1", true, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another group's schedule = %v", err)
	}
}

func TestHealthSamplesKeepTheWorstOfEachStep(t *testing.T) {
	db := newTestDB(t)
	for _, h := range []HealthSample{{1000, 5, 90, 0, true}, {1500, 9, 80, 3, false}, {2500, 1, 70, 0, true}} {
		if err := db.AddHealthSample(t.Context(), h); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.ListHealthSamples(t.Context(), 0, 1000)
	if want := []HealthSample{{1000, 9, 80, 3, false}, {2000, 1, 70, 0, true}}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("samples = %+v, %v", got, err)
	}
}

func TestGroupChatsCountEachMessageOnce(t *testing.T) {
	db := newTestDB(t)
	seen := time.Now().UnixMilli()
	for range 2 {
		if err := db.FlushGroupMemberStats(t.Context(), []GroupMemberStat{{GroupJID: "a@g.us", MemberJID: "1@lid", MsgCount: 3, LastSeenAt: seen}, {GroupJID: "b@g.us", MemberJID: "1@lid", MsgCount: 5, LastSeenAt: seen}}); err != nil {
			t.Fatal(err)
		}
	}
	groups, days, err := db.ListGroupChats(t.Context(), WIBDay(time.Now()))
	if err != nil || len(groups) != 2 || groups[0].JID != "b@g.us" || groups[0].Runs != 10 || days[WIBDay(time.Now())] != 16 {
		t.Fatalf("groups = %+v, days = %v, %v", groups, days, err)
	}
	hours, n, err := db.ListGroupHours(t.Context(), "a@g.us", WIBDay(time.Now()))
	if err != nil || n != 1 || hours[time.UnixMilli(seen).In(WIB).Hour()] != 6 {
		t.Fatalf("hours = %v over %d days, %v", hours, n, err)
	}
}
