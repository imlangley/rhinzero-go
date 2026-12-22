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
		get: func(c *config.RuntimeCfg) string {
			if v := get(c); v > 0 {
				return strconv.Itoa(v)
			}
			return "Default (" + fallback + ")"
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

// batchStyleLabel names one saved delivery mode.
func batchStyleLabel(mode string) string {
	if mode == "album" {
		return "Album"
	}
	return "Carousel"
}

// batchStyleDisplay shows the effective mode, marking a legacy env fallback so
// an unset saved choice never claims to be the operator's own.
func batchStyleDisplay(c *config.RuntimeCfg) string {
	if mode := c.BatchStyleMode(); mode != "" {
		return batchStyleLabel(mode)
	}
	if batchStyleMode(c) == "album" {
		return "Album (env)"
	}
	return "Carousel (default)"
}

var liveSettingOptions = []settingOption{
	boolOption("autotyping", "Indikator mengetik", func(c *config.RuntimeCfg) *bool { return &c.AutoTyping }),
	boolOption("autoreadpc", "Baca chat pribadi", func(c *config.RuntimeCfg) *bool { return &c.AutoReadPC }),
	boolOption("autoreadgc", "Baca chat grup", func(c *config.RuntimeCfg) *bool { return &c.AutoReadGC }),
	boolOption("autoreadsw", "Baca status WhatsApp", func(c *config.RuntimeCfg) *bool { return &c.AutoReadSW }),
	boolOption("linkpreview", "Preview tautan", func(c *config.RuntimeCfg) *bool { return &c.LinkPreview }),
	{
		key: "batch", label: "Tampilan banyak media",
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
	boolOption("partresponse", "AI part response", func(c *config.RuntimeCfg) *bool { return &c.AIInteractive.PartResponse }),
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
				"pengaturan bot belum siap, konfigurasinya belum dimuat. bentar ya.")
		}
		args := cc.Envelope.Args
		if len(args) == 0 {
			return dp.sendSetHub(ctx, cc, 1)
		}
		if len(args) == 1 {
			if page, ok := parseListPageArg(args[0]); ok {
				return dp.sendSetHub(ctx, cc, page)
			}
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
			keys := make([]string, 0, len(liveSettingOptions)+6)
			for _, live := range liveSettingOptions {
				keys = append(keys, live.key)
			}
			keys = append(keys, "menu", "prefix", "ephemeral", "chid", "mode", "autoreactsw")
			cats := make([]string, 0, len(setHubCategories))
			for _, cat := range setHubCategories {
				cats = append(cats, cat.id)
			}
			return &dispatch.UsageError{Message: fmt.Sprintf("pengaturan itu belum gua kenal nih. yang bisa dipilih: %s.\nkategori: %s.", strings.Join(keys, ", "), strings.Join(cats, ", "))}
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
		return "kepake di giliran AI berikutnya. model dan environment tetap; 0 balikin ke default."
	}},
	{id: "grup", title: "Grup", items: []setHubItem{
		{label: "Welcome/leave", key: "setwelcome"},
		{label: "Tambah link grup", key: "addlinkgc"},
		{label: "Daftar link grup", key: "listlinkgc"},
	}},
	{id: "respon", title: "Respon", items: []setHubItem{
		{label: "Set respon", key: "setrespon"},
		{label: "Daftar respon", key: "listrespon"},
	}},
	{id: "media", title: "Media", items: []setHubItem{
		{key: "batch"},
		// setthumb needs attached media, which a picker tap can never supply;
		// the row opens this category and the hint below carries the command.
		{label: "Media menu", key: "media", opener: true},
	}, hint: func(prefix string) string {
		return "pilih pengaturan di bawah. buat media menu: reply atau kirim gambar/video lalu " + uiCommand(prefix+"setthumb") + "."
	}},
	{id: "lanjutan", title: "Lanjutan", items: []setHubItem{
		{label: "Badword", key: "badword"},
		{label: "Custom command", key: "setcmd"},
		{label: "Set plan", key: "setplan"},
		{label: "Tambah kredit", key: "addcredit"},
		{label: "Set affinity", key: "setaffinity"},
		{label: "Daftar affinity", key: "affinitylist"},
		{label: "Reset kredit", key: "resetcredit"},
	}},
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
	if label, value, ok := dp.setHubValue(item.key, cfg); ok {
		return label + " · " + value, prefix + "set " + item.key, true
	}
	if item.label == "" || dp.Router == nil {
		return "", "", false
	}
	if _, ok := dp.Router.Lookup(item.key); !ok {
		return "", "", false
	}
	return item.label, prefix + item.key, true
}

