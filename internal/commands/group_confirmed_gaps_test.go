// group_confirmed_gaps_test.go — focused regressions for the confirmed v1
// group-command gaps. Source contracts: group.js:654-683 (antibot status),
// group.js:732-813 (bancmd/unbancmd), group.js:1321-1393 + func.js:485-487
// (welcome template whitelist). Real temp store + frozen router; no WA socket.
package commands

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
)

func gapSettings(t *testing.T, h *giHarness) store.GroupSettings {
	t.Helper()
	g, err := h.db.GetGroupSettings(context.Background(), groupJID)
	if err == store.ErrNotFound {
		return store.GroupSettings{}
	}
	if err != nil {
		t.Fatalf("group settings: %v", err)
	}
	return g
}

// TestAntibotNoArgReportsStatusNoMutation snapshots the whole settings row:
// status reads must not write OFF, create a row, or stamp updated_at.
func TestAntibotNoArgReportsStatusNoMutation(t *testing.T) {
	h := newGIHarness(t)
	before := gapSettings(t, h)
	if out := h.reply("antibot", ""); !strings.Contains(out, "- *Status*: Nonaktif") {
		t.Fatalf("initial status = %q", out)
	}
	if after := gapSettings(t, h); after != before {
		t.Fatalf("status read mutated row: before=%+v after=%+v", before, after)
	}

	h.reply("antibot", "on")
	onRow := gapSettings(t, h)
	if !onRow.AntibotEnabled {
		t.Fatal(".antibot on did not persist")
	}
	for _, args := range []string{"", "bogus"} {
		out := h.reply("antibot", args)
		if !strings.Contains(out, "- *Status*: Aktif") {
			t.Fatalf("status %q = %q, want aktif", args, out)
		}
		if after := gapSettings(t, h); after != onRow {
			t.Fatalf("status %q mutated row: before=%+v after=%+v", args, onRow, after)
		}
	}
	if out := h.reply("antibot", "on"); !strings.Contains(out, "udah aktif") {
		t.Fatalf("double-on reply = %q", out)
	}
	if after := gapSettings(t, h); after != onRow {
		t.Fatalf("idempotent on mutated row: before=%+v after=%+v", onRow, after)
	}
	if out := h.reply("antibot", "off"); !strings.Contains(out, "Nonaktif: *antibot*") || gapSettings(t, h).AntibotEnabled {
		t.Fatalf("off reply = %q", out)
	}
	offRow := gapSettings(t, h)
	if out := h.reply("antibot", "off"); !strings.Contains(out, "udah non-aktif") {
		t.Fatalf("double-off reply = %q", out)
	}
	if after := gapSettings(t, h); after != offRow {
		t.Fatalf("idempotent off mutated row: before=%+v after=%+v", offRow, after)
	}
}

// TestBanCmdListMultiAndSelfExclusion proves list mode, `[,\s]+` splitting,
// dedupe, and the substring self-refusal (bancmd/unbancmd/notbancmd).
func TestBanCmdListMultiAndSelfExclusion(t *testing.T) {
	h := newGIHarness(t)
	empty := gapSettings(t, h)
	if out := h.reply("bancmd", "--LIST"); !strings.Contains(out, "Perintah yang Diblokir") {
		t.Fatalf("--LIST reply = %q", out)
	}
	if after := gapSettings(t, h); after != empty {
		t.Fatalf("--list mutated row: before=%+v after=%+v", empty, after)
	}

	h.reply("bancmd", "ytdlp, tiktok ytdlp")
	if got := strings.Join(groups.BannedCmds(gapSettings(t, h)), ","); got != "ytdlp,tiktok" {
		t.Fatalf("banned = %q, want ytdlp,tiktok", got)
	}
	beforeList := gapSettings(t, h)
	if out := h.reply("bancmd", "--list extra"); !strings.Contains(out, "ytdlp") || !strings.Contains(out, "tiktok") {
		t.Fatalf("list reply = %q", out)
	}
	if after := gapSettings(t, h); after != beforeList {
		t.Fatalf("--list with extra token mutated row: before=%+v after=%+v", beforeList, after)
	}

	out := h.reply("bancmd", "bancmd, unbancmd, notbancmd, extra")
	if !strings.Contains(out, "`bancmd, unbancmd, notbancmd` ga bisa di blokir!") {
		t.Fatalf("self-exclusion reply = %q", out)
	}
	if got := strings.Join(groups.BannedCmds(gapSettings(t, h)), ","); got != "ytdlp,tiktok,extra" {
		t.Fatalf("banned after self-exclusion = %q", got)
	}
}

