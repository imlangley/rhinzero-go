// rhinapi_research.go — R7 RhinAPI research commands (.stalk/.cari/.carivideo/.kbbi).
//
// This file is deliberately self-contained: the parent owns registration into
// the live runtime and the price map. Only the four bounded capabilities in
// this family are implemented here; no generic catalog generator is added.
package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

const (
	rhinapiResearchCapabilityProfile    = "/v1/profile/public"
	rhinapiResearchCapabilityCatalog    = "/v1/search/catalog"
	rhinapiResearchCapabilityVideo      = "/v1/search/video"
	rhinapiResearchCapabilityDictionary = "/v1/search/dictionary"

	rhinapiResearchMaxOutputBytes = 1 << 20 // 1 MiB; client rejects larger bodies.
	rhinapiResearchMaxItems       = 100
	rhinapiResearchMaxFieldRunes  = 320
	rhinapiResearchMaxBodyRunes   = 8000
	rhinapiResearchRowsPerPage    = 5
	rhinapiResearchMenuRows       = 10

	rhinapiResearchMaxUsernameRunes = 64
	rhinapiResearchMaxZoneRunes     = 32
	rhinapiResearchMaxQueryRunes    = 100
	rhinapiResearchMaxWordRunes     = 64
)

var (
	rhinapiResearchPlatforms = []string{
		"tiktok", "instagram", "twitter", "github", "youtube", "discord",
		"mlbb", "facebook", "roblox", "freefire", "pinterest", "threads",
		"spotify", "genshin", "hok", "coc", "8ballpool", "stumbleguys",
	}
	rhinapiResearchCatalogSources = []string{
		"spotify", "soundcloud", "applemusic", "recipe", "npm", "pypi",
		"device", "font", "sticker", "job", "chord", "sound",
		"capcut-template", "wikipedia",
	}
	rhinapiResearchVideoSources = []string{"youtube", "tiktok"}

	errResearchUnsafeURL = errors.New("rhinapi research: unsafe result URL")
	errResearchTooLarge  = errors.New("rhinapi research: oversized result")
	errResearchEmpty     = errors.New("rhinapi research: empty result")
)

// rhinapiResearchScalar is a typed JSON scalar: upstream whitelists string,
// number and bool metadata, never nested objects or arrays.
type rhinapiResearchScalar string

func (s *rhinapiResearchScalar) UnmarshalJSON(b []byte) error {
	var value any
	if err := json.Unmarshal(b, &value); err != nil {
		return err
	}
	switch typed := value.(type) {
	case nil:
		*s = ""
	case string:
		*s = rhinapiResearchScalar(typed)
	case float64:
		*s = rhinapiResearchScalar(strconv.FormatFloat(typed, 'f', -1, 64))
	case bool:
		*s = rhinapiResearchScalar(strconv.FormatBool(typed))
	default:
		return fmt.Errorf("rhinapi research: non-scalar metadata")
	}
	return nil
}

// Canonical typed payloads. Unknown upstream keys are intentionally discarded
// by encoding/json; no untrusted map or raw JSON reaches the UI.
type rhinapiResearchProfile struct {
	Platform  string                `json:"platform"`
	Username  string                `json:"username"`
	Name      string                `json:"name"`
	AvatarURL string                `json:"avatar_url"`
	Bio       string                `json:"bio"`
	Followers rhinapiResearchScalar `json:"followers"`
	Following rhinapiResearchScalar `json:"following"`
	Level     rhinapiResearchScalar `json:"level"`
	Region    string                `json:"region"`
	Verified  rhinapiResearchScalar `json:"verified"`
}

