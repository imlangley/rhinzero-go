// rhinapi_info.go — R10 RhinAPI info, religi, radio, random and tools commands.
package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

var rhinapiInfoADM4Pattern = regexp.MustCompile(`^[0-9]{2}(\.[0-9]{2}){1,2}(\.[0-9]{4})?$`)

const (
	rhinapiInfoMaxOutputBytes = 1 << 20
	rhinapiInfoMenuPageRows   = 8
	rhinapiInfoResultPageRows = 10
	rhinapiInfoLongValueRunes = 180
	rhinapiInfoMaxFields      = 12
)

type rhinapiInfoScalar string

func (s *rhinapiInfoScalar) UnmarshalJSON(raw []byte) error {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	switch v := value.(type) {
	case nil:
		*s = ""
	case string:
		*s = rhinapiInfoScalar(v)
	case bool:
		*s = rhinapiInfoScalar(strconv.FormatBool(v))
	case float64:
		*s = rhinapiInfoScalar(strconv.FormatFloat(v, 'f', -1, 64))
	default:
		*s = rhinapiInfoScalar(string(raw))
	}
	return nil
}

type rhinapiInfoFields map[string]rhinapiInfoScalar

func (f *rhinapiInfoFields) UnmarshalJSON(raw []byte) error {
	var values map[string]json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		return err
	}
	out := make(rhinapiInfoFields, len(values))
	for key, value := range values {
		var scalar rhinapiInfoScalar
		if err := json.Unmarshal(value, &scalar); err != nil {
			return err
		}
		out[key] = scalar
	}
	*f = out
	return nil
}

type rhinapiInfoItem struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Title       string            `json:"title"`
	Artist      string            `json:"artist"`
	Text        string            `json:"text"`
	Translation string            `json:"translation"`
	Subtitle    string            `json:"subtitle"`
	Description string            `json:"description"`
	Channel     string            `json:"channel"`
	Number      string            `json:"number"`
	Book        string            `json:"book"`
	Type        string            `json:"type"`
	Source      string            `json:"source"`
	Provider    string            `json:"provider"`
	URL         string            `json:"url"`
	Link        string            `json:"link"`
	ImageURL    string            `json:"image_url"`
	StreamURL   string            `json:"stream_url"`
	Homepage    string            `json:"homepage"`
	Date        string            `json:"date"`
	Day         string            `json:"day"`
	Episode     string            `json:"episode"`
	PublishedAt string            `json:"published_at"`
	Time        string            `json:"time"`
	Location    string            `json:"location"`
	City        string            `json:"city"`
	Region      string            `json:"region"`
	Condition   string            `json:"condition"`
	Temperature rhinapiInfoScalar `json:"temperature_c"`
	Humidity    rhinapiInfoScalar `json:"humidity"`
	Wind        rhinapiInfoScalar `json:"wind"`
	Magnitude   rhinapiInfoScalar `json:"magnitude"`
	Depth       rhinapiInfoScalar `json:"depth"`
	Coordinates rhinapiInfoScalar `json:"coordinates"`
	Potential   rhinapiInfoScalar `json:"potential"`
	Felt        rhinapiInfoScalar `json:"felt"`
	Domain      string            `json:"domain"`
	Registrar   string            `json:"registrar"`
	CreatedAt   string            `json:"created_at"`
	ExpiresAt   string            `json:"expires_at"`
	Direction   string            `json:"direction"`
	Codec       string            `json:"codec"`
	Bitrate     string            `json:"bitrate"`
	Tags        rhinapiInfoScalar `json:"tags"`
	Status      []string          `json:"status"`
	Nameservers []string          `json:"nameservers"`
	Fields      rhinapiInfoFields `json:"fields"`
}

type rhinapiInfoData struct {
	Location    string            `json:"location"`
	City        string            `json:"city"`
	Date        string            `json:"date"`
	Time        string            `json:"time"`
	Mode        string            `json:"mode"`
	Type        string            `json:"type"`
	Source      string            `json:"source"`
	Provider    string            `json:"provider"`
	Title       string            `json:"title"`
	Artist      string            `json:"artist"`
	Text        string            `json:"text"`
	Translation string            `json:"translation"`
	ImageURL    string            `json:"image_url"`
	URL         string            `json:"url"`
	Domain      string            `json:"domain"`
	Registrar   string            `json:"registrar"`
	CreatedAt   string            `json:"created_at"`
	ExpiresAt   string            `json:"expires_at"`
	Direction   string            `json:"direction"`
	Returned    int               `json:"returned"`
	Items       []rhinapiInfoItem `json:"items"`
	Stations    []rhinapiInfoItem `json:"stations"`
	Status      []string          `json:"status"`
	Nameservers []string          `json:"nameservers"`
	Fields      rhinapiInfoFields `json:"fields"`
}

type rhinapiInfoFlag struct {
	name     string
	maxLen   int
	enum     []string
	pattern  string
	required bool
}
type rhinapiInfoSpec struct {
	name, capability, route, category, descr string
	flags                                    []rhinapiInfoFlag
	positional                               func(map[string]string) []string
	menu                                     []string
	noMenu, binary                           bool
}
type rhinapiInfo struct {
	deps   *Deps
	picker *RhinAPIPicker
}

