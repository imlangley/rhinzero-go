package commands

import (
	"testing"
	"time"
)

func TestTimesHaveOneLook(t *testing.T) {
	if got := DateWIB(time.Date(2026, 12, 24, 3, 5, 0, 0, time.UTC).UnixMilli()); got != "24 Desember 2026 · 10.05 WIB" {
		t.Errorf("DateWIB = %q", got)
	}
	for seconds, want := range map[int64]string{0: "0:00", 90: "1:30", 3661: "1:01:01", -1: "0:00"} {
		if got := uiClock(seconds); got != want {
			t.Errorf("uiClock(%d) = %q, want %q", seconds, got, want)
		}
	}
	if got := rhinapiProfileDuration("90061s"); got != "1 hari 1 jam 1 menit 1 detik" {
		t.Errorf("profile duration = %q", got)
	}
	// 3 April or 4 March: the source does not say, so neither do we.
	if got := uiDate("03/04/2026"); got != "03/04/2026" {
		t.Errorf("ambiguous date = %q", got)
	}
	if got := uiDate("10/16/2025"); got != "16 Oktober 2025" {
		t.Errorf("month-first date = %q", got)
	}
}
