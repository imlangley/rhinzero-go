package commands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai/compaction"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ephemeral"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

type settingOption struct {
	key, label string
	get        func(*config.RuntimeCfg) string
	set        func(*config.RuntimeCfg, string) error
	// raw is the value set accepts, for editors that show the current choice.
	raw func(*config.RuntimeCfg) string
	// Numeric options carry a bounded native list. Zero restores the
	// consumer's fallback (env for rounds, compaction defaults otherwise).
	min, max int
	choices  []int
	fallback string
}

// numericOption exposes one real AIConfig int field with its actual consumer
// bounds. It never accepts arbitrary JSON or values outside that range.
func numericOption(key, label, fallback string, min, max int, choices []int,
	get func(*config.RuntimeCfg) int, set func(*config.RuntimeCfg, int)) settingOption {
	return settingOption{
		key: key, label: label, min: min, max: max, choices: choices, fallback: fallback,
		raw: func(c *config.RuntimeCfg) string { return strconv.Itoa(get(c)) },
		get: func(c *config.RuntimeCfg) string {
			if v := get(c); v > 0 {
				return uiMetric(strconv.Itoa(v))
			}
			return defaultSettingLabel(fallback)
		},
		set: func(c *config.RuntimeCfg, value string) error {
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || (n != 0 && (n < min || n > max)) {
				return fmt.Errorf("gunakan 0 (default) atau angka %d–%d", min, max)
			}
			set(c, n)
			return nil
		},
	}
}

// defaultSettingLabel names an unset numeric value. "env" marks a default that
// comes from deployment config, which has no number worth showing in chat.
func defaultSettingLabel(fallback string) string {
	if fallback == "env" {
		return "Bawaan"
	}
	return "Bawaan (" + uiMetric(fallback) + ")"
}

