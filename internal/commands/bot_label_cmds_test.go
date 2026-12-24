package commands

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/botlabel"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

type labelGroups struct{ GroupLister }

func (labelGroups) ListGroups(context.Context) ([]GroupSummary, error) {
	return []GroupSummary{{JID: "120363000000000001@g.us", Subject: "Grup Contoh"}, {JID: "120363000000000008@g.us", Subject: "Induk Komunitas", IsCommunity: true}}, nil
}

func TestBotLabelCommands(t *testing.T) {
	const group = "120363000000000001@g.us"
	h := newExtraHarness(t)
	sent := map[string]string{}
	h.deps.GroupLister = labelGroups{}
	h.deps.BotLabels = &botlabel.Service{DB: h.deps.DB,
		SetAbout: func(_ context.Context, s string) error { sent["about"] = s; return nil },
		SetTag:   func(_ context.Context, g, s string) error { sent[g] = s; return nil },
	}
	dm := func(cmd, args string) ingest.Envelope {
		return ingest.Envelope{ChatJID: "owner@s.whatsapp.net", Command: cmd, RawArgs: args}
	}
	in := func(args string) ingest.Envelope {
		return ingest.Envelope{ChatJID: group, IsGroup: true, Command: "tagbot", RawArgs: args}
	}

	if out := h.reply(dm("setabout", "")); !strings.Contains(out, "Otomatis") {
		t.Fatalf("About starts automatic: %q", out)
	}
	if out := h.reply(dm("setabout", "lagi liburan | 2 hari")); sent["about"] != "lagi liburan" || !strings.Contains(out, "WIB") {
		t.Fatalf("text with duration = %q, %v", out, sent)
	}
	if out := h.reply(dm("setabout", "durasi tanpa batas")); !strings.Contains(out, "Tanpa batas") {
		t.Fatalf("duration = %q", out)
	}
	if out := h.reply(dm("setabout", "off")); sent["about"] != "" || !strings.Contains(out, "Mati") {
		t.Fatalf("off = %q", out)
	}
	if out := h.reply(in("")); !strings.Contains(out, "Otomatis (ikut semua grup)") {
		t.Fatalf("tag starts on = %q", out)
	}
	h.reply(in("on"))
	if sent[group] != botlabel.DefaultTag {
		t.Fatalf("group on = %v", sent)
	}
	h.reply(dm("tagbot", group+" lagi ujian"))
	if sent[group] != "lagi ujian" {
		t.Fatalf("private chat target = %v", sent)
	}
	h.reply(dm("tagbot", "semua on"))
	if l, err := h.deps.DB.GetBotLabel(context.Background(), store.BotLabelAllGroups); err != nil || l.Mode != "on" {
		t.Fatalf("all groups = %+v, %v", l, err)
	}

	for _, bad := range []ingest.Envelope{
		dm("setabout", "hapus"), dm("setabout", "teks | besok"), dm("setabout", "satu\ndua"), dm("setabout", "| 1 jam"),
		dm("tagbot", "lagi ujian"), dm("tagbot", "120363000000000009@g.us on"), dm("tagbot", "120363000000000008@g.us on"), in(strings.Repeat("a", 31)), in("teks | 2 tahun"),
	} {
		if _, err := h.call(bad); err == nil {
			t.Errorf("%q must be refused", bad.RawArgs)
		}
	}
}
