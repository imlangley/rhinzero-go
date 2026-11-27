package commands

import (
	"context"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ephemeral"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
)

type settingOption struct {
	key, label string
	get        func(*config.RuntimeCfg) string
	set        func(*config.RuntimeCfg, string) error
}

func boolOption(key, label string, get func(*config.RuntimeCfg) *bool) settingOption {
	return settingOption{key: key, label: label,
		get: func(c *config.RuntimeCfg) string { return onOff(*get(c)) },
		set: func(c *config.RuntimeCfg, value string) error {
			v, ok := parseOnOff(value)
			if !ok {
				return fmt.Errorf("gunakan on atau off")
			}
			*get(c) = v
			return nil
		},
	}
}

var liveSettingOptions = []settingOption{
	boolOption("autotyping", "Indikator mengetik", func(c *config.RuntimeCfg) *bool { return &c.AutoTyping }),
	boolOption("autoreadpc", "Baca chat pribadi", func(c *config.RuntimeCfg) *bool { return &c.AutoReadPC }),
	boolOption("autoreadgc", "Baca chat grup", func(c *config.RuntimeCfg) *bool { return &c.AutoReadGC }),
	boolOption("autoreadsw", "Baca status WhatsApp", func(c *config.RuntimeCfg) *bool { return &c.AutoReadSW }),
	boolOption("linkpreview", "Preview tautan", func(c *config.RuntimeCfg) *bool { return &c.LinkPreview }),
	boolOption("ai_private", "AI otomatis di chat pribadi", func(c *config.RuntimeCfg) *bool { return &c.AIInteractive.Private }),
	{
		key: "public", label: "Mode akses publik",
		get: publicModeLabel,
		set: func(c *config.RuntimeCfg, value string) error { return c.SetPublicAccessMode(value) },
	},
	{
		key: "call", label: "Panggilan masuk",
		get: func(c *config.RuntimeCfg) string { return callSettingLabel(c.Call) },
		set: func(c *config.RuntimeCfg, value string) error {
			switch value {
			case "off":
				c.Call = config.CallCfg{}
			case "block":
				c.Call = config.CallCfg{Block: true}
			case "reject":
				c.Call = config.CallCfg{Reject: true}
			case "block-reject", "reject-block":
				c.Call = config.CallCfg{Block: true, Reject: true}
			default:
				return fmt.Errorf("pilih off, block, reject, atau block-reject")
			}
			return nil
		},
	},
	{
		key: "reactsw", label: "Reaksi status WhatsApp",
		get: func(c *config.RuntimeCfg) string {
			if !c.ReactSW.On {
				return "Off"
			}
			if len(c.ReactSW.Emojis) == 0 {
				return "On (tanpa emoji)"
			}
			return "On " + strings.Join(c.ReactSW.Emojis, "")
		},
		set: func(c *config.RuntimeCfg, value string) error {
			parts := strings.Fields(value)
			if len(parts) == 0 {
				return fmt.Errorf("gunakan on, off, atau on diikuti emoji")
			}
			switch strings.ToLower(parts[0]) {
			case "off":
				c.ReactSW.On = false
				c.ReactSW.Emojis = nil
			case "on":
				if len(parts) < 2 {
					return fmt.Errorf("setidaknya satu emoji perlu dipilih")
				}
				c.ReactSW.On = true
				c.ReactSW.Emojis = parts[1:]
			default:
				return fmt.Errorf("gunakan on atau off")
			}
			return nil
		},
	},
}

// publicModeLabel mirrors v1's publicLabel (owner.js:124-130).
func publicModeLabel(c *config.RuntimeCfg) string {
	switch c.PublicAccessMode() {
	case "on":
		return "On"
	case "onlypc":
		return "Only Private Chat"
	case "onlygc":
		return "Only Group"
	case "onlyjoingc":
		return "Only Join Group"
	default:
		return "Off"
	}
}

func callSettingLabel(c config.CallCfg) string {
	switch {
	case c.Block && c.Reject:
		return "Blokir + tolak"
	case c.Block:
		return "Blokir"
	case c.Reject:
		return "Tolak"
	default:
		return "Off"
	}
}

func (dp *Deps) set() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if dp.Config == nil || dp.Config.Snapshot() == nil {
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
				"Pengaturan belum tersedia karena konfigurasi bot belum dimuat.")
		}
		args := cc.Envelope.Args
		if len(args) == 0 {
			return dp.sendSetHub(ctx, cc)
		}
		key := strings.ToLower(args[0])
		val := ""
		if len(args) > 1 {
			val = strings.ToLower(strings.Join(args[1:], " "))
		}
		if key == "ephemeral" {
			return dp.setEphemeral(ctx, cc, val)
		}
		option := findLiveSetting(key)
		if option == nil {
			keys := make([]string, 0, len(liveSettingOptions)+1)
			for _, live := range liveSettingOptions {
				keys = append(keys, live.key)
			}
			keys = append(keys, "ephemeral")
			return &dispatch.UsageError{Message: fmt.Sprintf("Pengaturan tidak dikenal. Pilihan aktif: %s.", strings.Join(keys, ", "))}
		}
		if val == "" {
			return dp.sendSettingActions(ctx, cc, *option)
		}
		if err := option.set(&config.RuntimeCfg{}, val); err != nil {
			return &dispatch.UsageError{Message: settingUsage(cc.Envelope.Prefix, option)}
		}
		if err := dp.Config.Update(func(fc *config.FileConfig) error { return option.set(&fc.Cfg, val) }); err != nil {
			return fmt.Errorf("set %s: %w", key, err)
		}
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
			uiCard("PENGATURAN", uiItem(uiFact(option.label, option.get(&dp.Config.Snapshot().Cfg)))))
	}
}