// RegisterRhinAPIInfoCommands requires the shared picker already installed by builtin setup.
func RegisterRhinAPIInfoCommands(reg *dispatch.Registry, deps *Deps) error {
	if reg == nil {
		return errors.New("commands: nil registry")
	}
	if deps == nil || deps.RhinAPIPicker == nil {
		return errors.New("commands: shared RhinAPI picker is required")
	}
	i := &rhinapiInfo{deps: deps, picker: deps.RhinAPIPicker}
	specs := []rhinapiInfoSpec{
		{name: "cuaca", capability: "info.weather", route: "/v1/info/weather", category: "info", descr: "Prakiraan cuaca.", flags: []rhinapiInfoFlag{{name: "adm4", maxLen: 16, pattern: `^[0-9]{2}(\.[0-9]{2}){1,2}(\.[0-9]{4})?$`}, {name: "q", maxLen: 100}}, positional: func(map[string]string) []string { return []string{"q"} }, menu: []string{"{c}cuaca <nama/lokasi>", "contoh: {c}cuaca Yogyakarta", "bisa juga: {c}cuaca --q Yogyakarta"}},
		{name: "gempa", capability: "info.earthquake", route: "/v1/info/earthquake", category: "info", descr: "Gempa terkini.", noMenu: true},
		{name: "libur", capability: "info.holiday", route: "/v1/info/holiday", category: "info", descr: "Kalender hari libur.", flags: []rhinapiInfoFlag{{name: "date", maxLen: 10, pattern: `^[0-9]{4}(-[0-9]{2}(-[0-9]{2})?)?$`}}, positional: fixedInfoPositional("date"), menu: []string{"{c}libur 2026", "{c}libur 2026-12", "{c}libur 2026-12-16"}},
		{name: "krl", capability: "info.krl", route: "/v1/info/krl", category: "info", descr: "Jadwal KRL.", flags: []rhinapiInfoFlag{{name: "from", maxLen: 64, pattern: `^[A-Za-z0-9 ._-]{1,64}$`}, {name: "to", maxLen: 64, pattern: `^[A-Za-z0-9 ._-]{1,64}$`}, {name: "station", maxLen: 64, pattern: `^[A-Za-z0-9 ._-]{1,64}$`}}, positional: fixedInfoPositional("from", "to", "station"), menu: []string{"{c}krl --from <stasiun> --to <stasiun>", "{c}krl --station <stasiun>"}},
		{name: "tv", capability: "info.tv", route: "/v1/info/tv", category: "info", descr: "Jadwal TV.", flags: []rhinapiInfoFlag{{name: "channel", maxLen: 64, pattern: `^[A-Za-z0-9 ._-]{1,64}$`}}, positional: fixedInfoPositional("channel"), menu: []string{"{c}tv --channel <nama>", "{c}tv <nama channel>"}},
		{name: "berita", capability: "info.news", route: "/v1/info/news", category: "info", descr: "Berita terkini.", flags: []rhinapiInfoFlag{{name: "source", maxLen: 32, required: true, enum: []string{"kompas", "cnn", "antara", "liputan6", "cnbc", "merdeka", "tribunnews", "suara", "sindonews", "jkt48", "anime"}}, {name: "q", maxLen: 100}}, positional: fixedInfoPositional("source", "q"), menu: []string{"{c}berita <kanal> [query]", "pilihan: kompas, cnn, antara, liputan6, cnbc, merdeka, tribunnews, suara, sindonews, jkt48, anime"}},
		{name: "shalat", capability: "info.prayer", route: "/v1/info/prayer", category: "religi", descr: "Waktu shalat dan daftar kota.", flags: []rhinapiInfoFlag{{name: "mode", maxLen: 16, enum: []string{"schedule", "cities"}}, {name: "city", maxLen: 64}, {name: "date", maxLen: 10, pattern: `^[0-9]{4}-[0-9]{2}-[0-9]{2}$`}}, positional: fixedInfoPositional("mode", "city", "date"), menu: []string{"{c}shalat cities", "{c}shalat schedule <city> [date]"}},
		{name: "quran", capability: "info.quran", route: "/v1/info/quran", category: "religi", descr: "Al-Qur'an.", flags: []rhinapiInfoFlag{{name: "mode", maxLen: 16, enum: []string{"surah-list", "surah", "tafsir", "search", "daily"}}, {name: "number", maxLen: 4, pattern: `^[0-9]{1,4}$`}, {name: "q", maxLen: 100}}, positional: func(f map[string]string) []string {
			switch f["mode"] {
			case "search":
				return []string{"mode", "q"}
			case "daily", "surah-list":
				return []string{"mode"}
			default:
				return []string{"mode", "number"}
			}
		}, menu: []string{"{c}quran surah-list", "{c}quran surah <number>", "{c}quran tafsir <number>", "{c}quran search <query>", "{c}quran daily"}},
		{name: "hadis", capability: "info.hadith", route: "/v1/info/hadith", category: "religi", descr: "Hadis.", flags: []rhinapiInfoFlag{{name: "mode", maxLen: 16, enum: []string{"books", "hadith", "search"}}, {name: "book", maxLen: 64, pattern: `^[A-Za-z0-9._-]{1,64}$`}, {name: "number", maxLen: 4, pattern: `^[0-9]{1,4}$`}, {name: "q", maxLen: 100}}, positional: func(f map[string]string) []string {
			switch f["mode"] {
			case "books":
				return []string{"mode"}
			case "search":
				return []string{"mode", "q"}
			default:
				return []string{"mode", "book", "number"}
			}
		}, menu: []string{"{c}hadis books", "{c}hadis hadith <book> <number>", "{c}hadis search <query>"}},
		{name: "islami", capability: "info.islamic-text", route: "/v1/info/islamic-text", category: "religi", descr: "Teks islami.", flags: []rhinapiInfoFlag{{name: "type", maxLen: 16, required: true, enum: []string{"doa", "wirid", "khutbah", "maulid", "tahlil"}}, {name: "id", maxLen: 64, pattern: `^[A-Za-z0-9._:-]{1,64}$`}}, positional: fixedInfoPositional("type", "id"), menu: []string{"{c}islami <doa|wirid|khutbah|maulid|tahlil> [kategori]", "contoh: `{c}islami doa ilmu`, `{c}islami doa` buat pilih kategori.", "alias: {c}islamic"}},
		{name: "kitab", capability: "info.scripture", route: "/v1/info/scripture", category: "religi", descr: "Cari ayat kitab.", flags: []rhinapiInfoFlag{{name: "q", maxLen: 100, required: true}}, positional: fixedInfoPositional("q"), menu: []string{"{c}kitab <query>", "alias: {c}alkitab"}},
		{name: "lokasi", capability: "info.place", route: "/v1/info/place", category: "info", descr: "Cari tempat/wilayah.", flags: []rhinapiInfoFlag{{name: "mode", maxLen: 16, required: true, enum: []string{"country", "city", "postal"}}, {name: "q", maxLen: 100, required: true}}, positional: fixedInfoPositional("mode", "q"), menu: []string{"{c}lokasi <country|city|postal> <query>"}},
		{name: "bola", capability: "info.football", route: "/v1/info/football", category: "info", descr: "Skor dan jadwal bola.", flags: []rhinapiInfoFlag{{name: "mode", maxLen: 16, enum: []string{"tv", "live"}}}, positional: fixedInfoPositional("mode"), menu: []string{"{c}bola tv", "{c}bola live"}},
		{name: "kripto", capability: "info.crypto", route: "/v1/info/crypto", category: "info", descr: "Harga kripto; bukan nasihat investasi.", flags: []rhinapiInfoFlag{{name: "q", maxLen: 32, required: true}}, positional: fixedInfoPositional("q"), menu: []string{"{c}kripto <query>", "data harga, bukan rekomendasi."}},
		{name: "primbon", capability: "info.primbon", route: "/v1/info/primbon", category: "hiburan", descr: "Primbon (hiburan).", flags: []rhinapiInfoFlag{{name: "type", maxLen: 32, required: true, enum: []string{"zodiak", "artinama", "tafsirmimpi", "nomorhoki", "ramalanjodoh", "ramalanjodohbali", "rejeki-hoki-weton", "sifat-usaha-bisnis", "kecocokan-nama-pasangan"}}, {name: "q", maxLen: 100}, {name: "name", maxLen: 100}, {name: "date", maxLen: 10, pattern: `^[0-9]{4}(-[0-9]{2}(-[0-9]{2})?)?$`}, {name: "partner", maxLen: 100}}, menu: []string{"{c}primbon --type zodiak --date YYYY-MM-DD", "{c}primbon --type artinama --name <name>", "{c}primbon --type kecocokan-nama-pasangan --name <name> --partner <name>"}},
		{name: "radio", capability: "radio.stations", route: "/v1/radio/stations", category: "info", descr: "Daftar stasiun radio.", flags: []rhinapiInfoFlag{{name: "tag", maxLen: 32}, {name: "q", maxLen: 100}}, positional: fixedInfoPositional("tag", "q"), menu: []string{"daftar stasiun baru diambil setelah kasih --tag atau --q.", "{c}radio --tag <tag> atau {c}radio --q <nama>"}},
		{name: "random", capability: "random.item", route: "/v1/random/item", category: "info", descr: "Kutipan anime, kucing, atau makanan.", flags: []rhinapiInfoFlag{{name: "source", maxLen: 32, required: true, enum: []string{"anime-quote", "cat", "meal"}}, {name: "count", maxLen: 4, pattern: `^[0-9]{1,4}$`}, {name: "tags", maxLen: 100}, {name: "nsfw", maxLen: 5, enum: []string{"true", "false"}}}, positional: fixedInfoPositional("source", "count", "tags", "nsfw"), menu: []string{"{c}random <anime-quote|cat|meal> [--nsfw true|false]", "waifu/neko tetap pakai command yang sudah ada."}},
		{name: "whois", capability: "tools.whois", route: "/v1/tools/whois", category: "utility", descr: "Cek data domain (WHOIS).", flags: []rhinapiInfoFlag{{name: "domain", maxLen: 253, required: true, pattern: `^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)+$`}}, positional: fixedInfoPositional("domain"), menu: []string{"{c}whois <domain>"}},
		{name: "aksara", capability: "tools.aksara", route: "/v1/tools/aksara", category: "utility", descr: "Huruf Latin ke Jawa atau sebaliknya.", flags: []rhinapiInfoFlag{{name: "text", maxLen: 1000, required: true}, {name: "direction", maxLen: 16, enum: []string{"latin-jawa", "jawa-latin", "l2j", "j2l"}}}, positional: fixedInfoPositional("direction", "text"), menu: []string{"{c}aksara <l2j|j2l|latin-jawa|jawa-latin> <teks>"}},
		{name: "qr", capability: "tools.qr", route: "/v1/tools/qr", category: "utility", descr: "Bikin QR.", flags: []rhinapiInfoFlag{{name: "text", maxLen: 500, required: true}}, positional: fixedInfoPositional("text"), binary: true, menu: []string{"{c}qr <text>"}},
	}
	for _, spec := range specs {
		aliases := []string(nil)
		if spec.name == "kitab" {
			aliases = []string{"alkitab"}
		}
		if spec.name == "islami" {
			aliases = []string{"islamic"}
		}
		if spec.name == "berita" {
			aliases = []string{"news"}
		}
		if spec.name == "gempa" {
			spec.noMenu = true
		}
		route := dispatch.RouteSpec{Name: spec.name, Aliases: aliases, Category: spec.category, Description: spec.descr, Handler: i.command(spec)}
		for _, line := range spec.menu {
			if strings.Contains(line, "{c}") {
				route.Usage = append(route.Usage, line)
			}
		}
		if spec.noMenu {
			route.FreeMenuArgs = nil
		} else {
			route.FreeMenuArgs = []string{""}
		}
		if err := reg.Register(route); err != nil {
			return fmt.Errorf("commands: register %s: %w", spec.name, err)
		}
	}
	return nil
}

