package ai

import "testing"

// TestLooksLikeDraftOnlyRequestSharedNegations: one predicate covers every
// non-persistence phrase the native checklist tool already honored, so the
// bridged personal actions cannot persist against an explicit prohibition.
func TestLooksLikeDraftOnlyRequestSharedNegations(t *testing.T) {
	draft := []string{
		"bikin checklist belanja, jangan disimpan dulu",
		"bikin checklist belanja, jangan simpan",
		"bikin checklist belanja, jangan simpen",
		"bikin checklist belanja, jangan save",
		"bikin checklist belanja, tidak disimpan",
		"bikin checklist belanja, ga disimpan",
		"bikin checklist belanja, gak disimpan",
		"bikin checklist belanja, ga usah simpan",
		"bikin checklist belanja, gak usah simpan",
		"ingetin minum obat 10 menit lagi, jangan disimpan",
		"bikinin list bahannya biar gua lihat",
		"buat aku lihat aja daftarnya",
		"cuma tampil aja",
		"preview dong",
	}
	for _, text := range draft {
		if !LooksLikeDraftOnlyRequest(text) {
			t.Errorf("LooksLikeDraftOnlyRequest(%q) = false, want true", text)
		}
	}

	persist := []string{
		"",
		"simpan checklist belanja: beras, telur",
		"bikin checklist belanja buat dicentang nanti",
		"ingetin minum obat 10 menit lagi",
	}
	for _, text := range persist {
		if LooksLikeDraftOnlyRequest(text) {
			t.Errorf("LooksLikeDraftOnlyRequest(%q) = true, want false", text)
		}
	}
}
