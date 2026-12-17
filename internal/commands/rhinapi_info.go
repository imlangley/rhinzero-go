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

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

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
		{name: "cuaca", capability: "info.weather", route: "/v1/info/weather", category: "info", descr: "Prakiraan cuaca RhinAPI.", flags: []rhinapiInfoFlag{{name: "adm4", maxLen: 16, pattern: `^[0-9]{2}(\.[0-9]{2}){1,2}(\.[0-9]{4})?$`}, {name: "q", maxLen: 100}}, positional: fixedInfoPositional("adm4", "q"), menu: []string{".cuaca --adm4 31.71.01.1001", ".cuaca --q <nama/lokasi>"}},
		{name: "gempa", capability: "info.earthquake", route: "/v1/info/earthquake", category: "info", descr: "Gempa terkini RhinAPI.", noMenu: true},
		{name: "libur", capability: "info.holiday", route: "/v1/info/holiday", category: "info", descr: "Kalender libur RhinAPI.", flags: []rhinapiInfoFlag{{name: "date", maxLen: 10, pattern: `^[0-9]{4}(-[0-9]{2}(-[0-9]{2})?)?$`}}, positional: fixedInfoPositional("date"), menu: []string{".libur 2026", ".libur 2026-12", ".libur 2026-12-16"}},
		{name: "krl", capability: "info.krl", route: "/v1/info/krl", category: "info", descr: "Jadwal KRL RhinAPI.", flags: []rhinapiInfoFlag{{name: "from", maxLen: 64, pattern: `^[A-Za-z0-9 ._-]{1,64}$`}, {name: "to", maxLen: 64, pattern: `^[A-Za-z0-9 ._-]{1,64}$`}, {name: "station", maxLen: 64, pattern: `^[A-Za-z0-9 ._-]{1,64}$`}}, positional: fixedInfoPositional("from", "to", "station"), menu: []string{".krl --from <stasiun> --to <stasiun>", ".krl --station <stasiun>"}},
		{name: "tv", capability: "info.tv", route: "/v1/info/tv", category: "info", descr: "Jadwal TV RhinAPI.", flags: []rhinapiInfoFlag{{name: "channel", maxLen: 64, pattern: `^[A-Za-z0-9 ._-]{1,64}$`}}, positional: fixedInfoPositional("channel"), menu: []string{".tv --channel <nama>", ".tv <nama channel>"}},
		{name: "berita", capability: "info.news", route: "/v1/info/news", category: "info", descr: "Berita RhinAPI per sumber.", flags: []rhinapiInfoFlag{{name: "source", maxLen: 32, required: true, enum: []string{"kompas", "cnn", "antara", "liputan6", "cnbc", "merdeka", "tribunnews", "suara", "sindonews", "jkt48", "anime"}}, {name: "q", maxLen: 100}}, positional: fixedInfoPositional("source", "q"), menu: []string{".berita <sumber> [query]", "Sumber mengikuti enum Specs."}},
		{name: "shalat", capability: "info.prayer", route: "/v1/info/prayer", category: "religi", descr: "Waktu shalat dan daftar kota RhinAPI.", flags: []rhinapiInfoFlag{{name: "mode", maxLen: 16, enum: []string{"schedule", "cities"}}, {name: "city", maxLen: 64}, {name: "date", maxLen: 10, pattern: `^[0-9]{4}-[0-9]{2}-[0-9]{2}$`}}, positional: fixedInfoPositional("mode", "city", "date"), menu: []string{".shalat cities", ".shalat schedule <city> [date]"}},
		{name: "quran", capability: "info.quran", route: "/v1/info/quran", category: "religi", descr: "Al-Qur'an RhinAPI (teks provider).", flags: []rhinapiInfoFlag{{name: "mode", maxLen: 16, enum: []string{"surah-list", "surah", "tafsir", "search", "daily"}}, {name: "number", maxLen: 4, pattern: `^[0-9]{1,4}$`}, {name: "q", maxLen: 100}}, positional: func(f map[string]string) []string {
			switch f["mode"] {
			case "search":
				return []string{"mode", "q"}
			case "daily", "surah-list":
				return []string{"mode"}
			default:
				return []string{"mode", "number"}
			}
		}, menu: []string{".quran surah-list", ".quran surah <number>", ".quran tafsir <number>", ".quran search <query>", ".quran daily"}},
		{name: "hadis", capability: "info.hadith", route: "/v1/info/hadith", category: "religi", descr: "Hadis RhinAPI (teks provider).", flags: []rhinapiInfoFlag{{name: "mode", maxLen: 16, enum: []string{"books", "hadith", "search"}}, {name: "book", maxLen: 64, pattern: `^[A-Za-z0-9._-]{1,64}$`}, {name: "number", maxLen: 4, pattern: `^[0-9]{1,4}$`}, {name: "q", maxLen: 100}}, positional: func(f map[string]string) []string {
			switch f["mode"] {
			case "books":
				return []string{"mode"}
			case "search":
				return []string{"mode", "q"}
			default:
				return []string{"mode", "book", "number"}
			}
		}, menu: []string{".hadis books", ".hadis hadith <book> <number>", ".hadis search <query>"}},
		{name: "islami", capability: "info.islamic-text", route: "/v1/info/islamic-text", category: "religi", descr: "Teks Islami RhinAPI.", flags: []rhinapiInfoFlag{{name: "type", maxLen: 16, required: true, enum: []string{"doa", "wirid", "khutbah", "maulid", "tahlil"}}, {name: "id", maxLen: 64, pattern: `^[A-Za-z0-9._:-]{1,64}$`}}, positional: fixedInfoPositional("type", "id"), menu: []string{".islami <type> [id]", "Alias: .islamic"}},
		{name: "kitab", capability: "info.scripture", route: "/v1/info/scripture", category: "religi", descr: "Pencarian scripture RhinAPI.", flags: []rhinapiInfoFlag{{name: "q", maxLen: 100, required: true}}, positional: fixedInfoPositional("q"), menu: []string{".kitab <query>", "Alias: .alkitab"}},
		{name: "lokasi", capability: "info.place", route: "/v1/info/place", category: "info", descr: "Lookup tempat RhinAPI.", flags: []rhinapiInfoFlag{{name: "mode", maxLen: 16, required: true, enum: []string{"country", "city", "postal"}}, {name: "q", maxLen: 100, required: true}}, positional: fixedInfoPositional("mode", "q"), menu: []string{".lokasi <country|city|postal> <query>"}},
		{name: "bola", capability: "info.football", route: "/v1/info/football", category: "info", descr: "Skor dan jadwal bola RhinAPI.", flags: []rhinapiInfoFlag{{name: "mode", maxLen: 16, enum: []string{"tv", "live"}}}, positional: fixedInfoPositional("mode"), menu: []string{".bola tv", ".bola live"}},
		{name: "kripto", capability: "info.crypto", route: "/v1/info/crypto", category: "info", descr: "Harga kripto RhinAPI; bukan nasihat investasi.", flags: []rhinapiInfoFlag{{name: "q", maxLen: 32, required: true}}, positional: fixedInfoPositional("q"), menu: []string{".kripto <query>", "Data harga, bukan rekomendasi."}},
		{name: "primbon", capability: "info.primbon", route: "/v1/info/primbon", category: "hiburan", descr: "Primbon RhinAPI (hiburan).", flags: []rhinapiInfoFlag{{name: "type", maxLen: 32, required: true, enum: []string{"zodiak", "artinama", "tafsirmimpi", "nomorhoki", "ramalanjodoh", "ramalanjodohbali", "rejeki-hoki-weton", "sifat-usaha-bisnis", "kecocokan-nama-pasangan"}}, {name: "q", maxLen: 100}, {name: "name", maxLen: 100}, {name: "date", maxLen: 10, pattern: `^[0-9]{4}(-[0-9]{2}(-[0-9]{2})?)?$`}, {name: "partner", maxLen: 100}}, menu: []string{".primbon --type zodiak --date YYYY-MM-DD", ".primbon --type artinama --name <name>", ".primbon --type kecocokan-nama-pasangan --name <name> --partner <name>"}},
		{name: "radio", capability: "radio.stations", route: "/v1/radio/stations", category: "info", descr: "Stasiun radio RhinAPI.", flags: []rhinapiInfoFlag{{name: "tag", maxLen: 32}, {name: "q", maxLen: 100}}, positional: fixedInfoPositional("tag", "q"), menu: []string{"Provider sesuai Specs; daftar stasiun di-fetch hanya dengan argumen.", ".radio --tag <tag> atau .radio --q <nama>"}},
		{name: "random", capability: "random.item", route: "/v1/random/item", category: "info", descr: "Kutipan anime, kucing, atau makanan RhinAPI.", flags: []rhinapiInfoFlag{{name: "source", maxLen: 32, required: true, enum: []string{"anime-quote", "cat", "meal"}}, {name: "count", maxLen: 4, pattern: `^[0-9]{1,4}$`}, {name: "tags", maxLen: 100}, {name: "nsfw", maxLen: 5, enum: []string{"true", "false"}}}, positional: fixedInfoPositional("source", "count", "tags", "nsfw"), menu: []string{".random <anime-quote|cat|meal> [--nsfw true|false]", "Waifu/neko tetap memakai command existing."}},
		{name: "whois", capability: "tools.whois", route: "/v1/tools/whois", category: "utility", descr: "WHOIS domain RhinAPI.", flags: []rhinapiInfoFlag{{name: "domain", maxLen: 253, required: true, pattern: `^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)+$`}}, positional: fixedInfoPositional("domain"), menu: []string{".whois <domain>"}},
		{name: "aksara", capability: "tools.aksara", route: "/v1/tools/aksara", category: "utility", descr: "Transliterasi Latin/Jawa RhinAPI.", flags: []rhinapiInfoFlag{{name: "text", maxLen: 1000, required: true}, {name: "direction", maxLen: 16, enum: []string{"latin-jawa", "jawa-latin", "l2j", "j2l"}}}, positional: fixedInfoPositional("direction", "text"), menu: []string{".aksara <l2j|j2l|latin-jawa|jawa-latin> <teks>"}},
		{name: "qr", capability: "tools.qr", route: "/v1/tools/qr", category: "utility", descr: "QR RhinAPI.", flags: []rhinapiInfoFlag{{name: "text", maxLen: 500, required: true}}, positional: fixedInfoPositional("text"), binary: true, menu: []string{".qr <text>"}},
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
		if spec.noMenu && len(cc.Envelope.Args) == 0 {
			return i.fetchAndRender(ctx, cc, spec, map[string]string{})
		}
		if len(cc.Envelope.Args) == 0 {
			return i.showMenu(ctx, cc, spec)
		}
		if spec.binary {
			return i.handleBinary(ctx, cc, spec)
		}
		flags, err := rhinapiInfoParseFlags(cc.Envelope.Args, spec, cc.Envelope.IsGroup)
		if err != nil {
			return err
		}
		return i.fetchAndRender(ctx, cc, spec, flags)
	}
}