func TestUnbanCmdReportsUnblockedAndNotFound(t *testing.T) {
	h := newGIHarness(t)
	h.reply("bancmd", "ytdlp, tiktok")
	out := h.reply("unbancmd", "ytdlp, nope")
	if !strings.Contains(out, "udah gua buka blokir *ytdlp*") || !strings.Contains(out, "`nope` ga ada di daftar blokir!") {
		t.Fatalf("unban reply = %q", out)
	}
	if got := strings.Join(groups.BannedCmds(gapSettings(t, h)), ","); got != "tiktok" {
		t.Fatalf("banned after unban = %q", got)
	}
	before := gapSettings(t, h)
	if out := h.reply("unbancmd", "nope"); !strings.Contains(out, "`nope` ga ada di daftar blokir!") {
		t.Fatalf("not-found-only reply = %q", out)
	}
	if out := h.reply("unbancmd", "."); !strings.Contains(out, "ga ada perintah yang bisa gua buka blokirnya!") {
		t.Fatalf("no-target reply = %q", out)
	}
	if after := gapSettings(t, h); after != before {
		t.Fatalf("failed unban mutated row: before=%+v after=%+v", before, after)
	}
}

// TestUnbanCmdNoArgHint proves the no-argument hint of `.unbancmd` starts with
// the typed command, never the blocking command's usage.
func TestUnbanCmdNoArgHint(t *testing.T) {
	h := newGIHarness(t)
	out := strings.TrimSpace(h.reply("unbancmd", ""))
	if !strings.Contains(out, "`.unbancmd <perintah>`") || strings.Contains(out, "`.bancmd") {
		t.Fatalf("unbancmd no-arg hint = %q", out)
	}
	if strings.Contains(out, "`.bancmd <cmd...>`") {
		t.Fatalf("unbancmd hint points at .bancmd: %q", out)
	}
}

func TestSetWelcomeValidatesExactWhitelistAndKeepsTextPath(t *testing.T) {
	h := newGIHarness(t)
	before := gapSettings(t, h)
	for _, args := range []string{"", "TEXT halo", "bogus halo", "text halo <bogus>"} {
		if _, err := h.call("setwelcome", args); !asUsage(err) {
			t.Fatalf("setwelcome %q err = %v, want UsageError", args, err)
		}
		if after := gapSettings(t, h); after != before {
			t.Fatalf("invalid %q mutated row: before=%+v after=%+v", args, before, after)
		}
	}
	for _, typ := range []string{"image", "order", "product"} {
		args := typ + " halo"
		out := h.reply("setwelcome", args)
		if !strings.Contains(out, "udah gua simpan") {
			t.Fatalf("rich type %q reply = %q, want supported renderer notice", typ, out)
		}
		feats, err := h.db.GetGroupFeatures(context.Background(), groupJID)
		if err != nil {
			t.Fatalf("features: %v", err)
		}
		if feats.WelcomeType != typ {
			t.Fatalf("rich type %q not persisted: %+v", typ, feats)
		}
	}
	if out := h.reply("setwelcome", "linkpreview halo"); !strings.Contains(out, "udah gua simpan") {
		t.Fatalf("linkpreview reply = %q, want supported renderer notice", out)
	}
	// Type-only is valid in v1 (group.js:1382/1385) and must not be a usage error.
	if out := h.reply("setwelcome", "text"); !strings.Contains(out, "teks biasa") {
		t.Fatalf("type-only reply = %q", out)
	}
	if feats, err := h.db.GetGroupFeatures(context.Background(), groupJID); err != nil || feats.WelcomeType != "text" {
		t.Fatalf("type-only persistence = %+v, err=%v", feats, err)
	}
	h.reply("setwelcome", "text Hai <members> dari <subject>")
	h.reply("setleave", "text Dadah <desc>")
	g := gapSettings(t, h)
	if g.WelcomeText != "Hai <members> dari <subject>" || !g.WelcomeEnabled {
		t.Fatalf("welcome text = %q enabled=%v", g.WelcomeText, g.WelcomeEnabled)
	}
	if g.LeaveText != "Dadah <desc>" {
		t.Fatalf("leave text = %q", g.LeaveText)
	}
}

// .antibot once wrote a column that moderation never reads.
func TestAntibotSwitchesTheEnforcedFeature(t *testing.T) {
	h := newGIHarness(t)
	h.reply("antibot", "on")
	if f, err := h.db.GetGroupFeatures(t.Context(), groupJID); err != nil || !f.Antibot {
		t.Fatalf("features = %+v, %v", f, err)
	}
}
