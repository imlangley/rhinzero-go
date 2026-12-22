package commands

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestListUserModeFilters proves the v1 afk/banned modes filter only real
// stored state: group_afk for afk and profile ban/deadline for banned. Premium
// is stopped with evidence: Go has no premium field or writer, so no dataset
// is claimed from a plan, balance or LID digit.
func TestListUserModeFilters(t *testing.T) {
	h := newOwnerHarness(t)
	ctx := context.Background()
	afkUser := "628111000001@s.whatsapp.net"
	banUser := "628111000002@s.whatsapp.net"
	plainUser := "628111000003@s.whatsapp.net"
	for _, jid := range []string{afkUser, banUser, plainUser} {
		if _, err := h.db.GetOrCreateProfile(ctx, jid, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.db.SetPlan(ctx, plainUser, "vip"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.AddTopupCredit(ctx, plainUser, 9999, "test"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := h.db.SetAFK(ctx, afkUser, "tidur", now.Add(-2*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.ExtendBan(ctx, banUser, time.Hour, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}

	afkOut := h.reply(ownerEnv("listuser", "afk"))
	if !strings.Contains(afkOut, "628111000001") || !strings.Contains(afkOut, "Lama afk") || !strings.Contains(afkOut, "tidur") {
		t.Fatalf("afk filter = %q", afkOut)
	}
	if strings.Contains(afkOut, "628111000002") || strings.Contains(afkOut, "628111000003") {
		t.Fatalf("afk filter leaked non-AFK users: %q", afkOut)
	}

	banOut := h.reply(ownerEnv("listuser", "banned"))
	if !strings.Contains(banOut, "628111000002") || !strings.Contains(banOut, "Sisa waktu") {
		t.Fatalf("banned filter = %q", banOut)
	}
	if strings.Contains(banOut, "628111000001") || strings.Contains(banOut, "628111000003") {
		t.Fatalf("banned filter leaked non-banned users: %q", banOut)
	}

	premiumOut := h.reply(ownerEnv("listuser", "premium"))
	if !strings.Contains(premiumOut, "belum bisa dipakai") || !strings.Contains(premiumOut, "datanya belum ada") {
		t.Fatalf("premium must stop with evidence, not a dataset: %q", premiumOut)
	}
	if strings.Contains(premiumOut, "628111000003") {
		t.Fatalf("a credit plan/topup was fabricated as premium: %q", premiumOut)
	}
	if out := h.reply(ownerEnv("listuser", "ghost")); !strings.Contains(out, "mode listuser ga dikenal") {
		t.Fatalf("invalid mode reply = %q", out)
	}

	// Filtered output stays owner-DM private: PN rows stay bare numbers (no raw
	// PN JID), LID rows stay labelled opaque IDs, and no balance/history leaks.
	// Explicit page compatibility is unchanged.
	for _, out := range []string{afkOut, banOut} {
		if strings.Contains(out, "@s.whatsapp.net") || strings.Contains(out, "topup:") || strings.Contains(out, "plan:") {
			t.Fatalf("filtered list leaked profile detail: %q", out)
		}
	}
	defaultOut := h.reply(ownerEnv("listuser", "2"))
	if !strings.Contains(defaultOut, "halaman 2 kosong") || strings.Contains(defaultOut, "mode listuser") {
		t.Fatalf("default pagination changed: %q", defaultOut)
	}
}