func (i *rhinapiInfo) handleBinary(ctx context.Context, cc *dispatch.CommandContext, spec rhinapiInfoSpec) error {
	flags, err := rhinapiInfoParseFlags(cc.Envelope.Args, spec, cc.Envelope.IsGroup)
	if err != nil {
		return err
	}
	if i.deps.RhinAPI == nil {
		return &dispatch.UsageError{Message: "RhinAPI belum tersedia."}
	}
	media, meta, err := i.deps.RhinAPI.GetBinary(ctx, spec.route, rhinapiInfoValues(flags), rhinapiInfoMaxOutputBytes)
	if err != nil {
		return rhinapiInfoFetchError(spec, err)
	}
	if len(media.Data) == 0 {
		return &dispatch.UsageError{Message: "RhinAPI mengembalikan QR kosong."}
	}
	if err := validateImageBytes(media.Data); err != nil {
		return fmt.Errorf("qr: gambar tidak valid: %w", err)
	}
	if i.deps == nil || i.deps.Media == nil {
		return &dispatch.UsageError{Message: "pengirim media belum tersedia."}
	}
	caption := uiFact("teks", rhinapiInfoCell(flags["text"], 500))
	if facts := rhinapiInfoFacts(rhinapiInfoData{}, meta); facts != "" {
		caption = uiJoin(caption, facts)
	}
	cc.MarkNoRetry()
	if err := i.deps.Media.SendImage(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, caption, media.Data); err != nil {
		return fmt.Errorf("qr: %w", err)
	}
	cc.MarkEffect()
	return nil
}