type rhinapiResearchFields struct {
	Artist      rhinapiResearchScalar `json:"artist"`
	Album       rhinapiResearchScalar `json:"album"`
	Duration    rhinapiResearchScalar `json:"duration"`
	Version     rhinapiResearchScalar `json:"version"`
	Downloads   rhinapiResearchScalar `json:"downloads"`
	Rating      rhinapiResearchScalar `json:"rating"`
	Year        rhinapiResearchScalar `json:"year"`
	Genre       rhinapiResearchScalar `json:"genre"`
	Author      rhinapiResearchScalar `json:"author"`
	Publisher   rhinapiResearchScalar `json:"publisher"`
	License     rhinapiResearchScalar `json:"license"`
	Language    rhinapiResearchScalar `json:"language"`
	Stars       rhinapiResearchScalar `json:"stars"`
	Forks       rhinapiResearchScalar `json:"forks"`
	Servings    rhinapiResearchScalar `json:"servings"`
	Difficulty  rhinapiResearchScalar `json:"difficulty"`
	Time        rhinapiResearchScalar `json:"time"`
	PrepTime    rhinapiResearchScalar `json:"prep_time"`
	CookTime    rhinapiResearchScalar `json:"cook_time"`
	Price       rhinapiResearchScalar `json:"price"`
	Currency    rhinapiResearchScalar `json:"currency"`
	Platform    rhinapiResearchScalar `json:"platform"`
	Format      rhinapiResearchScalar `json:"format"`
	Size        rhinapiResearchScalar `json:"size"`
	Developer   rhinapiResearchScalar `json:"developer"`
	ReleaseDate rhinapiResearchScalar `json:"release_date"`
	UpdatedAt   rhinapiResearchScalar `json:"updated_at"`
	CreatedAt   rhinapiResearchScalar `json:"created_at"`
	Source      rhinapiResearchScalar `json:"source"`
	Region      rhinapiResearchScalar `json:"region"`
	Server      rhinapiResearchScalar `json:"server"`
}

type rhinapiResearchItem struct {
	ID       string                `json:"id"`
	Title    string                `json:"title"`
	Subtitle string                `json:"subtitle"`
	URL      string                `json:"url"`
	Poster   string                `json:"poster"`
	Episode  string                `json:"episode"`
	Rating   string                `json:"rating"`
	Type     string                `json:"type"`
	Day      string                `json:"day"`
	Date     string                `json:"date"`
	Fields   rhinapiResearchFields `json:"fields"`
}

type rhinapiResearchVideoItem struct {
	ID       string                `json:"id"`
	Title    string                `json:"title"`
	URL      string                `json:"url"`
	Poster   string                `json:"poster"`
	Author   rhinapiResearchScalar `json:"author"`
	Duration rhinapiResearchScalar `json:"duration"`
	Fields   rhinapiResearchFields `json:"fields"`
}

type rhinapiResearchDictionary struct {
	Title       string   `json:"title"`
	Definitions []string `json:"definitions"`
	Source      string   `json:"source"`
}

type rhinapiResearchCatalogPayload struct {
	Source string                `json:"source"`
	Items  []rhinapiResearchItem `json:"items"`
}

type rhinapiResearchVideoPayload struct {
	Items []rhinapiResearchVideoItem `json:"items"`
}

// RegisterRhinAPIResearchCommands registers only the four R7 routes. The
// parent owns integration with the live registry and the approved price map.
func RegisterRhinAPIResearchCommands(reg *dispatch.Registry, deps *Deps) error {
	if reg == nil {
		return errors.New("commands: nil registry")
	}
	stalkFree := append([]string{""}, rhinapiResearchPlatforms...)
	cariFree := append([]string{""}, rhinapiResearchCatalogSources...)
	videoFree := append([]string{""}, rhinapiResearchVideoSources...)
	specs := []dispatch.RouteSpec{
		{Name: "stalk", FreeMenuArgs: stalkFree, Handler: rhinapiStalkHandler(deps)},
		{Name: "cari", FreeMenuArgs: cariFree, Handler: rhinapiCariHandler(deps)},
		{Name: "carivideo", FreeMenuArgs: videoFree, Handler: rhinapiCariVideoHandler(deps)},
		{Name: "kbbi", Handler: rhinapiKBBIHandler(deps)},
	}
	for _, spec := range specs {
		if err := reg.Register(spec); err != nil {
			return fmt.Errorf("commands: register %s: %w", spec.Name, err)
		}
	}
	return nil
}

