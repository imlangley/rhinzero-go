package commands

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// TestParseBanDurationConcatenatedAndSumOverflow covers the v1 parseTimeString
// shapes the old single-token parser missed, plus the sum/segment overflow
// guards that must never wrap into a tiny or negative ban.
func TestParseBanDurationConcatenatedAndSumOverflow(t *testing.T) {
	cases := []struct {
		args []string
		want time.Duration
		ok   bool
	}{
		{[]string{"1d2h"}, 26 * time.Hour, true}, // concatenated segments
		{[]string{"1d2h30m"}, 26*time.Hour + 30*time.Minute, true},
		{[]string{"1d", "2h"}, 26 * time.Hour, true}, // space separated
		{[]string{"1h30m"}, 90 * time.Minute, true},
		{[]string{"2w1d"}, 15 * 24 * time.Hour, true},
		{[]string{"30m"}, 30 * time.Minute, true},
		// Segment product overflow (n * unit).
		{[]string{"9999999999999999d"}, 0, false},
		// Running-sum overflow across many large-but-representable segments.
		{[]string{"292471208677d", "292471208677d", "292471208677d", "292471208677d"}, 0, false},
		// Trailing number with no unit, and stray characters.
		{[]string{"1d2"}, 0, false},
		{[]string{"1d2x"}, 0, false},
		{[]string{"d1"}, 0, false},
		{[]string{"1d", "abc"}, 0, false},
		{[]string{""}, 0, false},
		// v1 parseTimeString allows whitespace between number and unit ("1 d").
		{[]string{"1", "d"}, 24 * time.Hour, true},
	}
	for _, tc := range cases {
		got, ok := parseBanDuration(tc.args)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("parseBanDuration(%v) = %v,%v want %v,%v", tc.args, got, ok, tc.want, tc.ok)
		}
	}
}

// TestListUserHugePageRejectedBeforeMultiply proves a page number large enough
// to wrap (page-1)*size is rejected up front, never silently reading page 1.
func TestListUserHugePageRejectedBeforeMultiply(t *testing.T) {
	h := newOwnerHarness(t)
	// Fits in int64 but far past the page cap: must be rejected with the bound
	// message, not an Atoi error and not a wrapped offset.
	out := h.reply(ownerEnv("listuser", "461168601842738790"))
	if !strings.Contains(out, "listuser afk") || strings.Contains(out, "*Paket*:") {
		t.Fatalf("huge page reply = %q, want bounded rejection", out)
	}
	// Non-numeric input also gets valid filter examples, not a query.
	out = h.reply(ownerEnv("listuser", "abc"))
	if !strings.Contains(out, "listuser banned") || strings.Contains(out, "*Paket*:") {
		t.Fatalf("non-numeric page reply = %q", out)
	}
}

// TestPhoneJIDRejectsNonDigitNoise proves stray letters/symbols make a token
// not-a-phone rather than being stripped into a different number.
func TestPhoneJIDRejectsNonDigitNoise(t *testing.T) {
	valid := map[string]string{
		"6281234567890":                "6281234567890@s.whatsapp.net",
		"+62 812-3456-7890":            "6281234567890@s.whatsapp.net",
		"0812.3456.7890":               "6281234567890@s.whatsapp.net",
		"6281234567890:12":             "6281234567890@s.whatsapp.net", // device suffix
		"6281234567890@s.whatsapp.net": "6281234567890@s.whatsapp.net",
	}
	for in, want := range valid {
		if got := phoneJID(in); got != want {
			t.Fatalf("phoneJID(%q) = %q, want %q", in, got, want)
		}
	}
	invalid := []string{
		"62abc8123456789",     // letters inside
		"6281234567890xyz",    // trailing junk
		"6281234567890@lid",   // not a phone server
		"123456789012345@lid", // opaque LID, no derivation
		"120363021212121212@g.us",
		"100",              // amount, not a phone
		"081234",           // too short
		"62/812/3456/7890", // unsupported separator
	}
	for _, in := range invalid {
		if got := phoneJID(in); got != "" {
			t.Fatalf("phoneJID(%q) = %q, want empty", in, got)
		}
	}
}

// TestBanCmdExtendsActiveDeadline proves the command stacks onto an active ban
// (v1 owner.js:1501) and reports the persisted deadline.
func TestBanCmdExtendsActiveDeadline(t *testing.T) {
	h := newOwnerHarness(t)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, ownerTargetJID, "Target"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	first, err := h.db.ExtendBan(ctx, ownerTargetJID, 2*time.Hour, now.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	// A second .banned from an active ban must extend beyond the first deadline.
	env := ownerEnv("banned", "@6281234567890", "2h")
	env.MentionedJIDs = []string{ownerTargetJID}
	out := h.reply(env)
	if !strings.Contains(out, "6281234567890 diblokir selama 2 jam.") || strings.Contains(out, "belum ngeblokir") {
		t.Fatalf("banned reply = %q", out)
	}
	p, err := h.db.GetProfile(ctx, ownerTargetJID)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Banned {
		t.Fatal("ban not recorded")
	}
	var extra map[string]any
	if err := json.Unmarshal([]byte(p.ExtraJSON), &extra); err != nil {
		t.Fatal(err)
	}
	until, ok := extra["bannedUntil"].(float64)
	if !ok {
		t.Fatalf("bannedUntil missing: %s", p.ExtraJSON)
	}
	if want := first + (2 * time.Hour).Milliseconds(); int64(until) != want {
		t.Fatalf("extended ban deadline = %d, want %d", int64(until), want)
	}
	if !strings.Contains(out, "*Hingga*: "+formatPersonalTime(int64(until))) || !strings.HasSuffix(out, " WIB") {
		t.Fatalf("reply does not match persisted deadline: %q", out)
	}
}

// TestBanCmdDelimiterForm proves the v1 "user|duration" pipe form parses.
func TestBanCmdDelimiterForm(t *testing.T) {
	h := newOwnerHarness(t)
	ctx := context.Background()
	// A bare phone and its value joined by '|' must resolve target + duration.
	env := ingest.Envelope{
		ChatJID: userJID, SenderJID: ownerJID,
		Command: "banned", Args: []string{"6281234567890|1d"},
	}
	out := h.reply(env)
	if !strings.Contains(out, "6281234567890 diblokir selama 1 hari.") {
		t.Fatalf("pipe-form banned reply = %q", out)
	}
	p, err := h.db.GetProfile(ctx, "6281234567890@s.whatsapp.net")
	if err != nil {
		t.Fatal(err)
	}
	if !p.Banned {
		t.Fatalf("pipe form did not ban: %+v", p)
	}
	if until, ok := profileBanDeadline(p.ExtraJSON); !ok || !strings.Contains(out, "*Hingga*: "+formatPersonalTime(until)) {
		t.Fatalf("pipe-form reply does not match persisted deadline: %q", out)
	}
}

// TestBanCmdOverflowRejected proves an overflowing duration is refused, not
// written.
func TestBanCmdOverflowRejected(t *testing.T) {
	h := newOwnerHarness(t)
	env := ownerEnv("banned", "@6281234567890", "9999999999999999d")
	env.MentionedJIDs = []string{ownerTargetJID}
	out := h.reply(env)
	if !strings.Contains(out, "atau isi nomornya dulu ya") {
		t.Fatalf("overflow banned reply = %q", out)
	}
	if _, err := h.db.GetProfile(context.Background(), ownerTargetJID); err != store.ErrNotFound {
		t.Fatalf("overflow ban wrote a row: %v", err)
	}
}
