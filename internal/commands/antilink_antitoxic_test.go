// antilink_antitoxic_test.go — focused regressions for v1 group.js:607-730
// management: syntax, per-group persistence, no-mutation status paths, and
// bounded/validated list input. Real temp store + frozen router, no WA socket.
package commands

import (
	"context"
	"database/sql"
	"reflect"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/store"
)

func rawFeatures(t *testing.T, h *giHarness) string {
	t.Helper()
	var raw string
	err := h.db.QueryRowContext(context.Background(),
		`SELECT COALESCE(features_json, '') FROM group_settings WHERE group_jid = ?`, groupJID).Scan(&raw)
	if err == sql.ErrNoRows {
		return ""
	}
	if err != nil {
		t.Fatalf("read features_json: %v", err)
	}
	return raw
}

func featureState(t *testing.T, h *giHarness) store.GroupFeatures {
	t.Helper()
	f, err := h.db.GetGroupFeatures(context.Background(), groupJID)
	if err != nil {
		t.Fatalf("get features: %v", err)
	}
	return f
}

func assertNoMutation(t *testing.T, h *giHarness, rawBefore string, settingsBefore store.GroupSettings) {
	t.Helper()
	if rawAfter := rawFeatures(t, h); rawAfter != rawBefore {
		t.Fatalf("features_json mutated: before=%q after=%q", rawBefore, rawAfter)
	}
	if settingsAfter := gapSettings(t, h); settingsAfter != settingsBefore {
		t.Fatalf("settings mutated: before=%+v after=%+v", settingsBefore, settingsAfter)
	}
}