func (dp *Deps) setCategoryRows(cat setHubCategory, cfg *config.RuntimeCfg, prefix string, hub bool) []interactive.ListRow {
	rows := make([]interactive.ListRow, 0, len(cat.items))
	for _, item := range cat.items {
		if item.opener && !hub {
			continue // category openers belong to the hub only
		}
		title, rowID, ok := dp.setItemView(item, cfg, prefix)
		if !ok {
			continue
		}
		if !item.opener {
			if label, value, live := dp.setHubValue(item.key, cfg); live {
				title = listRowTitleValue(label, value)
			}
		}
		rows = append(rows, interactive.ListRow{Title: listRowTitle(title), RowID: rowID})
	}
	return rows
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

type setHubSection struct {
	title string
	rows  []interactive.ListRow
}

// paginateSetHubSections packs whole categories into list pages. A hub that
// already fits one list stays on one page; a larger hub pages 8 content rows
// so two navigation rows still keep the total within listMaxRows.
func paginateSetHubSections(sections []setHubSection) [][]setHubSection {
	total := 0
	for _, sec := range sections {
		total += len(sec.rows)
	}
	if total <= listMaxRows {
		if len(sections) == 0 {
			return [][]setHubSection{{}}
		}
		return [][]setHubSection{sections}
	}
	pages := make([][]setHubSection, 0, listPageCount(total, listPageRows))
	var cur []setHubSection
	used := 0
	flush := func() {
		if len(cur) == 0 {
			return
		}
		pages = append(pages, cur)
		cur = nil
		used = 0
	}
	for _, sec := range sections {
		for start := 0; start < len(sec.rows); start += listPageRows {
			end := min(start+listPageRows, len(sec.rows))
			chunk := setHubSection{title: sec.title, rows: sec.rows[start:end]}
			if used+len(chunk.rows) > listPageRows {
				flush()
			}
			cur = append(cur, chunk)
			used += len(chunk.rows)
		}
	}
	flush()
	if len(pages) == 0 {
		pages = [][]setHubSection{{}}
	}
	return pages
}

func (dp *Deps) sendSetHub(ctx context.Context, cc *dispatch.CommandContext, requestedPage int) error {
	cfg := &dp.Config.Snapshot().Cfg
	prefix := menuPrefix(cc.Envelope.Prefix)
	sections := make([]setHubSection, 0, len(setHubCategories))
	for _, cat := range setHubCategories {
		catRows := dp.setCategoryRows(cat, cfg, prefix, true)
		if len(catRows) == 0 {
			continue
		}
		sections = append(sections, setHubSection{title: cat.title, rows: catRows})
	}
	pages := paginateSetHubSections(sections)
	page := clampListPage(requestedPage, len(pages))
	rows := make([]string, 0, len(liveSettingOptions)+4)
	for _, option := range liveSettingOptions {
		rows = append(rows, uiFact(option.label, option.get(cfg)))
	}
	for _, key := range []string{"menu", "prefix", "ephemeral", "chid"} {
		if label, value, ok := dp.setHubValue(key, cfg); ok {
			rows = append(rows, uiFact(label, value))
		}
	}
	note := "pilih kategori di bawah."
	if len(pages) > 1 {
		note = fmt.Sprintf("pilih kategori di bawah (halaman %d/%d).", page, len(pages))
	}
	text := uiJoin(
		uiCard("PENGATURAN", rows...),
		uiNote(note),
	)
	return dp.deliverSettingCard(ctx, cc, text, func() (*waE2E.Message, error) {
		out := make([]interactive.ListSection, 0, len(pages[page-1])+1)
		for _, sec := range pages[page-1] {
			out = append(out, interactive.ListSection{
				Title:          sec.title,
				HighlightLabel: fmt.Sprintf("%d ITEM", len(sec.rows)),
				Rows:           sec.rows,
			})
		}
		nav := make([]interactive.ListRow, 0, 2)
		if page > 1 {
			nav = append(nav, interactive.ListRow{
				Title: listRowTitle(fmt.Sprintf("Sebelumnya · %d/%d", page-1, len(pages))),
				RowID: fmt.Sprintf("%sset --page=%d", prefix, page-1),
			})
		}
		if page < len(pages) {
			nav = append(nav, interactive.ListRow{
				Title: listRowTitle(fmt.Sprintf("Berikutnya · %d/%d", page+1, len(pages))),
				RowID: fmt.Sprintf("%sset --page=%d", prefix, page+1),
			})
		}
		if len(nav) > 0 {
			out = append(out, interactive.ListSection{
				Title:          "Halaman",
				HighlightLabel: fmt.Sprintf("%d/%d", page, len(pages)),
				Rows:           nav,
			})
		}
		return interactive.BuildListMessage("Pengaturan bot", text, "Menu", dp.botDisplayName(), out)
	})
}

func (dp *Deps) sendSetCategory(ctx context.Context, cc *dispatch.CommandContext, cat setHubCategory) error {
	cfg := &dp.Config.Snapshot().Cfg
	prefix := menuPrefix(cc.Envelope.Prefix)
	rows := make([]string, 0, len(cat.items))
	for _, item := range cat.items {
		if item.opener {
			continue // the hub row that led here would just repeat this view
		}
		if title, _, ok := dp.setItemView(item, cfg, prefix); ok {
			rows = append(rows, uiItem(title))
		}
	}
	if len(rows) == 0 {
		return &dispatch.UsageError{Message: "kategori ini belum punya pengaturan aktif di build ini."}
	}
	note := "pilih pengaturan di bawah."
	if cat.hint != nil {
		note = cat.hint(prefix)
	}
	text := uiJoin(
		uiCard("PENGATURAN · "+strings.ToUpper(cat.title), rows...),
		uiNote(note),
	)
	return dp.deliverSettingCard(ctx, cc, text, func() (*waE2E.Message, error) {
		return interactive.BuildListMessage(cat.title, text, "Menu", dp.botDisplayName(),
			[]interactive.ListSection{{Title: cat.title, HighlightLabel: fmt.Sprintf("%d ITEM", len(rows)), Rows: dp.setCategoryRows(cat, cfg, prefix, false)}})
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
		uiCard("PENGATURAN", uiItem(uiFact(option.label, current))),
		uiNote(example),
	)
	buttons := []interactive.QuickReply{
		{Title: "Aktifkan", ID: prefix + "set " + option.key + " on"},
		{Title: "Matikan", ID: prefix + "set " + option.key + " off"},
		{Title: "Kembali", ID: prefix + "set"},
	}
	switch option.key {
	case "call", "reactsw", "public":
		// Compound values are text-driven; on/off buttons would imply that
		// toggling alone selects the access policy. One text card is the whole
		// delivery here.
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text)
	case "batch":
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

// sendAITuningPicker offers the bounded values as one native list card. The
// body carries the current value, the accepted range and the restart boundary;
// no text card precedes it.
func (dp *Deps) sendAITuningPicker(ctx context.Context, cc *dispatch.CommandContext, option settingOption, current string) error {
	prefix := menuPrefix(cc.Envelope.Prefix)
	text := uiJoin(
		uiCard("PENGATURAN AI",
			uiItem(uiFact(option.label, current)),
			uiItem(fmt.Sprintf("Rentang %d–%d; 0 = default.", option.min, option.max))),
		uiNote("kepake di giliran AI berikutnya. model dan environment tetap ya."),
	)
	return dp.deliverSettingCard(ctx, cc, text, func() (*waE2E.Message, error) {
		rows := make([]interactive.ListRow, 0, len(option.choices)+2)
		for _, value := range option.choices {
			rows = append(rows, interactive.ListRow{
				Title: strconv.Itoa(value),
				RowID: fmt.Sprintf("%sset %s %d", prefix, option.key, value),
			})
		}
		rows = append(rows,
			interactive.ListRow{Title: "Default", RowID: prefix + "set " + option.key + " 0"},
			interactive.ListRow{Title: "Kembali", RowID: prefix + "set ai"},
		)
		return interactive.BuildListMessage(option.label, text, "Pilih", dp.botDisplayName(),
			[]interactive.ListSection{{Title: option.label, Rows: rows}})
	})
}

func settingUsage(prefix string, option *settingOption) string {
	prefix = menuPrefix(prefix)
	if len(option.choices) > 0 {
		middle := option.choices[len(option.choices)/2]
		return usageText("atur "+strings.ToLower(option.label),
			[]string{fmt.Sprintf("%sset %s %d", prefix, option.key, middle)},
			[]string{fmt.Sprintf("0 (default) atau %d–%d", option.min, option.max)})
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
				uiItem("udah disimpan, tapi koneksi WA belum siap buat nerapiin. pengaturan belum kepake di WhatsApp.")))
	}
	states := ephemeral.ScopeStates{All: triState(cfg.Ephemeral), Group: triState(cfg.EphemeralGroup), Private: triState(cfg.EphemeralPrivate)}
	if err := dp.EphemeralToggle(ctx, states, scope, enabled); err != nil {
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
			"pengaturan pesan sementara udah disimpan, tapi WhatsApp belum berhasil diperbarui. coba lagi bentar atau tanya owner ya.")
	}
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
		uiCard("PESAN SEMENTARA", uiItem(uiFact("Diperbarui", ephemeralLabel(cfg)))))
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
		uiNote("on masang timer 24 jam, off matiinnya."),
	)
	return dp.deliverSettingCard(ctx, cc, text, func() (*waE2E.Message, error) {
		sections := []interactive.ListSection{
			{Title: "Grup", HighlightLabel: "GRUP", Rows: []interactive.ListRow{{Title: "Nyalakan grup", RowID: prefix + "set ephemeral group-on"}, {Title: "Matikan grup", RowID: prefix + "set ephemeral group-off"}}},
			{Title: "Privat", HighlightLabel: "PRIBADI", Rows: []interactive.ListRow{{Title: "Nyalakan privat", RowID: prefix + "set ephemeral priv-on"}, {Title: "Matikan privat", RowID: prefix + "set ephemeral priv-off"}}},
			{Title: "Semua chat", Rows: []interactive.ListRow{{Title: "Nyalakan semua", RowID: prefix + "set ephemeral on"}, {Title: "Matikan semua", RowID: prefix + "set ephemeral off"}}},
		}
		return interactive.BuildListMessage("Pesan sementara", text, "Menu", dp.botDisplayName(), sections)
	})
}

