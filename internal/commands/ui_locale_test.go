package commands

import "testing"

func TestUX3Locale(t *testing.T) {
	for in, want := range map[string]string{"1277": "1.277", "793.66%": "793,7%", "684.1M": "684,1 juta", "0": "0", "https://a/1.2": "https://a/1.2", "a_b": "a_b", "-1.20": "-1,2"} {
		if got := uiMetric(in); got != want {
			t.Errorf("metric %q=%q want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"2026-01-07": "7 Januari 2026", "20260107": "7 Januari 2026", "2026-01-07T00:00:00Z": "7 Januari 2026 · 07.00 WIB", "contoh": "contoh"} {
		if got := uiDate(in); got != want {
			t.Errorf("date %q=%q want %q", in, got, want)
		}
	}
}
