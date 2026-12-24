package app

import "testing"

// Saving needs no magic word; only an explicit "don't save" stops it.
func TestMemoryAllowedUnlessRefused(t *testing.T) {
	for _, yes := range []string{"id ff gue 123456789012", "gue ga suka pedas", "cekin ig gue rhin_contoh dong?", "lupain ig gue"} {
		if !memoryAllowed(yes) {
			t.Errorf("%q should allow saving", yes)
		}
	}
	for _, no := range []string{"", "jangan simpan ig ini", "gausah diinget ya", "jgn di catat", "don't remember this", "ga usah disimpen"} {
		if memoryAllowed(no) {
			t.Errorf("%q must not allow saving", no)
		}
	}
}
