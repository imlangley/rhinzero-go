package commands

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/wa/ephemeral"
)

// The web panel edits the same settings as .set through this file, so both
// follow one set of rules.

// Setting is one owner setting with its current value.
type Setting struct {
	Key     string          `json:"key"`
	Group   string          `json:"group"`
	Label   string          `json:"label"`
	Hint    string          `json:"hint,omitempty"`
	Kind    string          `json:"kind"` // toggle | choice | number | text
	Value   string          `json:"value"`
	Choices []SettingChoice `json:"choices,omitempty"`
	Min     int             `json:"min,omitempty"`
	Max     int             `json:"max,omitempty"`
	Default string          `json:"default,omitempty"`
	Restart bool            `json:"restart,omitempty"` // read once at boot
}

// SettingChoice is one allowed value.
type SettingChoice struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// SettingError is a refused value with a sentence for the panel page, which
// writes full neutral sentences instead of chat hints.
type SettingError struct{ Text string }

func (e *SettingError) Error() string { return "setting: " + e.Text }

const (
	maxNameRunes     = 60
	maxAffinityXP    = 10_000_000
	affinityKeyStart = "affinity_"
)

var liveSettingChoices = map[string][]SettingChoice{
	"batch":  {{"carousel", "Carousel"}, {"album", "Album"}},
	"public": {{"on", "Semua chat"}, {"off", "Hanya owner"}, {"onlypc", "Hanya chat pribadi"}, {"onlygc", "Hanya grup"}, {"onlyjoingc", "Hanya yang ikut grup"}},
	"call":   {{"off", "Biarkan"}, {"reject", "Tolak"}, {"block", "Blokir"}, {"block-reject", "Tolak dan blokir"}},
}

var chatDayChoices = []SettingChoice{{"30", "30 hari"}, {"90", "90 hari"}, {"365", "1 tahun"}, {"0", "Selamanya"}}

type nameSetting struct {
	key, label, hint string
	field            func(*config.FileConfig) *string
}

var nameSettings = []nameSetting{
	{"botname", "Nama bot", "Dipakai di menu dan oleh AI", func(c *config.FileConfig) *string { return &c.BotName }},
	{"botnickname", "Panggilan bot", "Kata yang dikenali sebagai panggilan", func(c *config.FileConfig) *string { return &c.BotNickname }},
	{"ownername", "Nama owner", "Disebut di menu dan oleh AI", func(c *config.FileConfig) *string { return &c.OwnerName }},
}

func rawOnOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func settingGroup(key string) string {
	for _, cat := range setHubCategories {
		for _, item := range cat.items {
			if item.key == key {
				return cat.title
			}
		}
	}
	return "Inti"
}