func (i *rhinapiInfo) fetchAndRender(ctx context.Context, cc *dispatch.CommandContext, spec rhinapiInfoSpec, flags map[string]string) error {
	if i.deps.RhinAPI == nil {
		return &dispatch.UsageError{Message: "RhinAPI belum tersedia."}
	}
	var data rhinapiInfoData
	meta, err := i.deps.RhinAPI.Get(ctx, spec.route, rhinapiInfoValues(flags), rhinapiInfoMaxOutputBytes, &data)
	if err != nil {
		return rhinapiInfoFetchError(spec, err)
	}
	if rhinapiInfoEmpty(data) {
		return &dispatch.UsageError{Message: "RhinAPI tidak mengembalikan hasil untuk permintaan ini."}
	}
	if spec.name == "random" {
		return i.renderRandom(ctx, cc, spec, data, meta)
	}
	return i.renderInfo(ctx, cc, spec, data, meta)
}

func rhinapiInfoFetchError(spec rhinapiInfoSpec, err error) error {
	var apiErr *rhinapi.Error
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return &dispatch.UsageError{Message: "data tidak ditemukan di " + spec.capability + "."}
	}
	return fmt.Errorf("%s: %w", spec.capability, err)
}

func (i *rhinapiInfo) showMenu(ctx context.Context, cc *dispatch.CommandContext, spec rhinapiInfoSpec) error {
	rows := append([]string{"Capability: " + spec.capability}, spec.menu...)
	return i.picker.Show(ctx, cc, "Menu "+spec.name, rhinapiInfoMenuPages(rows))
}