func rhinapiResearchClient(deps *Deps) (*rhinapi.Client, error) {
	if deps == nil || deps.RhinAPI == nil {
		return nil, &dispatch.UsageError{Message: "RhinAPI belum tersedia."}
	}
	return deps.RhinAPI, nil
}

func rhinapiResearchPicker(deps *Deps) (*RhinAPIPicker, error) {
	if deps == nil || deps.RhinAPIPicker == nil {
		return nil, &dispatch.UsageError{Message: "Menu RhinAPI belum tersedia."}
	}
	return deps.RhinAPIPicker, nil
}

func rhinapiStalkHandler(deps *Deps) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		args := cc.Envelope.Args
		prefix := menuPrefix(cc.Envelope.Prefix)
		if len(args) == 0 {
			picker, err := rhinapiResearchPicker(deps)
			if err != nil {
				return err
			}
			pages := rhinapiResearchMenuPages("PILIH PLATFORM", prefix+"stalk <platform> <username> [zone]", "stalk", rhinapiResearchPlatforms)
			if err := picker.Show(ctx, cc, "Stalk RhinAPI", pages); err != nil {
				return err
			}
			return &dispatch.UsageError{}
		}
		if len(args) == 1 && rhinapiResearchContains(rhinapiResearchPlatforms, strings.ToLower(strings.TrimSpace(args[0]))) {
			return &dispatch.UsageError{Message: prefix + "stalk <platform> <username> [zone]"}
		}
		if len(args) < 2 || len(args) > 3 {
			return &dispatch.UsageError{Message: "Format: " + prefix + "stalk <platform> <username> [zone]"}
		}
		platform := strings.ToLower(strings.TrimSpace(args[0]))
		username := strings.TrimSpace(args[1])
		zone := ""
		if len(args) == 3 {
			zone = strings.TrimSpace(args[2])
		}
		if !rhinapiResearchContains(rhinapiResearchPlatforms, platform) || !rhinapiResearchASCII(platform) ||
			!rhinapiResearchHandle(username, rhinapiResearchMaxUsernameRunes) ||
			(zone != "" && !rhinapiResearchHandle(zone, rhinapiResearchMaxZoneRunes)) {
			return &dispatch.UsageError{Message: "Platform atau username tidak valid."}
		}
		picker, err := rhinapiResearchPicker(deps)
		if err != nil {
			return err
		}
		client, err := rhinapiResearchClient(deps)
		if err != nil {
			return err
		}
		params := url.Values{"platform": {platform}, "username": {username}}
		if zone != "" {
			params.Set("zone", zone)
		}
		var payload rhinapiResearchProfile
		meta, err := client.Get(ctx, rhinapiResearchCapabilityProfile, params, rhinapiResearchMaxOutputBytes, &payload)
		if err != nil {
			return fmt.Errorf("stalk: %w", err)
		}
		pages, err := rhinapiResearchProfilePages(payload, meta.Provider)
		if err != nil {
			return rhinapiResearchPageError(err)
		}
		return picker.Show(ctx, cc, "Stalk RhinAPI", pages)
	}
}