// Settings lists every setting that takes effect from the config file.
func (d *Deps) Settings() []Setting {
	fc := d.Config.Snapshot()
	cfg := &fc.Cfg
	var out []Setting
	for _, n := range nameSettings {
		out = append(out, Setting{Key: n.key, Group: "Inti", Label: n.label, Hint: n.hint, Kind: "text", Value: *n.field(fc), Max: maxNameRunes})
	}
	for _, o := range liveSettingOptions {
		s := Setting{Key: o.key, Group: settingGroup(o.key), Label: o.label, Hint: settingPurposes[o.key], Kind: "toggle", Value: o.raw(cfg)}
		switch {
		case o.max > 0:
			s.Kind, s.Min, s.Max, s.Default = "number", o.min, o.max, defaultSettingLabel(o.fallback)
		case liveSettingChoices[o.key] != nil:
			s.Kind, s.Choices = "choice", liveSettingChoices[o.key]
		case o.key == "reactsw":
			s.Kind = "text"
			s.Hint = "off, atau on diikuti emoji yang dipisah spasi"
		}
		out = append(out, s)
	}
	out = append(out,
		Setting{Key: "ai_group", Group: "Otomasi", Label: "AI otomatis di grup", Hint: "Bawaan untuk grup yang belum mengatur sendiri", Kind: "toggle", Value: rawOnOff(cfg.AIInteractive.Group)},
		Setting{Key: "ai_guard", Group: "Otomasi", Label: "Penjaga AI di chat pribadi", Hint: "Menahan pesan otomatis dan topik yang dijaga", Kind: "toggle", Value: rawOnOff(cfg.PrivateAutoAIGuard.GuardEnabled())},
		Setting{Key: "ephemeral_group", Group: "Perilaku", Label: "Pesan sementara di grup", Hint: "Terhapus setelah 24 jam", Kind: "toggle", Value: rawOnOff(cfg.EphemeralGroup > 0)},
		Setting{Key: "ephemeral_private", Group: "Perilaku", Label: "Pesan sementara di chat pribadi", Hint: "Terhapus setelah 24 jam", Kind: "toggle", Value: rawOnOff(cfg.EphemeralPrivate > 0)},
	)
	if d.Env != nil && d.Env.PanelEnabled { // the panel is what watches
		out = append(out, Setting{Key: "owner_alerts", Group: "Peringatan", Label: "Peringatan ke WhatsApp owner", Hint: "Kabar kalau ada layanan, disk, atau antrean yang bermasalah", Kind: "toggle", Value: rawOnOff(cfg.OwnerAlerts == nil || *cfg.OwnerAlerts)})
		out = append(out, Setting{Key: "chat_days", Group: "Chat", Label: "Simpan riwayat chat", Hint: "Untuk halaman Chat. Yang lebih lama terhapus sendiri dan tidak bisa dikembalikan", Kind: "choice", Value: strconv.Itoa(cfg.KeepChatDays()), Choices: chatDayChoices})
	}
	menu := Setting{Key: "menu", Group: "Tampilan", Label: "Tipe menu", Hint: settingPurposes["menu"], Kind: "choice", Value: d.activeMenuType()}
	for _, m := range menuTypeLabels {
		if m.id != "rich" {
			menu.Choices = append(menu.Choices, SettingChoice{m.id, m.label})
		}
	}
	prefix := Setting{Key: "prefix", Group: "Tampilan", Label: "Awalan perintah", Hint: settingPurposes["prefix"], Kind: "choice", Value: strings.Join(cfg.Prefixes, "")}
	for _, c := range prefixChoices {
		choice := SettingChoice{c.id, c.label}
		if strings.Join(c.value, "") == prefix.Value {
			prefix.Value = c.id
		}
		prefix.Choices = append(prefix.Choices, choice)
	}
	out = append(out, menu, prefix,
		Setting{Key: "chid", Group: "Tampilan", Label: "Kanal menu", Hint: "Tautan kanal WhatsApp, kosong untuk melepas", Kind: "text", Value: cfg.Menu.ChID.ChannelURL, Max: 300})
	tiers := cfg.AffinityTiers
	if len(tiers) == 0 {
		tiers = credits.DefaultTierThresholds
	}
	for _, t := range affinityTiers {
		if t.Key == string(credits.TierSoulbound) || t.Key == string(credits.TierStranger) {
			continue
		}
		out = append(out, Setting{Key: affinityKeyStart + t.Key, Group: "Affinity", Label: "XP untuk " + t.Label, Kind: "number", Value: strconv.Itoa(tiers[t.Key]), Min: 1, Max: maxAffinityXP, Restart: true})
	}
	return out
}

// ChangeSetting writes one setting for origin. version must match the config
// the owner was looking at; 0 skips that check.
func (d *Deps) ChangeSetting(ctx context.Context, origin string, version uint64, key, value string) error {
	value = strings.TrimSpace(value)
	var apply func(*config.FileConfig) error
	after := func() error { return nil }
	option := findLiveSetting(key)
	switch {
	case option != nil:
		if err := option.set(&config.RuntimeCfg{}, value); err != nil {
			return &SettingError{Text: "Nilai itu tidak bisa dipakai: " + err.Error() + "."}
		}
		apply = func(fc *config.FileConfig) error { return option.set(&fc.Cfg, value) }
	case key == "ephemeral_group" || key == "ephemeral_private":
		on, ok := parseOnOff(value)
		if !ok {
			return &SettingError{Text: "Pilih nyala atau mati."}
		}
		scope, word := ephemeral.Scope(""), "group-"
		if key == "ephemeral_private" {
			word = "priv-"
		}
		word += rawOnOff(on)
		scope, on, _ = ephemeral.ParseScope(word)
		apply = func(fc *config.FileConfig) error { applyEphemeral(&fc.Cfg, word); return nil }
		after = func() error {
			if d.EphemeralToggle == nil {
				return &SettingError{Text: "Sudah disimpan, tapi WhatsApp belum tersambung jadi belum diterapkan."}
			}
			if err := d.EphemeralToggle(ctx, ephemeralStates(&d.Config.Snapshot().Cfg), scope, on); err != nil {
				return &SettingError{Text: "Sudah disimpan, tapi WhatsApp belum berhasil diperbarui."}
			}
			return nil
		}
	default:
		var err error
		if apply, err = d.otherSetting(ctx, key, value); err != nil {
			return err
		}
	}
	if err := d.Config.UpdateFrom(origin, version, apply); err != nil {
		return err
	}
	return after()
}

