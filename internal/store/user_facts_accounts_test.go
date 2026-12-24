package store

import "testing"

// Social handles and game IDs are kept; contact and secret data never are.
func TestAccountFactsKeptSecretsRejected(t *testing.T) {
	for _, keep := range [][2]string{
		{"ig", "@contoh.akun"}, {"tiktok", "contohakun"}, {"pinterest", "contohakun"},
		{"id_mlbb", "1234567890 (12345)"}, {"id_ff", "123456789012"}, {"uid_genshin", "800000001"},
		{"discord", "123456789012345678"},
	} {
		if isSensitiveUserFact(keep[0], keep[1]) {
			t.Errorf("%s=%q rejected", keep[0], keep[1])
		}
	}
	for _, drop := range [][2]string{
		{"ig", "081234567890"}, {"id_ml", "0812 3456 7890"}, {"tiktok", "+62 812-3456-7890"},
		{"nomor", "123456789012"}, {"akun_bank", "1234567890"}, {"pin_ml", "123456"},
		{"password_ig", "rahasia123"}, {"ig", "nama@example.invalid"}, {"hp", "1234567"}, {"ig", "+1 415 555 0100"},
	} {
		if !isSensitiveUserFact(drop[0], drop[1]) {
			t.Errorf("%s=%q accepted", drop[0], drop[1])
		}
	}
}
