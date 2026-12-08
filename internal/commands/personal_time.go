// personal_time.go — bounded one-shot reminder time parser (W2 absolute
// improvement over V1 services/personal/reminders.js:20-43, which only accepted
// a relative duration string).
//
// parsePersonalReminderTime accepts the existing relative forms plus a strict,
// anchored set of one-shot absolute forms in Asia/Jakarta (fixed +7, no IANA
// tzdata dependency): 24-hour "HH:mm" and bounded 12-hour daypart clocks
// (pagi/siang/sore/malam). Recurrence words, trailing garbage and explicitly
// invalid dates/times are rejected rather than guessed, normalized or
// reinterpreted as a relative duration. Only the two observed V1 relative
// filler wrappers ("sekitar X", "X lagi") are tolerated; arbitrary filler is
// not. The handler still owns the 30s..365d window; this parser never
// reinterprets a past dated time as "soon".
package commands

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	// recurrenceWordRe refuses open-ended recurrence: a one-shot reminder must
	// never be silently read out of "tiap/setiap ...".
	recurrenceWordRe = regexp.MustCompile(`(?i)\b(?:tiap|setiap)\b`)

	// absoluteDateRe is "YYYY-MM-DD HH:mm" with an optional literal WIB.
	absoluteDateRe = regexp.MustCompile(`^(\d{4})-(\d{1,2})-(\d{1,2})\s+(\d{1,2}):(\d{2})(?:\s+wib)?$`)

	// Date qualifiers keep only the clock tail; the tail is parsed by the shared
	// parseClockExpr, never by one broad alternation.
	besokPrefixRe   = regexp.MustCompile(`^besok\s+(.+)$`)
	hariIniPrefixRe = regexp.MustCompile(`^hari\s+ini\s+(.+)$`)
	weekdayPrefixRe = regexp.MustCompile(`^(senin|selasa|rabu|kamis|jumat|sabtu|minggu)\s+(.+)$`)

	// hm24Re is the 24-hour clock and always requires minutes, so a bare number
	// is never an ambiguous hour. h12Re is the daypart clock with optional
	// minutes.
	hm24Re = regexp.MustCompile(`^(\d{1,2}):(\d{2})$`)
	h12Re  = regexp.MustCompile(`^(\d{1,2})(?::(\d{2}))?\s+(pagi|siang|sore|malam)$`)

	// relativePairRe mirrors personalDurationUnits, longest alternatives first so
	// a strict anchored tiling cannot stop on "minute" inside "minutes".
	relativePairRe = regexp.MustCompile(`(?i)(\d+)\s*(seconds|second|minutes|minute|hours|hour|days|day|weeks|week|years|year|detik|menit|minggu|bulan|tahun|month|jam|hari|mo|s|m|h|d|w|y)`)
)

// weekdayIndex maps the Indonesian weekday word to time.Weekday.
var weekdayIndex = map[string]time.Weekday{
	"minggu": time.Sunday,
	"senin":  time.Monday,
	"selasa": time.Tuesday,
	"rabu":   time.Wednesday,
	"kamis":  time.Thursday,
	"jumat":  time.Friday,
	"sabtu":  time.Saturday,
}

// parsePersonalReminderTime resolves a reminder time from one duration/time
// text. Absolute/date forms resolve to minute precision (seconds zero); a
// relative duration keeps its exact resolution, so "30 detik" is 30s ahead. It
// returns ok=false for any text that is not an accepted one-shot form. A
// resolved past time is returned as-is (ok=true); the caller's 30s..365d
// validation decides, so a past dated reminder is never reinterpreted as a
// near-future relative one. The expression is case-folded once, so "WIB",
// "Besok"/"Jumat" and their lowercase forms are equivalent.
func parsePersonalReminderTime(text string, now time.Time) (time.Time, bool) {
	s := strings.ToLower(strings.Join(strings.Fields(text), " "))
	if s == "" || recurrenceWordRe.MatchString(s) {
		return time.Time{}, false
	}
	if m := absoluteDateRe.FindStringSubmatch(s); m != nil {
		return parseAbsoluteDate(m)
	}
	if m := besokPrefixRe.FindStringSubmatch(s); m != nil {
		hour, minute, ok := parseClockExpr(m[1])
		if !ok {
			return time.Time{}, false
		}
		base := now.In(wibZone)
		y, mo, d := base.Date()
		return time.Date(y, mo, d+1, hour, minute, 0, 0, wibZone), true
	}
	if m := hariIniPrefixRe.FindStringSubmatch(s); m != nil {
		hour, minute, ok := parseClockExpr(m[1])
		if !ok {
			return time.Time{}, false
		}
		base := now.In(wibZone)
		y, mo, d := base.Date()
		return time.Date(y, mo, d, hour, minute, 0, 0, wibZone), true
	}
	if m := weekdayPrefixRe.FindStringSubmatch(s); m != nil {
		return parseWeekday(m[1], m[2], now)
	}
	if hour, minute, ok := parseClockExpr(s); ok {
		base := now.In(wibZone)
		y, mo, d := base.Date()
		due := time.Date(y, mo, d, hour, minute, 0, 0, wibZone)
		if !due.After(now) {
			due = due.AddDate(0, 0, 1)
		}
		return due, true
	}
	if ms, ok := parseRelativeDurationMS(trimRelativeWrappers(s)); ok {
		if ms > math.MaxInt64/int64(time.Millisecond) {
			return time.Time{}, false
		}
		return now.Add(time.Duration(ms) * time.Millisecond), true
	}
	return time.Time{}, false
}

