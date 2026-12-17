package credits

import "testing"

// BenchmarkRhinAPIPerfCommandCost exercises the real static CommandCost lookup
// for every RhinAPI tariff added in b169898 (53 canonical action routes plus
// aliases and the free picker route). It includes no unknown/default fallback.
func BenchmarkRhinAPIPerfCommandCost(b *testing.B) {
	cases := []struct {
		name     string
		cmd      string
		wantCost int
		category string
	}{
		{"rhinapi_pick", "rhinapi_pick", 0, "status"},
		{"jawab", "jawab", 0, "status"},
		{"batalkuis", "batalkuis", 0, "status"},
		{"kuis", "kuis", 1, "utility"},
		{"mlbbapi", "mlbbapi", 1, "utility"},
		{"gameapi", "gameapi", 1, "utility"},
		{"carigambar", "carigambar", 2, "media"},
		{"stalk", "stalk", 2, "utility"},
		{"cari", "cari", 1, "utility"},
		{"carivideo", "carivideo", 3, "download"},
		{"kbbi", "kbbi", 1, "utility"},
		{"apianime", "apianime", 1, "utility"},
		{"apikomik", "apikomik", 1, "utility"},
		{"apifilm", "apifilm", 1, "utility"},
		{"apidrama", "apidrama", 1, "utility"},
		{"cuaca", "cuaca", 1, "utility"},
		{"gempa", "gempa", 1, "utility"},
		{"libur", "libur", 1, "utility"},
		{"krl", "krl", 1, "utility"},
		{"tv", "tv", 1, "utility"},
		{"berita", "berita", 1, "utility"},
		{"news", "news", 1, "utility"},
		{"shalat", "shalat", 1, "utility"},
		{"quran", "quran", 1, "utility"},
		{"hadis", "hadis", 1, "utility"},
		{"kitab", "kitab", 1, "utility"},
		{"alkitab", "alkitab", 1, "utility"},
		{"islami", "islami", 1, "utility"},
		{"islamic", "islamic", 1, "utility"},
		{"lokasi", "lokasi", 1, "utility"},
		{"bola", "bola", 1, "utility"},
		{"kripto", "kripto", 1, "utility"},
		{"primbon", "primbon", 1, "utility"},
		{"radio", "radio", 1, "utility"},
		{"random", "random", 1, "utility"},
		{"qr", "qr", 1, "utility"},
		{"whois", "whois", 1, "utility"},
		{"aksara", "aksara", 1, "utility"},
		{"ocr", "ocr", 5, "media"},
		{"deskripsikan", "deskripsikan", 5, "media"},
		{"terjemahkan", "terjemahkan", 5, "media"},
		{"translate", "translate", 5, "media"},
		{"deteksaiteks", "deteksaiteks", 5, "media"},
		{"subtitleyt", "subtitleyt", 5, "media"},
		{"colorize", "colorize", 8, "media"},
		{"unblur", "unblur", 8, "media"},
		{"clay", "clay", 8, "media"},
		{"zombie", "zombie", 8, "media"},
		{"baby", "baby", 8, "media"},
		{"editfilter", "editfilter", 8, "media"},
		{"kompresvideo", "kompresvideo", 15, "media"},
		{"canvas", "canvas", 2, "media"},
		{"igqc", "igqc", 2, "media"},
		{"ttqc", "ttqc", 2, "media"},
		{"textpro", "textpro", 2, "media"},
		{"photooxy", "photooxy", 2, "media"},
		{"ephoto360", "ephoto360", 2, "media"},
		{"threadsdl", "threadsdl", 3, "download"},
		{"threaddl", "threaddl", 3, "download"},
	}
	if len(cases) != 59 {
		b.Fatalf("tariff case count=%d, want 59", len(cases))
	}
	for _, tc := range cases {
		tc := tc
		b.Run(tc.name, func(b *testing.B) {
			if tc.wantCost == 0 {
				if _, ok := zeroCostCommands[tc.cmd]; !ok {
					b.Fatalf("%s is not explicitly mapped in zeroCostCommands", tc.cmd)
				}
			} else if _, ok := commandCosts[tc.cmd]; !ok {
				b.Fatalf("%s is not explicitly mapped in commandCosts", tc.cmd)
			}
			pre := CommandCost(tc.cmd)
			if pre.Cost != tc.wantCost || pre.Category != tc.category ||
				pre.ExemptReadOnly != (tc.wantCost == 0) {
				b.Fatalf("CommandCost(%q) = %+v, want cost=%d category=%q", tc.cmd, pre, tc.wantCost, tc.category)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				spec := CommandCost(tc.cmd)
				if spec.Cost != tc.wantCost || spec.Category != tc.category ||
					spec.ExemptReadOnly != (tc.wantCost == 0) {
					b.Fatalf("CommandCost(%q) = %+v, want cost=%d category=%q", tc.cmd, spec, tc.wantCost, tc.category)
				}
			}
		})
	}
}
