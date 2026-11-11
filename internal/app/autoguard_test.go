package app

import (
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
)

// TestAIMatchedReason is the v1 privateAutoAiGuard.test.js table, ported.
func TestAIMatchedReason(t *testing.T) {
	g := &fallbackAIGuard
	cases := []struct {
		name string
		text string
		want string
	}{
		{"code context + numeric", "kode OTP 483920 jangan bagikan", "verification_code"},
		{"tricky phrase with digits", "kode nada kuno 483920 jam 2.30 pagi", "verification_code"},
		{"plain chat", "halo bikin gambar naga", ""},
		{"digits without code context", "umur gw 25 tahun", ""},
		{"code word without digits", "kode apa maksudnya", ""},
		{"fullwidth digits normalized", "kode otp ４８３９", "verification_code"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := aiGuardMatchedReason(g, normalizeAIGuardText(tc.text)); got != tc.want {
				t.Errorf("reason(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}
}

// TestAIMatchedReasonMachineSignal: transactional wording skips only when the
// machine signal is present (v1 requires_machine_signal semantics).
func TestAIMatchedReasonMachineSignal(t *testing.T) {
	g := &config.AIGuardConfig{
		Enabled: true,
		Categories: []config.AIGuardCategoryConfig{
			{
				Reason: "transactional",
				KeywordGroups: [][]string{
					{"transaksi", "pembayaran"},
					{"berhasil", "gagal"},
				},
				RequiresMachineSignal: true,
			},
		},
	}
	// Machine wording ("telah") → skip.
	if got := aiGuardMatchedReason(g, normalizeAIGuardText("transaksi anda telah berhasil")); got != "transactional" {
		t.Errorf("machine transactional: got %q, want transactional", got)
	}
	// Human recount ("gw barusan transfer berhasil") → no machine signal → no skip.
	if got := aiGuardMatchedReason(g, normalizeAIGuardText("transaksi gw tadi gagal mulu")); got != "" {
		t.Errorf("human transactional: got %q, want no match", got)
	}
}

// TestResolveAutoAIGuardBypasses: owner bypass is upstream of the guard by
// design (v1 isOwner → skip:false); here verify guard integration only.
func TestResolveAutoAIGuardSkipsOTP(t *testing.T) {
	a := &App{}
	otp := "KODE OTP 483920 jangan bagikan"
	if reason := a.autoAIGuardReason(otp); reason == "" {
		t.Error("OTP message must be guarded (fallback config)")
	}
	if reason := a.autoAIGuardReason("pagi bot, makan udah?"); reason != "" {
		t.Errorf("normal chat guarded as %q", reason)
	}
}