func fixedInfoPositional(names ...string) func(map[string]string) []string {
	return func(map[string]string) []string { return names }
}

func (i *rhinapiInfo) command(spec rhinapiInfoSpec) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		if spec.noMenu && len(cc.Envelope.Args) == 0 {
			return i.fetchAndRender(ctx, cc, spec, map[string]string{})
		}
		if len(cc.Envelope.Args) == 0 {
			if spec.name == "islami" {
				return i.showIslamiMenu(ctx, cc)
			}
			return i.showMenu(ctx, cc, spec)
		}
		if spec.binary {
			return i.handleBinary(ctx, cc, spec)
		}
		flags, err := rhinapiInfoParseFlags(prefix, cc.Envelope.Args, spec, cc.Envelope.IsGroup)
		if err != nil {
			return err
		}
		return i.fetchAndRender(ctx, cc, spec, flags)
	}
}

func (i *rhinapiInfo) handleBinary(ctx context.Context, cc *dispatch.CommandContext, spec rhinapiInfoSpec) error {
	prefix := menuPrefix(cc.Envelope.Prefix)
	flags, err := rhinapiInfoParseFlags(prefix, cc.Envelope.Args, spec, cc.Envelope.IsGroup)
	if err != nil {
		return err
	}
	if i.deps.RhinAPI == nil {
		return &dispatch.UsageError{Message: "layanannya belum nyala nih, coba lagi bentar ya."}
	}
	media, _, err := i.deps.RhinAPI.GetBinary(ctx, spec.route, rhinapiInfoValues(flags), rhinapiInfoMaxOutputBytes)
	if err != nil {
		return rhinapiInfoFetchError(spec, err)
	}
	if len(media.Data) == 0 {
		return &dispatch.UsageError{Message: "QR-nya kosong nih, coba lagi bentar ya."}
	}
	if err := validateImageBytes(media.Data); err != nil {
		return fmt.Errorf("qr: gambar tidak valid: %w", err)
	}
	if i.deps == nil || i.deps.Media == nil {
		return &dispatch.UsageError{Message: "pengiriman medianya belum nyala nih, coba lagi bentar ya."}
	}
	caption := uiFact("teks", rhinapiInfoCell(flags["text"], 500))
	cc.MarkNoRetry()
	if err := i.deps.Media.SendImage(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, caption, media.Data); err != nil {
		return fmt.Errorf("qr: %w", err)
	}
	cc.MarkEffect()
	return nil
}

