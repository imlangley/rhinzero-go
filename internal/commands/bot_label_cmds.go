// bot_label_cmds.go - owner settings for the bot's About (.setabout) and its
// tag in each group (.tagbot).
package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/botlabel"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

const (
	tagAllGroups     = "semua"
	labelForever     = "tanpa batas"
	maxLabelDuration = 365 * 24 * time.Hour
)

var labelDurations = []string{"1 jam", "8 jam", "24 jam", "7 hari", labelForever}

// labelTarget is one About or tag the owner is managing.
type labelTarget struct {
	scope, title string
	command      string // full command that addresses this target again
	maxRunes     int
}

func (oe *operatorExtra) setAboutCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := oe.labelReady(cc); err != nil {
			return err
		}
		return oe.runLabel(ctx, cc, labelTarget{scope: store.BotLabelAbout, title: "About bot",
			command: menuPrefix(cc.Envelope.Prefix) + "setabout", maxRunes: botlabel.MaxAboutRunes}, cc.Envelope.RawArgs)
	}
}

func (oe *operatorExtra) tagBotCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := oe.labelReady(cc); err != nil {
			return err
		}
		t := labelTarget{scope: cc.Envelope.ChatJID, title: "Tag bot di grup ini",
			command: menuPrefix(cc.Envelope.Prefix) + "tagbot", maxRunes: botlabel.MaxTagRunes}
		if cc.Envelope.IsGroup {
			return oe.runLabel(ctx, cc, t, cc.Envelope.RawArgs)
		}
		target, rest, _ := strings.Cut(strings.TrimSpace(cc.Envelope.RawArgs), " ")
		if strings.EqualFold(target, tagAllGroups) {
			t.scope, t.title, t.command = store.BotLabelAllGroups, "Tag bot di semua grup", t.command+" "+tagAllGroups
			return oe.runLabel(ctx, cc, t, rest)
		}
		if oe.deps.GroupLister == nil {
			return &dispatch.UsageError{Message: "daftar grupnya" + NotReady}
		}
		groups, err := oe.deps.GroupLister.ListGroups(ctx)
		if err != nil {
			return fmt.Errorf("tagbot groups: %w", err)
		}
		if target == "" {
			return oe.sendTagTargets(ctx, cc, t.command, groups)
		}
		for _, g := range groups {
			if g.JID == target && !g.IsCommunity {
				t.scope, t.title, t.command = g.JID, "Tag bot di "+g.Subject, t.command+" "+g.JID
				return oe.runLabel(ctx, cc, t, rest)
			}
		}
		return &dispatch.UsageError{Message: "pilih dulu grupnya lewat " + uiCommand(t.command) + ", atau ketik perintahnya langsung di grup itu."}
	}
}

func (oe *operatorExtra) labelReady(cc *dispatch.CommandContext) error {
	if err := requireOwner(cc); err != nil {
		return err
	}
	if oe.deps.BotLabels == nil || cc.Reply == nil {
		return &dispatch.UsageError{Message: "pengaturan ini" + NotReady}
	}
	return nil
}

// runLabel applies one owner action and answers with the resulting state.
func (oe *operatorExtra) runLabel(ctx context.Context, cc *dispatch.CommandContext, t labelTarget, raw string) error {
	labels := oe.deps.BotLabels
	raw = strings.TrimSpace(raw)
	action, rest, _ := strings.Cut(strings.ToLower(raw), " ")
	receipt := ""
	var err error
	switch lower := strings.ToLower(raw); {
	case lower == "":
	case lower == "on":
		receipt, err = "otomatis lagi.", labels.SetMode(ctx, t.scope, "on")
	case lower == "off":
		receipt, err = "udah gua matiin.", labels.SetMode(ctx, t.scope, "off")
	case lower == "default":
		receipt, err = "balik ke setelan awal.", labels.SetMode(ctx, t.scope, "")
	case lower == "hapus", action == "durasi" && isLabelDuration(rest):
		v, viewErr := labels.View(ctx, t.scope)
		if viewErr != nil {
			return viewErr
		}
		if v.Text == "" || v.Inherited {
			return &dispatch.UsageError{Message: "belum ada teks buatan lu di sini. isi dulu: " + uiCommand(t.command+" <teks>")}
		}
		if action == "hapus" {
			receipt, err = "teksnya udah gua hapus, balik otomatis.", labels.SetMode(ctx, t.scope, "on")
			break
		}
		d, _ := parseLabelDuration(rest)
		receipt, err = "durasinya udah gua ganti.", labels.SetDuration(ctx, t.scope, d)
	default:
		text, d, usageErr := parseLabelText(raw, t)
		if usageErr != nil {
			return usageErr
		}
		receipt, err = "udah gua ganti.", labels.SetText(ctx, t.scope, text, d)
	}
	var notApplied *botlabel.ApplyError
	if errors.As(err, &notApplied) {
		cc.MarkEffect()
		return &dispatch.FailureNote{Note: "pengaturannya udah kesimpan, tapi WhatsApp belum nerima. nanti gua coba lagi otomatis.", Err: err}
	}
	if err != nil {
		return fmt.Errorf("bot label: %w", err)
	}
	if receipt != "" {
		cc.MarkEffect()
		if t.scope == store.BotLabelAllGroups {
			receipt += " grup diganti bertahap, beberapa tiap menit."
		}
	}
	return oe.sendLabelPanel(ctx, cc, t, receipt)
}