// menuTypeLabels is the ordered .set menu picker; labels follow v1
// owner.js:637-646. menuTypes stays the validator for what .menu can render.
var menuTypeLabels = []struct{ id, label string }{
	{"default", "Default"},
	{"catalog", "Catalog"},
	{"location", "Location"},
	{"document", "Document"},
	{"linkpreview", "Link preview"},
	{"interactive-product", "Product quote"},
	{"interactive-order", "Order quote"},
	{"rich", "Rich Meta"},
}

func menuTypeLabel(id string) string {
	for _, mt := range menuTypeLabels {
		if mt.id == id {
			return mt.label
		}
	}
	return id
}

// setMenuType persists cfg.menu.activeType, the default `.menu` variant. Rich
// stays selectable because .menu answers it honestly (unsupportedMenuVariant).
func (dp *Deps) setMenuType(ctx context.Context, cc *dispatch.CommandContext, value string) error {
	prefix := menuPrefix(cc.Envelope.Prefix)
	if value == "" {
		return dp.sendMenuTypePicker(ctx, cc)
	}
	if !menuTypes[value] {
		ids := make([]string, 0, len(menuTypeLabels))
		for _, mt := range menuTypeLabels {
			ids = append(ids, mt.id)
		}
		return &dispatch.UsageError{Message: usageText("tipe menu ga dikenal", []string{prefix + "set menu default"}, ids)}
	}
	if err := dp.Config.Update(func(fc *config.FileConfig) error {
		fc.Cfg.Menu.ActiveType = value
		return nil
	}); err != nil {
		return fmt.Errorf("set menu: %w", err)
	}
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
		uiCard("PENGATURAN", uiItem(uiFact("Tipe menu", menuTypeLabel(value)))))
}