func boolOption(key, label string, get func(*config.RuntimeCfg) *bool) settingOption {
	return settingOption{key: key, label: label,
		raw: func(c *config.RuntimeCfg) string { return rawOnOff(*get(c)) },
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

// batchStyleLabel names one saved delivery mode.
func batchStyleLabel(mode string) string {
	if mode == "album" {
		return "Album"
	}
	return "Carousel"
}

// batchStyleDisplay shows the effective mode, marking an unset choice as the
// default so it never claims to be the operator's own.
func batchStyleDisplay(c *config.RuntimeCfg) string {
	if mode := c.BatchStyleMode(); mode != "" {
		return batchStyleLabel(mode) + " (tersimpan)"
	}
	if batchStyleMode(c) == "album" {
		return "Album (bawaan)"
	}
	return "Carousel (bawaan)"
}

var liveSettingOptions = []settingOption{
	boolOption("autotyping", "Indikator mengetik", func(c *config.RuntimeCfg) *bool { return &c.AutoTyping }),
	boolOption("autoreadpc", "Baca chat pribadi", func(c *config.RuntimeCfg) *bool { return &c.AutoReadPC }),
	boolOption("autoreadgc", "Baca chat grup", func(c *config.RuntimeCfg) *bool { return &c.AutoReadGC }),
	boolOption("autoreadsw", "Baca status WhatsApp", func(c *config.RuntimeCfg) *bool { return &c.AutoReadSW }),
	boolOption("linkpreview", "Pratinjau tautan", func(c *config.RuntimeCfg) *bool { return &c.LinkPreview }),
	{
		key: "batch", label: "Tampilan banyak media",
		raw: batchStyleMode,
		get: batchStyleDisplay,
		set: func(c *config.RuntimeCfg, value string) error {
			switch value {
			case "carousel", "album":
				c.BatchStyle = value
				return nil
			}
			return fmt.Errorf("gunakan carousel atau album")
		},
	},
	boolOption("ai_private", "AI otomatis di chat pribadi", func(c *config.RuntimeCfg) *bool { return &c.AIInteractive.Private }),
	boolOption("partresponse", "Balasan terpisah", func(c *config.RuntimeCfg) *bool { return &c.AIInteractive.PartResponse }),
	{
		key: "public", label: "Mode akses publik",
		raw: (*config.RuntimeCfg).PublicAccessMode,
		get: publicModeLabel,
		set: func(c *config.RuntimeCfg, value string) error { return c.SetPublicAccessMode(value) },
	},
	{
		key: "call", label: "Panggilan masuk",
		raw: func(c *config.RuntimeCfg) string {
			switch {
			case c.Call.Block && c.Call.Reject:
				return "block-reject"
			case c.Call.Block:
				return "block"
			case c.Call.Reject:
				return "reject"
			}
			return "off"
		},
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
		raw: func(c *config.RuntimeCfg) string {
			if !c.ReactSW.On {
				return "off"
			}
			return strings.Join(append([]string{"on"}, c.ReactSW.Emojis...), " ")
		},
		get: func(c *config.RuntimeCfg) string {
			if !c.ReactSW.On {
				return "Nonaktif"
			}
			if len(c.ReactSW.Emojis) == 0 {
				return "Aktif tanpa emoji"
			}
			return "Aktif " + strings.Join(c.ReactSW.Emojis, "")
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
	numericOption("max_tool_rounds", "Putaran tool AI", "env", 3, 40,
		[]int{3, 8, 15, 24, 40},
		func(c *config.RuntimeCfg) int { return c.AIConfig.MaxToolRounds },
		func(c *config.RuntimeCfg, n int) { c.AIConfig.MaxToolRounds = n }),
	numericOption("compaction_token_threshold", "Ambang ringkasan AI", strconv.Itoa(compaction.DefaultThresholdTokens),
		1_000, compaction.DefaultMaxHistoryTokens,
		[]int{16_000, 32_000, compaction.DefaultThresholdTokens, 128_000, compaction.DefaultMaxHistoryTokens},
		func(c *config.RuntimeCfg) int { return c.AIConfig.CompactionTokenThreshold },
		func(c *config.RuntimeCfg, n int) { c.AIConfig.CompactionTokenThreshold = n }),
	numericOption("max_history_tokens", "Batas riwayat AI", strconv.Itoa(compaction.DefaultMaxHistoryTokens),
		1_000, compaction.DefaultMaxHistoryTokens,
		[]int{5_000, 32_000, 64_000, 128_000, compaction.DefaultMaxHistoryTokens},
		func(c *config.RuntimeCfg) int { return c.AIConfig.MaxHistoryTokens },
		func(c *config.RuntimeCfg, n int) { c.AIConfig.MaxHistoryTokens = n }),
	numericOption("recent_messages_after_compact", "Pesan terbaru setelah ringkas", strconv.Itoa(compaction.DefaultKeepRecentMessages),
		1, 100, []int{5, 10, compaction.DefaultKeepRecentMessages, 50},
		func(c *config.RuntimeCfg) int { return c.AIConfig.RecentMessagesAfterCompact },
		func(c *config.RuntimeCfg, n int) { c.AIConfig.RecentMessagesAfterCompact = n }),
}

// publicModeLabel mirrors v1's publicLabel (owner.js:124-130).
func publicModeLabel(c *config.RuntimeCfg) string {
	switch c.PublicAccessMode() {
	case "on":
		return "Aktif untuk semua chat"
	case "onlypc":
		return "Hanya chat pribadi"
	case "onlygc":
		return "Hanya grup"
	case "onlyjoingc":
		return "Hanya grup yang diikuti"
	default:
		return "Nonaktif"
	}
}

func callSettingLabel(c config.CallCfg) string {
	switch {
	case c.Block && c.Reject:
		return "Blokir dan tolak"
	case c.Block:
		return "Blokir"
	case c.Reject:
		return "Tolak"
	default:
		return "Nonaktif"
	}
}

func (dp *Deps) set() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if dp.Config == nil || dp.Config.Snapshot() == nil {
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
				"pengaturan bot"+NotReady)
		}
		args := cc.Envelope.Args
		// Legacy --page tokens are ignored: the settings hub is one full list.
		if len(args) > 0 {
			kept := make([]string, 0, len(args))
			for _, a := range args {
				if !strings.HasPrefix(strings.TrimSpace(a), "--page=") {
					kept = append(kept, a)
				}
			}
			args = kept
		}
		if len(args) == 0 {
			return dp.sendSetHub(ctx, cc)
		}
		key := strings.ToLower(args[0])
		val := ""
		if len(args) > 1 {
			val = strings.ToLower(strings.Join(args[1:], " "))
		}
		// v1 spellings: .set mode (owner.js:835) and .set autoreactsw
		// (owner.js:782) are the same settings under their old names.
		switch key {
		case "mode":
			key = "public"
		case "autoreactsw":
			key = "reactsw"
		case "on-partresponse":
			key, val = "partresponse", "on"
		case "off-partresponse":
			key, val = "partresponse", "off"
		}
		if key == "chid" {
			// The channel link is case-sensitive; never use the lowercased val.
			return dp.setChID(ctx, cc, strings.TrimSpace(strings.Join(args[1:], " ")))
		}
		if cat := findSetCategory(key); cat != nil {
			return dp.sendSetCategory(ctx, cc, *cat)
		}
		if key == "menu" {
			return dp.setMenuType(ctx, cc, val)
		}
		if key == "prefix" {
			return dp.setPrefix(ctx, cc, val)
		}
		if key == "ephemeral" {
			return dp.setEphemeral(ctx, cc, val)
		}
		option := findLiveSetting(key)
		if option == nil {
			return &dispatch.UsageError{Message: "pengaturan itu belum gua kenal nih. ketik " + uiCommand(menuPrefix(cc.Envelope.Prefix)+"set") + " buat lihat semua pilihannya ya."}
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
			uiCard("Pengaturan", uiItem(uiFact(option.label, option.get(&dp.Config.Snapshot().Cfg)))))
	}
}

// setHubCategories groups the owner controls that actually have an engine in
// Go (v1 owner.js:201-208 categories). Items without a label are live/special
// settings and resolve their current value; labelled items point straight at an
// already registered command and are dropped when that route is absent.
var setHubCategories = []setHubCategory{
	{id: "core", title: "Inti", items: []setHubItem{
		{key: "public"}, {key: "call"},
		{label: "Foto profil", key: "setpp"},
		{label: "Tambah owner", key: "addowner"},
		{label: "Hapus owner", key: "delowner"},
	}},
	{id: "tampilan", title: "Tampilan", items: []setHubItem{
		{key: "menu"}, {key: "prefix"}, {key: "chid"},
	}},
	{id: "otomasi", title: "Otomasi", items: []setHubItem{
		{key: "autotyping"}, {key: "autoreadpc"}, {key: "autoreadgc"}, {key: "autoreadsw"},
		{key: "linkpreview"}, {key: "reactsw"}, {key: "ai_private"},
	}},
	{id: "perilaku", title: "Perilaku", items: []setHubItem{
		{key: "partresponse"}, {key: "ephemeral"},
		{label: "Mode offline", key: "offline"},
		{label: "Mode online", key: "online"},
	}},
	{id: "ai", title: "AI", items: []setHubItem{
		{key: "max_tool_rounds"}, {key: "compaction_token_threshold"},
		{key: "max_history_tokens"}, {key: "recent_messages_after_compact"},
	}, hint: func(string) string {
		return "Berlaku di giliran AI berikutnya. Model AI tidak berubah; 0 mengembalikan nilai bawaan."
	}},
	{id: "grup", title: "Grup", items: []setHubItem{
		{label: "Pesan sambutan", key: "setwelcome"},
		{label: "Tambah tautan grup", key: "addlinkgc"},
		{label: "Daftar tautan grup", key: "listlinkgc"},
	}},
	{id: "respon", title: "Respons", items: []setHubItem{
		{label: "Atur respons", key: "setrespon"},
		{label: "Daftar respons", key: "listrespon"},
	}},
	{id: "media", title: "Media", items: []setHubItem{
		{key: "batch"},
		// setthumb needs attached media, which a picker tap can never supply;
		// the row opens this category and the hint below carries the command.
		{label: "Media menu", key: "media", opener: true},
	}, hint: func(prefix string) string {
		return "Pilih pengaturan di bawah. Untuk media menu, balas atau kirim gambar atau video dengan " + uiCommand(prefix+"setthumb") + "."
	}},
	{id: "lanjutan", title: "Lanjutan", items: []setHubItem{
		{label: "Kata terlarang", key: "badword"},
		{label: "Perintah kustom", key: "setcmd"},
		{label: "Atur paket", key: "setplan"},
		{label: "Tambah kredit", key: "addcredit"},
		{label: "Atur affinity", key: "setaffinity"},
		{label: "Daftar affinity", key: "affinitylist"},
		{label: "Reset kredit", key: "resetcredit"},
	}},
}

// settingPurposes explains each hub row. It is the section heading above the
// row, so it must say what the setting does without repeating the row label.
var settingPurposes = map[string]string{
	"public": "Siapa saja yang bisa memakai bot", "call": "Tindakan saat bot ditelepon",
	"setpp": "Ganti gambar akun bot", "addowner": "Beri akses pengelola", "delowner": "Cabut akses pengelola",
	"menu": "Bentuk pesan saat menu dibuka", "prefix": "Simbol di depan perintah", "chid": "Tujuan tombol kanal di menu",
	"autotyping": "Tampilkan status sedang menulis", "autoreadpc": "Centang biru untuk pesan pribadi",
	"autoreadgc": "Centang biru untuk pesan di grup", "autoreadsw": "Lihat status kontak secara otomatis",
	"linkpreview": "Kartu ringkasan untuk URL", "reactsw": "Beri emoji pada status kontak",
	"ai_private": "Balas pesan pribadi tanpa perintah", "partresponse": "Kirim jawaban AI dalam beberapa bubble",
	"ephemeral": "Hapus pesan otomatis setelah 24 jam", "offline": "Sembunyikan kehadiran bot", "online": "Tampilkan kehadiran bot",
	"max_tool_rounds":               "Batas langkah AI saat memakai fitur",
	"compaction_token_threshold":    "Kapan percakapan panjang diringkas",
	"max_history_tokens":            "Jumlah konteks yang diingat AI",
	"recent_messages_after_compact": "Pesan yang tetap utuh sesudah diringkas",
	"setwelcome":                    "Teks saat anggota masuk atau keluar",
	"addlinkgc":                     "Simpan undangan grup resmi", "listlinkgc": "Lihat undangan grup tersimpan",
	"setrespon": "Buat balasan otomatis", "listrespon": "Lihat balasan otomatis tersimpan",
	"batch": "Susunan saat mengirim beberapa file", "media": "Gambar atau video pembuka menu",
	"badword": "Saring kata kasar di grup", "setcmd": "Buat pintasan sendiri", "setplan": "Ubah langganan pengguna",
	"addcredit": "Isi saldo pengguna", "setaffinity": "Ubah tingkat kedekatan pengguna",
	"affinitylist": "Lihat tingkat kedekatan pengguna", "resetcredit": "Kembalikan saldo ke jatah awal",
}

type setHubCategory struct {
	id, title string
	items     []setHubItem
	// hint replaces the generic picker note when the category needs a command
	// that no row can carry (setthumb needs attached media).
	hint func(prefix string) string
}

type setHubItem struct {
	label, key string
	// opener marks a row that opens a category view instead of running a
	// command, so only the hub lists it.
	opener bool
}

func findSetCategory(id string) *setHubCategory {
	for i := range setHubCategories {
		if setHubCategories[i].id == id {
			return &setHubCategories[i]
		}
	}
	return nil
}

// setHubValue resolves a live or special setting to its label and current
// value. ok=false marks a plain command reference.
func (dp *Deps) setHubValue(key string, cfg *config.RuntimeCfg) (string, string, bool) {
	if option := findLiveSetting(key); option != nil {
		return option.label, option.get(cfg), true
	}
	switch key {
	case "menu":
		return "Tipe menu", menuTypeLabel(dp.activeMenuType()), true
	case "prefix":
		return "Prefix", prefixLabel(cfg.Prefixes), true
	case "ephemeral":
		return "Pesan sementara", ephemeralLabel(cfg), true
	case "chid":
		return "Kanal menu", chidLabel(&cfg.Menu.ChID), true
	}
	return "", "", false
}

// setItemView returns a row title and target ID, or ok=false when a command
// item has no registered route (never a dead row).
func (dp *Deps) setItemView(item setHubItem, cfg *config.RuntimeCfg, prefix string) (string, string, bool) {
	if item.opener {
		if findSetCategory(item.key) == nil {
			return "", "", false
		}
		return item.label, prefix + "set " + item.key, true
	}
	if label, _, ok := dp.setHubValue(item.key, cfg); ok {
		return label, prefix + "set " + item.key, true
	}
	if item.label == "" || dp.Router == nil {
		return "", "", false
	}
	if _, ok := dp.Router.Lookup(item.key); !ok {
		return "", "", false
	}
	return item.label, prefix + item.key, true
}

// setCategorySections gives every available setting its own section: purpose as
// heading, name as row title, current value as row description.
func (dp *Deps) setCategorySections(cat setHubCategory, cfg *config.RuntimeCfg, prefix string, hub bool) []interactive.ListSection {
	sections := make([]interactive.ListSection, 0, len(cat.items))
	for _, item := range cat.items {
		if item.opener && !hub {
			continue
		}
		title, rowID, ok := dp.setItemView(item, cfg, prefix)
		if !ok {
			continue
		}
		description := "Pilih untuk membuka."
		if label, value, live := dp.setHubValue(item.key, cfg); live {
			title = label
			description = "Saat ini: " + value + ". Pilih untuk mengubah."
		}
		short, full := listRowTitleDescription(title)
		if full != "" {
			description = strings.TrimSpace(full + ". " + description)
		}
		sections = append(sections, interactive.ListSection{
			Title: fallback(settingPurposes[item.key], "Pengaturan "+strings.ToLower(cat.title)),
			Rows:  []interactive.ListRow{{Title: short, Description: description, RowID: rowID}},
		})
	}
	return sections
}

// deliverSettingCard is the one-message contract for every .set view: the
// interactive picker carries the full status/instructions when the adapter can
// build and send it; the same card goes out as text only when the adapter is
// absent, construction failed before any send, or the server definitively
// rejected the stanza. Any other (ambiguous) send error keeps its cause and is
// returned without a second delivery.
func (dp *Deps) deliverSettingCard(ctx context.Context, cc *dispatch.CommandContext, text string, build func() (*waE2E.Message, error)) error {
	if dp.InteractiveSender != nil {
		msg, err := build()
		if err != nil {
			slog.Warn("set_interactive_build_failed", "err", err.Error())
		} else if sendErr := dp.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg); sendErr == nil {
			cc.MarkEffect()
			return nil
		} else if !errors.Is(sendErr, whatsmeow.ErrServerReturnedError) {
			return fmt.Errorf("set interactive: %w", sendErr)
		}
		// A definitive rejection means the stanza was not delivered, so the
		// one text card below is a fallback, not a duplicate.
	}
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text)
}

