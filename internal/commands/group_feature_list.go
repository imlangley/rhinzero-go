package commands

import (
	"context"
	"fmt"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// groupFeatureLabels names every `.on/.off` feature by what it does.
var groupFeatureLabels = map[string]choiceLabel{
	"welcome":      {"Pesan Sambutan", "Sambut anggota yang baru masuk"},
	"leave":        {"Pesan Perpisahan", "Kirim pesan saat anggota keluar"},
	"antilink":     {"Antitautan", "Hapus pesan berisi tautan terlarang"},
	"antitagall":   {"Anti Sebut Semua", "Hapus pesan yang menyebut semua anggota"},
	"mute":         {"Senyapkan Bot", "Bot tidak menanggapi grup ini"},
	"antibot":      {"Antibot", "Tolak bot lain di grup"},
	"antiimg":      {"Blokir Gambar", "Hapus kiriman gambar"},
	"antivid":      {"Blokir Video", "Hapus kiriman video"},
	"antivoice":    {"Blokir Pesan Suara", "Hapus kiriman pesan suara"},
	"antidoct":     {"Blokir Dokumen", "Hapus kiriman dokumen"},
	"antistk":      {"Blokir Stiker", "Hapus kiriman stiker"},
	"antistkpck":   {"Blokir Paket Stiker", "Hapus kiriman paket stiker"},
	"antiaud":      {"Blokir Audio", "Hapus kiriman audio"},
	"onlyadmin":    {"Khusus Admin", "Hanya admin yang bisa memakai bot"},
	"antidelete":   {"Antihapus", "Tampilkan lagi pesan yang dihapus"},
	"antitoxic":    {"Filter Bahasa", "Hapus pesan berisi kata kasar"},
	"autosticker":  {"Stiker Otomatis", "Ubah gambar dan video menjadi stiker"},
	"autodownload": {"Unduh Otomatis", "Unduh media dari tautan di chat"},
	"antitagsw":    {"Anti Tag Status", "Hapus sebutan grup dari status"},
	"ai":           {"AI Otomatis", "Balas obrolan tanpa perintah"},
}

// sendFeatureList shows every group feature with its current state. A tap runs
// the same `.on/.off <feature>` command, so all permission checks still apply.
func (d *Deps) sendFeatureList(ctx context.Context, cc *dispatch.CommandContext, prefix, cmd string) error {
	env := cc.Envelope
	if !env.IsGroup || d.RhinAPIPicker == nil || d.InteractiveSender == nil {
		return &dispatch.UsageError{Message: featureListText(prefix, cmd)}
	}
	var features store.GroupFeatures
	antilink := false
	if d.DB != nil {
		var err error
		if features, err = d.DB.GetGroupFeatures(ctx, env.ChatJID); err != nil {
			return fmt.Errorf("feature list read: %w", err)
		}
		settings, err := d.loadSettings(ctx, env.ChatJID)
		if err != nil {
			return err
		}
		antilink = settings.AntilinkMode != "" && settings.AntilinkMode != groups.AntilinkOff
	}
	choices := make([]RhinAPIChoice, 0, len(groups.FeatureActions))
	for _, feature := range groups.FeatureActions {
		label := labelFor(groupFeatureLabels, feature.Name)
		on := groups.FeatureEnabled(features, feature.Name)
		if feature.Name == "antilink" {
			on = antilink
		}
		state := "Nonaktif"
		if on {
			state = "Aktif"
		}
		choices = append(choices, RhinAPIChoice{Title: label.title, Description: label.purpose + " · " + state, Command: cmd, RawArgs: feature.Name})
	}
	title, body := "Aktifkan Fitur", "Pilih fitur grup yang mau diaktifkan."
	if cmd == "off" {
		title, body = "Matikan Fitur", "Pilih fitur grup yang mau dimatikan."
	}
	if err := d.RhinAPIPicker.Offer(ctx, cc, title, body, choices); err != nil {
		return err
	}
	return &dispatch.UsageError{}
}

// featureListText is the typed form, used where no list can be sent.
func featureListText(prefix, cmd string) string {
	rows := make([]string, 0, len(groups.FeatureActions))
	for _, feature := range groups.FeatureActions {
		rows = append(rows, uiFact(labelFor(groupFeatureLabels, feature.Name).title, uiCommand(prefix+cmd+" "+feature.Name)))
	}
	return uiCard("Pilihan Fitur", rows...)
}