func (dp *Deps) sendMenuTypePicker(ctx context.Context, cc *dispatch.CommandContext) error {
	label := menuTypeLabel(dp.activeMenuType())
	text := uiJoin(
		uiCard("MENU", uiFact("Aktif", label)),
		uiNote("pilih tipe menu di bawah."),
	)
	prefix := menuPrefix(cc.Envelope.Prefix)
	return dp.deliverSettingCard(ctx, cc, text, func() (*waE2E.Message, error) {
		rows := make([]interactive.ListRow, 0, len(menuTypeLabels))
		for _, mt := range menuTypeLabels {
			rows = append(rows, interactive.ListRow{Title: mt.label, RowID: prefix + "set menu " + mt.id})
		}
		return interactive.BuildListMessage("Tipe menu", text, "Pilih", dp.botDisplayName(),
			[]interactive.ListSection{{Title: "Tipe menu", Rows: rows}})
	})
}

// prefixChoices are v1's .set prefix values that have a Go equivalent. v1
// "all" and "none" modes are not ported (ingest only reads a prefix list), so
// the picker never offers them.
var prefixChoices = []struct {
	id, label string
	value     []string
}{
	{".", "Titik (.)", []string{"."}},
	{"!?#/", "Campur ( . ! ? # / )", []string{".", "!", "?", "#", "/"}},
}