// sendSetHub sends the complete settings hub as one native scrollable list;
// every setting row gets its own descriptive section and stable action ID.
func (dp *Deps) sendSetHub(ctx context.Context, cc *dispatch.CommandContext) error {
	cfg := &dp.Config.Snapshot().Cfg
	prefix := menuPrefix(cc.Envelope.Prefix)
	sections := make([]interactive.ListSection, 0, len(settingPurposes))
	for _, cat := range setHubCategories {
		sections = append(sections, dp.setCategorySections(cat, cfg, prefix, true)...)
	}
	facts := make([]string, 0, len(liveSettingOptions)+4)
	for _, option := range liveSettingOptions {
		facts = append(facts, uiFact(option.label, option.get(cfg)))
	}
	for _, key := range []string{"menu", "prefix", "ephemeral", "chid"} {
		if label, value, ok := dp.setHubValue(key, cfg); ok {
			facts = append(facts, uiFact(label, value))
		}
	}
	text := uiCard("Pengaturan", facts...)
	// The list rows carry every current value; only the text fallback needs
	// the values in the message itself.
	body := uiCard("Pengaturan", "Pilih pengaturan yang mau diubah. Nilai saat ini ada di tiap pilihan.")
	return dp.deliverSettingCard(ctx, cc, text, func() (*waE2E.Message, error) {
		return interactive.BuildListMessage("Pengaturan bot", body, "Pilih Pengaturan", dp.botDisplayName(), sections, "Pengaturan")
	})
}