func parseLabelText(raw string, t labelTarget) (string, time.Duration, error) {
	text, d := raw, time.Duration(0)
	if i := strings.LastIndex(raw, "|"); i >= 0 {
		var ok bool
		if d, ok = parseLabelDuration(raw[i+1:]); !ok {
			return "", 0, &dispatch.UsageError{Message: "durasinya belum kebaca. contoh: " + uiCommand(t.command+" lagi liburan | 2 hari")}
		}
		text = strings.TrimSpace(raw[:i])
	}
	if text == "" || strings.ContainsAny(text, "\r\n") {
		return "", 0, &dispatch.UsageError{Message: "teksnya satu baris aja ya. contoh: " + uiCommand(t.command+" lagi liburan | 2 hari")}
	}
	if n := utf8.RuneCountInString(text); n > t.maxRunes {
		return "", 0, &dispatch.UsageError{Message: fmt.Sprintf("teksnya kepanjangan, %d huruf. maksimal %d ya.", n, t.maxRunes)}
	}
	return text, d, nil
}

func isLabelDuration(s string) bool { _, ok := parseLabelDuration(s); return ok }

// parseLabelDuration returns zero for "tanpa batas".
func parseLabelDuration(s string) (time.Duration, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == labelForever {
		return 0, true
	}
	ms, ok := parseDuration(s)
	if !ok || ms <= 0 || ms > maxLabelDuration.Milliseconds() {
		return 0, false
	}
	return time.Duration(ms) * time.Millisecond, true
}

func (oe *operatorExtra) sendLabelPanel(ctx context.Context, cc *dispatch.CommandContext, t labelTarget, receipt string) error {
	v, err := oe.deps.BotLabels.View(ctx, t.scope)
	if err != nil {
		return err
	}
	status := map[string]string{"text": "Teks owner", "on": "Otomatis", "off": "Mati"}[v.Mode]
	if v.Inherited {
		status += " (ikut semua grup)"
	}
	facts := []string{uiItem(uiFact("Status", status))}
	current := v.Shown
	if t.scope == store.BotLabelAllGroups {
		current = v.Text
	}
	if current != "" {
		facts = append(facts, uiItem(uiFact("Teks", current)))
	}
	if v.Mode == "text" {
		until := "Tanpa batas"
		if v.ExpiresAt > 0 {
			until = time.UnixMilli(v.ExpiresAt).In(store.WIB).Format("02-01-2006 15.04") + " WIB"
		}
		facts = append(facts, uiItem(uiFact("Berlaku sampai", until)))
	}
	body := uiJoin(receipt, uiCard(t.title, facts...), uiNote("Isi sendiri: "+uiCommand(t.command+" <teks> | <durasi>")))
	rows := []interactive.ListRow{
		{Title: "Nyalakan otomatis", Description: "Teks diganti sendiri oleh bot", RowID: t.command + " on"},
		{Title: "Matikan", Description: "Kosongkan dan berhenti", RowID: t.command + " off"},
		{Title: "Setelan awal", Description: "Batalkan semua perubahan", RowID: t.command + " default"},
	}
	if v.Mode == "text" && !v.Inherited {
		rows = append(rows, interactive.ListRow{Title: "Hapus teks", Description: "Kembali ke teks otomatis", RowID: t.command + " hapus"})
		for _, d := range labelDurations {
			rows = append(rows, interactive.ListRow{Title: "Durasi " + d, Description: "Berlaku " + d + " mulai sekarang", RowID: t.command + " durasi " + d})
		}
	}
	fallback := uiJoin(body, uiNote("Pilihan: on, off, hapus, default, durasi <lama>"))
	return oe.deps.deliverSettingCard(ctx, cc, fallback, func() (*waE2E.Message, error) {
		return interactive.BuildListMessage(t.title, body, "Pilih Pengaturan", oe.deps.botDisplayName(), listSingleRowSections("Pilihan", rows), t.title)
	})
}

func (oe *operatorExtra) sendTagTargets(ctx context.Context, cc *dispatch.CommandContext, command string, groups []GroupSummary) error {
	rows := []interactive.ListRow{{Title: "Semua grup", Description: "Berlaku di grup tanpa setelan sendiri", RowID: command + " " + tagAllGroups}}
	for _, g := range groups {
		if jid, err := types.ParseJID(g.JID); err == nil && jid.Server == types.GroupServer && !g.IsCommunity {
			rows = append(rows, interactive.ListRow{Title: g.Subject, RowID: command + " " + g.JID})
		}
	}
	body := uiCard("Tag bot", "Pilih grup yang mau diatur.")
	fallback := uiJoin(body, uiNote("Ketik "+uiCommand(command)+" langsung di grupnya, atau "+uiCommand(command+" "+tagAllGroups)+" buat semua grup."))
	return oe.deps.deliverSettingCard(ctx, cc, fallback, func() (*waE2E.Message, error) {
		return interactive.BuildListMessage("Tag bot", body, "Pilih Grup", oe.deps.botDisplayName(), listSingleRowSections("Grup", rows), "Tag bot")
	})
}
