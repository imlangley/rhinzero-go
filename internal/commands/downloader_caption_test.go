package commands

import "testing"

// TestCaptionBytesUsesBinaryUnits proves the size label matches the 1024-based
// division: KiB/MiB/GiB, never KB/MB/GB. The byte caps themselves are untouched.
func TestCaptionBytesUsesBinaryUnits(t *testing.T) {
	cases := []struct {
		bytes int64
		want  string
	}{
		{0, "0 B"},
		{1024, "1.0 KiB"},
		{1536, "1.5 KiB"},
		{2048, "2.0 KiB"},
		{1 << 20, "1.0 MiB"},
		{100_000_000, "95.4 MiB"},
		{1 << 30, "1.0 GiB"},
	}
	for _, tc := range cases {
		if got := captionBytes(tc.bytes); got != tc.want {
			t.Errorf("captionBytes(%d) = %q, want %q", tc.bytes, got, tc.want)
		}
	}
}