func (dp *Deps) sendSetCategory(ctx context.Context, cc *dispatch.CommandContext, cat setHubCategory) error {
	cfg := &dp.Config.Snapshot().Cfg
	prefix := menuPrefix(cc.Envelope.Prefix)
	sections := dp.setCategorySections(cat, cfg, prefix, false)
	if len(sections) == 0 {
		return &dispatch.UsageError{Message: "kategori ini belum punya pengaturan yang bisa dipakai."}
	}
	rows := make([]string, 0, len(cat.items))
	for _, item := range cat.items {
		if item.opener {
			continue
		}
		if label, value, live := dp.setHubValue(item.key, cfg); live {
			rows = append(rows, uiFact(label, value))
			continue
		}
		if title, _, ok := dp.setItemView(item, cfg, prefix); ok {
			rows = append(rows, uiItem(title))
		}
	}
	note := "Pilih pengaturan di bawah."
	if cat.hint != nil {
		note = cat.hint(prefix)
	}
	heading := "Pengaturan · " + cat.title
	text := uiJoin(uiCard(heading, rows...), uiNote(note))
	body := uiJoin(uiCard(heading), uiNote(note))
	return dp.deliverSettingCard(ctx, cc, text, func() (*waE2E.Message, error) {
		return interactive.BuildListMessage(cat.title, body, "Pilih Pengaturan", dp.botDisplayName(), sections, "Pengaturan "+cat.title)
	})
}

func (dp *Deps) sendSettingActions(ctx context.Context, cc *dispatch.CommandContext, option settingOption) error {
	current := option.get(&dp.Config.Snapshot().Cfg)
	if len(option.choices) > 0 {
		return dp.sendAITuningPicker(ctx, cc, option, current)
	}
	prefix := menuPrefix(cc.Envelope.Prefix)
	example := ""
	switch option.key {
	case "call":
		example = "contoh: " + uiCommand(prefix+"set call block")
	case "reactsw":
		example = "contoh: " + uiCommand(prefix+"set reactsw on <emoji1> <emoji2>") + " atau " + uiCommand(prefix+"set reactsw off")
	case "public":
		example = "contoh: " + uiCommand(prefix+"set public on") + ", " + uiCommand(prefix+"set public onlygc") + ", atau " + uiCommand(prefix+"set public onlyjoingc")
	case "batch":
		example = "contoh: " + uiCommand(prefix+"set batch carousel") + " atau " + uiCommand(prefix+"set batch album")
	default:
		example = "contoh: " + uiCommand(prefix+"set "+option.key+" on") + " atau " + uiCommand(prefix+"set "+option.key+" off")
	}
	text := uiJoin(
		uiCard("Pengaturan", uiItem(uiFact(option.label, current))),
		uiNote(example),
	)
	buttons := []interactive.QuickReply{
		{Title: "Aktifkan", ID: prefix + "set " + option.key + " on"},
		{Title: "Matikan", ID: prefix + "set " + option.key + " off"},
		{Title: "Kembali", ID: prefix + "set"},
	}
	if choices, ok := settingValueChoices[option.key]; ok {
		return dp.sendSettingChoices(ctx, cc, option, current, choices, text)
	}
	if option.key == "batch" {
		buttons = []interactive.QuickReply{
			{Title: "Carousel", ID: prefix + "set batch carousel"},
			{Title: "Album", ID: prefix + "set batch album"},
			{Title: "Kembali", ID: prefix + "set"},
		}
	}
	return dp.deliverSettingCard(ctx, cc, text, func() (*waE2E.Message, error) {
		return interactive.BuildNativeFlowQuickReplies(option.label, text, "Rhin", buttons)
	})
}