func (i *rhinapiInfo) fetchAndRender(ctx context.Context, cc *dispatch.CommandContext, spec rhinapiInfoSpec, flags map[string]string) error {
	if i.deps.RhinAPI == nil {
		return &dispatch.UsageError{Message: "layanannya belum nyala nih, coba lagi bentar ya."}
	}
	selector := ""
	if spec.name == "islami" {
		switch strings.ToLower(strings.TrimSpace(flags["type"])) {
		case "doa", "wirid", "maulid":
			selector = strings.ToLower(strings.TrimSpace(flags["id"]))
			delete(flags, "id")
		}
	}
	var data rhinapiInfoData
	meta, err := i.deps.RhinAPI.Get(ctx, spec.route, rhinapiInfoValues(flags), rhinapiInfoMaxOutputBytes, &data)
	if err != nil {
		return rhinapiInfoFetchError(spec, err)
	}
	if rhinapiInfoEmpty(data) {
		return &dispatch.UsageError{Message: "ga ada hasil buat permintaan ini nih, coba yang lain ya."}
	}
	if spec.name == "cuaca" && flags["q"] != "" && rhinapiInfoWeatherMismatch(flags["q"], data) {
		return &dispatch.UsageError{Message: "prakiraan yang ditemukan untuk lokasi lain. Perjelas nama kota/kabupaten beserta provinsinya; contoh " + uiCommand(menuPrefix(cc.Envelope.Prefix)+"cuaca Yogyakarta") + "."}
	}
	if spec.name == "random" {
		return i.renderRandom(ctx, cc, spec, data, meta)
	}
	if spec.name == "islami" {
		return i.renderIslami(ctx, cc, spec, data, meta, flags, selector)
	}
	return i.renderInfo(ctx, cc, spec, data, meta, flags)
}

func rhinapiInfoFetchError(spec rhinapiInfoSpec, err error) error {
	var apiErr *rhinapi.Error
	if errors.As(err, &apiErr) && (apiErr.Status == http.StatusNotFound || apiErr.Code == "not_found") {
		if spec.name == "berita" {
			return &dispatch.UsageError{Message: "kanal beritanya ga ada atau ga ketemu nih, coba kanal lain ya."}
		}
		return &dispatch.UsageError{Message: "datanya ga ketemu nih, coba yang lain ya."}
	}
	return providerFailureNote(fmt.Errorf("%s: %w", spec.capability, err))
}

func (i *rhinapiInfo) showMenu(ctx context.Context, cc *dispatch.CommandContext, spec rhinapiInfoSpec) error {
	prefix := menuPrefix(cc.Envelope.Prefix)
	rows := append([]string(nil), spec.menu...)
	for idx := range rows {
		rows[idx] = strings.ReplaceAll(rows[idx], "{c}", prefix)
	}
	return i.picker.Show(ctx, cc, "Menu "+spec.name, rhinapiInfoMenuPages(rows))
}

func (i *rhinapiInfo) showIslamiMenu(ctx context.Context, cc *dispatch.CommandContext) error {
	types := []struct{ title, raw string }{
		{"Doa", "doa"},
		{"Wirid", "wirid"},
		{"Khutbah", "khutbah"},
		{"Maulid", "maulid"},
		{"Tahlil", "tahlil"},
	}
	choices := make([]RhinAPIChoice, 0, len(types))
	for _, t := range types {
		choices = append(choices, RhinAPIChoice{Title: t.title, Command: "islami", RawArgs: t.raw})
	}
	body := uiCard("TEKS ISLAMI", uiFact("pilihan", "pilih jenis teks islami di bawah ya."))
	return i.picker.Show(ctx, cc, "Teks Islami", []RhinAPIPage{{Body: body, Choices: choices}})
}

type rhinapiIslamiCategory struct{ title, id string }

