// rhinapi_game_data.go — R11 non-quiz game data commands backed by the shared
// RhinAPI gateway only. No quiz state, no join/connect/socket, no giveaway
// participation, no auth/DRM handling: these are catalog/list lookups.
package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

const (
	gameDataMaxQ      = 64
	gameDataMaxFields = 12
	gameDataMaxValue  = 512
	gameDataMaxBody   = 2 << 20
)

var gameDataMLBBModes = []string{"build", "counter", "tier", "equipment", "synergy", "damage"}
var gameDataCatalogSources = []string{"pokemon", "dragonball", "giveaway", "free-game"}
var gameDataPlatforms = []string{"steam", "pc", "epic", "all"}

type gameDataField struct {
	Key   string
	Value string
}

type gameDataItem struct {
	ID       string          `json:"id"`
	Title    string          `json:"title"`
	Subtitle string          `json:"subtitle"`
	Poster   string          `json:"poster"`
	URL      string          `json:"url"`
	Type     string          `json:"type"`
	Rating   string          `json:"rating"`
	Day      string          `json:"day"`
	Fields   []gameDataField `json:"fields"`
}

// UnmarshalJSON keeps every provider field in typed form; the allowlist and
// field cap are applied at display time so unknown keys cannot starve real ones.
func (item *gameDataItem) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID       string                     `json:"id"`
		Title    string                     `json:"title"`
		Subtitle string                     `json:"subtitle"`
		Poster   string                     `json:"poster"`
		URL      string                     `json:"url"`
		Type     string                     `json:"type"`
		Rating   string                     `json:"rating"`
		Day      string                     `json:"day"`
		Fields   map[string]json.RawMessage `json:"fields"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	item.ID, item.Title, item.Subtitle, item.Poster, item.URL = raw.ID, raw.Title, raw.Subtitle, raw.Poster, raw.URL
	item.Type, item.Rating, item.Day = raw.Type, raw.Rating, raw.Day
	keys := make([]string, 0, len(raw.Fields))
	for k := range raw.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		var value string
		if err := json.Unmarshal(raw.Fields[key], &value); err != nil {
			var number float64
			if err2 := json.Unmarshal(raw.Fields[key], &number); err2 == nil {
				value = strconv.FormatFloat(number, 'f', -1, 64)
			} else {
				var boolean bool
				if err3 := json.Unmarshal(raw.Fields[key], &boolean); err3 == nil {
					value = strconv.FormatBool(boolean)
				} else {
					continue
				}
			}
		}
		item.Fields = append(item.Fields, gameDataField{Key: key, Value: value})
	}
	return nil
}

type gameDataResponse struct {
	Mode   string         `json:"mode"`
	Source string         `json:"source"`
	Game   string         `json:"game"`
	Items  []gameDataItem `json:"items"`
}

// Field names below mirror live payloads (2026-12-17 probe): MLBB items carry
// rating/day plus fields{score,ban_rate,...}; catalog sources use their own
// provider field names (dragonball maxki/ki, giveaway worth, free-game
// developer) rather than guessed aliases.
var gameDataFieldsAllowed = map[string][]string{
	"build":      {"roles", "lanes", "win_rate", "pick_rate", "ban_rate", "damage", "category", "score"},
	"counter":    {"roles", "lanes", "win_rate", "pick_rate", "ban_rate", "damage", "category", "score"},
	"tier":       {"roles", "lanes", "win_rate", "pick_rate", "ban_rate", "damage", "category", "score"},
	"equipment":  {"roles", "lanes", "win_rate", "pick_rate", "ban_rate", "damage", "category", "score"},
	"synergy":    {"roles", "lanes", "win_rate", "pick_rate", "ban_rate", "damage", "category", "score"},
	"damage":     {"roles", "lanes", "win_rate", "pick_rate", "ban_rate", "damage", "category", "score"},
	"pokemon":    {"types", "abilities", "height", "weight", "base_experience", "stats"},
	"dragonball": {"race", "affiliation", "gender", "ki", "maxki"},
	"giveaway":   {"platforms", "end_date", "worth", "type", "status", "users"},
	"free-game":  {"genre", "platform", "release_date", "publisher", "developer"},
}

// RegisterRhinAPIGameDataCommands registers .mlbb and .kataloggame (legacy
// .mlbbapi/.gameapi stay as hidden aliases).// Cost is parent-owned; noarg static mode/source pickers are free because they
// make no service call and return an empty UsageError after successful delivery
// to suppress billed-usage accounting.
func RegisterRhinAPIGameDataCommands(reg *dispatch.Registry, deps *Deps) error {
	g := &rhinAPIGameData{deps: deps}
	for _, spec := range []dispatch.RouteSpec{
		{
			Name:         "mlbb",
			Aliases:      []string{"mlbbapi"},
			Category:     "games",
			Description:  "Data hero dan item Mobile Legends",
			FreeMenuArgs: []string{""},
			Handler:      g.mlbbCmd(),
		},
		{
			Name:         "kataloggame",
			Aliases:      []string{"gameapi"},
			Category:     "games",
			Description:  "Katalog game dan giveaway",
			FreeMenuArgs: []string{""},
			Handler:      g.gameCatalogCmd(),
		},
	} {
		if err := reg.Register(spec); err != nil {
			return err
		}
	}
	return nil
}

type rhinAPIGameData struct{ deps *Deps }

func (g *rhinAPIGameData) client() *rhinapi.Client {
	if g == nil || g.deps == nil {
		return nil
	}
	return g.deps.RhinAPI
}

func (g *rhinAPIGameData) ready(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("game data: %w", err)
	}
	if g == nil || g.deps == nil || g.deps.RhinAPI == nil {
		return &dispatch.UsageError{Message: "layanannya belum nyala nih, coba lagi bentar ya."}
	}
	return nil
}

func (g *rhinAPIGameData) mlbbCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		args := strings.Fields(strings.TrimSpace(cc.Envelope.RawArgs))
		if len(args) == 0 {
			return g.showPicker(ctx, cc, "Mobile Legends", gameDataMLBBModes, "mlbb")
		}
		if err := g.ready(ctx); err != nil {
			return err
		}
		mode := strings.ToLower(args[0])
		if !containsGameDataValue(gameDataMLBBModes, mode) {
			return &dispatch.UsageError{Message: "pilihan itu ga ada nih. ketik " + uiCommand(menuPrefix(cc.Envelope.Prefix)+"mlbb") + " buat lihat semua pilihannya ya."}
		}
		q, _, err := gameDataQuery(args[1:], nil)
		if err != nil {
			return err
		}
		if q == "" && (mode == "build" || mode == "counter" || mode == "synergy") {
			return &dispatch.UsageError{Message: commandUsage(labelFor(gameDataLabels, mode).purpose+".", menuPrefix(cc.Envelope.Prefix)+"mlbb "+mode+" <nama hero>", menuPrefix(cc.Envelope.Prefix)+"mlbb "+mode+" layla")}
		}
		params := url.Values{"mode": {mode}}
		if q != "" {
			params.Set("q", q)
		}
		resp, meta, err := g.fetch(ctx, "/v1/games/mlbb", params)
		if err != nil {
			return err
		}
		return g.render(ctx, cc, labelFor(gameDataLabels, mode).title, resp, meta.Provider, mode)
	}
}

func (g *rhinAPIGameData) gameCatalogCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		args := strings.Fields(strings.TrimSpace(cc.Envelope.RawArgs))
		if len(args) == 0 {
			return g.showPicker(ctx, cc, "Katalog Game", gameDataCatalogSources, "kataloggame")
		}
		if err := g.ready(ctx); err != nil {
			return err
		}
		source := strings.ToLower(args[0])
		if !containsGameDataValue(gameDataCatalogSources, source) {
			return &dispatch.UsageError{Message: "pilihan itu ga ada nih. ketik " + uiCommand(menuPrefix(cc.Envelope.Prefix)+"kataloggame") + " buat lihat semua pilihannya ya."}
		}
		q, platform, err := gameDataQuery(args[1:], gameDataPlatforms)
		if err != nil {
			return err
		}
		if q != "" && source != "pokemon" && source != "dragonball" {
			return &dispatch.UsageError{Message: "kata kunci cuma bisa buat Pokémon dan Dragon Ball ya."}
		}
		if platform != "" && source != "giveaway" && source != "free-game" {
			return &dispatch.UsageError{Message: "--platform cuma bisa buat giveaway dan free-game ya."}
		}
		params := url.Values{"source": {source}}
		if q != "" {
			params.Set("q", q)
		}
		if platform != "" {
			params.Set("platform", platform)
		}
		resp, meta, err := g.fetch(ctx, "/v1/games/catalog", params)
		if err != nil {
			return err
		}
		return g.render(ctx, cc, "Katalog · "+source, resp, meta.Provider, source)
	}
}

// gameDataQuery parses optional q and --platform. platformValues == nil means
// --platform is not accepted. q length is measured in Unicode characters, and
// unknown/repeated options are rejected instead of leaking into the query.
func gameDataQuery(args []string, platformValues []string) (q, platform string, err error) {
	var words []string
	seenPlatform := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg != "--platform" {
			if strings.HasPrefix(arg, "-") {
				return "", "", &dispatch.UsageError{Message: "argumennya ga kebaca: " + gameDataClean(arg, 32)}
			}
			words = append(words, arg)
			continue
		}
		if seenPlatform || platformValues == nil || i+1 >= len(args) {
			return "", "", &dispatch.UsageError{Message: "pilihan --platform: " + strings.Join(gameDataPlatforms, "|")}
		}
		seenPlatform = true
		platform = strings.ToLower(args[i+1])
		if !containsGameDataValue(platformValues, platform) {
			return "", "", &dispatch.UsageError{Message: "pilihan --platform: " + strings.Join(gameDataPlatforms, "|")}
		}
		i++
	}
	q = strings.Join(words, " ")
	if utf8.RuneCountInString(q) > gameDataMaxQ {
		return "", "", &dispatch.UsageError{Message: fmt.Sprintf("query-nya kepanjangan, maks %d karakter ya.", gameDataMaxQ)}
	}
	return q, platform, nil
}

func containsGameDataValue(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

// showPicker offers only static choices and never calls the service. Show marks
// effect/no-retry on the successful send; the empty UsageError then suppresses
// usage counting and any false refund message from dispatch.
func (g *rhinAPIGameData) showPicker(ctx context.Context, cc *dispatch.CommandContext, title string, values []string, command string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("game data picker: %w", err)
	}
	if g == nil || g.deps == nil {
		return &dispatch.UsageError{Message: "pilihannya belum nyala nih, coba lagi bentar ya."}
	}
	p := g.deps.RhinAPIPicker
	if p == nil {
		return &dispatch.UsageError{Message: "pilihannya belum nyala nih, coba lagi bentar ya."}
	}
	body := "Pilih data yang mau dibuka."
	if err := p.Offer(ctx, cc, title, body, labelledChoices(gameDataLabels, command, values)); err != nil {
		return fmt.Errorf("game data picker: %w", err)
	}
	return &dispatch.UsageError{}
}

func (g *rhinAPIGameData) fetch(ctx context.Context, route string, params url.Values) (gameDataResponse, rhinapi.Meta, error) {
	var out gameDataResponse
	client := g.client()
	if client == nil {
		return out, rhinapi.Meta{}, &dispatch.UsageError{Message: "layanannya belum nyala nih, coba lagi bentar ya."}
	}
	if err := ctx.Err(); err != nil {
		return out, rhinapi.Meta{}, fmt.Errorf("game data %s: %w", route, err)
	}
	// Get returns (Meta, error). All items are paginated by render; a genuine
	// transport/body-limit failure keeps its typed cause through %w.
	meta, err := client.Get(ctx, route, params, gameDataMaxBody, &out)
	if err != nil {
		return out, meta, providerFailureNote(fmt.Errorf("game data %s: %w", route, err))
	}
	if len(out.Items) == 0 {
		return out, meta, &dispatch.UsageError{Message: "ga ada data buat query itu nih, coba kata kunci lain ya."}
	}
	return out, meta, nil
}

// Each item owns its cached details and links; no refetch on selection.
func (g *rhinAPIGameData) render(ctx context.Context, cc *dispatch.CommandContext, heading string, resp gameDataResponse, provider, fieldKey string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("game data reply: %w", err)
	}
	p := g.deps.RhinAPIPicker
	if p == nil {
		return &dispatch.UsageError{Message: "pilihannya belum nyala nih, coba lagi bentar ya."}
	}
	pages := gameDataPages(heading, resp, provider, fieldKey)
	if len(pages) == 0 {
		return &dispatch.UsageError{Message: "ga ada data buat query itu nih, coba kata kunci lain ya."}
	}
	if err := p.Show(ctx, cc, heading, pages); err != nil {
		return fmt.Errorf("game data reply: %w", err)
	}
	return nil
}

func gameDataPages(heading string, resp gameDataResponse, provider, fieldKey string) []RhinAPIPage {
	_ = provider // provider identity stays in logs, never in user cards
	allowed := gameDataFieldsAllowed[fieldKey]
	choices := make([]RhinAPIChoice, 0, len(resp.Items))
	for i, item := range resp.Items {
		title := gameDataClean(item.Title, 160)
		if title == "" {
			title = fmt.Sprintf("Hasil %d", i+1)
		}
		detail := &RhinAPIDetail{Body: gameDataItemRow(i+1, item, allowed)}
		if gameDataPublicURL(item.URL) {
			detail.CTAs = catalogCTAs(item.URL, "Buka Detail")
		}
		if item.Poster != item.URL && gameDataPublicURL(item.Poster) {
			detail.CTAs = append(detail.CTAs, catalogCTAs(item.Poster, "Lihat Gambar")...)
		}
		choices = append(choices, RhinAPIChoice{Title: title, Detail: detail})
	}
	return resultPages(heading, choices)
}

func gameDataItemRow(n int, item gameDataItem, allowed []string) string {
	title := gameDataClean(item.Title, 160)
	if title == "" {
		title = fmt.Sprintf("Hasil %d", n)
	}
	row := uiBold(title)
	seenValues := map[string]bool{}
	if title != "" {
		seenValues[strings.ToLower(strings.TrimSpace(title))] = true
	}
	addRowFact := func(label, value string) {
		key := strings.ToLower(strings.TrimSpace(value))
		if key == "" || rhinapiPlaceholderValue(value) || seenValues[key] {
			return
		}
		seenValues[key] = true
		row += "\n" + uiItem(uiFact(label, clampRunes(value, 160)))
	}
	if subtitle := gameDataClean(decodeProviderText(item.Subtitle), 220); subtitle != "" && subtitle != title {
		row += "\n" + uiItem(uiFact("Deskripsi", gameDataTrimWords(subtitle, 180)))
	}
	fieldValues := make(map[string]string, len(item.Fields))
	for _, f := range item.Fields {
		fieldValues[strings.ToLower(strings.TrimSpace(f.Key))] = f.Value
	}
	// Internal type tokens such as counter_heroes describe the feed, not the item.
	typeDuplicated := strings.Contains(item.Type, "_")
	if t := strings.ToLower(strings.TrimSpace(item.Type)); t != "" {
		for _, v := range fieldValues {
			if strings.ToLower(strings.TrimSpace(v)) == t {
				typeDuplicated = true
				break
			}
		}
	}
	for _, fact := range []struct{ label, value string }{
		{"Jenis", item.Type}, {"Peringkat", item.Rating}, {"Grup", item.Day},
	} {
		if fact.label == "Jenis" && typeDuplicated {
			continue
		}
		if value := gameDataClean(fact.value, gameDataMaxValue); value != "" {
			if fact.label == "Peringkat" {
				value = uiMetric(value)
			}
			addRowFact(fact.label, value)
		}
	}
	shown := 0
	order := allowed
	if len(order) == 0 {
		order = make([]string, 0, len(fieldValues))
		for key := range fieldValues {
			order = append(order, key)
		}
		sort.Strings(order)
	}
	seen := map[string]bool{}
	for _, key := range order {
		lk := strings.ToLower(strings.TrimSpace(key))
		if seen[lk] {
			continue
		}
		seen[lk] = true
		if shown >= gameDataMaxFields {
			break
		}
		value, ok := fieldValues[lk]
		if !ok {
			continue
		}
		value = gameDataFieldPretty(lk, gameDataClean(decodeProviderText(value), gameDataMaxValue))
		if rhinapiPlaceholderValue(value) {
			continue
		}
		before := len(row)
		addRowFact(gameDataFieldLabel(lk), value)
		if len(row) > before {
			shown++
		}
	}
	return row
}

func gameDataFieldLabel(key string) string {
	labels := map[string]string{
		"roles": "Peran", "lanes": "Jalur", "win_rate": "Tingkat kemenangan", "pick_rate": "Tingkat pemilihan",
		"ban_rate": "Tingkat pemblokiran", "damage": "Daya serang", "category": "Kategori", "score": "Skor",
		"types": "Tipe", "abilities": "Kemampuan", "height": "Tinggi", "weight": "Berat",
		"base_experience": "Pengalaman dasar", "stats": "Statistik",
		"race": "Ras", "affiliation": "Afiliasi", "gender": "Gender", "ki": "Ki", "maxki": "Ki maksimum",
		"platforms": "Platform", "end_date": "Berakhir", "worth": "Nilai", "type": "Tipe",
		"status": "Status", "users": "Pengguna", "genre": "Genre", "platform": "Platform",
		"release_date": "Rilis", "publisher": "Penerbit", "developer": "Pengembang",
	}
	if label, ok := labels[strings.ToLower(strings.TrimSpace(key))]; ok {
		return label
	}
	key = strings.ReplaceAll(key, "_", " ")
	if key == "" {
		return "Keterangan"
	}
	r := []rune(key)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// gameDataRate adds the unit to a rate. The source already sends percentages
// (52.49), so a small value such as 0.5 stays half a percent.
func gameDataRate(value string) string {
	f, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(value), "%")), 64)
	if err != nil {
		return value
	}
	return uiMetric(strconv.FormatFloat(f, 'f', 1, 64) + "%")
}

func gameDataFieldPretty(key, value string) string {
	switch key {
	case "stats":
		parts := strings.Split(value, ",")
		for i, part := range parts {
			parts[i] = gameDataStatLabel(strings.TrimSpace(part))
		}
		return strings.Join(parts, ", ")
	case "abilities", "types", "genre", "platforms":
		parts := strings.Split(value, ",")
		for i, part := range parts {
			part = strings.TrimSpace(part)
			if key == "abilities" {
				part = strings.ReplaceAll(part, "-", " ")
			}
			parts[i] = part
		}
		return strings.Join(parts, ", ")
	case "height":
		if f, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil && f > 0 {
			return uiMetric(strconv.FormatFloat(f/10, 'f', -1, 64)) + " m"
		}
	case "weight":
		if f, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil && f > 0 {
			return uiMetric(strconv.FormatFloat(f/10, 'f', -1, 64)) + " kg"
		}
	case "win_rate", "pick_rate", "ban_rate":
		return gameDataRate(value)
	case "users", "base_experience":
		return uiMetric(value)
	case "end_date", "release_date":
		return uiDate(value)
	}
	return uiMetadata(key, value)
}

func gameDataStatLabel(stat string) string {
	switch strings.ToLower(strings.TrimSpace(stat)) {
	case "hp":
		return "HP"
	case "attack":
		return "Serangan"
	case "defense":
		return "Pertahanan"
	case "special-attack":
		return "Serangan spesial"
	case "special-defense":
		return "Pertahanan spesial"
	case "speed":
		return "Kecepatan"
	}
	return stat
}

// gameDataTrimWords clips on a word boundary with an ellipsis so provider
// descriptions never end mid-word like "c...".
func gameDataTrimWords(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	cut := r[:max]
	if i := strings.LastIndex(string(cut), " "); i > max/2 {
		cut = []rune(string(cut)[:i])
	}
	return strings.TrimRight(string(cut), " ,.;:") + "..."
}

// gameDataClean bounds text by runes so UTF-8 is never cut mid-character.
func gameDataClean(s string, max int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return clampRunes(s, max)
}

func gameDataPublicURL(raw string) bool {
	if !isHTTPSPublicURL(raw) {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			return false
		}
	}
	return true
}
