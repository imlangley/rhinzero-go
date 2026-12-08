// personal_recurrence.go — bounded recurring-reminder expression parser (W2,
// operator-approved 2026-12-08 tariff card: create series 1 credit, whole
// series' notifications within bounds, <=30 events / 90 days, first bound or the
// user's end wins).
//
// V1 services/personal/reminders.js:20-43 accepted only a single relative
// duration; the Go one-shot parser (personal_time.go) intentionally rejects
// recurrence words. This adds the approved bounded series grammar with no RRULE
// and no generic recurrence: fixed daily 24h / weekly 7*24h WIB spacing, at most
// 30 occurrences or 90 days, whichever comes first. The command route detects
// recurrenceWordRe and calls this; an unmatched/invalid text is the handler's
// UsageError, never a silently truncated series.
package commands

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	seriesMaxCount       = 30
	seriesHorizonDays    = 90
	seriesScheduleMaxLen = 128
)

var (
	// seriesUntilRe / seriesCountRe peel one optional explicit end from the end
	// of the whole expression; both present is rejected.
	seriesUntilRe = regexp.MustCompile(`\s+sampai\s+(\d{4})-(\d{1,2})-(\d{1,2})$`)
	seriesCountRe = regexp.MustCompile(`\s+(\d{1,3})\s+kali$`)

	seriesWeekdayName = map[time.Weekday]string{
		time.Sunday:    "minggu",
		time.Monday:    "senin",
		time.Tuesday:   "selasa",
		time.Wednesday: "rabu",
		time.Thursday:  "kamis",
		time.Friday:    "jumat",
		time.Saturday:  "sabtu",
	}
)

// parsePersonalReminderSeries parses one bounded recurring-reminder expression
// and returns its canonical schedule label plus the due instants (Unix millis).
// ok is true only for a fully valid, bounded series: the first occurrence is at
// least 30s ahead, spacing is fixed daily or weekly WIB, at most 30 occurrences
// or 90 days apply, and at least one occurrence falls in the window.
func parsePersonalReminderSeries(text string, now time.Time) (string, []int64, bool) {
	s := strings.ToLower(strings.Join(strings.Fields(text), " "))

	count := seriesMaxCount
	hasCount := false
	var until time.Time
	hasUntil := false

	if m := seriesUntilRe.FindStringSubmatch(s); m != nil {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		parsed, err := time.ParseInLocation("2006-01-02", fmt.Sprintf("%04d-%02d-%02d", y, mo, d), wibZone)
		if err != nil {
			return "", nil, false
		}
		until = parsed
		hasUntil = true
		s = strings.TrimSpace(s[:len(s)-len(m[0])])
	}
	if m := seriesCountRe.FindStringSubmatch(s); m != nil {
		n, err := strconv.Atoi(m[1])
		if err != nil || n < 1 || n > seriesMaxCount {
			return "", nil, false
		}
		count = n
		hasCount = true
		s = strings.TrimSpace(s[:len(s)-len(m[0])])
	}
	if hasUntil && hasCount {
		return "", nil, false
	}

	var rest string
	switch {
	case strings.HasPrefix(s, "tiap "):
		rest = s[len("tiap "):]
	case strings.HasPrefix(s, "setiap "):
		rest = s[len("setiap "):]
	default:
		return "", nil, false
	}

	freqDays := 0
	label := ""
	clockExpr := ""
	weekday := time.Sunday
	if after, ok := strings.CutPrefix(rest, "hari "); ok {
		freqDays = 1
		label = "tiap hari"
		clockExpr = after
	} else {
		fields := strings.SplitN(rest, " ", 2)
		if len(fields) != 2 {
			return "", nil, false
		}
		wd, ok := weekdayIndex[fields[0]]
		if !ok {
			return "", nil, false
		}
		freqDays = 7
		weekday = wd
		label = "tiap " + seriesWeekdayName[wd]
		clockExpr = fields[1]
	}

	hour, minute, ok := parseClockExpr(clockExpr)
	if !ok {
		return "", nil, false
	}

	base := now.In(wibZone)
	y, mo, d := base.Date()
	first := time.Date(y, mo, d, hour, minute, 0, 0, wibZone)
	if freqDays == 7 {
		delta := (int(weekday) - int(base.Weekday()) + 7) % 7
		first = first.AddDate(0, 0, delta)
	}
	threshold := now.Add(time.Duration(personalMinDelayMS) * time.Millisecond)
	for first.Before(threshold) {
		first = first.AddDate(0, 0, freqDays)
	}

	horizon := now.Add(seriesHorizonDays * 24 * time.Hour)
	untilEnd := until.AddDate(0, 0, 1) // inclusive end day in WIB

	due := make([]int64, 0, count)
	for len(due) < count {
		if first.After(horizon) {
			break
		}
		if hasUntil && !first.Before(untilEnd) {
			break
		}
		due = append(due, first.UnixMilli())
		first = first.AddDate(0, 0, freqDays)
	}
	if len(due) == 0 {
		return "", nil, false
	}

	schedule := fmt.Sprintf("%s %02d:%02d WIB", label, hour, minute)
	if len(schedule) > seriesScheduleMaxLen {
		return "", nil, false
	}
	return schedule, due, true
}