func (i *rhinapiInfo) renderInfo(ctx context.Context, cc *dispatch.CommandContext, spec rhinapiInfoSpec, data rhinapiInfoData, meta rhinapi.Meta) error {
	rows := rhinapiInfoRows(data)
	if len(rows) == 0 {
		return &dispatch.UsageError{Message: "RhinAPI tidak mengembalikan rincian yang bisa ditampilkan."}
	}
	facts := rhinapiInfoFacts(data, meta)
	if spec.name == "kripto" {
		facts = uiJoin(facts, uiFact("catatan", "bukan nasihat investasi"))
	}
	if err := i.picker.Show(ctx, cc, "Hasil "+spec.name, rhinapiInfoResultPages("Hasil "+spec.name, rows, facts)); err != nil {
		return err
	}
	return nil
}

func (i *rhinapiInfo) renderRandom(ctx context.Context, cc *dispatch.CommandContext, spec rhinapiInfoSpec, data rhinapiInfoData, meta rhinapi.Meta) error {
	item, single := rhinapiInfoRandomPayloadItem(data)
	if single {
		caption := rhinapiInfoRandomCaption(data, item, meta)
		if imageURL := rhinapiInfoSafeURL(item.ImageURL); imageURL != "" {
			body, err := httpGetBoundedVia(ctx, nil, nil, imageURL, int64(maxSendImageBytes), nil)
			if err == nil && validateImageBytes(body) == nil {
				if i.deps == nil || i.deps.Media == nil {
					return &dispatch.UsageError{Message: "pengirim media belum tersedia."}
				}
				cc.MarkNoRetry()
				if err := i.deps.Media.SendImage(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, caption, body); err != nil {
					return fmt.Errorf("random: %w", err)
				}
				cc.MarkEffect()
				return nil
			}
			caption = uiJoin(caption, uiFact("gambar", "tidak dapat diambil; teks provider tetap ditampilkan"))
		}
		if err := i.picker.Show(ctx, cc, "Hasil random", rhinapiInfoResultPages("Hasil random", []string{caption}, "")); err != nil {
			return err
		}
		return nil
	}
	return i.renderInfo(ctx, cc, spec, data, meta)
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

func rhinapiInfoRandomCaption(data rhinapiInfoData, item rhinapiInfoItem, meta rhinapi.Meta) string {
	parts := []string{}
	if item.Title != "" {
		parts = append(parts, uiFact("judul", rhinapiInfoCell(item.Title, 300)))
	}
	if item.Artist != "" {
		parts = append(parts, uiFact("artis", rhinapiInfoCell(item.Artist, 200)))
	}
	if item.Text != "" {
		parts = append(parts, uiFact("teks", rhinapiInfoCell(item.Text, 600)))
	}
	if item.Translation != "" {
		parts = append(parts, uiFact("terjemahan", rhinapiInfoCell(item.Translation, 300)))
	}
	if link := rhinapiInfoSafeURL(item.URL); link != "" {
		parts = append(parts, uiFact("tautan", link))
	}
	if item.Source != "" && item.Source != data.Source {
		parts = append(parts, uiFact("sumber", item.Source))
	}
	keys := make([]string, 0, len(item.Fields))
	for k := range item.Fields {
		if strings.ToLower(strings.TrimSpace(k)) != "source" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for idx, k := range keys {
		if idx == rhinapiInfoMaxFields {
			break
		}
		v := rhinapiInfoSafeURL(string(item.Fields[k]))
		if !strings.Contains(strings.ToLower(k), "url") {
			v = string(item.Fields[k])
		}
		if !rhinapiPlaceholderValue(v) {
			parts = append(parts, uiFact(k, rhinapiInfoCell(v, rhinapiInfoLongValueRunes)))
		}
	}
	if facts := rhinapiInfoFacts(data, meta); facts != "" {
		parts = append(parts, facts)
	}
	return uiJoin(parts...)
}

func rhinapiInfoParseFlags(args []string, spec rhinapiInfoSpec, isGroup bool) (map[string]string, error) {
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
				return nil, &dispatch.UsageError{Message: "flag tidak dikenal: " + name}
			}
			if !hasEq {
				idx++
				if idx >= len(args) {
					return nil, &dispatch.UsageError{Message: "flag --" + name + " butuh nilai."}
				}
				if rhinapiInfoJoinFlag(name) {
					vals := []string{rhinapiInfoUnquote(strings.TrimSpace(args[idx]))}
					for idx+1 < len(args) && !strings.HasPrefix(strings.TrimSpace(args[idx+1]), "--") {
						idx++
						vals = append(vals, rhinapiInfoUnquote(strings.TrimSpace(args[idx])))
					}
					value = strings.Join(vals, " ")
				} else {
					value = rhinapiInfoUnquote(strings.TrimSpace(args[idx]))
				}
			}
			if _, exists := flags[name]; exists {
				return nil, &dispatch.UsageError{Message: "flag --" + name + " diberikan dua kali."}
			}
			flags[name] = value
		} else {
			rest = append(rest, token)
		}
	}
	positional := []string{}
	if spec.positional != nil {
		positional = spec.positional(flags)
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
			return nil, &dispatch.UsageError{Message: "argumen berlebih untuk ." + spec.name + "."}
		}
	}
	if len(args) == 0 {
		for _, f := range spec.flags {
			if f.required {
				return nil, &dispatch.UsageError{Message: "flag --" + f.name + " wajib diisi."}
			}
		}
	}
	for idx, token := range rest {
		if _, set := flags[positional[idx]]; set {
			return nil, &dispatch.UsageError{Message: "nilai " + positional[idx] + " diberikan dua kali."}
		}
		flags[positional[idx]] = token
	}
	if spec.name == "random" && (flags["source"] == "waifu" || flags["source"] == "neko") {
		return nil, &dispatch.UsageError{Message: "sumber waifu/neko memakai command existing ." + flags["source"] + "."}
	}
	if strings.EqualFold(flags["nsfw"], "true") && isGroup {
		return nil, &dispatch.UsageError{Message: "nsfw=true hanya tersedia di chat private."}
	}
	for _, f := range spec.flags {
		value, set := flags[f.name]
		if !set || value == "" {
			if f.required {
				return nil, &dispatch.UsageError{Message: "flag --" + f.name + " wajib diisi."}
			}
			continue
		}
		value = rhinapiInfoCanonicalFlag(f.name, value)
		if f.maxLen > 0 && len([]rune(value)) > f.maxLen {
			return nil, &dispatch.UsageError{Message: "nilai --" + f.name + " terlalu panjang."}
		}
		if len(f.enum) > 0 && !rhinapiInfoHasEnum(f.enum, value) {
			return nil, &dispatch.UsageError{Message: "--" + f.name + " harus salah satu dari: " + strings.Join(f.enum, ", ") + "."}
		}
		if f.pattern != "" && !regexp.MustCompile(f.pattern).MatchString(value) {
			return nil, &dispatch.UsageError{Message: "format --" + f.name + " tidak sesuai Specs."}
		}
		if f.name == "date" && (len(value) == 7 || len(value) == 10) {
			layout := "2006-01"
			if len(value) == 10 {
				layout = "2006-01-02"
			}
			if _, err := time.Parse(layout, value); err != nil {
				return nil, &dispatch.UsageError{Message: "tanggal tidak valid."}
			}
		}
		if f.name == "count" {
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > 10 {
				return nil, &dispatch.UsageError{Message: "--count harus 1..10."}
			}
		}
		flags[f.name] = value
	}
	if err := rhinapiInfoValidateCombo(spec.name, flags); err != nil {
		return nil, err
	}
	return flags, nil
}