// settingValueChoices are the values of the settings that are more than on/off.
var settingValueChoices = map[string][]struct{ value, title, description string }{
	"call": {
		{"off", "Nonaktif", "Panggilan dibiarkan saja"},
		{"reject", "Tolak", "Panggilan langsung ditolak"},
		{"block", "Blokir", "Penelepon langsung diblokir"},
		{"block-reject", "Blokir dan tolak", "Ditolak lalu penelepon diblokir"},
	},
	"public": {
		{"off", "Nonaktif", "Hanya owner yang dilayani"},
		{"on", "Semua chat", "Chat pribadi dan semua grup"},
		{"onlypc", "Hanya chat pribadi", "Grup tidak dilayani"},
		{"onlygc", "Hanya grup", "Chat pribadi tidak dilayani"},
		{"onlyjoingc", "Hanya grup yang diikuti", "Grup yang sudah terdaftar"},
	},
	// Any emoji can still be typed; these are the ready-made picks.
	"reactsw": {
		{"off", "Nonaktif", "Status tidak diberi reaksi"},
		{"on ❤️", "Aktif ❤️", "Reaksi hati"},
		{"on 👍", "Aktif 👍", "Reaksi jempol"},
		{"on 🔥", "Aktif 🔥", "Reaksi api"},
	},
}

// sendSettingChoices lists the values of one setting; a tap applies it.
func (dp *Deps) sendSettingChoices(ctx context.Context, cc *dispatch.CommandContext, option settingOption, current string,
	choices []struct{ value, title, description string }, fallbackText string) error {
	prefix := menuPrefix(cc.Envelope.Prefix)
	body := uiCard("Pengaturan", uiItem(uiFact(option.label, current)))
	if option.key == "reactsw" {
		body = uiJoin(body, uiNote("Emoji lain: "+uiCommand(prefix+"set reactsw on <emoji>")))
	}
	return dp.deliverSettingCard(ctx, cc, fallbackText, func() (*waE2E.Message, error) {
		rows := make([]interactive.ListRow, 0, len(choices)+1)
		for _, choice := range choices {
			rows = append(rows, interactive.ListRow{Title: choice.title, Description: choice.description, RowID: prefix + "set " + option.key + " " + choice.value})
		}
		rows = append(rows, interactive.ListRow{Title: "Kembali", Description: "Buka daftar pengaturan", RowID: prefix + "set"})
		return interactive.BuildListMessage(option.label, body, "Pilih Nilai", dp.botDisplayName(), listSingleRowSections("Pilihan", rows), option.label)
	})
}

// sendAITuningPicker offers the bounded values as one native list card. The
// body carries the current value, the accepted range and the restart boundary;
// no text card precedes it.
func (dp *Deps) sendAITuningPicker(ctx context.Context, cc *dispatch.CommandContext, option settingOption, current string) error {
	prefix := menuPrefix(cc.Envelope.Prefix)
	text := uiJoin(
		uiCard("Pengaturan AI",
			uiItem(uiFact(option.label, current)),
			uiItem("Rentang "+settingRange(option)+"; 0 = bawaan.")),
		uiNote("Berlaku di giliran AI berikutnya. Model AI tidak berubah."),
	)
	return dp.deliverSettingCard(ctx, cc, text, func() (*waE2E.Message, error) {
		rows := make([]interactive.ListRow, 0, len(option.choices)+2)
		for _, value := range option.choices {
			rows = append(rows, interactive.ListRow{
				Title: uiMetric(strconv.Itoa(value)),
				RowID: fmt.Sprintf("%sset %s %d", prefix, option.key, value),
			})
		}
		rows = append(rows,
			interactive.ListRow{Title: "Pakai nilai bawaan", Description: "Batalkan perubahan nilai ini", RowID: prefix + "set " + option.key + " 0"},
			interactive.ListRow{Title: "Kembali ke pengaturan AI", Description: "Buka daftar pengaturan", RowID: prefix + "set ai"},
		)
		return interactive.BuildListMessage(option.label, text, "Pilih Nilai", dp.botDisplayName(),
			listSingleRowSections("Pilihan", rows), option.label)
	})
}

func settingRange(option settingOption) string {
	return uiMetric(strconv.Itoa(option.min)) + "–" + uiMetric(strconv.Itoa(option.max))
}