func (dp *Deps) sendSetHub(ctx context.Context, cc *dispatch.CommandContext) error {
	cfg := &dp.Config.Snapshot().Cfg
	prefix := menuPrefix(cc.Envelope.Prefix)
	rows := make([]string, 0, len(liveSettingOptions)+1)
	for _, option := range liveSettingOptions {
		rows = append(rows, uiFact(option.label, option.get(cfg)))
	}
	rows = append(rows, uiFact("Pesan sementara", ephemeralLabel(cfg)))
	text := uiJoin(
		uiCard("PENGATURAN", rows...),
		uiNote("Pilih pengaturan untuk melihat aksi."),
	)
	if err := cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text); err != nil {
		return err
	}
	if dp.InteractiveSender == nil {
		return nil
	}
	// Native list rows carry title+id only; the current value rides in the
	// title so no description field is serialized.
	// WhatsApp single_select has no per-row selected state; a section badge
	// would mislabel the first row as active while it shows its true value.
	sections := []interactive.ListSection{{Title: "Pengaturan aktif", Rows: make([]interactive.ListRow, 0, len(liveSettingOptions)+1)}}
	for _, option := range liveSettingOptions {
		sections[0].Rows = append(sections[0].Rows, interactive.ListRow{
			Title: fmt.Sprintf("%s · %s", option.label, option.get(cfg)), RowID: prefix + "set " + option.key,
		})
	}
	sections[0].Rows = append(sections[0].Rows, interactive.ListRow{
		Title: fmt.Sprintf("Pesan sementara · %s", ephemeralLabel(cfg)), RowID: prefix + "set ephemeral",
	})
	msg, err := interactive.BuildListMessage("Pengaturan bot", uiNote("Pilih pengaturan di bawah."), "Menu", dp.botDisplayName(), sections)
	if err != nil {
		return nil
	}
	if err := dp.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg); err != nil {
		return nil // Text hub was already sent; avoid a duplicate fallback after ambiguous errors.
	}
	return nil
}

func (dp *Deps) sendSettingActions(ctx context.Context, cc *dispatch.CommandContext, option settingOption) error {
	current := option.get(&dp.Config.Snapshot().Cfg)
	prefix := menuPrefix(cc.Envelope.Prefix)
	example := ""
	switch option.key {
	case "call":
		example = fmt.Sprintf("Contoh: %sset call block.", prefix)
	case "reactsw":
		example = fmt.Sprintf("Contoh: %sset reactsw on <emoji1> <emoji2> atau %sset reactsw off.", prefix, prefix)
	case "public":
		example = fmt.Sprintf("Contoh: %sset public on, %sset public onlygc, atau %sset public onlyjoingc.", prefix, prefix, prefix)
	default:
		example = fmt.Sprintf("Contoh: %sset %s on atau %sset %s off.", prefix, option.key, prefix, option.key)
	}
	text := uiJoin(
		uiCard("PENGATURAN", uiItem(uiFact(option.label, current))),
		uiNote(example),
	)
	if err := cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text); err != nil {
		return err
	}
	if dp.InteractiveSender == nil {
		return nil
	}
	buttons := []interactive.QuickReply{
		{Title: "Aktifkan", ID: prefix + "set " + option.key + " on"},
		{Title: "Matikan", ID: prefix + "set " + option.key + " off"},
		{Title: "Kembali", ID: prefix + "set"},
	}
	if option.key == "call" || option.key == "reactsw" || option.key == "public" {
		// Compound values are text-driven; on/off buttons would imply that
		// toggling alone selects the access policy.
		return nil
	}
	msg, err := interactive.BuildNativeFlowQuickReplies(option.label, text, "Rhin", buttons)
	if err != nil {
		return nil
	}
	_ = dp.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg)
	return nil
}

func settingUsage(prefix string, option *settingOption) string {
	prefix = menuPrefix(prefix)
	switch option.key {
	case "call":
		return usageText("atur respons panggilan masuk", []string{prefix + "set call off", prefix + "set call reject", prefix + "set call block-reject"}, nil)
	case "reactsw":
		return usageText("atur reaksi otomatis ke status", []string{prefix + "set reactsw on <emoji1> <emoji2>", prefix + "set reactsw off"}, nil)
	case "public":
		return usageText("atur mode akses bot", []string{prefix + "set public on", prefix + "set public off", prefix + "set public onlypc", prefix + "set public onlygc", prefix + "set public onlyjoingc"}, nil)
	default:
		return usageText("ubah "+strings.ToLower(option.label), []string{prefix + "set " + option.key + " on", prefix + "set " + option.key + " off"}, nil)
	}
}