func prefixLabel(prefixes []string) string {
	if len(prefixes) == 0 {
		return "(kosong)"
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
			uiCard("PENGATURAN", uiItem(uiFact("Prefix", c.label))))
	}
	return &dispatch.UsageError{Message: usageText("prefix-nya ga dikenal", []string{prefix + "set prefix .", prefix + "set prefix !?#/"}, nil)}
}

func (dp *Deps) sendPrefixPicker(ctx context.Context, cc *dispatch.CommandContext) error {
	cfg := &dp.Config.Snapshot().Cfg
	text := uiJoin(
		uiCard("PREFIX", uiFact("Aktif", prefixLabel(cfg.Prefixes))),
		uiNote("pilih simbol trigger command di bawah."),
	)
	prefix := menuPrefix(cc.Envelope.Prefix)
	return dp.deliverSettingCard(ctx, cc, text, func() (*waE2E.Message, error) {
		rows := make([]interactive.ListRow, 0, len(prefixChoices))
		for _, c := range prefixChoices {
			rows = append(rows, interactive.ListRow{Title: c.label, RowID: prefix + "set prefix " + c.id})
		}
		return interactive.BuildListMessage("Prefix", text, "Pilih", dp.botDisplayName(),
			[]interactive.ListSection{{Title: "Prefix", Rows: rows}})
	})
}

func chidLabel(ch *config.MenuChID) string {
	if ch == nil {
		return "Kosong"
	}
	if strings.TrimSpace(ch.NewsletterJID) != "" || strings.TrimSpace(ch.ChannelURL) != "" {
		return "Set"
	}
	return "Kosong"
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
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
			uiCard("KANAL", uiItem(uiFact("Status", "Dikosongkan"))))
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
	info, err := transport.NewsletterInfoByInvite(ctx, parts[1])
	if err != nil {
		return &dispatch.UsageError{Message: "info channel belum bisa diambil. pengaturan lu belum berubah ya."}
	}
	jid, err := types.ParseJID(strings.TrimSpace(info.JID))
	if err != nil || jid.Server != types.NewsletterServer || jid.User == "" {
		return &dispatch.UsageError{Message: "info channel yang diterima belum valid. pengaturan lu belum berubah ya."}
	}
	if strings.TrimSpace(info.Name) == "" {
		return &dispatch.UsageError{Message: "nama channel belum ada. pengaturan lu belum berubah ya."}
	}
	serverID := 0
	if len(parts) == 3 {
		serverID, _ = strconv.Atoi(parts[2])
	}
	if err := dp.Config.Update(func(fc *config.FileConfig) error {
		ch := &fc.Cfg.Menu.ChID
		if serverID > 0 {
			ch.ServerMessageID = serverID
		} else if strings.TrimSpace(ch.NewsletterJID) != jid.String() {
			// Never carry another channel's message id into the new channel.
			ch.ServerMessageID = 0
		}
		ch.NewsletterJID, ch.NewsletterName, ch.ChannelURL = jid.String(), strings.TrimSpace(info.Name), raw
		return nil
	}); err != nil {
		return fmt.Errorf("set chid: %w", err)
	}
	ch := &dp.Config.Snapshot().Cfg.Menu.ChID
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
		uiCard("KANAL",
			uiItem(uiFact("Nama", orDash(ch.NewsletterName))),
			uiItem(uiFact("ID", orDash(ch.NewsletterJID))),
			uiItem(uiFact("URL", orDash(ch.ChannelURL)))))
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
	note := "URL kanalnya ga berubah (kirim link kalau mau ganti)."
	if strings.TrimSpace(keptURL) == "" {
		note = "URL kanal masih kosong, kirim link channel buat ngisinya."
	}
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
		uiJoin(
			uiCard("KANAL",
				uiItem(uiFact("Nama", orDash(name))),
				uiItem(uiFact("ID", orDash(jid))),
				uiItem(uiFact("URL", orDash(keptURL)))),
			uiNote(note),
		))
}

func (dp *Deps) sendChannelStatus(ctx context.Context, cc *dispatch.CommandContext, note string) error {
	ch := &dp.Config.Snapshot().Cfg.Menu.ChID
	prefix := menuPrefix(cc.Envelope.Prefix)
	if note == "" {
		note = "kirim " + uiCommand(prefix+"set chid <link>") + " atau reply pesan channel lalu " + uiCommand(prefix+"set chid") + "."
	}
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
		uiJoin(
			uiCard("KANAL",
				uiItem(uiFact("ID", orDash(ch.NewsletterJID))),
				uiItem(uiFact("Nama", orDash(ch.NewsletterName))),
				uiItem(uiFact("URL", orDash(ch.ChannelURL)))),
			uiNote(note),
		))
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