func rhinapiCariHandler(deps *Deps) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		args := cc.Envelope.Args
		prefix := menuPrefix(cc.Envelope.Prefix)
		if len(args) == 0 {
			picker, err := rhinapiResearchPicker(deps)
			if err != nil {
				return err
			}
			pages := rhinapiResearchMenuPages("PILIH SUMBER KATALOG", prefix+"cari <sumber> <kata kunci>", "cari", rhinapiResearchCatalogSources)
			if err := picker.Show(ctx, cc, "Cari RhinAPI", pages); err != nil {
				return err
			}
			return &dispatch.UsageError{}
		}
		if len(args) == 1 && rhinapiResearchContains(rhinapiResearchCatalogSources, strings.ToLower(strings.TrimSpace(args[0]))) {
			return &dispatch.UsageError{Message: prefix + "cari <sumber> <kata kunci>"}
		}
		if len(args) < 2 {
			return &dispatch.UsageError{Message: "Format: " + prefix + "cari <sumber> <kata kunci>"}
		}
		source := strings.ToLower(strings.TrimSpace(args[0]))
		query := strings.TrimSpace(strings.Join(args[1:], " "))
		if !rhinapiResearchContains(rhinapiResearchCatalogSources, source) || !rhinapiResearchASCII(source) ||
			!rhinapiResearchValidField(query, rhinapiResearchMaxQueryRunes) {
			return &dispatch.UsageError{Message: "Sumber atau kata kunci tidak valid."}
		}
		picker, err := rhinapiResearchPicker(deps)
		if err != nil {
			return err
		}
		client, err := rhinapiResearchClient(deps)
		if err != nil {
			return err
		}
		var payload rhinapiResearchCatalogPayload
		params := url.Values{"source": {source}, "q": {query}}
		meta, err := client.Get(ctx, rhinapiResearchCapabilityCatalog, params, rhinapiResearchMaxOutputBytes, &payload)
		if err != nil {
			return fmt.Errorf("cari: %w", err)
		}
		pages, err := rhinapiResearchItemPages("KATALOG RHINAPI", payload.Source, meta.Provider, prefix+"cari <sumber> <kata kunci>", payload.Items)
		if err != nil {
			return rhinapiResearchPageError(err)
		}
		return picker.Show(ctx, cc, "Cari RhinAPI", pages)
	}
}

func rhinapiCariVideoHandler(deps *Deps) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		args := cc.Envelope.Args
		prefix := menuPrefix(cc.Envelope.Prefix)
		if len(args) == 0 {
			picker, err := rhinapiResearchPicker(deps)
			if err != nil {
				return err
			}
			pages := rhinapiResearchMenuPages("PILIH SUMBER VIDEO", prefix+"carivideo <youtube|tiktok> <kata kunci>", "carivideo", rhinapiResearchVideoSources)
			if err := picker.Show(ctx, cc, "Cari Video RhinAPI", pages); err != nil {
				return err
			}
			return &dispatch.UsageError{}
		}
		if len(args) == 1 && rhinapiResearchContains(rhinapiResearchVideoSources, rhinapiResearchVideoSource(args[0])) {
			return &dispatch.UsageError{Message: prefix + "carivideo <youtube|tiktok> <kata kunci>"}
		}
		if len(args) < 2 {
			return &dispatch.UsageError{Message: "Format: " + prefix + "carivideo <youtube|tiktok> <kata kunci>"}
		}
		source := rhinapiResearchVideoSource(args[0])
		query := strings.TrimSpace(strings.Join(args[1:], " "))
		if !rhinapiResearchContains(rhinapiResearchVideoSources, source) ||
			!rhinapiResearchValidField(query, rhinapiResearchMaxQueryRunes) {
			return &dispatch.UsageError{Message: "Sumber atau kata kunci video tidak valid."}
		}
		picker, err := rhinapiResearchPicker(deps)
		if err != nil {
			return err
		}
		client, err := rhinapiResearchClient(deps)
		if err != nil {
			return err
		}
		var payload rhinapiResearchVideoPayload
		params := url.Values{"platform": {source}, "q": {query}}
		meta, err := client.Get(ctx, rhinapiResearchCapabilityVideo, params, rhinapiResearchMaxOutputBytes, &payload)
		if err != nil {
			return fmt.Errorf("carivideo: %w", err)
		}
		pages, err := rhinapiResearchVideoPages(meta.Provider, prefix+"carivideo <youtube|tiktok> <kata kunci>", payload.Items)
		if err != nil {
			return rhinapiResearchPageError(err)
		}
		return picker.Show(ctx, cc, "Cari Video RhinAPI", pages)
	}
}

