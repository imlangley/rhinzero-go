package ffmpeg

import (
	"slices"
	"testing"
)

func TestParseHEVCTiming(t *testing.T) {
	trace := "" +
		"[trace_headers @ 0x1] 157 vps_timing_info_present_flag 1 = 1\r\n" +
		"[trace_headers @ 0x1] 158 vps_num_units_in_tick 00000000000000000000000000000001 = 1\r\n" +
		"[trace_headers @ 0x1] 190 vps_time_scale 00000000000000000000000000111100 = 60\r\n" +
		"[trace_headers @ 0x1] 237 vui_timing_info_present_flag 1 = 1\r\n" +
		"[trace_headers @ 0x1] 238 vui_num_units_in_tick 00000000000000000000000000000001 = 1\r\n" +
		"[trace_headers @ 0x1] 270 vui_time_scale 00000000000000000000000000111100 = 60\r\n"
	timing := parseHEVCTiming(trace)
	if timing.vpsNum != 1 || timing.vpsScale != 60 || timing.vuiNum != 1 || timing.vuiScale != 60 {
		t.Fatalf("timing = %+v", timing)
	}
	fps, ok := timing.fps()
	if !ok || fps != 60 {
		t.Fatalf("fps = %v ok=%v, want 60", fps, ok)
	}
}

func TestParseHEVCTimingFallsBackToVPS(t *testing.T) {
	timing := parseHEVCTiming("[x] 158 vps_num_units_in_tick 1 = 1\n[x] 190 vps_time_scale 1 = 30\n")
	fps, ok := timing.fps()
	if !ok || fps != 30 {
		t.Fatalf("fps = %v ok=%v, want 30", fps, ok)
	}
}

func TestParseHEVCTimingAbsent(t *testing.T) {
	if _, ok := parseHEVCTiming("no timing fields here").fps(); ok {
		t.Fatal("absent timing reported a frame rate")
	}
}

func TestParseFrameRate(t *testing.T) {
	cases := []struct {
		in   string
		want float64
		ok   bool
	}{
		{"60/1", 60, true},
		{"30000/1001", 30000.0 / 1001.0, true},
		{"0/0", 0, false},
		{"-1/1", 0, false},
		{"60", 0, false},
		{"", 0, false},
	}
	for _, tc := range cases {
		got, ok := parseFrameRate(tc.in)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Fatalf("parseFrameRate(%q) = %v,%v want %v,%v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestFrameRatesClose(t *testing.T) {
	if !frameRatesClose(60, 60) {
		t.Fatal("identical rates not close")
	}
	if !frameRatesClose(30000.0/1001.0, 29.97) {
		t.Fatal("NTSC 29.97 forms not close")
	}
	if frameRatesClose(60, 30) {
		t.Fatal("60 and 30 treated as close")
	}
	if frameRatesClose(0, 30) || frameRatesClose(30, 0) {
		t.Fatal("zero rate treated as close")
	}
}

func TestHEVCTimingArgs(t *testing.T) {
	want := []string{"-bsf:v", "hevc_metadata=tick_rate=60/1"}
	if got := hevcTimingArgs("60/1"); !slices.Equal(got, want) {
		t.Fatalf("args = %v, want %v", got, want)
	}
}

func TestFirstValidFrameRate(t *testing.T) {
	if got := firstValidFrameRate("0/0", "30/1"); got != "30/1" {
		t.Fatalf("fallback = %q", got)
	}
	if got := firstValidFrameRate("60/1", "30/1"); got != "" {
		t.Fatalf("VFR disagreement = %q, want empty", got)
	}
	if got := firstValidFrameRate("", ""); got != "" {
		t.Fatalf("empty = %q", got)
	}
}