// renderIslami turns doa/wirid/maulid category lists into an interactive
// category picker. A selector is resolved against the list first, then the
// detail is fetched with the canonical category slug; an empty upstream detail
// reaches the bot as gateway 502 upstream_invalid (or 503 when the gateway
// circuit is open) and both are reported with the same honest note.
func (i *rhinapiInfo) renderIslami(ctx context.Context, cc *dispatch.CommandContext, spec rhinapiInfoSpec, data rhinapiInfoData, meta rhinapi.Meta, flags map[string]string, selector string) error {
	kind := strings.ToLower(strings.TrimSpace(flags["type"]))
	if (kind == "doa" || kind == "wirid" || kind == "maulid") && len(data.Items) > 0 {
		categories := make([]rhinapiIslamiCategory, 0, len(data.Items))
		for _, it := range data.Items {
			title := strings.TrimSpace(decodeProviderText(it.Title))
			if title == "" {
				title = strings.TrimSpace(it.Name)
			}
			id := strings.TrimSpace(it.ID)
			if title == "" || id == "" {
				continue
			}
			categories = append(categories, rhinapiIslamiCategory{title: title, id: id})
		}
		if len(categories) > 0 {
			if selector != "" {
				idx := rhinapiIslamiCategoryIndex(selector, categories)
				if idx < 0 {
					return &dispatch.UsageError{Message: "kategori " + kind + " ga ketemu nih; pilih dari " + uiCommand(menuPrefix(cc.Envelope.Prefix)+"islami "+kind) + " ya."}
				}
				var detail rhinapiInfoData
				detailMeta, err := i.deps.RhinAPI.Get(ctx, spec.route, url.Values{
					"type": {kind},
					"id":   {categories[idx].id},
				}, rhinapiInfoMaxOutputBytes, &detail)
				if err != nil {
					if rhinapiErrorCodeIs(err, "upstream_invalid") || rhinapiErrorCodeIs(err, "upstream_unavailable") {
						return rhinapiIslamiDetailUnavailable(kind, fmt.Errorf("%s: %w", spec.capability, err))
					}
					return rhinapiInfoFetchError(spec, err)
				}
				if rhinapiInfoEmpty(detail) {
					return rhinapiIslamiDetailUnavailable(kind, errors.New(spec.capability+": detail kosong"))
				}
				return i.renderInfo(ctx, cc, spec, detail, detailMeta, flags)
			}
			const perPage = rhinapiPickMaxChoices
			var pages []RhinAPIPage
			for start := 0; start < len(categories); start += perPage {
				end := start + perPage
				if end > len(categories) {
					end = len(categories)
				}
				choices := make([]RhinAPIChoice, 0, end-start)
				for _, cat := range categories[start:end] {
					choices = append(choices, RhinAPIChoice{
						Title:   rhinapiInfoCell(cat.title, 24),
						Command: "islami",
						RawArgs: kind + " " + cat.id,
					})
				}
				body := uiCard("DAFTAR "+strings.ToUpper(kind),
					uiFact("judul", infoClean(data.Title)),
					uiFact("kategori", fmt.Sprintf("%d pilihan", len(categories))),
					"pilih kategori buat lihat detailnya ya.")
				pages = append(pages, RhinAPIPage{Body: body, Choices: choices})
			}
			return i.picker.Show(ctx, cc, "Teks Islami", pages)
		}
	}
	return i.renderInfo(ctx, cc, spec, data, meta, flags)
}

// rhinapiIslamiDetailUnavailable reports an empty or invalid upstream detail
// without claiming the whole service is down or inventing content.
func rhinapiIslamiDetailUnavailable(kind string, err error) error {
	return &dispatch.FailureNote{
		Note:        "detail " + kind + " belum bisa diambil nih; pilih kategori lain atau coba lagi bentar ya.",
		Err:         err,
		ExplainNoop: true,
	}
}

func rhinapiIslamiCategoryIndex(selector string, categories []rhinapiIslamiCategory) int {
	selector = strings.ToLower(strings.TrimSpace(selector))
	if selector == "" {
		return -1
	}
	for idx, cat := range categories {
		if selector == strings.ToLower(cat.id) || selector == strings.ToLower(cat.title) {
			return idx
		}
	}
	for idx, cat := range categories {
		for _, token := range strings.FieldsFunc(strings.ToLower(cat.id), func(r rune) bool { return r == '-' || r == '_' || r == ' ' }) {
			if token == selector {
				return idx
			}
		}
	}
	return -1
}

func (i *rhinapiInfo) renderInfo(ctx context.Context, cc *dispatch.CommandContext, spec rhinapiInfoSpec, data rhinapiInfoData, meta rhinapi.Meta, flags map[string]string) error {
	if title, intro, cards, ok := rhinapiInfoCarouselCards(spec, data, flags); ok {
		handled, err := rhinapiCardCarousel(ctx, cc, i.deps, title, intro, cards)
		if err != nil {
			return err
		}
		if handled {
			return nil
		}
	}
	title, pages := rhinapiInfoCommandPages(spec, data, flags)
	if len(pages) == 0 {
		return &dispatch.UsageError{Message: "rinciannya ga kebaca nih, coba lagi bentar ya."}
	}
	return i.picker.Show(ctx, cc, title, pages)
}

func (i *rhinapiInfo) renderRandom(ctx context.Context, cc *dispatch.CommandContext, spec rhinapiInfoSpec, data rhinapiInfoData, meta rhinapi.Meta) error {
	item, single := rhinapiInfoRandomPayloadItem(data)
	if single {
		caption := infoRandomCaption(data, item)
		if imageURL := rhinapiInfoSafeURL(item.ImageURL); imageURL != "" {
			body, err := httpGetBoundedVia(ctx, nil, nil, imageURL, int64(maxSendImageBytes), nil)
			if err == nil && validateImageBytes(body) == nil {
				if i.deps == nil || i.deps.Media == nil {
					return &dispatch.UsageError{Message: "pengiriman medianya belum nyala nih, coba lagi bentar ya."}
				}
				cc.MarkNoRetry()
				if err := i.deps.Media.SendImage(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, caption, body); err != nil {
					return fmt.Errorf("random: %w", err)
				}
				cc.MarkEffect()
				return nil
			}
			if caption == "" {
				caption = "gambarnya ga bisa diambil nih."
			} else {
				caption = uiJoin(caption, "gambarnya ga bisa diambil, jadi ini teksnya aja ya.")
			}
		}
		if strings.TrimSpace(caption) == "" {
			return &dispatch.UsageError{Message: "ga ada hasil buat permintaan ini nih, coba yang lain ya."}
		}
		if err := i.picker.Show(ctx, cc, "Hasil random", infoPaginateSections("Hasil random", []string{caption})); err != nil {
			return err
		}
		return nil
	}
	return i.renderInfo(ctx, cc, spec, data, meta, map[string]string{})
}

