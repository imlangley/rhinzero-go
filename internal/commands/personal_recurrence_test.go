package commands

import (
	"testing"
	"time"
)

func recurAt(y int, mo time.Month, d, h, mi int) time.Time {
	return time.Date(y, mo, d, h, mi, 0, 0, wibZone)
}

func recurMS(ts ...time.Time) []int64 {
	out := make([]int64, len(ts))
	for i, t := range ts {
		out[i] = t.UnixMilli()
	}
	return out
}

func equalInt64(t *testing.T, got, want []int64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("due len=%d, want %d (%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("due[%d]=%d, want %d", i, got[i], want[i])
		}
	}
}

// TestParsePersonalReminderSeriesFull pins exact due instants for short series
// with an explicit end. now is a fixed Tuesday 2026-12-08 10:00 WIB.
func TestParsePersonalReminderSeriesFull(t *testing.T) {
	now := recurAt(2026, time.December, 8, 10, 0)
	cases := []struct {
		in       string
		schedule string
		due      []int64
	}{
		{"tiap hari 8 pagi 3 kali", "tiap hari 08:00 WIB",
			recurMS(recurAt(2026, 12, 9, 8, 0), recurAt(2026, 12, 10, 8, 0), recurAt(2026, 12, 11, 8, 0))},
		{"tiap hari 8 pagi sampai 2026-12-11", "tiap hari 08:00 WIB",
			recurMS(recurAt(2026, 12, 9, 8, 0), recurAt(2026, 12, 10, 8, 0), recurAt(2026, 12, 11, 8, 0))},
		{"tiap jumat 19:30 2 kali", "tiap jumat 19:30 WIB",
			recurMS(recurAt(2026, 12, 11, 19, 30), recurAt(2026, 12, 18, 19, 30))},
		{"tiap senin 07:00 sampai 2026-12-21", "tiap senin 07:00 WIB",
			recurMS(recurAt(2026, 12, 14, 7, 0), recurAt(2026, 12, 21, 7, 0))},
		{"tiap minggu jam 10 pagi 2 kali", "tiap minggu 10:00 WIB",
			recurMS(recurAt(2026, 12, 13, 10, 0), recurAt(2026, 12, 20, 10, 0))},
		{"setiap selasa 06:00 2 kali", "tiap selasa 06:00 WIB",
			recurMS(recurAt(2026, 12, 15, 6, 0), recurAt(2026, 12, 22, 6, 0))},
	}
	for _, tc := range cases {
		schedule, due, ok := parsePersonalReminderSeries(tc.in, now)
		if !ok {
			t.Fatalf("parsePersonalReminderSeries(%q) ok=false", tc.in)
		}
		if schedule != tc.schedule {
			t.Fatalf("parsePersonalReminderSeries(%q) schedule=%q, want %q", tc.in, schedule, tc.schedule)
		}
		equalInt64(t, due, tc.due)
	}
}

