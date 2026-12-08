package commands

import (
	"strings"
	"testing"
	"time"
)

// TestParsePersonalReminderTime uses one deterministic Tuesday in WIB so weekday
// math, month/leap boundaries and the "past vs roll-over" distinctions are
// pinned without the real clock. 2026-12-08 is a Tuesday.
func TestParsePersonalReminderTime(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, wibZone)
	at := func(y int, mo time.Month, d, h, mi int) time.Time {
		return time.Date(y, mo, d, h, mi, 0, 0, wibZone)
	}

	cases := []struct {
		in   string
		want time.Time
		ok   bool
	}{
		// relative duration (existing forms, anchored + checked)
		{"10 menit", at(2026, 12, 8, 10, 10), true},
		{"2 jam", at(2026, 12, 8, 12, 0), true},
		{"1 jam 30 menit", at(2026, 12, 8, 11, 30), true},
		{"30 detik", now.Add(30 * time.Second), true},
		{"1 hari", at(2026, 12, 9, 10, 0), true},
		{"1 minggu", at(2026, 12, 15, 10, 0), true},
		{"1mo", at(2027, 1, 7, 10, 0), true},
		{"1 bulan", at(2027, 1, 7, 10, 0), true},
		{"1 tahun", at(2027, 12, 8, 10, 0), true},
		{"400 hari", at(2028, 1, 12, 10, 0), true},

		// only the two observed V1 filler wrappers are tolerated
		{"10 menit lagi", at(2026, 12, 8, 10, 10), true},
		{"sekitar 10 menit", at(2026, 12, 8, 10, 10), true},
		{"sekitar 2 jam", at(2026, 12, 8, 12, 0), true},
		{"sekitar 10 menit lagi", at(2026, 12, 8, 10, 10), true},

		// absolute date, optional WIB, case-folded
		{"2026-12-09 19:30", at(2026, 12, 9, 19, 30), true},
		{"2026-12-09 19:30 WIB", at(2026, 12, 9, 19, 30), true},
		{"2026-12-09 19:30 wIb", at(2026, 12, 9, 19, 30), true},
		{"2028-02-29 08:05", at(2028, 2, 29, 8, 5), true}, // leap year
		{"1999-02-29 10:00", time.Time{}, false},          // not a leap year
		{"2027-02-29 08:05", time.Time{}, false},
		{"2026-02-30 08:05", time.Time{}, false},
		{"2026-13-01 08:05", time.Time{}, false},
		{"2026-12-09 24:00", time.Time{}, false},
		{"2026-12-09 19:60", time.Time{}, false},
		{"2026-12-09 19:30 WITA", time.Time{}, false},
		// an explicit past date stays a past time (handler validation decides)
		{"2020-01-01 10:00", at(2020, 1, 1, 10, 0), true},

		// besok
		{"besok 19:30", at(2026, 12, 9, 19, 30), true},
		{"besok jam 07:05", at(2026, 12, 9, 7, 5), true},
		{"Besok 19:30", at(2026, 12, 9, 19, 30), true},
		{"besok jam 8 pagi", at(2026, 12, 9, 8, 0), true},
		{"besok 8 malam", at(2026, 12, 9, 20, 0), true},
		{"besok 25:00", time.Time{}, false},
		{"besok 19:30 bro", time.Time{}, false},

		// hari ini is explicit today (past stays past)
		{"hari ini 19:30", at(2026, 12, 8, 19, 30), true},
		{"Hari Ini Jam 19:30", at(2026, 12, 8, 19, 30), true},
		{"hari ini jam 08:00", at(2026, 12, 8, 8, 0), true},
		{"hari ini jam 10:00", at(2026, 12, 8, 10, 0), true},
		{"hari ini jam 8 pagi", at(2026, 12, 8, 8, 0), true},

		// weekday: next occurrence; same-day future stays today
		{"jumat 19:30", at(2026, 12, 11, 19, 30), true},
		{"jumat jam 19:30", at(2026, 12, 11, 19, 30), true},
		{"Jumat 19:30", at(2026, 12, 11, 19, 30), true},
		{"JUMAT Jam 19:30", at(2026, 12, 11, 19, 30), true},
		{"jumat jam 7 malam", at(2026, 12, 11, 19, 0), true},
		{"jumat jam 7:15 malam", at(2026, 12, 11, 19, 15), true},
		{"jumat 8 pagi", at(2026, 12, 11, 8, 0), true},
		{"sabtu 07:00", at(2026, 12, 12, 7, 0), true},
		{"minggu 08:00", at(2026, 12, 13, 8, 0), true},
		{"senin 08:00", at(2026, 12, 14, 8, 0), true},
		{"rabu 08:00", at(2026, 12, 9, 8, 0), true},
		{"kamis 06:00", at(2026, 12, 10, 6, 0), true},
		{"selasa 19:30", at(2026, 12, 8, 19, 30), true}, // same weekday, future: today
		{"selasa 09:00", at(2026, 12, 15, 9, 0), true},  // same weekday, past: next week
		{"jumat 25:00", time.Time{}, false},

		// bare clock: today if future else next day
		{"19:30", at(2026, 12, 8, 19, 30), true},
		{"jam 19:30", at(2026, 12, 8, 19, 30), true},
		{"08:00", at(2026, 12, 9, 8, 0), true},
		{"10:00", at(2026, 12, 9, 10, 0), true}, // equal to now: next day
		{"24:00", time.Time{}, false},
		{"7:5", time.Time{}, false}, // 24h minutes must be two digits

		// bare daypart clock: 12h labels -> bounded 24h
		{"jam 8 pagi", at(2026, 12, 9, 8, 0), true},
		{"8 pagi", at(2026, 12, 9, 8, 0), true},
		{"8:30 pagi", at(2026, 12, 9, 8, 30), true},
		{"jam 10 pagi", at(2026, 12, 9, 10, 0), true}, // equal to now: next day
		{"jam 11 pagi", at(2026, 12, 8, 11, 0), true},
		{"12 pagi", at(2026, 12, 9, 0, 0), true}, // 12 pagi = 00, past -> next day
		{"12 malam", at(2026, 12, 9, 0, 0), true},
		{"12 siang", at(2026, 12, 8, 12, 0), true},
		{"3 sore", at(2026, 12, 8, 15, 0), true},
		{"6 sore", at(2026, 12, 8, 18, 0), true},
		{"6 malam", at(2026, 12, 8, 18, 0), true},
		{"11 malam", at(2026, 12, 8, 23, 0), true},
		{"8:30 malam", at(2026, 12, 8, 20, 30), true},
		{"jam 8 malam", at(2026, 12, 8, 20, 0), true},

		// daypart boundaries rejected
		{"25 pagi", time.Time{}, false},
		{"0 pagi", time.Time{}, false},
		{"14 pagi", time.Time{}, false},
		{"8 siang", time.Time{}, false},
		{"7 sore", time.Time{}, false},
		{"5 malam", time.Time{}, false},
		{"8", time.Time{}, false},
		{"jam 8", time.Time{}, false},
		{"8:30 pagi extra", time.Time{}, false},

		// malformed / recurrence / unknown leftovers / overflow
		{"", time.Time{}, false},
		{"besok", time.Time{}, false},
		{"jumat", time.Time{}, false},
		{"19:30:00", time.Time{}, false},
		{"2026/12/09 19:30", time.Time{}, false},
		{"10", time.Time{}, false},
		{"nanti", time.Time{}, false},
		{"0 menit", time.Time{}, false},
		{"10 menitan", time.Time{}, false},
		{"kira kira 10 menit", time.Time{}, false},
		{"lagi 10 menit", time.Time{}, false},
		{"sekitar besok 19:30", time.Time{}, false},
		{"10 menit besok", time.Time{}, false},
		{"tiap 10 menit", time.Time{}, false},
		{"setiap 10 menit", time.Time{}, false},
		{"setiap hari 10:00", time.Time{}, false},
		{"10 menit tiap hari", time.Time{}, false},
		{"999999999999999999999999 menit", time.Time{}, false},
		{strings.Repeat("9", 30) + " jam", time.Time{}, false},
	}

	for _, tc := range cases {
		got, ok := parsePersonalReminderTime(tc.in, now)
		if ok != tc.ok {
			t.Fatalf("parsePersonalReminderTime(%q) ok=%v, want %v", tc.in, ok, tc.ok)
		}
		if ok && !got.Equal(tc.want) {
			t.Fatalf("parsePersonalReminderTime(%q) = %s, want %s", tc.in, got, tc.want)
		}
	}
}