func settingUsage(prefix string, option *settingOption) string {
	prefix = menuPrefix(prefix)
	if len(option.choices) > 0 {
		middle := option.choices[len(option.choices)/2]
		return usageText("atur "+strings.ToLower(option.label),
			[]string{fmt.Sprintf("%sset %s %d", prefix, option.key, middle)},
			[]string{"0 (bawaan)", settingRange(*option)})
	}
	switch option.key {
	case "call":
		return usageText("atur respons panggilan masuk", []string{prefix + "set call off", prefix + "set call reject", prefix + "set call block-reject"}, nil)
	case "reactsw":
		return usageText("atur reaksi otomatis ke status", []string{prefix + "set reactsw on <emoji1> <emoji2>", prefix + "set reactsw off"}, nil)
	case "public":
		return usageText("atur mode akses bot", []string{prefix + "set public on", prefix + "set public off", prefix + "set public onlypc", prefix + "set public onlygc", prefix + "set public onlyjoingc"}, nil)
	case "batch":
		return usageText("atur tampilan batch media", []string{prefix + "set batch carousel", prefix + "set batch album"}, []string{"carousel", "album"})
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
		applyEphemeral(&fc.Cfg, value)
		return nil
	}); err != nil {
		return fmt.Errorf("set ephemeral: %w", err)
	}
	cfg := &dp.Config.Snapshot().Cfg
	if dp.EphemeralToggle == nil {
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
			uiCard("Pesan Sementara",
				uiItem(uiFact("Tersimpan", ephemeralLabel(cfg))),
				uiItem("udah disimpan, tapi koneksi WA belum siap buat nerapin. pengaturan belum kepake di WhatsApp.")))
	}
	if err := dp.EphemeralToggle(ctx, ephemeralStates(cfg), scope, enabled); err != nil {
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
			"pengaturan pesan sementara udah disimpan, tapi WhatsApp belum berhasil diperbarui. coba lagi bentar atau tanya owner ya.")
	}
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
		uiCard("Pesan Sementara", uiItem(uiFact("Diperbarui", ephemeralLabel(cfg)))))
}

func (dp *Deps) sendEphemeralHub(ctx context.Context, cc *dispatch.CommandContext) error {
	cfg := &dp.Config.Snapshot().Cfg
	prefix := menuPrefix(cc.Envelope.Prefix)
	text := uiJoin(
		uiCard("Pesan Sementara",
			uiFact("Status", ephemeralLabel(cfg)),
			uiFact("Grup", onOff(cfg.EphemeralGroup > 0)),
			uiFact("Privat", onOff(cfg.EphemeralPrivate > 0)),
		),
		uiNote("Pesan terhapus otomatis setelah 24 jam saat fitur aktif."),
	)
	return dp.deliverSettingCard(ctx, cc, text, func() (*waE2E.Message, error) {
		rows := []interactive.ListRow{
			{Title: "Grup · nyalakan", Description: "Aktifkan timer 24 jam untuk pesan grup", RowID: prefix + "set ephemeral group-on"},
			{Title: "Grup · matikan", Description: "Nonaktifkan timer pesan grup", RowID: prefix + "set ephemeral group-off"},
			{Title: "Privat · nyalakan", Description: "Aktifkan timer 24 jam untuk chat pribadi", RowID: prefix + "set ephemeral priv-on"},
			{Title: "Privat · matikan", Description: "Nonaktifkan timer chat pribadi", RowID: prefix + "set ephemeral priv-off"},
			{Title: "Semua chat · nyalakan", Description: "Aktifkan timer 24 jam untuk semua chat", RowID: prefix + "set ephemeral on"},
			{Title: "Semua chat · matikan", Description: "Nonaktifkan timer untuk semua chat", RowID: prefix + "set ephemeral off"},
		}
		return interactive.BuildListMessage("Pesan sementara", text, "Pilih Tindakan", dp.botDisplayName(), listSingleRowSections("Tindakan", rows), "Pesan sementara")
	})
}

// menuTypeLabels is the ordered .set menu picker; labels follow v1
// owner.js:637-646. menuTypes stays the validator for what .menu can render.
var menuTypeLabels = []struct{ id, label, description string }{
	{"default", "Standar", "Menu interaktif dengan header bawaan"},
	{"catalog", "Katalog", "Ringkasan menu dan daftar kategori"},
	{"location", "Lokasi", "Menu dengan kartu lokasi WhatsApp"},
	{"document", "Dokumen", "Menu berlabel dokumen bila thumbnail tersedia"},
	{"linkpreview", "Pratinjau tautan", "Menu dengan header dan tombol kanal"},
	{"interactive-product", "Kartu produk", "Menu dengan kutipan kartu produk"},
	{"interactive-order", "Kartu pesanan", "Menu dengan kutipan kartu pesanan"},
	{"rich", "Rich", "Tidak tersedia; pilihan ini hanya menjelaskan status"},
}

func menuTypeLabel(id string) string {
	for _, mt := range menuTypeLabels {
		if mt.id == id {
			return mt.label
		}
	}
	return id
}

// setMenuType persists cfg.menu.activeType, the default `.menu` variant. Typed
// rich stays accepted because .menu answers it honestly
// (unsupportedMenuVariant); the picker does not offer it.
func (dp *Deps) setMenuType(ctx context.Context, cc *dispatch.CommandContext, value string) error {
	prefix := menuPrefix(cc.Envelope.Prefix)
	if value == "" {
		return dp.sendMenuTypePicker(ctx, cc)
	}
	if !menuTypes[value] {
		return &dispatch.UsageError{Message: "tipe menu itu ga ada nih. ketik " + uiCommand(prefix+"set menu") + " buat lihat pilihannya ya."}
	}
	if err := dp.Config.Update(func(fc *config.FileConfig) error {
		fc.Cfg.Menu.ActiveType = value
		return nil
	}); err != nil {
		return fmt.Errorf("set menu: %w", err)
	}
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
		uiCard("Pengaturan", uiItem(uiFact("Tipe menu", menuTypeLabel(value)))))
}

func (dp *Deps) sendMenuTypePicker(ctx context.Context, cc *dispatch.CommandContext) error {
	label := menuTypeLabel(dp.activeMenuType())
	text := uiJoin(
		uiCard("Tipe Menu", uiFact("Aktif", label)),
		uiNote("Pilih tipe menu di bawah."),
	)
	prefix := menuPrefix(cc.Envelope.Prefix)
	return dp.deliverSettingCard(ctx, cc, text, func() (*waE2E.Message, error) {
		rows := make([]interactive.ListRow, 0, len(menuTypeLabels))
		for _, mt := range menuTypeLabels {
			if mt.id == "rich" {
				continue // never offer a menu that cannot be sent
			}
			rows = append(rows, interactive.ListRow{Title: mt.label, Description: mt.description, RowID: prefix + "set menu " + mt.id})
		}
		return interactive.BuildListMessage("Tipe Menu", text, "Pilih Tipe", dp.botDisplayName(), listSingleRowSections("Tipe", rows), "Tipe Menu")
	})
}