func (d *Deps) otherSetting(ctx context.Context, key, value string) (func(*config.FileConfig) error, error) {
	refuse := func(msg string) (func(*config.FileConfig) error, error) { return nil, &SettingError{Text: msg} }
	for _, n := range nameSettings {
		if n.key == key {
			name := strings.Join(strings.Fields(value), " ")
			if name == "" || utf8.RuneCountInString(name) > maxNameRunes {
				return refuse(fmt.Sprintf("Nama harus 1 sampai %d huruf.", maxNameRunes))
			}
			return func(fc *config.FileConfig) error { *n.field(fc) = name; return nil }, nil
		}
	}
	if tier, ok := strings.CutPrefix(key, affinityKeyStart); ok {
		return affinitySetting(tier, value)
	}
	switch key {
	case "ai_group", "ai_guard":
		on, ok := parseOnOff(value)
		if !ok {
			return refuse("Pilih nyala atau mati.")
		}
		if key == "ai_group" {
			return func(fc *config.FileConfig) error { fc.Cfg.AIInteractive.Group = on; return nil }, nil
		}
		return func(fc *config.FileConfig) error {
			guard := config.AIGuardConfig{}
			if fc.Cfg.PrivateAutoAIGuard != nil {
				guard = *fc.Cfg.PrivateAutoAIGuard
			}
			guard.Enabled = &on
			fc.Cfg.PrivateAutoAIGuard = &guard
			return nil
		}, nil
	case "owner_alerts":
		on, ok := parseOnOff(value)
		if !ok {
			return refuse("Pilih nyala atau mati.")
		}
		return func(fc *config.FileConfig) error { fc.Cfg.OwnerAlerts = &on; return nil }, nil
	case "chat_days":
		if !slices.ContainsFunc(chatDayChoices, func(c SettingChoice) bool { return c.Value == value }) {
			return refuse("Pilih salah satu lama simpan yang ada.")
		}
		days, err := strconv.Atoi(value)
		if err != nil {
			return refuse("Pilih salah satu lama simpan yang ada.")
		}
		if days == 0 {
			days = -1 // 0 in the file means the default
		}
		return func(fc *config.FileConfig) error { fc.Cfg.ChatDays = days; return nil }, nil
	case "menu":
		if !menuTypes[value] || value == "rich" {
			return refuse("Tipe menu itu tidak ada.")
		}
		return func(fc *config.FileConfig) error { fc.Cfg.Menu.ActiveType = value; return nil }, nil
	case "prefix":
		for _, c := range prefixChoices {
			if c.id == value {
				return func(fc *config.FileConfig) error { fc.Cfg.Prefixes = slices.Clone(c.value); return nil }, nil
			}
		}
		return refuse("Awalan itu tidak ada di pilihan.")
	case "chid":
		if value == "" {
			return func(fc *config.FileConfig) error { fc.Cfg.Menu.ChID = config.MenuChID{}; return nil }, nil
		}
		parts, ok := parseChannelURL(value)
		if !ok {
			return refuse("Tautan kanalnya tidak dikenal. Contoh: https://whatsapp.com/channel/xxxx")
		}
		transport, ok := newsletterTransport(d, nil)
		if !ok {
			return refuse("WhatsApp belum tersambung, jadi kanalnya belum bisa diperiksa.")
		}
		apply, err := channelFromLink(ctx, transport, parts, value)
		if err != nil {
			return refuse("Kanal itu tidak bisa dibaca. Setelan belum berubah.")
		}
		return apply, nil
	}
	return refuse("Setelan itu tidak dikenal.")
}

// affinitySetting keeps the ladder rising: every tier needs more XP than the
// one below it.
func affinitySetting(tier, value string) (func(*config.FileConfig) error, error) {
	xp, err := strconv.Atoi(value)
	if err != nil || xp < 1 || xp > maxAffinityXP || !isKnownTier(tier) || tier == string(credits.TierSoulbound) || tier == string(credits.TierStranger) {
		return nil, &SettingError{Text: "Batas XP itu tidak bisa dipakai."}
	}
	return func(fc *config.FileConfig) error {
		next := map[string]int{}
		for k, v := range credits.DefaultTierThresholds {
			next[k] = v
		}
		for k, v := range fc.Cfg.AffinityTiers {
			next[k] = v
		}
		next[tier] = xp
		last := -1
		for _, t := range affinityTiers {
			if t.Key == string(credits.TierSoulbound) {
				continue
			}
			if next[t.Key] <= last {
				return &SettingError{Text: "Setiap tingkat harus butuh XP lebih banyak dari tingkat di bawahnya."}
			}
			last = next[t.Key]
		}
		fc.Cfg.AffinityTiers = next
		return nil
	}, nil
}