func rhinapiKBBIHandler(deps *Deps) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		args := cc.Envelope.Args
		prefix := menuPrefix(cc.Envelope.Prefix)
		if len(args) == 0 {
			return &dispatch.UsageError{Message: "Format: " + prefix + "kbbi <kata>"}
		}
		word := strings.TrimSpace(strings.Join(args, " "))
		if !rhinapiResearchValidField(word, rhinapiResearchMaxWordRunes) {
			return &dispatch.UsageError{Message: "Kata KBBI tidak valid."}
		}
		picker, err := rhinapiResearchPicker(deps)
		if err != nil {
			return err
		}
		client, err := rhinapiResearchClient(deps)
		if err != nil {
			return err
		}
		var payload rhinapiResearchDictionary
		params := url.Values{"q": {word}}
		meta, err := client.Get(ctx, rhinapiResearchCapabilityDictionary, params, rhinapiResearchMaxOutputBytes, &payload)
		if err != nil {
			return fmt.Errorf("kbbi: %w", err)
		}
		pages, err := rhinapiResearchDictionaryPages(prefix+"kbbi <kata>", payload, meta.Provider)
		if err != nil {
			return rhinapiResearchPageError(err)
		}
		return picker.Show(ctx, cc, "KBBI RhinAPI", pages)
	}
}

// shortcut: "yt" is accepted only as the documented alias for youtube;
// remove this line if the UX artifact drops the alias.
func rhinapiResearchVideoSource(raw string) string {
	source := strings.ToLower(strings.TrimSpace(raw))
	if source == "yt" {
		return "youtube"
	}
	return source
}

func rhinapiResearchContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func rhinapiResearchASCII(value string) bool {
	for _, r := range value {
		if r > 127 {
			return false
		}
	}
	return true
}

