package commands

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// GroupPart is one set of group settings that can be copied. The member
// blacklist is not one: it names people of one group.
type GroupPart string

const (
	PartFeatures GroupPart = "features" // every switch, antilink included
	PartNotices  GroupPart = "notices"  // welcome and leave texts
	PartWords    GroupPart = "words"    // forbidden links and words
	PartCommands GroupPart = "commands" // commands switched off in the group
)

// CopyGroupSettings makes the chosen parts of one group equal to another's.
func (d *Deps) CopyGroupSettings(ctx context.Context, from, to string, parts []GroupPart) error {
	known := []GroupPart{PartFeatures, PartNotices, PartWords, PartCommands}
	if len(parts) == 0 || slices.ContainsFunc(parts, func(p GroupPart) bool { return !slices.Contains(known, p) }) {
		return &SettingError{Text: "Pilih bagian yang mau disalin."}
	}
	if from == to {
		return &SettingError{Text: "Grup asal dan tujuannya sama."}
	}
	src, err := d.DB.GetGroupFeatures(ctx, from)
	if err != nil {
		return fmt.Errorf("copy group: %w", err)
	}
	srcSet, err := d.loadSettings(ctx, from)
	if err != nil {
		return err
	}
	dstSet, err := d.loadSettings(ctx, to)
	if err != nil {
		return err
	}
	has := func(p GroupPart) bool { return slices.Contains(parts, p) }
	if has(PartFeatures) {
		dstSet.WelcomeEnabled, dstSet.AntibotEnabled, dstSet.AntitoxicEnabled, dstSet.AntilinkMode = srcSet.WelcomeEnabled, srcSet.AntibotEnabled, srcSet.AntitoxicEnabled, srcSet.AntilinkMode
	}
	if has(PartNotices) {
		dstSet.WelcomeText, dstSet.LeaveText = srcSet.WelcomeText, srcSet.LeaveText
	}
	if has(PartCommands) {
		dstSet.BannedCmdsJSON = srcSet.BannedCmdsJSON
	}
	dstSet.UpdatedAt = 0 // store stamps it
	if err := d.saveSettings(ctx, dstSet); err != nil {
		return err
	}
	if err := d.DB.SetGroupFeature(ctx, to, func(f *store.GroupFeatures) {
		if has(PartFeatures) {
			for _, a := range groups.FeatureActions {
				groups.ApplyGroupFeature(f, a.Name, groups.FeatureEnabled(src, a.Name))
			}
			f.Leave, f.AIInteractive = src.Leave, src.AIInteractive // nil means "follow the default"
		}
		if has(PartNotices) {
			f.WelcomeType, f.LeaveType = src.WelcomeType, src.LeaveType
		}
		if has(PartWords) {
			f.Links, f.Badwords = slices.Clone(src.Links), slices.Clone(src.Badwords)
		}
		if dstSet.AntilinkMode == groups.AntilinkDelete && len(f.Links) == 0 {
			f.Links = []string{defaultAntilinkLink} // as when it is switched on
		}
	}); err != nil {
		return fmt.Errorf("copy group: %w", err)
	}
	return nil
}

// MakeSticker turns a picture, GIF or short video into a WebP sticker.
func (d *Deps) MakeSticker(ctx context.Context, data []byte) ([]byte, error) {
	kind := http.DetectContentType(data)
	animated := kind == "image/gif" || strings.HasPrefix(kind, "video/")
	if !animated && !strings.HasPrefix(kind, "image/") {
		return nil, &SettingError{Text: "File itu bukan gambar atau video."}
	}
	webp, _, err := ffmpeg.ConvertToSticker(ctx, data, animated || stickerInputIsAnimated(data), d.stickerMetadata())
	return webp, err
}

// SettingNames names the stored setting and group fields for the change log.
func SettingNames() map[string]string {
	out := map[string]string{
		"cfg.ai_interactive.group": "AI otomatis di grup", "cfg.ai_interactive.private": "AI otomatis di chat pribadi",
		"cfg.ai_interactive.partResponse": "Balasan terpisah", "cfg.private_auto_ai_guard.enabled": "Penjaga AI di chat pribadi",
		"cfg.ephemeral": "Pesan sementara", "cfg.ephemeralGroup": "Pesan sementara di grup", "cfg.ephemeralPrivate": "Pesan sementara di chat pribadi",
		"cfg.batch_style": "Tampilan banyak media", "cfg.menu.activeType": "Tipe menu", "cfg.prefixes": "Awalan perintah",
		"cfg.menu.chId.channelUrl": "Kanal menu", "cfg.gcurl": "Tautan grup", "cfg.call.block": "Blokir penelepon", "cfg.call.reject": "Tolak panggilan",
		"cfg.owner_alerts": "Peringatan ke WhatsApp owner", "cfg.chat_days": "Lama simpan riwayat chat (hari)", "cfg.offline.reason": "Alasan offline", "cfg.offline.time": "Mode offline", "cfg.offline": "Mode offline",
		"cfg.ai_voice": "Suara AI", "tts_voices": "Pilihan suara AI", "owner": "Daftar owner", "cfg.menu.ownerContacts": "Kontak owner",
		"cfg.reactsw.on": "Reaksi status WhatsApp", "cfg.reactsw.emojis": "Emoji reaksi status",
		"WelcomeText": "Teks sambutan", "LeaveText": "Teks perpisahan", "AntilinkMode": "Antitautan", "BannedCmdsJSON": "Perintah yang dimatikan",
		"WelcomeEnabled": "Pesan Sambutan", "AntibotEnabled": "Antibot", "AntitoxicEnabled": "Filter Bahasa", "EphemeralKnown": "Pesan sementara diketahui",
		"links": "Tautan terlarang", "badwords": "Kata kasar", "blacklist": "Daftar hitam", "wtype": "Bentuk sambutan", "ltype": "Bentuk perpisahan",
	}
	for _, o := range liveSettingOptions {
		if _, named := out["cfg."+o.key]; !named {
			out["cfg."+o.key] = o.label
			out["cfg.ai_config."+o.key] = o.label
		}
	}
	for _, n := range nameSettings {
		out[n.key] = n.label
	}
	for _, t := range affinityTiers {
		out["cfg.affinity_tiers."+t.Key] = "XP untuk " + t.Label
	}
	for key, label := range groupFeatureLabels {
		out[key] = label.title
	}
	out["ai_interactive"] = groupFeatureLabels["ai"].title
	return out
}