// TestCommandWordsSplitsOnCommas pins the v1 split semantics for .antilink add,
// .antitoxic add and .bancmd: every comma is a separator with or without a
// following space.
func TestCommandWordsSplitsOnCommas(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"a,b", []string{"a", "b"}},
		{"a, b", []string{"a", "b"}},
		{"a ,b", []string{"a", "b"}},
		{"a,b,", []string{"a", "b"}},
		{"chat.whatsapp.com/abc,chat.whatsapp.com/def", []string{"chat.whatsapp.com/abc", "chat.whatsapp.com/def"}},
	}
	for _, tc := range cases {
		got := commandWords(tc.in)
		if strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Fatalf("commandWords(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAntilinkManagementNoMutationSyntaxAndPersistence(t *testing.T) {
	h := newGIHarness(t)
	rawBefore, settingsBefore := rawFeatures(t, h), gapSettings(t, h)
	for _, args := range []string{"", "bogus", "list"} {
		h.reply("antilink", args)
		assertNoMutation(t, h, rawBefore, settingsBefore)
	}

	h.reply("antilink", "on")
	if got := gapSettings(t, h).AntilinkMode; got != "delete" {
		t.Fatalf("on mode = %q, want delete", got)
	}
	if links := featureState(t, h).Links; !reflect.DeepEqual(links, []string{defaultAntilinkLink}) {
		t.Fatalf("default links = %v, want [%s]", links, defaultAntilinkLink)
	}
	rawOn, settingsOn := rawFeatures(t, h), gapSettings(t, h)
	h.reply("antilink", "on")
	assertNoMutation(t, h, rawOn, settingsOn)

	h.reply("antilink", "add t.me, https://x.com, chat.whatsapp.com")
	want := []string{defaultAntilinkLink, "t.me", "https://x.com"}
	if links := featureState(t, h).Links; !reflect.DeepEqual(links, want) {
		t.Fatalf("links after add = %v, want %v", links, want)
	}
	rawAdded, settingsAdded := rawFeatures(t, h), gapSettings(t, h)
	if _, err := h.call("antilink", "add not a url"); !asUsage(err) {
		t.Fatalf("invalid link err = %v, want UsageError", err)
	}
	assertNoMutation(t, h, rawAdded, settingsAdded)

	if out := h.reply("antilink", "list"); strings.Contains(out, "https://x.com") || !strings.Contains(out, "tautan") {
		t.Fatalf("list reply = %q, want named link summary without raw URL", out)
	}
	assertNoMutation(t, h, rawAdded, settingsAdded)

	h.reply("antilink", "del t.me")
	if links := featureState(t, h).Links; !reflect.DeepEqual(links, []string{defaultAntilinkLink, "https://x.com"}) {
		t.Fatalf("links after del = %v", links)
	}
	h.reply("antilink", "off")
	if got := gapSettings(t, h).AntilinkMode; got != "off" {
		t.Fatalf("off mode = %q, want off", got)
	}
	if links := featureState(t, h).Links; !reflect.DeepEqual(links, []string{defaultAntilinkLink, "https://x.com"}) {
		t.Fatalf("off wiped links: %v", links)
	}
	h.reply("antilink", "off")
	h.reply("antilink", "off")
	assertNoMutation(t, h, rawFeatures(t, h), gapSettings(t, h))
}

func TestAntitoxicManagementNoMutationSyntaxAndPersistence(t *testing.T) {
	h := newGIHarness(t)
	rawBefore, settingsBefore := rawFeatures(t, h), gapSettings(t, h)
	for _, args := range []string{"", "bogus", "list"} {
		h.reply("antitoxic", args)
		assertNoMutation(t, h, rawBefore, settingsBefore)
	}

	h.reply("antitoxic", "on")
	if !featureState(t, h).Antitoxic || !gapSettings(t, h).AntitoxicEnabled {
		t.Fatal(".antitoxic on must set both feature and legacy scalar")
	}
	rawOn, settingsOn := rawFeatures(t, h), gapSettings(t, h)
	h.reply("antitoxic", "on")
	assertNoMutation(t, h, rawOn, settingsOn)

	h.reply("antitoxic", "add budot, TOXIC")
	if words := featureState(t, h).Badwords; !reflect.DeepEqual(words, []string{"budot", "TOXIC"}) {
		t.Fatalf("badwords after add = %v", words)
	}
	rawAdded, settingsAdded := rawFeatures(t, h), gapSettings(t, h)
	if _, err := h.call("antitoxic", "add "+strings.Repeat("a", 65)); !asUsage(err) {
		t.Fatalf("oversized word err = %v, want UsageError", err)
	}
	assertNoMutation(t, h, rawAdded, settingsAdded)

	if out := h.reply("antitoxic", "list"); !strings.Contains(out, "budot") || !strings.Contains(out, "TOXIC") {
		t.Fatalf("list reply = %q", out)
	}
	assertNoMutation(t, h, rawAdded, settingsAdded)

	h.reply("antitoxic", "del TOXIC")
	if words := featureState(t, h).Badwords; !reflect.DeepEqual(words, []string{"budot"}) {
		t.Fatalf("badwords after del = %v", words)
	}
	h.reply("antitoxic", "off")
	if featureState(t, h).Antitoxic || gapSettings(t, h).AntitoxicEnabled {
		t.Fatal(".antitoxic off must clear both feature and legacy scalar")
	}
	h.reply("antitoxic", "off")
	assertNoMutation(t, h, rawFeatures(t, h), gapSettings(t, h))
}

func TestGroupListWritesPreserveUnknownJSONKeys(t *testing.T) {
	h := newGIHarness(t)
	ctx := context.Background()
	if err := h.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO group_settings (group_jid, features_json, updated_at)
			VALUES (?, ?, 0)`, groupJID, `{"future_flag":"keepme","nested":{"a":1}}`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.reply("antilink", "add t.me")
	h.reply("antitoxic", "add budot")
	raw := rawFeatures(t, h)
	for _, want := range []string{`"future_flag":"keepme"`, `"nested":{"a":1}`, `"links":["t.me"]`, `"badwords":["budot"]`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("features_json lost %s: %s", want, raw)
		}
	}
}