// prefixChoices are v1's .set prefix values that have a Go equivalent. v1
// "all" and "none" modes are not ported (ingest only reads a prefix list), so
// the picker never offers them.
var prefixChoices = []struct {
	id, label, description string
	value                  []string
}{
	{".", "Titik (.)", "Hanya satu simbol", []string{"."}},
	{"!?#/", "Campur ( . ! ? # / )", "Lima simbol sekaligus", []string{".", "!", "?", "#", "/"}},
}

func prefixLabel(prefixes []string) string {
	if len(prefixes) == 0 {
		return "Belum diatur"
	}
	joined := strings.Join(prefixes, "")
	for _, c := range prefixChoices {
		if strings.Join(c.value, "") == joined {
			return c.label
		}
	}
	return joined
}

func (dp *Deps) setPrefix(ctx context.Context, cc *dispatch.CommandContext, value string) error {
	prefix := menuPrefix(cc.Envelope.Prefix)
	if value == "" {
		return dp.sendPrefixPicker(ctx, cc)
	}
	for _, c := range prefixChoices {
		if c.id != value {
			continue
		}
		next := append([]string(nil), c.value...)
		if err := dp.Config.Update(func(fc *config.FileConfig) error {
			fc.Cfg.Prefixes = next
			return nil
		}); err != nil {
			return fmt.Errorf("set prefix: %w", err)
		}
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
			uiCard("Pengaturan", uiItem(uiFact("Prefix", c.label))))
	}
	return &dispatch.UsageError{Message: usageText("prefix-nya ga dikenal", []string{prefix + "set prefix .", prefix + "set prefix !?#/"}, nil)}
}

func (dp *Deps) sendPrefixPicker(ctx context.Context, cc *dispatch.CommandContext) error {
	cfg := &dp.Config.Snapshot().Cfg
	text := uiJoin(
		uiCard("Prefix", uiFact("Aktif", prefixLabel(cfg.Prefixes))),
		uiNote("Pilih awalan perintah di bawah."),
	)
	prefix := menuPrefix(cc.Envelope.Prefix)
	return dp.deliverSettingCard(ctx, cc, text, func() (*waE2E.Message, error) {
		rows := make([]interactive.ListRow, 0, len(prefixChoices))
		for _, c := range prefixChoices {
			rows = append(rows, interactive.ListRow{Title: c.label, Description: c.description, RowID: prefix + "set prefix " + c.id})
		}
		return interactive.BuildListMessage("Prefix", text, "Pilih Prefix", dp.botDisplayName(), listSingleRowSections("Pilihan simbol", rows), "Prefix")
	})
}

func chidLabel(ch *config.MenuChID) string {
	if ch == nil {
		return "Belum diatur"
	}
	if strings.TrimSpace(ch.NewsletterJID) != "" || strings.TrimSpace(ch.ChannelURL) != "" {
		return "Terpasang"
	}
	return "Belum diatur"
}

// setChID owns cfg.menu.chId, which feeds the menu CTA (ChannelURL) and the
// welcome linkpreview (NewsletterJID/Name/ServerMessageID). The link is stored
// exactly as typed; the reply path never clears an existing URL.
func (dp *Deps) setChID(ctx context.Context, cc *dispatch.CommandContext, raw string) error {
	prefix := menuPrefix(cc.Envelope.Prefix)
	switch strings.ToLower(raw) {
	case "reset", "clear":
		if err := dp.Config.Update(func(fc *config.FileConfig) error {
			fc.Cfg.Menu.ChID = config.MenuChID{}
			return nil
		}); err != nil {
			return fmt.Errorf("set chid: %w", err)
		}
		return replyText(ctx, cc, "kanal menunya udah gua kosongin ya.")
	case "status":
		return dp.sendChannelStatus(ctx, cc, "")
	}
	if raw != "" {
		return dp.setChIDFromLink(ctx, cc, prefix, raw)
	}
	if cc.Envelope.Quoted != nil {
		if jid, name, serverID, ok := newsletterForwardedInfo(cc.Envelope.Quoted.RawQuoted); ok {
			return dp.setChIDFromQuote(ctx, cc, jid, name, serverID)
		}
	}
	return dp.sendChannelStatus(ctx, cc, "")
}

