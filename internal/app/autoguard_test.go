package app

import (
	"sync"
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

// TestResolveAutoAIGuardSkipsOTP: owner bypass is upstream of the guard by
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

// TestAIGuardNumericBoundaries ports v1's NUMERIC_CODE_PATTERN edge behavior:
// only a 4..8 digit run is a code; a 9+ contiguous run (phone number) is not.
func TestAIGuardNumericBoundaries(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"kode 123", false},            // 3 digits
		{"kode 1234", true},            // 4 digits (lower bound)
		{"kode 12345678", true},        // 8 digits (upper bound)
		{"kode 123456789", false},      // 9 contiguous digits — phone-like
		{"kode 1234567890", false},     // 10 contiguous digits
		{"kode 1234 5678", true},       // spaced run, valid boundary
		{"kode 123-456", true},         // dashed run
		{"nomor 6281234567890", false}, // phone in text, not a code
		{"otp 12 34 56 78 90", true},   // spaced, separator after 4..8
		{"kode 123456789 0", false},    // 9-run then orphan digit: no boundary
		{"kode 12345678 9", true},      // 8-run followed by separator
	}
	for _, tc := range cases {
		if got := aiGuardHasNumericCode(tc.text); got != tc.want {
			t.Errorf("aiGuardHasNumericCode(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

// TestAIGuardUppercaseAndNormalization: the keyword matcher is
// case-insensitive (v1 /i) and collapses whitespace across multiword keywords.
func TestAIGuardUppercaseAndNormalization(t *testing.T) {
	g := &fallbackAIGuard
	for _, text := range []string{
		"KODE OTP 483920 JANGAN BAGIKAN",
		"kode   otp   483920\n  jangan   bagikan",
		"Code otp 4839 do not share",
	} {
		if got := aiGuardMatchedReason(g, normalizeAIGuardText(text)); got != "verification_code" {
			t.Errorf("reason(%q) = %q, want verification_code", text, got)
		}
	}
}

// TestAIGuardCategoryReasonSignal: a known machine reason demands the machine
// signal even without requires_machine_signal (v1 needsSignal ===
// hasOwnProperty(MACHINE_SIGNAL_BY_REASON, reason)).
func TestAIGuardCategoryReasonSignal(t *testing.T) {
	g := &config.AIGuardConfig{Categories: []config.AIGuardCategoryConfig{{
		Reason:        "order_shipping",
		KeywordGroups: [][]string{{"paket"}, {"dikirim"}},
		// RequiresMachineSignal deliberately false.
	}}}
	if got := aiGuardMatchedReason(g, normalizeAIGuardText("paket gw dikirim dari toko")); got != "" {
		t.Errorf("human shipping recount guarded as %q, want no match", got)
	}
	if got := aiGuardMatchedReason(g, normalizeAIGuardText("paket anda telah dikirim")); got != "order_shipping" {
		t.Errorf("machine shipping = %q, want order_shipping", got)
	}
}

// TestAIGuardConcurrentMatches exercises the shared keyword cache under the
// race detector — an unsynchronized map here panics or races.
func TestAIGuardConcurrentMatches(t *testing.T) {
	g := &fallbackAIGuard
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = aiGuardMatchedReason(g, normalizeAIGuardText("kode otp 483920 jangan bagikan"))
				_ = aiGuardMatchedReason(g, normalizeAIGuardText("halo apa kabar"))
			}
		}(i)
	}
	wg.Wait()
}