// rhinapiInfoRandomPayloadItem normalizes both real random.item shapes: a
// single result is top-level {title,text,image_url,url,fields}, while a batch
// returns items[].
func rhinapiInfoRandomPayloadItem(data rhinapiInfoData) (rhinapiInfoItem, bool) {
	if len(data.Items) == 1 {
		return data.Items[0], true
	}
	if len(data.Items) > 1 || len(data.Stations) > 0 {
		return rhinapiInfoItem{}, false
	}
	item := rhinapiInfoItem{
		Title: data.Title, Artist: data.Artist, Text: data.Text,
		Translation: data.Translation, Source: data.Source,
		ImageURL: data.ImageURL, URL: data.URL, Fields: data.Fields,
	}
	if item.Title == "" && item.Artist == "" && item.Text == "" && item.Translation == "" &&
		item.ImageURL == "" && item.URL == "" && len(item.Fields) == 0 {
		return rhinapiInfoItem{}, false
	}
	return item, true
}

func rhinapiInfoParseFlags(prefix string, args []string, spec rhinapiInfoSpec, isGroup bool) (map[string]string, error) {
	flags := map[string]string{}
	rest := []string{}
	known := make(map[string]bool, len(spec.flags))
	for _, f := range spec.flags {
		known[f.name] = true
	}
	if len(args) == 0 {
		return flags, nil
	}
	for idx := 0; idx < len(args); idx++ {
		token := rhinapiInfoUnquote(strings.TrimSpace(args[idx]))
		if token == "" {
			continue
		}
		if strings.HasPrefix(token, "--") {
			name, value, hasEq := strings.Cut(strings.TrimPrefix(token, "--"), "=")
			if name == "" || !known[name] {
				return nil, &dispatch.UsageError{Message: "flag --" + name + " ga dikenal nih."}
			}
			if !hasEq {
				idx++
				if idx >= len(args) {
					return nil, &dispatch.UsageError{Message: "flag --" + name + " butuh nilai nih."}
				}
				if rhinapiInfoJoinFlag(name) {
					vals := []string{rhinapiInfoUnquote(strings.TrimSpace(args[idx]))}
					for idx+1 < len(args) && !strings.HasPrefix(strings.TrimSpace(args[idx+1]), "--") {
						idx++
						vals = append(vals, rhinapiInfoUnquote(strings.TrimSpace(args[idx])))
					}
					value = rhinapiInfoUnquote(strings.TrimSpace(strings.Join(vals, " ")))
				} else {
					value = rhinapiInfoUnquote(strings.TrimSpace(args[idx]))
				}
			}
			if _, exists := flags[name]; exists {
				return nil, &dispatch.UsageError{Message: "flag --" + name + " ditulis dua kali nih."}
			}
			flags[name] = value
		} else {
			rest = append(rest, token)
		}
	}
	positional := []string{}
	if spec.name == "cuaca" {
		_, hasQ := flags["q"]
		_, hasADM4 := flags["adm4"]
		if (hasQ && hasADM4) || (len(rest) > 0 && (hasQ || hasADM4)) {
			return nil, &dispatch.UsageError{Message: "isi satu lokasi aja, contoh " + uiCommand(prefix+"cuaca Yogyakarta") + "."}
		}
	}
	if spec.name == "cuaca" && len(rest) > 0 {
		if rhinapiInfoADM4Pattern.MatchString(rest[0]) {
			if len(rest) != 1 {
				return nil, &dispatch.UsageError{Message: "lokasinya harus satu nama kota/kabupaten saja."}
			}
			flags["adm4"] = rest[0]
			rest = nil
		} else {
			flags["q"] = strings.Join(rest, " ")
			rest = nil
		}
	}
	if spec.positional != nil {
		preview := make(map[string]string, len(flags)+1)
		for k, v := range flags {
			preview[k] = v
		}
		// quran/hadis positional lists depend on the first free token (mode);
		// resolve that peek so a search query maps to q instead of treating it as --number.
		if len(rest) > 0 && (spec.name == "quran" || spec.name == "hadis") {
			if _, ok := preview["mode"]; !ok {
				preview["mode"] = strings.ToLower(rest[0])
			}
		}
		positional = spec.positional(preview)
	}
	if len(rest) > len(positional) {
		if len(positional) > 0 {
			last := positional[len(positional)-1]
			if last == "q" || last == "text" {
				flags[last] = strings.Join(rest[len(positional)-1:], " ")
				rest = rest[:len(positional)-1]
			}
		}
		if len(rest) > len(positional) {
			return nil, &dispatch.UsageError{Message: "argumennya kebanyakan buat " + prefix + spec.name + "."}
		}
	}
	if len(args) == 0 {
		for _, f := range spec.flags {
			if f.required {
				return nil, &dispatch.UsageError{Message: "flag --" + f.name + " wajib diisi ya."}
			}
		}
	}
	for idx, token := range rest {
		if _, set := flags[positional[idx]]; set {
			return nil, &dispatch.UsageError{Message: "nilai " + positional[idx] + " ditulis dua kali nih."}
		}
		flags[positional[idx]] = token
	}
	if spec.name == "random" && (flags["source"] == "waifu" || flags["source"] == "neko") {
		return nil, &dispatch.UsageError{Message: "waifu/neko pakai command yang sudah ada aja: " + uiCommand(prefix+flags["source"])}
	}
	if strings.EqualFold(flags["nsfw"], "true") && isGroup {
		return nil, &dispatch.UsageError{Message: "opsi nsfw=true cuma bisa di chat private ya."}
	}
	for _, f := range spec.flags {
		value, set := flags[f.name]
		if !set || value == "" {
			if f.required {
				return nil, &dispatch.UsageError{Message: "flag --" + f.name + " wajib diisi ya."}
			}
			continue
		}
		value = rhinapiInfoCanonicalFlag(f.name, value)
		if f.maxLen > 0 && len([]rune(value)) > f.maxLen {
			return nil, &dispatch.UsageError{Message: "nilai --" + f.name + " kepanjangan."}
		}
		if len(f.enum) > 0 && !rhinapiInfoHasEnum(f.enum, value) {
			return nil, &dispatch.UsageError{Message: "pilihan --" + f.name + ": " + strings.Join(f.enum, ", ") + "."}
		}
		if f.pattern != "" && !regexp.MustCompile(f.pattern).MatchString(value) {
			return nil, &dispatch.UsageError{Message: rhinapiInfoFormatHint(prefix, spec, f.name)}
		}
		if f.name == "date" && (len(value) == 7 || len(value) == 10) {
			layout := "2006-01"
			if len(value) == 10 {
				layout = "2006-01-02"
			}
			if _, err := time.Parse(layout, value); err != nil {
				return nil, &dispatch.UsageError{Message: "tanggalnya ga valid nih."}
			}
		}
		if f.name == "count" {
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > 10 {
				return nil, &dispatch.UsageError{Message: "--count-nya harus 1..10 ya."}
			}
		}
		flags[f.name] = value
	}
	if err := rhinapiInfoValidateCombo(prefix, spec.name, flags); err != nil {
		return nil, err
	}
	return flags, nil
}