// trimRelativeWrappers removes only the two observed V1 relative filler
// wrappers ("sekitar X", "X lagi") before a relative duration is parsed. It is
// deliberately not a general filler stripper: any other unknown word still
// fails the anchored tiling.
func trimRelativeWrappers(s string) string {
	if rest, ok := strings.CutPrefix(s, "sekitar "); ok {
		s = strings.TrimSpace(rest)
	}
	if rest, ok := strings.CutSuffix(s, " lagi"); ok {
		s = strings.TrimSpace(rest)
	}
	return s
}

// parseClockExpr parses one clock expression: 24-hour "HH:mm" (minutes required)
// or a 12-hour daypart "H[:mm] pagi|siang|sore|malam", with an optional leading
// literal "jam".
func parseClockExpr(expr string) (int, int, bool) {
	expr = strings.TrimSpace(expr)
	if rest, ok := strings.CutPrefix(expr, "jam "); ok {
		expr = strings.TrimSpace(rest)
	}
	if m := hm24Re.FindStringSubmatch(expr); m != nil {
		return parseClock(m[1], m[2])
	}
	if m := h12Re.FindStringSubmatch(expr); m != nil {
		return parseClock12(m[1], m[2], m[3])
	}
	return 0, 0, false
}

// parseClock12 converts a bounded 12-hour daypart clock to 24-hour. The accepted
// label range per daypart is explicit; any other hour is rejected.
//
//	pagi  1..12  (12 pagi  = 00)
//	siang 12,1..3; sore 3..6; malam 12,6..11  (12 malam = 00)
func parseClock12(hourText, minuteText, daypart string) (int, int, bool) {
	h, err := strconv.ParseInt(hourText, 10, 32)
	if err != nil {
		return 0, 0, false
	}
	minute := int64(0)
	if minuteText != "" {
		minute, err = strconv.ParseInt(minuteText, 10, 32)
		if err != nil {
			return 0, 0, false
		}
	}
	if h < 1 || h > 12 || minute < 0 || minute > 59 {
		return 0, 0, false
	}
	switch daypart {
	case "pagi":
		if h == 12 {
			h = 0
		}
	case "siang":
		if h != 12 && h > 3 {
			return 0, 0, false
		}
		if h != 12 {
			h += 12
		}
	case "sore":
		if h < 3 || h > 6 {
			return 0, 0, false
		}
		h += 12
	case "malam":
		if h != 12 && h < 6 {
			return 0, 0, false
		}
		if h == 12 {
			h = 0
		} else {
			h += 12
		}
	default:
		return 0, 0, false
	}
	return int(h), int(minute), true
}

func parseAbsoluteDate(m []string) (time.Time, bool) {
	year, err1 := strconv.ParseInt(m[1], 10, 32)
	month, err2 := strconv.ParseInt(m[2], 10, 32)
	day, err3 := strconv.ParseInt(m[3], 10, 32)
	hour, minute, ok := parseClock(m[4], m[5])
	if err1 != nil || err2 != nil || err3 != nil || !ok {
		return time.Time{}, false
	}
	if !validCivilDate(int(year), int(month), int(day)) {
		return time.Time{}, false
	}
	return time.Date(int(year), time.Month(month), int(day), hour, minute, 0, 0, wibZone), true
}

func parseWeekday(weekday, tail string, now time.Time) (time.Time, bool) {
	target, ok := weekdayIndex[weekday]
	if !ok {
		return time.Time{}, false
	}
	hour, minute, ok := parseClockExpr(tail)
	if !ok {
		return time.Time{}, false
	}
	base := now.In(wibZone)
	y, mo, d := base.Date()
	due := time.Date(y, mo, d, hour, minute, 0, 0, wibZone)
	delta := (int(target) - int(base.Weekday()) + 7) % 7
	if delta == 0 && !due.After(now) {
		delta = 7
	}
	return due.AddDate(0, 0, delta), true
}

// parseClock parses and range-checks a 24-hour HH:MM.
func parseClock(hourText, minuteText string) (int, int, bool) {
	hour, err := strconv.ParseInt(hourText, 10, 32)
	if err != nil {
		return 0, 0, false
	}
	minute, err := strconv.ParseInt(minuteText, 10, 32)
	if err != nil {
		return 0, 0, false
	}
	if hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, 0, false
	}
	return int(hour), int(minute), true
}

// validCivilDate rejects an impossible calendar date instead of letting
// time.Date roll 2026-02-30 into March.
func validCivilDate(year, month, day int) bool {
	if month < 1 || month > 12 || day < 1 {
		return false
	}
	days := 31
	switch month {
	case 4, 6, 9, 11:
		days = 30
	case 2:
		days = 28
		if year%4 == 0 && (year%100 != 0 || year%400 == 0) {
			days = 29
		}
	}
	return day <= days
}

// parseRelativeDurationMS sums anchored "<number><unit>" pairs with checked
// multiplication and addition, so a huge string is rejected instead of wrapping.
func parseRelativeDurationMS(s string) (int64, bool) {
	locs := relativePairRe.FindAllStringSubmatchIndex(s, -1)
	if len(locs) == 0 {
		return 0, false
	}
	var total int64
	pos := 0
	for _, loc := range locs {
		if strings.TrimSpace(s[pos:loc[0]]) != "" {
			return 0, false
		}
		value, err := strconv.ParseInt(s[loc[2]:loc[3]], 10, 64)
		if err != nil {
			return 0, false
		}
		unitMS, ok := personalDurationUnits[strings.ToLower(s[loc[4]:loc[5]])]
		if !ok || unitMS <= 0 {
			return 0, false
		}
		if value > math.MaxInt64/unitMS {
			return 0, false
		}
		prod := value * unitMS
		if prod > math.MaxInt64-total {
			return 0, false
		}
		total += prod
		pos = loc[1]
	}
	if strings.TrimSpace(s[pos:]) != "" || total <= 0 {
		return 0, false
	}
	return total, true
}