func (dp *Deps) setChIDFromLink(ctx context.Context, cc *dispatch.CommandContext, prefix, raw string) error {
	parts, ok := parseChannelURL(raw)
	if !ok {
		return &dispatch.UsageError{Message: usageText("atur kanal menu", []string{prefix + "set chid https://whatsapp.com/channel/xxxx", prefix + "set chid reset"}, nil)}
	}
	transport, ok := newsletterTransport(dp, cc)
	if !ok {
		return &dispatch.UsageError{Message: "fitur channel belum siap karena WhatsApp belum nyambung. pengaturan lu belum berubah ya."}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	apply, err := channelFromLink(ctx, transport, parts, raw)
	if err != nil {
		return err
	}
	if err := dp.Config.Update(apply); err != nil {
		return fmt.Errorf("set chid: %w", err)
	}
	ch := &dp.Config.Snapshot().Cfg.Menu.ChID
	return dp.replyChannelCard(ctx, cc, ch.NewsletterName, ch.NewsletterJID, ch.ChannelURL, "")
}

// channelFromLink looks a channel up and returns the change that makes it the
// menu channel. Nothing is changed when the lookup fails.
func channelFromLink(ctx context.Context, transport NewsletterTransport, parts []string, raw string) (func(*config.FileConfig) error, error) {
	info, err := transport.NewsletterInfoByInvite(ctx, parts[1])
	if err != nil {
		return nil, &dispatch.UsageError{Message: "info channel belum bisa diambil. pengaturan lu belum berubah ya."}
	}
	jid, err := types.ParseJID(strings.TrimSpace(info.JID))
	if err != nil || jid.Server != types.NewsletterServer || jid.User == "" {
		return nil, &dispatch.UsageError{Message: "info channel yang diterima belum valid. pengaturan lu belum berubah ya."}
	}
	if strings.TrimSpace(info.Name) == "" {
		return nil, &dispatch.UsageError{Message: "nama channel belum ada. pengaturan lu belum berubah ya."}
	}
	serverID := 0
	if len(parts) == 3 {
		serverID, _ = strconv.Atoi(parts[2])
	}
	return func(fc *config.FileConfig) error {
		ch := &fc.Cfg.Menu.ChID
		if serverID > 0 {
			ch.ServerMessageID = serverID
		} else if strings.TrimSpace(ch.NewsletterJID) != jid.String() {
			// Never carry another channel's message id into the new channel.
			ch.ServerMessageID = 0
		}
		ch.NewsletterJID, ch.NewsletterName, ch.ChannelURL = jid.String(), strings.TrimSpace(info.Name), raw
		return nil
	}, nil
}

// replyChannelCard shows the menu channel; its link is a button, never a raw
// address. The ID stays visible because the owner matches it with .getchid.
func (dp *Deps) replyChannelCard(ctx context.Context, cc *dispatch.CommandContext, name, jid, link, note string) error {
	rows := []string{uiFact("Nama", fallback(strings.TrimSpace(name), "Belum diatur"))}
	if jid = strings.TrimSpace(jid); jid != "" {
		rows = append(rows, uiFact("ID", uiCommand(jid)))
	}
	links := catalogCTAs(link, "Buka Kanal")
	if len(links) == 0 {
		rows = append(rows, uiFact("Tautan", "Belum diatur"))
	}
	if note != "" {
		note = uiNote(note)
	}
	body := uiJoin(uiCard("Kanal Menu", rows...), note)
	if len(links) == 0 {
		return replyText(ctx, cc, body)
	}
	return dp.replyResultLinks(ctx, cc, "Kanal Menu", body, links)
}

func (dp *Deps) setChIDFromQuote(ctx context.Context, cc *dispatch.CommandContext, jid, name string, serverID int) error {
	var keptURL string
	if err := dp.Config.Update(func(fc *config.FileConfig) error {
		ch := &fc.Cfg.Menu.ChID
		keptURL = ch.ChannelURL
		ch.NewsletterJID, ch.NewsletterName = jid, name
		if serverID > 0 {
			ch.ServerMessageID = serverID
		}
		return nil
	}); err != nil {
		return fmt.Errorf("set chid: %w", err)
	}
	note := "Tautan kanal tidak berubah. Kirim tautan baru untuk menggantinya."
	if strings.TrimSpace(keptURL) == "" {
		note = "Kirim tautan kanal untuk melengkapinya."
	}
	return dp.replyChannelCard(ctx, cc, name, jid, keptURL, note)
}

func (dp *Deps) sendChannelStatus(ctx context.Context, cc *dispatch.CommandContext, note string) error {
	ch := &dp.Config.Snapshot().Cfg.Menu.ChID
	prefix := menuPrefix(cc.Envelope.Prefix)
	if note == "" {
		note = "Ganti dengan " + uiCommand(prefix+"set chid <tautan>") + " atau balas pesan kanal dengan " + uiCommand(prefix+"set chid") + "."
	}
	return dp.replyChannelCard(ctx, cc, ch.NewsletterName, ch.NewsletterJID, ch.ChannelURL, note)
}

// newsletterForwardedInfo extracts the channel identity from a quoted channel
// post's forwardedNewsletterMessageInfo. Quick enough for the common channel
// post leaves; shortcut: other leaf types fall back to the link flow.
func newsletterForwardedInfo(raw *waE2E.Message) (jid, name string, serverID int, ok bool) {
	if raw == nil {
		return "", "", 0, false
	}
	inner, _ := ingest.UnwrapMessage(raw)
	if inner == nil {
		return "", "", 0, false
	}
	var ci *waE2E.ContextInfo
	switch {
	case inner.GetExtendedTextMessage() != nil:
		ci = inner.GetExtendedTextMessage().GetContextInfo()
	case inner.GetImageMessage() != nil:
		ci = inner.GetImageMessage().GetContextInfo()
	case inner.GetVideoMessage() != nil:
		ci = inner.GetVideoMessage().GetContextInfo()
	case inner.GetPtvMessage() != nil:
		ci = inner.GetPtvMessage().GetContextInfo()
	case inner.GetDocumentMessage() != nil:
		ci = inner.GetDocumentMessage().GetContextInfo()
	case inner.GetAudioMessage() != nil:
		ci = inner.GetAudioMessage().GetContextInfo()
	case inner.GetStickerMessage() != nil:
		ci = inner.GetStickerMessage().GetContextInfo()
	}
	info := ci.GetForwardedNewsletterMessageInfo()
	if info == nil {
		return "", "", 0, false
	}
	parsed, err := types.ParseJID(strings.TrimSpace(info.GetNewsletterJID()))
	if err != nil || parsed.Server != types.NewsletterServer || parsed.User == "" {
		return "", "", 0, false
	}
	name = strings.TrimSpace(info.GetNewsletterName())
	if name == "" {
		return "", "", 0, false
	}
	return parsed.String(), name, int(info.GetServerMessageID()), true
}

// menuPrefix returns the active command prefix. Empty means no-prefix mode, so
// hints render as `menu`, never `.menu`.
func menuPrefix(prefix string) string {
	return strings.TrimSpace(prefix)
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
		return "Aktif"
	}
	return "Nonaktif"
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