func rhinapiResearchValidField(value string, maxRunes int) bool {
	value = strings.TrimSpace(value)
	if value == "" || utf8.RuneCountInString(value) > maxRunes {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func rhinapiResearchHandle(value string, maxRunes int) bool {
	if !rhinapiResearchValidField(value, maxRunes) {
		return false
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func rhinapiResearchField(value string) bool {
	if value == "" || utf8.RuneCountInString(value) > rhinapiResearchMaxFieldRunes {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func rhinapiResearchPublicURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if !quizSafeURL(raw) {
		return "", errResearchUnsafeURL
	}
	if err := download.ValidatePublicURL(raw); err != nil {
		return "", errResearchUnsafeURL
	}
	return raw, nil
}

func rhinapiResearchPageError(err error) error {
	if errors.Is(err, errResearchEmpty) {
		return &dispatch.UsageError{Message: "RhinAPI tidak mengembalikan hasil."}
	}
	return fmt.Errorf("rhinapi research payload: %w", err)
}

func rhinapiResearchMenuPages(heading, hint, command string, values []string) []RhinAPIPage {
	var pages []RhinAPIPage
	for start := 0; start < len(values); start += rhinapiResearchMenuRows {
		end := start + rhinapiResearchMenuRows
		if end > len(values) {
			end = len(values)
		}
		choices := make([]RhinAPIChoice, 0, end-start)
		for _, value := range values[start:end] {
			choices = append(choices, RhinAPIChoice{Title: value, Command: command, RawArgs: value})
		}
		pages = append(pages, RhinAPIPage{
			Body:    uiCard(heading, uiCommand(hint)),
			Choices: choices,
		})
	}
	return pages
}

func rhinapiResearchPage(heading string, rows []string, choices []RhinAPIChoice) (RhinAPIPage, error) {
	body := uiCard(heading, rows...)
	if utf8.RuneCountInString(body) > rhinapiResearchMaxBodyRunes {
		return RhinAPIPage{}, errResearchTooLarge
	}
	return RhinAPIPage{Body: body, Choices: choices}, nil
}

func rhinapiResearchProfilePages(profile rhinapiResearchProfile, provider string) ([]RhinAPIPage, error) {
	fields := []string{
		profile.Platform, profile.Username, profile.Name, profile.Bio,
		profile.Region, string(profile.Followers), string(profile.Following),
		string(profile.Level), string(profile.Verified), provider,
	}
	for _, field := range fields {
		if field != "" && !rhinapiResearchField(field) {
			return nil, errResearchTooLarge
		}
	}
	if profile.Platform == "" && profile.Username == "" && profile.AvatarURL == "" &&
		profile.Name == "" && profile.Bio == "" && profile.Followers == "" &&
		profile.Following == "" && profile.Level == "" && profile.Region == "" && profile.Verified == "" {
		return nil, errResearchEmpty
	}
	avatarURL, err := rhinapiResearchPublicURL(profile.AvatarURL)
	if err != nil {
		return nil, err
	}
	var rows []string
	if profile.Name != "" {
		rows = append(rows, uiFact("nama", profile.Name))
	}
	if profile.Username != "" {
		rows = append(rows, uiFact("username", profile.Username))
	}
	if profile.Platform != "" {
		rows = append(rows, uiFact("platform", profile.Platform))
	}
	if profile.Region != "" {
		rows = append(rows, uiFact("region", profile.Region))
	}
	if profile.Followers != "" {
		rows = append(rows, uiFact("pengikut", string(profile.Followers)))
	}
	if profile.Following != "" {
		rows = append(rows, uiFact("mengikuti", string(profile.Following)))
	}
	if profile.Level != "" {
		rows = append(rows, uiFact("level", string(profile.Level)))
	}
	if profile.Verified != "" {
		rows = append(rows, uiFact("verifikasi", string(profile.Verified)))
	}
	if avatarURL != "" {
		rows = append(rows, uiFact("avatar", avatarURL))
	}
	if profile.Bio != "" {
		rows = append(rows, uiFact("bio", profile.Bio))
	}
	if provider != "" {
		rows = append(rows, uiFact("penyedia", provider))
	}
	page, err := rhinapiResearchPage("STALK RHINAPI", rows, nil)
	if err != nil {
		return nil, err
	}
	return []RhinAPIPage{page}, nil
}

func rhinapiResearchItemPages(heading, source, provider, hint string, items []rhinapiResearchItem) ([]RhinAPIPage, error) {
	if len(items) == 0 {
		return nil, errResearchEmpty
	}
	if len(items) > rhinapiResearchMaxItems {
		return nil, errResearchTooLarge
	}
	for _, field := range []string{source, provider} {
		if field != "" && !rhinapiResearchField(field) {
			return nil, errResearchTooLarge
		}
	}
	var pages []RhinAPIPage
	for start := 0; start < len(items); start += rhinapiResearchRowsPerPage {
		end := start + rhinapiResearchRowsPerPage
		if end > len(items) {
			end = len(items)
		}
		var rows []string
		for index, item := range items[start:end] {
			for _, field := range rhinapiResearchItemTexts(item) {
				if field != "" && !rhinapiResearchField(field) {
					return nil, errResearchTooLarge
				}
			}
			url, err := rhinapiResearchPublicURL(item.URL)
			if err != nil {
				return nil, err
			}
			poster, err := rhinapiResearchPublicURL(item.Poster)
			if err != nil {
				return nil, err
			}
			title := strings.TrimSpace(item.Title)
			if title == "" {
				title = strings.TrimSpace(item.Subtitle)
			}
			if title == "" {
				title = "Tanpa judul"
			}
			rows = append(rows, uiItem(fmt.Sprintf("%d. %s", start+index+1, title)))
			if subtitle := strings.TrimSpace(item.Subtitle); subtitle != "" && subtitle != title {
				rows = append(rows, "   "+uiFact("sub", subtitle))
			}
			for _, fact := range rhinapiResearchItemFacts(item) {
				rows = append(rows, "   "+uiFact(fact.label, fact.value))
			}
			if url != "" {
				rows = append(rows, "   "+uiFact("tautan", url))
			}
			if poster != "" {
				rows = append(rows, "   "+uiFact("poster", poster))
			}
			rows = append(rows, "")
		}
		if len(pages) == 0 {
			rows = append(rows, uiCommand(hint))
			if source != "" {
				rows = append(rows, uiFact("sumber", source))
			}
			if provider != "" {
				rows = append(rows, uiFact("penyedia", provider))
			}
		}
		page, err := rhinapiResearchPage(heading, rows, nil)
		if err != nil {
			return nil, err
		}
		pages = append(pages, page)
	}
	return pages, nil
}

type rhinapiResearchFact struct {
	label string
	value string
}

func rhinapiResearchItemTexts(item rhinapiResearchItem) []string {
	fields := item.Fields
	return []string{
		item.Title, item.Subtitle, item.URL, item.Poster, item.Episode, item.Rating,
		item.Type, item.Day, item.Date, string(fields.Artist), string(fields.Album),
		string(fields.Duration), string(fields.Version), string(fields.Downloads),
		string(fields.Rating), string(fields.Year), string(fields.Genre),
		string(fields.Author), string(fields.Publisher), string(fields.License),
		string(fields.Language), string(fields.Stars), string(fields.Forks),
		string(fields.Servings), string(fields.Difficulty), string(fields.Time),
		string(fields.PrepTime), string(fields.CookTime), string(fields.Price),
		string(fields.Currency), string(fields.Platform), string(fields.Format),
		string(fields.Size), string(fields.Developer), string(fields.ReleaseDate),
		string(fields.UpdatedAt), string(fields.CreatedAt), string(fields.Source),
		string(fields.Region), string(fields.Server),
	}
}

func rhinapiResearchItemFacts(item rhinapiResearchItem) []rhinapiResearchFact {
	facts := rhinapiResearchFieldFacts(item.Fields)
	if item.Episode != "" {
		facts = append([]rhinapiResearchFact{{label: "episode", value: item.Episode}}, facts...)
	}
	if item.Rating != "" {
		facts = append([]rhinapiResearchFact{{label: "rating", value: item.Rating}}, facts...)
	}
	if item.Type != "" {
		facts = append([]rhinapiResearchFact{{label: "jenis", value: item.Type}}, facts...)
	}
	if item.Day != "" {
		facts = append([]rhinapiResearchFact{{label: "hari", value: item.Day}}, facts...)
	}
	if item.Date != "" {
		facts = append([]rhinapiResearchFact{{label: "tanggal", value: item.Date}}, facts...)
	}
	return facts
}

func rhinapiResearchFieldFacts(fields rhinapiResearchFields) []rhinapiResearchFact {
	pairs := []struct {
		label string
		value rhinapiResearchScalar
	}{
		{"penulis", fields.Author}, {"artis", fields.Artist}, {"album", fields.Album},
		{"durasi", fields.Duration}, {"versi", fields.Version}, {"unduhan", fields.Downloads},
		{"rating", fields.Rating}, {"tahun", fields.Year}, {"genre", fields.Genre},
		{"penerbit", fields.Publisher}, {"lisensi", fields.License}, {"bahasa", fields.Language},
		{"bintang", fields.Stars}, {"fork", fields.Forks}, {"porsi", fields.Servings},
		{"tingkat", fields.Difficulty}, {"waktu", fields.Time}, {"prep", fields.PrepTime},
		{"masak", fields.CookTime}, {"harga", fields.Price}, {"mata uang", fields.Currency},
		{"platform", fields.Platform}, {"format", fields.Format}, {"ukuran", fields.Size},
		{"pengembang", fields.Developer}, {"rilis", fields.ReleaseDate},
		{"diperbarui", fields.UpdatedAt}, {"dibuat", fields.CreatedAt},
		{"sumber", fields.Source}, {"region", fields.Region}, {"server", fields.Server},
	}
	var facts []rhinapiResearchFact
	for _, pair := range pairs {
		if value := strings.TrimSpace(string(pair.value)); value != "" {
			facts = append(facts, rhinapiResearchFact{label: pair.label, value: value})
		}
	}
	return facts
}

func rhinapiResearchVideoPages(provider, hint string, items []rhinapiResearchVideoItem) ([]RhinAPIPage, error) {
	if len(items) == 0 {
		return nil, errResearchEmpty
	}
	if len(items) > rhinapiResearchMaxItems {
		return nil, errResearchTooLarge
	}
	if provider != "" && !rhinapiResearchField(provider) {
		return nil, errResearchTooLarge
	}
	var pages []RhinAPIPage
	for start := 0; start < len(items); start += rhinapiResearchRowsPerPage {
		end := start + rhinapiResearchRowsPerPage
		if end > len(items) {
			end = len(items)
		}
		var rows []string
		for index, item := range items[start:end] {
			author := item.Author
			if author == "" {
				author = item.Fields.Author
			}
			duration := item.Duration
			if duration == "" {
				duration = item.Fields.Duration
			}
			for _, field := range []string{
				item.Title, item.URL, item.Poster, string(author), string(duration),
				string(item.Fields.Source),
			} {
				if field != "" && !rhinapiResearchField(field) {
					return nil, errResearchTooLarge
				}
			}
			url, err := rhinapiResearchPublicURL(item.URL)
			if err != nil {
				return nil, err
			}
			poster, err := rhinapiResearchPublicURL(item.Poster)
			if err != nil {
				return nil, err
			}
			title := strings.TrimSpace(item.Title)
			if title == "" {
				title = "Tanpa judul"
			}
			rows = append(rows, uiItem(fmt.Sprintf("%d. %s", start+index+1, title)))
			if author != "" {
				rows = append(rows, "   "+uiFact("penulis", string(author)))
			}
			if duration != "" {
				rows = append(rows, "   "+uiFact("durasi", string(duration)))
			}
			if item.Fields.Source != "" {
				rows = append(rows, "   "+uiFact("sumber", string(item.Fields.Source)))
			}
			if url != "" {
				rows = append(rows, "   "+uiFact("tautan", url))
			}
			if poster != "" {
				rows = append(rows, "   "+uiFact("thumb", poster))
			}
			rows = append(rows, "")
		}
		if len(pages) == 0 {
			rows = append(rows, uiCommand(hint))
			if provider != "" {
				rows = append(rows, uiFact("penyedia", provider))
			}
		}
		page, err := rhinapiResearchPage("VIDEO RHINAPI", rows, nil)
		if err != nil {
			return nil, err
		}
		pages = append(pages, page)
	}
	return pages, nil
}

func rhinapiResearchDictionaryPages(hint string, data rhinapiResearchDictionary, provider string) ([]RhinAPIPage, error) {
	if len(data.Definitions) == 0 {
		return nil, errResearchEmpty
	}
	if len(data.Definitions) > rhinapiResearchMaxItems {
		return nil, errResearchTooLarge
	}
	for _, field := range append([]string{data.Title, data.Source, provider}, data.Definitions...) {
		if field != "" && !rhinapiResearchField(field) {
			return nil, errResearchTooLarge
		}
	}
	var rows []string
	if data.Title != "" {
		rows = append(rows, uiFact("kata", data.Title))
	}
	for index, definition := range data.Definitions {
		rows = append(rows, uiItem(fmt.Sprintf("%d. %s", index+1, definition)))
	}
	if data.Source != "" {
		rows = append(rows, uiFact("sumber", data.Source))
	}
	if provider != "" {
		rows = append(rows, uiFact("penyedia", provider))
	}
	rows = append(rows, uiCommand(hint))
	page, err := rhinapiResearchPage("KBBI RHINAPI", rows, nil)
	if err != nil {
		return nil, err
	}
	return []RhinAPIPage{page}, nil
}