// TestParsePersonalReminderSeriesBounds pins the 30-event / 90-day caps (first
// bound wins), the min-delay first-occurrence roll and case folding, asserting
// length, first and last and strict ascent instead of listing 30 instants.
func TestParsePersonalReminderSeriesBounds(t *testing.T) {
	cases := []struct {
		name     string
		in       string
		now      time.Time
		schedule string
		length   int
		first    time.Time
		last     time.Time
	}{
		{"daily default 30", "tiap hari jam 8 pagi", recurAt(2026, 12, 8, 10, 0),
			"tiap hari 08:00 WIB", 30, recurAt(2026, 12, 9, 8, 0), recurAt(2027, 1, 7, 8, 0)},
		{"weekly default 90d", "tiap jumat 19:30", recurAt(2026, 12, 8, 10, 0),
			"tiap jumat 19:30 WIB", 13, recurAt(2026, 12, 11, 19, 30), recurAt(2027, 3, 5, 19, 30)},
		{"daily until beyond horizon caps at 30", "tiap hari 8 pagi sampai 2028-02-29", recurAt(2026, 12, 8, 10, 0),
			"tiap hari 08:00 WIB", 30, recurAt(2026, 12, 9, 8, 0), recurAt(2027, 1, 7, 8, 0)},
		{"weekly until beyond horizon caps at 90d", "tiap jumat 19:30 sampai 2028-02-29", recurAt(2026, 12, 8, 10, 0),
			"tiap jumat 19:30 WIB", 13, recurAt(2026, 12, 11, 19, 30), recurAt(2027, 3, 5, 19, 30)},
		{"explicit 30", "tiap hari 8 pagi 30 kali", recurAt(2026, 12, 8, 10, 0),
			"tiap hari 08:00 WIB", 30, recurAt(2026, 12, 9, 8, 0), recurAt(2027, 1, 7, 8, 0)},
		{"first same day future", "tiap hari 19:30", recurAt(2026, 12, 8, 19, 0),
			"tiap hari 19:30 WIB", 30, recurAt(2026, 12, 8, 19, 30), recurAt(2027, 1, 6, 19, 30)},
		{"first inside min-delay rolls", "tiap hari 08:00", time.Date(2026, 12, 8, 7, 59, 45, 0, wibZone),
			"tiap hari 08:00 WIB", 30, recurAt(2026, 12, 9, 8, 0), recurAt(2027, 1, 7, 8, 0)},
		{"case folded", "Tiap Hari Jam 8 Pagi", recurAt(2026, 12, 8, 10, 0),
			"tiap hari 08:00 WIB", 30, recurAt(2026, 12, 9, 8, 0), recurAt(2027, 1, 7, 8, 0)},
		{"24h clock", "tiap hari 07:00", recurAt(2026, 12, 8, 10, 0),
			"tiap hari 07:00 WIB", 30, recurAt(2026, 12, 9, 7, 0), recurAt(2027, 1, 7, 7, 0)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			schedule, due, ok := parsePersonalReminderSeries(tc.in, tc.now)
			if !ok {
				t.Fatalf("ok=false for %q", tc.in)
			}
			if schedule != tc.schedule {
				t.Fatalf("schedule=%q, want %q", schedule, tc.schedule)
			}
			if len(due) != tc.length {
				t.Fatalf("len=%d, want %d", len(due), tc.length)
			}
			if due[0] != tc.first.UnixMilli() || due[len(due)-1] != tc.last.UnixMilli() {
				t.Fatalf("first/last=%d/%d, want %d/%d", due[0], due[len(due)-1], tc.first.UnixMilli(), tc.last.UnixMilli())
			}
			for i := 1; i < len(due); i++ {
				if due[i] <= due[i-1] {
					t.Fatalf("not strictly ascending at %d: %v", i, due)
				}
			}
			if len(due) > seriesMaxCount {
				t.Fatalf("len=%d exceeds cap %d", len(due), seriesMaxCount)
			}
		})
	}
}

// TestParsePersonalReminderSeriesRejects: only a fully valid bounded series is
// accepted; recurrence words alone, garbage, both ends, an over-cap count, an
// invalid/empty window and duplicate prefixes all fail.
func TestParsePersonalReminderSeriesRejects(t *testing.T) {
	now := recurAt(2026, 12, 8, 10, 0)
	for _, in := range []string{
		"10 menit",
		"besok jam 8 pagi",
		"tiap",
		"tiap 8 pagi",
		"tiap jam 8 pagi",
		"tiap bekerja hari 8 pagi",
		"tiap hari",
		"tiap hari bro",
		"tiap hari 8 pagi bro",
		"tiap hari 25:00",
		"tiap tiap hari 8 pagi",
		"setiap tiap hari 8 pagi",
		"tiap setiap hari 8 pagi",
		"tiap hari 8 pagi 0 kali",
		"tiap hari 8 pagi 31 kali",
		"tiap hari 8 pagi 999 kali",
		"tiap hari 8 pagi -5 kali",
		"tiap hari 8 pagi 3 kali sampai 2027-01-01",
		"tiap hari 8 pagi sampai 2027-02-29",
		"tiap hari 8 pagi sampai 2026-12-08",
	} {
		if schedule, due, ok := parsePersonalReminderSeries(in, now); ok {
			t.Fatalf("parsePersonalReminderSeries(%q) ok=true schedule=%q due=%d", in, schedule, len(due))
		}
	}
}