// rhinapiInfoValidateCombo mirrors the gateway's parameter combination rules
// so impossible requests are rejected before any billed fetch.
func rhinapiInfoValidateCombo(name string, flags map[string]string) error {
	switch name {
	case "cuaca":
		if (flags["adm4"] == "") == (flags["q"] == "") {
			return &dispatch.UsageError{Message: "isi tepat satu --adm4 atau --q."}
		}
	case "krl":
		route := flags["from"] != "" || flags["to"] != ""
		if route && (flags["from"] == "" || flags["to"] == "") {
			return &dispatch.UsageError{Message: "flag --from dan --to harus diisi bersama."}
		}
		if route && flags["station"] != "" {
			return &dispatch.UsageError{Message: "isi --station saja, atau --from dan --to."}
		}
	case "shalat":
		if flags["mode"] == "cities" {
			if flags["city"] != "" || flags["date"] != "" {
				return &dispatch.UsageError{Message: "mode cities tidak memakai --city atau --date."}
			}
		} else if flags["city"] == "" {
			return &dispatch.UsageError{Message: "flag --city wajib diisi."}
		}
	case "quran":
		switch flags["mode"] {
		case "surah", "tafsir":
			n, err := strconv.Atoi(flags["number"])
			if err != nil || n < 1 || n > 114 {
				return &dispatch.UsageError{Message: "mode " + flags["mode"] + " butuh --number 1..114."}
			}
			if flags["q"] != "" {
				return &dispatch.UsageError{Message: "flag --q hanya untuk mode search."}
			}
		case "search":
			if flags["q"] == "" {
				return &dispatch.UsageError{Message: "mode search butuh --q."}
			}
			if flags["number"] != "" {
				return &dispatch.UsageError{Message: "flag --number hanya untuk mode surah/tafsir."}
			}
		default:
			if flags["number"] != "" || flags["q"] != "" {
				return &dispatch.UsageError{Message: "mode ini tidak memakai --number atau --q."}
			}
		}
	case "hadis":
		switch flags["mode"] {
		case "search":
			if flags["q"] == "" {
				return &dispatch.UsageError{Message: "mode search butuh --q."}
			}
			if flags["book"] != "" || flags["number"] != "" {
				return &dispatch.UsageError{Message: "flag --book/--number hanya untuk mode hadith."}
			}
		case "hadith":
			if flags["book"] == "" {
				return &dispatch.UsageError{Message: "mode hadith butuh --book."}
			}
			if flags["q"] != "" {
				return &dispatch.UsageError{Message: "flag --q hanya untuk mode search."}
			}
		default:
			if flags["q"] != "" || flags["book"] != "" || flags["number"] != "" {
				return &dispatch.UsageError{Message: "mode books tidak memakai --q, --book, atau --number."}
			}
		}
	case "primbon":
		if flags["q"] == "" && flags["name"] == "" && flags["date"] == "" && flags["partner"] == "" {
			return &dispatch.UsageError{Message: "isi minimal satu dari --q, --name, --date, atau --partner."}
		}
		if flags["partner"] != "" && flags["name"] == "" {
			return &dispatch.UsageError{Message: "flag --partner wajib bersama --name."}
		}
	case "random":
		if flags["tags"] != "" && flags["source"] != "waifu" && flags["source"] != "neko" {
			return &dispatch.UsageError{Message: "flag --tags hanya untuk source waifu/neko."}
		}
		if n, err := strconv.Atoi(flags["count"]); err == nil && n > 1 {
			return &dispatch.UsageError{Message: "count>1 belum didukung provider untuk source ini; pakai tanpa count."}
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

func rhinapiInfoFacts(d rhinapiInfoData, meta rhinapi.Meta) string {
	parts := []string{}
	add := func(k, v string) {
		if !rhinapiPlaceholderValue(v) {
			parts = append(parts, uiFact(k, rhinapiInfoCell(v, 160)))
		}
	}
	if len(d.Items) > 0 || len(d.Stations) > 0 {
		add("judul", d.Title)
		add("terjemahan", d.Translation)
		add("jenis", d.Type)
		add("artis", d.Artist)
	}
	add("sumber", d.Source)
	add("penyedia", d.Provider)
	add("lokasi", d.Location)
	add("tanggal", d.Date)
	add("waktu", d.Time)
	add("mode", d.Mode)
	add("request", meta.RequestID)
	add("provider", meta.Provider)
	add("waktu proses", meta.ProcessingTime)
	if meta.Cached {
		add("cache", "true")
	}
	return uiJoin(parts...)
}
func rhinapiInfoRows(d rhinapiInfoData) []string {
	items := d.Items
	if len(items) == 0 {
		items = d.Stations
	}
	if len(items) > 0 {
		rows := make([]string, 0, len(items))
		for _, it := range items {
			rows = append(rows, rhinapiInfoItemRow(it))
		}
		return rows
	}
	parts := []string{}
	seenValues := map[string]struct{}{}
	add := func(k, v string) {
		if !rhinapiPlaceholderValue(v) {
			parts = append(parts, uiFact(k, rhinapiInfoCell(v, rhinapiInfoLongValueRunes)))
			seenValues[strings.TrimSpace(v)] = struct{}{}
		}
	}
	add("judul", d.Title)
	add("teks", d.Text)
	add("terjemahan", d.Translation)
	add("domain", d.Domain)
	add("registrar", d.Registrar)
	add("dibuat", d.CreatedAt)
	add("kedaluwarsa", d.ExpiresAt)
	add("arah", d.Direction)
	for _, s := range d.Status {
		add("status", s)
	}
	for _, n := range d.Nameservers {
		add("nameserver", n)
	}
	if len(d.Fields) > 0 {
		keys := make([]string, 0, len(d.Fields))
		for k := range d.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		shown := 0
		for _, k := range keys {
			v := string(d.Fields[k])
			if rhinapiPlaceholderValue(v) {
				continue
			}
			if _, dup := seenValues[strings.TrimSpace(v)]; dup {
				continue
			}
			if shown == rhinapiInfoMaxFields {
				add("field lain", strconv.Itoa(len(keys)-shown)+" tidak ditampilkan")
				break
			}
			add(k, v)
			shown++
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return []string{uiJoin(parts...)}
}
func rhinapiInfoItemRow(it rhinapiInfoItem) string {
	parts := []string{}
	add := func(k, v string) {
		if !rhinapiPlaceholderValue(v) {
			parts = append(parts, uiFact(k, rhinapiInfoCell(v, rhinapiInfoLongValueRunes)))
		}
	}
	for _, f := range []struct{ k, v string }{{"id", it.ID}, {"nama", it.Name}, {"judul", it.Title}, {"artis", it.Artist}, {"teks", it.Text}, {"terjemahan", it.Translation}, {"subjudul", it.Subtitle}, {"deskripsi", it.Description}, {"channel", it.Channel}, {"nomor", it.Number}, {"kitab", it.Book}, {"tipe", it.Type}, {"sumber", it.Source}, {"penyedia", it.Provider}, {"tanggal", it.Date}, {"hari", it.Day}, {"episode", it.Episode}, {"diterbitkan", it.PublishedAt}, {"waktu", it.Time}, {"lokasi", it.Location}, {"kota", it.City}, {"wilayah", it.Region}, {"kondisi", it.Condition}, {"suhu", string(it.Temperature)}, {"kelembapan", string(it.Humidity)}, {"angin", string(it.Wind)}, {"magnitudo", string(it.Magnitude)}, {"kedalaman", string(it.Depth)}, {"koordinat", string(it.Coordinates)}, {"potensi", string(it.Potential)}, {"dirasakan", string(it.Felt)}, {"domain", it.Domain}, {"registrar", it.Registrar}, {"dibuat", it.CreatedAt}, {"kedaluwarsa", it.ExpiresAt}, {"arah", it.Direction}, {"codec", it.Codec}, {"bitrate", it.Bitrate}, {"tags", string(it.Tags)}, {"url", rhinapiInfoSafeURL(it.URL)}, {"link", rhinapiInfoSafeURL(it.Link)}, {"gambar", rhinapiInfoSafeURL(it.ImageURL)}, {"stream", rhinapiInfoSafeURL(it.StreamURL)}, {"situs", rhinapiInfoSafeURL(it.Homepage)}} {
		add(f.k, f.v)
	}
	for _, s := range it.Status {
		add("status", s)
	}
	for _, n := range it.Nameservers {
		add("nameserver", n)
	}
	keys := make([]string, 0, len(it.Fields))
	for k := range it.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	shown := 0
	for _, k := range keys {
		v := string(it.Fields[k])
		if strings.Contains(strings.ToLower(k), "url") {
			v = rhinapiInfoSafeURL(v)
		}
		if rhinapiPlaceholderValue(v) {
			continue
		}
		if shown == rhinapiInfoMaxFields {
			add("field lain", strconv.Itoa(len(keys)-shown)+" tidak ditampilkan")
			break
		}
		add(k, v)
		shown++
	}
	return uiJoin(parts...)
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
func rhinapiInfoResultPages(title string, rows []string, facts string) []RhinAPIPage {
	return rhinapiInfoPages(title, rows, rhinapiInfoResultPageRows, facts)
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
				pages[len(pages)-1].Body += "\n" + uiFact("catatan", strconv.Itoa(len(rows)-end)+" baris tidak ditampilkan")
			}
			break
		}
	}
	if len(pages) == 0 {
		pages = append(pages, RhinAPIPage{Body: uiCard(title, "Tidak ada rincian.")})
	}
	return pages
}
