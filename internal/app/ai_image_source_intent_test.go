package app

import (
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
)

// A model-emitted .neko action for an unambiguous real cat must not be answered
// with NekosAPI anime art: one usage hint, no provider call, no child charge.
// Explicit .neko and a user-picked chooser stay untouched (tested below).
func TestAINekoRealCatIntentNoWork(t *testing.T) {
	cases := []struct {
		name string
		text string
		args string
	}{
		{"id_cat", "kirim 2 gambar kucing random", `{"query":"kucing random","amount":2}`},
		{"id_kitten", "gambar anak kucing lucu", `{"query":"anak kucing lucu"}`},
		{"en_cat", "send 2 random cat pictures", `{"query":"random cat","amount":2}`},
		{"en_kitten", "send a kitten photo", `{"query":"kitten"}`},
		{"model_query_only", "cariin dong", `{"query":"kucing"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, replies, media := bridgeApp(t)
			tr := newSearchTransport(t)
			tr.attach(t, a)
			bridgeWireAction(t, a, bridgeActionCall(t, "action_image_search", strings.Replace(tc.args, "{", `{"source":"neko",`, 1)))
			bridgeDispatch(t, a, dmEvent("neko-cat-"+tc.name, passiveUser, passiveUser, tc.text))

			if tr.total() != 0 || media.count(func(m *bridgeMedia) int { return m.images + m.videos }) != 0 {
				t.Fatalf("real-cat neko reached the provider: fetches=%d", tr.total())
			}
			if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], ".openimg") || !strings.Contains(replies.texts[0], ".gis") {
				t.Fatalf("hint=%q, want one correction naming the real-cat provider", replies.texts)
			}
			if strings.Contains(replies.texts[0], "NekosAPI") {
				t.Fatalf("hint leaked the provider name: %q", replies.texts[0])
			}
			rows := passiveLedger(t, a)
			if len(rows) != 1 || rows[0].Command != "rhin" || rows[0].Status != "refunded" {
				t.Fatalf("ledger=%+v, want only the refunded AI lease", rows)
			}
		})
	}
}

// The real-cat correction uses the live command prefix and never names the
// upstream provider.
func TestAINekoRealCatHintUsesLivePrefix(t *testing.T) {
	a, replies, _ := bridgeApp(t)
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Cfg.Prefixes = []string{"!"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tr := newSearchTransport(t)
	tr.attach(t, a)
	bridgeWireAction(t, a, bridgeActionCall(t, "action_image_search", `{"source":"neko","query":"kucing","amount":1}`))
	bridgeDispatch(t, a, dmEvent("neko-prefix", passiveUser, passiveUser, "kirim gambar kucing random"))
	if tr.total() != 0 {
		t.Fatal("real-cat neko reached the provider")
	}
	if len(replies.texts) != 1 {
		t.Fatalf("hint texts = %q", replies.texts)
	}
	hint := replies.texts[0]
	if strings.Contains(hint, "NekosAPI") {
		t.Fatalf("hint leaked the provider name: %q", hint)
	}
	if !strings.Contains(hint, "!openimg") || !strings.Contains(hint, "!gis") {
		t.Fatalf("hint lacks the live prefix: %q", hint)
	}
}

// Anime/catgirl wording and the source itself keep the normal NekosAPI path.
func TestAINekoAnimeIntentAllowed(t *testing.T) {
	cases := []struct {
		name string
		text string
		args string
		want int
	}{
		{"catgirl_anime", "kirim 2 gambar catgirl anime", `{"query":"catgirl","amount":2}`, 2},
		{"neko_slang", "kirim gambar neko", `{"query":"neko"}`, 1},
		{"anime_cat", "gambar kucing anime", `{"query":"kucing","amount":1}`, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, replies, media := bridgeApp(t)
			tr := newSearchTransport(t)
			tr.attach(t, a)
			bridgeWireAction(t, a, bridgeActionCall(t, "action_image_search", strings.Replace(tc.args, "{", `{"source":"neko",`, 1)))
			event := dmEvent("neko-anime-"+tc.name, passiveUser, passiveUser, tc.text)
			bridgeDispatch(t, a, event)
			assertSearchCountTurn(t, a, replies, media, tr, event, tc.want, -1)
			if tr.param("source=neko", "count") == "" {
				t.Fatal("NekosAPI was not queried")
			}
		})
	}
}

// A real-cat request routed to the general image provider is unaffected.
func TestAIOpenImageRealCatAllowed(t *testing.T) {
	a, replies, media := bridgeApp(t)
	tr := newSearchTransport(t)
	tr.attach(t, a)
	bridgeWireAction(t, a, bridgeActionCall(t, "action_image_search", `{"source":"openverse","query":"kucing","amount":2}`))
	event := dmEvent("openimg-real-cat", passiveUser, passiveUser, "kirim 2 gambar kucing random")
	bridgeDispatch(t, a, event)
	assertSearchCountTurn(t, a, replies, media, tr, event, 2, -1)
}

// The chooser is a user decision: the model asks, the user taps Neko, and the
// picked source still runs even though the query says "kucing".
func TestAINekoChooserTapUnaffected(t *testing.T) {
	a, _, media := bridgeApp(t)
	interactive := &captureInteractive{}
	a.pending.cmdDeps.InteractiveSender = interactive
	tr := newSearchTransport(t)
	tr.attach(t, a)
	bridgeWireAction(t, a, bridgeActionCall(t, "action_image_source_chooser",
		`{"msg":"pilih source dulu","query":"kucing","amount":2}`))
	bridgeDispatch(t, a, dmEvent("neko-chooser-src", passiveUser, passiveUser, "kirim 2 gambar kucing random"))
	if len(interactive.sent) != 1 {
		t.Fatalf("chooser sent=%d", len(interactive.sent))
	}
	if tr.total() != 0 {
		t.Fatal("chooser fetched before the user picked a source")
	}
	row := chooserRowID(t, interactive.sent[0], "Neko")
	bridgeDispatch(t, a, chooserListClick("neko-chooser-pick", row))
	if got := media.count(func(m *bridgeMedia) int { return m.images }); got != 2 {
		t.Fatalf("images sent=%d, want the picked Neko amount 2", got)
	}
	if tr.param("source=neko", "count") != "2" {
		t.Fatalf("picked provider limit=%q, want 2", tr.param("source=neko", "count"))
	}
}

// An explicit .neko command is the user's own choice and keeps working.
func TestExplicitNekoRealCatUnaffected(t *testing.T) {
	a, _, media := bridgeApp(t)
	wirePassive(t, a, "unused", false)
	tr := newSearchTransport(t)
	tr.attach(t, a)
	bridgeDispatch(t, a, dmEvent("explicit-neko-cat", passiveUser, passiveUser, ".neko kucing"))
	if tr.param("source=neko", "count") == "" {
		t.Fatal("explicit .neko did not query NekosAPI")
	}
	if got := media.count(func(m *bridgeMedia) int { return m.images }); got != 5 {
		t.Fatalf("images sent=%d, want the command default 5", got)
	}
}