// applyEphemeral writes one .set ephemeral word into c.
func applyEphemeral(c *config.RuntimeCfg, word string) {
	switch word {
	case "on":
		c.Ephemeral, c.EphemeralGroup, c.EphemeralPrivate = EphemeralOnSeconds, EphemeralOnSeconds, EphemeralOnSeconds
	case "off":
		c.Ephemeral, c.EphemeralGroup, c.EphemeralPrivate = 0, 0, 0
	case "group-on":
		c.EphemeralGroup = EphemeralOnSeconds
	case "group-off":
		c.EphemeralGroup = 0
	case "priv-on":
		c.EphemeralPrivate = EphemeralOnSeconds
	case "priv-off":
		c.EphemeralPrivate = 0
	}
}

func ephemeralStates(c *config.RuntimeCfg) ephemeral.ScopeStates {
	return ephemeral.ScopeStates{All: triState(c.Ephemeral), Group: triState(c.EphemeralGroup), Private: triState(c.EphemeralPrivate)}
}

// OwnerEntry is one owner; server-owned ones come from BOT_OWNER_NUMBERS.
type OwnerEntry struct {
	JID        string
	FromServer bool
}

// Owners lists every owner once.
func (d *Deps) Owners() []OwnerEntry {
	var out []OwnerEntry
	seen := map[string]bool{}
	add := func(list []string, server bool) {
		for _, raw := range list {
			if key := ownerListKey(raw); key != "" && !seen[key] {
				seen[key] = true
				out = append(out, OwnerEntry{JID: key, FromServer: server})
			}
		}
	}
	if d.Env != nil {
		add(d.Env.BotOwnerNumbers, true)
	}
	add(d.Config.Snapshot().Owner, false)
	return out
}

// ChangeOwner adds or removes one owner under the rules of .addowner and
// .delowner.
func (d *Deps) ChangeOwner(origin, id string, add bool) error {
	key := ownerListKey(id)
	if key == "" {
		return &SettingError{Text: "Nomor itu tidak bisa dibaca. Pakai kode negara, misalnya 628xxxxxxxxxx."}
	}
	if !add {
		for _, o := range d.Owners() {
			if o.JID == key && o.FromServer {
				return &SettingError{Text: "Owner itu diatur di .env server, jadi tidak bisa dihapus dari sini."}
			}
		}
	}
	var changed []string
	err := d.Config.UpdateFrom(origin, 0, func(fc *config.FileConfig) (err error) {
		changed, err = d.changeOwners(fc, []ownerListEntry{{Key: key}}, add)
		return err
	})
	switch {
	case errors.Is(err, errLastOwner):
		return &SettingError{Text: "Itu owner terakhir. Tidak dihapus supaya bot tetap punya owner."}
	case errors.Is(err, errOwnerListFull):
		return &SettingError{Text: fmt.Sprintf("Daftar owner sudah penuh, paling banyak %d.", maxOwnerListEntries)}
	case err != nil:
		return err
	case len(changed) == 0 && add:
		return &SettingError{Text: "Nomor itu sudah jadi owner."}
	case len(changed) == 0:
		return &SettingError{Text: "Nomor itu bukan owner."}
	}
	return nil
}

// SetOffline turns the private-chat offline mode on with a reason, or off.
func (d *Deps) SetOffline(origin string, on bool, reason string) error {
	reason = strings.TrimSpace(reason)
	if len(reason) > maxOfflineReasonBytes {
		return &SettingError{Text: "Alasannya terlalu panjang."}
	}
	if reason == "" {
		reason = "ga diketahui"
	}
	return d.Config.UpdateFrom(origin, 0, func(fc *config.FileConfig) error {
		fc.Cfg.Offline = nil
		if on {
			fc.Cfg.Offline = &config.OfflineCfg{Reason: reason, Time: time.Now().UnixMilli(), Max: offlineReplies}
		}
		return nil
	})
}

// SetBotPhoto replaces the bot's profile photo with any supported image.
func (d *Deps) SetBotPhoto(ctx context.Context, data []byte) error {
	setter, ok := d.GroupLister.(OwnProfilePhotoSetter)
	if !ok {
		return &SettingError{Text: "WhatsApp belum tersambung, jadi foto belum bisa diganti."}
	}
	photo, err := profilePhotoJPEG(data)
	if err != nil {
		return &SettingError{Text: "Gambar itu tidak bisa dibaca. Pakai JPG, PNG, atau WebP."}
	}
	if _, err := setter.SetOwnProfilePhoto(ctx, photo); err != nil {
		return fmt.Errorf("set bot photo: %w", err)
	}
	return nil
}

// ResetAIChats forgets the AI history of every private or every group chat.
func (d *Deps) ResetAIChats(ctx context.Context, groups bool) (total, done int, err error) {
	if d.RunAIReset == nil {
		return 0, 0, &SettingError{Text: "Antrean AI belum siap, jadi ingatan belum bisa direset."}
	}
	total, done, _, err = d.resetAIChats(ctx, groups)
	return max(0, total), done, err
}