// rhinapiInfoWeatherMismatch detects a known provider location that excludes the query.
func rhinapiInfoWeatherMismatch(query string, data rhinapiInfoData) bool {
	requested := rhinapiInfoLocationParts(query)
	if len(requested) == 0 {
		return false
	}
	root := []string{data.Location, data.City}
	locations := []string{strings.Join(root, " ")}
	for _, item := range data.Items {
		// Titles can be generic forecast headings; only typed location fields count.
		fields := append(append([]string(nil), root...), item.Location, item.City, item.Region,
			infoItemField(item, "desa"), infoItemField(item, "kecamatan"),
			infoItemField(item, "kotkab", "kota", "kabupaten"), infoItemField(item, "provinsi"))
		locations = append(locations, strings.Join(fields, " "))
	}
	known := false
	for _, location := range locations {
		parts := rhinapiInfoLocationParts(location)
		if len(parts) == 0 {
			continue
		}
		known = true
		if rhinapiInfoLocationMatches(requested, parts) {
			return false
		}
	}
	return known
}

func rhinapiInfoLocationParts(value string) []string {
	words := strings.FieldsFunc(strings.ToLower(value), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := words[:0]
	for _, word := range words {
		switch word {
		case "kota", "kabupaten", "kab", "adm":
			continue
		}
		out = append(out, word)
	}
	return out
}

func rhinapiInfoLocationMatches(requested, actual []string) bool {
	for _, word := range requested {
		found := false
		for _, candidate := range actual {
			if word == candidate {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return len(requested) > 0
}

// rhinapiInfoValidateCombo mirrors gateway parameter combinations to reject invalid billed fetches.
func rhinapiInfoValidateCombo(prefix, name string, flags map[string]string) error {
	switch name {
	case "cuaca":
		if (flags["adm4"] == "") == (flags["q"] == "") {
			return &dispatch.UsageError{Message: "isi satu lokasi aja, contoh " + uiCommand(prefix+"cuaca Yogyakarta") + "."}
		}
	case "krl":
		route := flags["from"] != "" || flags["to"] != ""
		if route && (flags["from"] == "" || flags["to"] == "") {
			return &dispatch.UsageError{Message: "--from dan --to harus diisi bareng ya."}
		}
		if route && flags["station"] != "" {
			return &dispatch.UsageError{Message: "isi --station aja, atau --from dan --to."}
		}
	case "shalat":
		if flags["mode"] == "cities" {
			if flags["city"] != "" || flags["date"] != "" {
				return &dispatch.UsageError{Message: "mode cities ga pakai --city atau --date."}
			}
		} else if flags["city"] == "" {
			return &dispatch.UsageError{Message: "--city wajib diisi ya."}
		}
	case "quran":
		switch flags["mode"] {
		case "surah", "tafsir":
			n, err := strconv.Atoi(flags["number"])
			if err != nil || n < 1 || n > 114 {
				return &dispatch.UsageError{Message: "cara pake: " + uiCommand(prefix+"quran "+flags["mode"]+" <1..114>")}
			}
			if flags["q"] != "" {
				return &dispatch.UsageError{Message: "flag --q cuma buat mode search."}
			}
		case "search":
			if flags["q"] == "" {
				return &dispatch.UsageError{Message: "cara pake: " + uiCommand(prefix+"quran search <query>")}
			}
			if flags["number"] != "" {
				return &dispatch.UsageError{Message: "flag --number cuma buat mode surah/tafsir."}
			}
		default:
			if flags["number"] != "" || flags["q"] != "" {
				return &dispatch.UsageError{Message: "mode ini ga pakai --number atau --q."}
			}
		}
	case "islami":
		id := strings.TrimSpace(flags["id"])
		if id == "" {
			return nil
		}
		switch flags["type"] {
		case "doa", "wirid", "maulid":
			slug := strings.ToLower(id)
			if rhinapiInfoAllDigits(slug) {
				return &dispatch.UsageError{Message: "daftar " + flags["type"] + " ga pakai id angka; pakai nama kategori kayak " + uiCommand(prefix+"islami "+flags["type"]+" ilmu") + " atau pilih dari " + uiCommand(prefix+"islami "+flags["type"]) + " ya."}
			}
			// The category slug is resolved against the list response before
			// the detail request is made with the canonical id.
			flags["id"] = slug
		case "khutbah", "tahlil":
			// detail lookup id is passed through unchanged
		default:
			return &dispatch.UsageError{Message: "tipe teks islami-nya ga dikenal nih."}
		}
	case "hadis":
		switch flags["mode"] {
		case "search":
			if flags["q"] == "" {
				return &dispatch.UsageError{Message: "cara pake: " + uiCommand(prefix+"hadis search <query>")}
			}
			if flags["book"] != "" || flags["number"] != "" {
				return &dispatch.UsageError{Message: "flag --book/--number cuma buat mode hadith."}
			}
		case "hadith":
			if flags["book"] == "" {
				return &dispatch.UsageError{Message: "cara pake: " + uiCommand(prefix+"hadis hadith <book> <number>")}
			}
			if flags["q"] != "" {
				return &dispatch.UsageError{Message: "flag --q cuma buat mode search."}
			}
		default:
			if flags["q"] != "" || flags["book"] != "" || flags["number"] != "" {
				return &dispatch.UsageError{Message: "mode books ga pakai --q, --book, atau --number."}
			}
		}
	case "primbon":
		if flags["q"] == "" && flags["name"] == "" && flags["date"] == "" && flags["partner"] == "" {
			return &dispatch.UsageError{Message: "isi minimal salah satu: --q, --name, --date, atau --partner."}
		}
		if flags["partner"] != "" && flags["name"] == "" {
			return &dispatch.UsageError{Message: "flag --partner wajib bareng --name."}
		}
	case "random":
		if flags["tags"] != "" && flags["source"] != "waifu" && flags["source"] != "neko" {
			return &dispatch.UsageError{Message: "--tags cuma bisa dipakai bareng pilihan waifu/neko ya."}
		}
		if n, err := strconv.Atoi(flags["count"]); err == nil && n > 1 {
			return &dispatch.UsageError{Message: "count lebih dari 1 belum didukung buat pilihan ini; pakai tanpa count ya."}
		}
	}
	return nil
}

func rhinapiInfoCanonicalFlag(name, value string) string {
	switch name {
	case "mode":
		switch strings.ToLower(value) {
		case "kota":
			return "cities"
		case "jadwal":
			return "schedule"
		}
	case "direction":
		switch strings.ToLower(value) {
		case "l2j":
			return "latin-jawa"
		case "j2l":
			return "jawa-latin"
		}
	case "source":
		return strings.ToLower(value)
	}
	return value
}
func rhinapiInfoHasEnum(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func rhinapiInfoAllDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// rhinapiInfoFormatHint turns pattern failures into the command's real usage
// line instead of leaking "Specs" wording.
func rhinapiInfoFormatHint(prefix string, spec rhinapiInfoSpec, flag string) string {
	hint := "format --" + flag + " ga valid nih."
	if len(spec.menu) > 0 {
		hint += " contoh: " + strings.ReplaceAll(spec.menu[0], "{c}", prefix)
	}
	return hint
}
func rhinapiInfoJoinFlag(name string) bool {
	switch name {
	case "q", "text", "name", "partner", "city", "channel", "from", "to", "station", "tags":
		return true
	}
	return false
}
func rhinapiInfoUnquote(token string) string {
	if len(token) >= 2 {
		a, b := token[0], token[len(token)-1]
		if (a == '"' && b == '"') || (a == '\'' && b == '\'') {
			return token[1 : len(token)-1]
		}
	}
	return token
}
func rhinapiInfoValues(flags map[string]string) url.Values {
	v := url.Values{}
	keys := make([]string, 0, len(flags))
	for k := range flags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if flags[k] != "" {
			v.Set(k, flags[k])
		}
	}
	return v
}
func rhinapiInfoEmpty(d rhinapiInfoData) bool {
	return len(d.Items) == 0 && len(d.Stations) == 0 && d.Text == "" && d.Title == "" && d.Artist == "" &&
		d.Translation == "" && d.ImageURL == "" && d.URL == "" && d.Domain == "" && d.Location == "" &&
		d.City == "" && d.Date == "" && d.Time == "" && len(d.Status) == 0 && len(d.Nameservers) == 0 && len(d.Fields) == 0
}

func rhinapiInfoSafeURL(value string) string {
	if value == "" || !isPublicHTTPURL(value) {
		return ""
	}
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return value
}
func rhinapiInfoCell(value string, max int) string {
	value = strings.Join(strings.Fields(value), " ")
	r := []rune(value)
	if max > 0 && len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return value
}
func rhinapiInfoMenuPages(rows []string) []RhinAPIPage {
	return rhinapiInfoPages("Menu", rows, rhinapiInfoMenuPageRows, "")
}
func rhinapiInfoPages(title string, rows []string, perPage int, facts string) []RhinAPIPage {
	if perPage <= 0 {
		perPage = rhinapiInfoResultPageRows
	}
	pages := []RhinAPIPage{}
	for start := 0; start < len(rows); start += perPage {
		end := start + perPage
		if end > len(rows) {
			end = len(rows)
		}
		rs := make([]string, 0, end-start)
		for _, row := range rows[start:end] {
			rs = append(rs, rhinapiInfoCell(row, rhinapiInfoLongValueRunes*4))
		}
		body := uiCard(title, rs...)
		if facts != "" {
			body += "\n" + facts
		}
		pages = append(pages, RhinAPIPage{Body: body})
		if len(pages) >= rhinapiPickMaxPages {
			if end < len(rows) {
				pages[len(pages)-1].Body += "\n" + uiFact("catatan", strconv.Itoa(len(rows)-end)+" baris ga ditampilkan")
			}
			break
		}
	}
	if len(pages) == 0 {
		pages = append(pages, RhinAPIPage{Body: uiCard(title, "ga ada rinciannya nih.")})
	}
	return pages
}