func findLiveSetting(key string) *settingOption {
	for i := range liveSettingOptions {
		if liveSettingOptions[i].key == key {
			return &liveSettingOptions[i]
		}
	}
	return nil
}

func (dp *Deps) setEphemeral(ctx context.Context, cc *dispatch.CommandContext, value string) error {
	if value == "" {
		return dp.sendEphemeralHub(ctx, cc)
	}
	scope, enabled, ok := ephemeral.ParseScope(value)
	if !ok {
		prefix := menuPrefix(cc.Envelope.Prefix)
		return &dispatch.UsageError{Message: usageText("atur pesan sementara", []string{prefix + "set ephemeral on", prefix + "set ephemeral group-off", prefix + "set ephemeral priv-on"}, nil)}
	}
	if err := dp.Config.Update(func(fc *config.FileConfig) error {
		c := &fc.Cfg
		switch value {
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
		return nil
	}); err != nil {
		return fmt.Errorf("set ephemeral: %w", err)
	}
	cfg := &dp.Config.Snapshot().Cfg
	if dp.EphemeralToggle == nil {
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
			uiCard("PESAN SEMENTARA",
				uiItem(uiFact("Tersimpan", ephemeralLabel(cfg))),
				uiItem("Konfigurasi disimpan, tetapi koneksi WA belum siap menerapkannya.")))
	}
	states := ephemeral.ScopeStates{All: triState(cfg.Ephemeral), Group: triState(cfg.EphemeralGroup), Private: triState(cfg.EphemeralPrivate)}
	if err := dp.EphemeralToggle(ctx, states, scope, enabled); err != nil {
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
			"Konfigurasi ephemeral sudah disimpan, tetapi WhatsApp belum berhasil diperbarui. Coba lagi atau hubungi owner.")
	}
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
		uiCard("PESAN SEMENTARA", uiItem(fmt.Sprintf("Diperbarui: %s", ephemeralLabel(cfg)))))
}

func (dp *Deps) sendEphemeralHub(ctx context.Context, cc *dispatch.CommandContext) error {
	cfg := &dp.Config.Snapshot().Cfg
	prefix := menuPrefix(cc.Envelope.Prefix)
	text := uiJoin(
		uiCard("PESAN SEMENTARA",
			uiFact("Status", ephemeralLabel(cfg)),
			uiFact("Grup", onOff(cfg.EphemeralGroup > 0)),
			uiFact("Privat", onOff(cfg.EphemeralPrivate > 0)),
		),
		uiNote("ON memasang timer 24 jam, OFF mematikannya."),
	)
	if err := cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text); err != nil {
		return err
	}
	if dp.InteractiveSender == nil {
		return nil
	}
	sections := []interactive.ListSection{
		{Title: "Grup", HighlightLabel: "GRUP", Rows: []interactive.ListRow{{Title: "Nyalakan grup", RowID: prefix + "set ephemeral group-on"}, {Title: "Matikan grup", RowID: prefix + "set ephemeral group-off"}}},
		{Title: "Privat", HighlightLabel: "PRIBADI", Rows: []interactive.ListRow{{Title: "Nyalakan privat", RowID: prefix + "set ephemeral priv-on"}, {Title: "Matikan privat", RowID: prefix + "set ephemeral priv-off"}}},
		{Title: "Semua chat", Rows: []interactive.ListRow{{Title: "Nyalakan semua", RowID: prefix + "set ephemeral on"}, {Title: "Matikan semua", RowID: prefix + "set ephemeral off"}}},
	}
	msg, err := interactive.BuildListMessage("Pesan sementara", uiNote("Pilih cakupan yang mau diubah."), "Menu", dp.botDisplayName(), sections)
	if err != nil {
		return nil
	}
	_ = dp.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg)
	return nil
}

func menuPrefix(prefix string) string {
	if prefix == "" {
		return "."
	}
	return prefix
}

func parseOnOff(value string) (bool, bool) {
	switch value {
	case "on", "true", "1":
		return true, true
	case "off", "false", "0":
		return false, true
	default:
		return false, false
	}
}

func onOff(value bool) string {
	if value {
		return "On"
	}
	return "Off"
}

func triState(seconds int) int {
	if seconds > 0 {
		return 1
	}
	return -1
}

func ephemeralLabel(c *config.RuntimeCfg) string {
	group, private := c.EphemeralGroup > 0, c.EphemeralPrivate > 0
	if group == private {
		return onOff(group)
	}
	return fmt.Sprintf("Grup %s · Privat %s", onOff(group), onOff(private))
}
