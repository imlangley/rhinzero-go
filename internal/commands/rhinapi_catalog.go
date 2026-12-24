// rhinapi_catalog.go — R9 catalog commands (.anime/.komik/.film/.drama
// with legacy .apianime/.apikomik/.apifilm/.apidrama aliases).
//
// Every op is a typed RhinAPI catalog call (no generic JSON dump, no invented
// route, no cross-catalog metadata join). Attribution comes from Meta.Provider.
package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
)

const (
	catalogResponseMaxByte = 1 << 20
	catalogMaxArgBytes     = 512 // dispatch nested per-arg cap
)

const (
	catRenderList = iota
	catRenderAnimeDetail
	catRenderAnimeEpisode
	catRenderAnimeBatch
	catRenderAnimeSources
	catRenderAnimeTrailer
	catRenderComicDetail
	catRenderComicChapter
	catRenderMovieDetail
	catRenderMovieSources
	catRenderDramaDetail
)

var (
	errCatalogEmpty = errors.New("rhinapi catalog empty result")

	catalogAnimeSourceValues = []string{"auto", "otakudesu", "samehadaku", "anichin", "animasu", "oploverz", "auratail", "donghua"}
	catalogComicSources      = []string{"auto", "komikindo", "shinigami"}
	catalogMovieSourceValues = []string{"auto", "moviebox", "hurawatch", "imdb", "justwatch"}
	catalogDramaPlats        = []string{"pinedrama", "dramabox", "reelshort", "shortmax", "goodshort", "netshort", "melolo", "mydrama", "flickreels", "freereels"}
	catalogAnimeDays         = []string{"senin", "selasa", "rabu", "kamis", "jumat", "sabtu", "minggu", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"}
	catalogAnimeModes        = []string{"recommended", "popular", "movie", "ongoing", "genre"}
	catalogComicModes        = []string{"latest", "popular", "recommended", "home"}
	catalogMovieModes        = []string{"home", "kdrama", "indo", "hollywood", "trending", "ranking", "movies", "tv"}
)

// catalogText accepts a JSON string or a bare scalar (numeric year/episode/
// rating) so real gateway payloads never fail decoding on type alone.
type catalogText string

func (s *catalogText) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		*s = ""
		return nil
	}
	if b[0] == '"' {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*s = catalogText(v)
		return nil
	}
	*s = catalogText(b)
	return nil
}

func (s catalogText) String() string { return string(s) }

type catalogFields map[string]catalogText

type catalogItem struct {
	ID      catalogText   `json:"id"`
	Title   catalogText   `json:"title"`
	URL     catalogText   `json:"url"`
	Poster  catalogText   `json:"poster"`
	Episode catalogText   `json:"episode"`
	Rating  catalogText   `json:"rating"`
	Type    catalogText   `json:"type"`
	Day     catalogText   `json:"day"`
	Fields  catalogFields `json:"fields"`
}

type catalogItemData struct {
	Platform catalogText   `json:"platform"`
	Items    []catalogItem `json:"items"`
}

type catalogRef struct {
	ID          catalogText `json:"id"`
	Title       catalogText `json:"title"`
	Number      catalogText `json:"number"`
	Date        catalogText `json:"date"`
	StreamURL   catalogText `json:"stream_url"`
	DownloadURL catalogText `json:"download_url"`
}

type catalogMirror struct {
	Provider catalogText `json:"provider"`
	Name     catalogText `json:"name"`
	Quality  catalogText `json:"quality"`
	Format   catalogText `json:"format"`
	URL      catalogText `json:"url"`
}

type catalogAnimeDetail struct {
	ID            catalogText   `json:"id"`
	Title         catalogText   `json:"title"`
	JapaneseTitle catalogText   `json:"japanese_title"`
	URL           catalogText   `json:"url"`
	Poster        catalogText   `json:"poster"`
	Synopsis      catalogText   `json:"synopsis"`
	Genres        []catalogText `json:"genres"`
	Status        catalogText   `json:"status"`
	Rating        catalogText   `json:"rating"`
	Type          catalogText   `json:"type"`
	EpisodeCount  catalogText   `json:"episode_count"`
	Duration      catalogText   `json:"duration"`
	ReleaseDate   catalogText   `json:"release_date"`
	Studio        catalogText   `json:"studio"`
	Producer      catalogText   `json:"producer"`
	Episodes      []catalogRef  `json:"episodes"`
	Fields        catalogFields `json:"fields"`
}

type catalogAnimeEpisode struct {
	ID         catalogText     `json:"id"`
	Title      catalogText     `json:"title"`
	AnimeID    catalogText     `json:"anime_id"`
	AnimeTitle catalogText     `json:"anime_title"`
	AnimeURL   catalogText     `json:"anime_url"`
	StreamURL  catalogText     `json:"stream_url"`
	Mirrors    []catalogMirror `json:"mirrors"`
	Downloads  []catalogMirror `json:"downloads"`
	Prev       catalogText     `json:"prev"`
	Next       catalogText     `json:"next"`
	Fields     catalogFields   `json:"fields"`
}

type catalogBatchLink struct {
	Provider catalogText `json:"provider"`
	URL      catalogText `json:"url"`
}

type catalogBatchQuality struct {
	Quality catalogText        `json:"quality"`
	Size    catalogText        `json:"size"`
	Links   []catalogBatchLink `json:"links"`
}

type catalogAnimeBatch struct {
	ID        catalogText           `json:"id"`
	Title     catalogText           `json:"title"`
	Poster    catalogText           `json:"poster"`
	AnimeID   catalogText           `json:"anime_id"`
	AnimeURL  catalogText           `json:"anime_url"`
	Downloads []catalogBatchQuality `json:"downloads"`
	Fields    catalogFields         `json:"fields"`
}

type catalogAnimeSources struct {
	Source catalogText     `json:"source"`
	Items  []catalogMirror `json:"items"`
	Fields catalogFields   `json:"fields"`
}

type catalogAnimeTrailer struct {
	Title        catalogText   `json:"title"`
	MatchedTitle catalogText   `json:"matched_title"`
	YouTubeID    catalogText   `json:"youtube_id"`
	YouTubeURL   catalogText   `json:"youtube_url"`
	Fields       catalogFields `json:"fields"`
}

type catalogComicDetail struct {
	ID       catalogText   `json:"id"`
	Title    catalogText   `json:"title"`
	URL      catalogText   `json:"url"`
	Poster   catalogText   `json:"poster"`
	Synopsis catalogText   `json:"synopsis"`
	Status   catalogText   `json:"status"`
	Type     catalogText   `json:"type"`
	Genres   []catalogText `json:"genres"`
	Chapters []catalogRef  `json:"chapters"`
	// Some providers return the chapter list under episodes; both keys are
	// decoded and rendered as the comic's chapter list.
	Episodes []catalogRef `json:"episodes"`
}

type catalogComicChapter struct {
	ID        catalogText   `json:"id"`
	Title     catalogText   `json:"title"`
	ComicSlug catalogText   `json:"comic_slug"`
	Chapter   catalogText   `json:"chapter"`
	Pages     []catalogText `json:"pages"`
	Prev      catalogText   `json:"prev"`
	Next      catalogText   `json:"next"`
	Fields    catalogFields `json:"fields"`
}

type catalogMovieDetail struct {
	ID          catalogText   `json:"id"`
	Title       catalogText   `json:"title"`
	URL         catalogText   `json:"url"`
	Poster      catalogText   `json:"poster"`
	Synopsis    catalogText   `json:"synopsis"`
	Status      catalogText   `json:"status"`
	Rating      catalogText   `json:"rating"`
	ReleaseDate catalogText   `json:"release_date"`
	Genres      []catalogText `json:"genres"`
	Episodes    []catalogRef  `json:"episodes"`
}

type catalogMovieSources struct {
	ID        catalogText     `json:"id"`
	MediaType catalogText     `json:"media_type"`
	Season    catalogText     `json:"season"`
	Episode   catalogText     `json:"episode"`
	Items     []catalogMirror `json:"items"`
	Fields    catalogFields   `json:"fields"`
}

type catalogDramaDetail struct {
	Platform catalogText   `json:"platform"`
	ID       catalogText   `json:"id"`
	Title    catalogText   `json:"title"`
	URL      catalogText   `json:"url"`
	Poster   catalogText   `json:"poster"`
	Synopsis catalogText   `json:"synopsis"`
	Genres   []catalogText `json:"genres"`
	Episodes []catalogRef  `json:"episodes"`
}

type catalogParam struct {
	name   string
	maxLen int
	enum   []string
}

type catalogOp struct {
	name      string
	route     string
	desc      string
	kind      int
	textParam string
	required  []string
	params    []catalogParam
	idOrURL   bool
}

func (o catalogOp) param(name string) (catalogParam, bool) {
	for _, p := range o.params {
		if p.name == name {
			return p, true
		}
	}
	return catalogParam{}, false
}

func catalogOps(ops ...catalogOp) map[string]catalogOp {
	m := make(map[string]catalogOp, len(ops))
	for _, o := range ops {
		m[o.name] = o
	}
	return m
}

func catalogSet(vals ...string) map[string]bool {
	m := make(map[string]bool, len(vals))
	for _, v := range vals {
		m[v] = true
	}
	return m
}

type catalogDomain struct {
	command    string
	aliases    []string
	title      string
	ops        map[string]catalogOp
	detailTap  string
	detailFlag string // "source" / "platform"
	detailOK   map[string]bool
}

var (
	catQParam          = catalogParam{name: "q", maxLen: 100}
	catAnimeSrcP       = catalogParam{name: "source", maxLen: 32, enum: catalogAnimeSourceValues}
	catAnimeDayP       = catalogParam{name: "day", maxLen: 16, enum: catalogAnimeDays}
	catAnimeModeP      = catalogParam{name: "mode", maxLen: 16, enum: catalogAnimeModes}
	catAnimeIDP        = catalogParam{name: "id", maxLen: 512}
	catAnimeURLP       = catalogParam{name: "url", maxLen: 512}
	catAnimeSrvP       = catalogParam{name: "server", maxLen: 512}
	catAnimeEpP        = catalogParam{name: "episode", maxLen: 16}
	catAnimeTitleP     = catalogParam{name: "title", maxLen: 200}
	catComicSrcP       = catalogParam{name: "source", maxLen: 16, enum: catalogComicSources}
	catComicModeP      = catalogParam{name: "mode", maxLen: 16, enum: catalogComicModes}
	catComicIDP        = catalogParam{name: "id", maxLen: 512}
	catComicChapterIDP = catalogParam{name: "id", maxLen: 128}
	catComicChP        = catalogParam{name: "chapter", maxLen: 32}
	catMovieSrcP       = catalogParam{name: "source", maxLen: 16, enum: catalogMovieSourceValues}
	catMovieDetailSrcP = catalogParam{name: "source", maxLen: 16, enum: []string{"auto", "moviebox", "hurawatch"}}
	catMovieModeP      = catalogParam{name: "mode", maxLen: 16, enum: catalogMovieModes}
	catMovieIDP        = catalogParam{name: "id", maxLen: 512}
	catMovieSourceIDP  = catalogParam{name: "id", maxLen: 64}
	catMovieSeasonP    = catalogParam{name: "season", maxLen: 8}
	catMovieEpP        = catalogParam{name: "episode", maxLen: 8}
	catDramaPlatP      = catalogParam{name: "platform", maxLen: 32, enum: catalogDramaPlats}
	catDramaIDP        = catalogParam{name: "id", maxLen: 512}
)

var catalogAnimeDomain = catalogDomain{
	command: "anime", aliases: []string{"apianime"}, title: "Anime",
	detailTap: "detail", detailFlag: "source",
	detailOK: catalogSet(catalogAnimeSourceValues[1:]...),
	ops: catalogOps(
		catalogOp{name: "search", route: "/v1/anime/search", desc: "Cari judul", kind: catRenderList, textParam: "q", required: []string{"q"}, params: []catalogParam{catQParam, catAnimeSrcP}},
		catalogOp{name: "latest", route: "/v1/anime/latest", desc: "Episode terbaru", kind: catRenderList, params: []catalogParam{catAnimeSrcP}},
		catalogOp{name: "schedule", route: "/v1/anime/schedule", desc: "Jadwal rilis", kind: catRenderList, params: []catalogParam{catAnimeDayP, catAnimeSrcP}},
		catalogOp{name: "list", route: "/v1/anime/list", desc: "Daftar anime", kind: catRenderList, params: []catalogParam{catAnimeModeP, catAnimeSrcP}},
		catalogOp{name: "detail", route: "/v1/anime/detail", desc: "Detail dan daftar episode", kind: catRenderAnimeDetail, idOrURL: true, params: []catalogParam{catAnimeIDP, catAnimeURLP, catAnimeSrcP}},
		catalogOp{name: "episode", route: "/v1/anime/episode", desc: "Tautan nonton episode", kind: catRenderAnimeEpisode, required: []string{"id"}, params: []catalogParam{catAnimeIDP, catAnimeSrcP}},
		catalogOp{name: "batch", route: "/v1/anime/batch", desc: "Kumpulan episode", kind: catRenderAnimeBatch, required: []string{"id"}, params: []catalogParam{catAnimeIDP, catAnimeSrcP}},
		catalogOp{name: "sources", route: "/v1/anime/sources", desc: "Tautan nonton", kind: catRenderAnimeSources, params: []catalogParam{catAnimeSrvP, catAnimeTitleP, catAnimeEpP, catAnimeSrcP}},
		catalogOp{name: "trailer", route: "/v1/anime/trailer", desc: "Cuplikan YouTube", kind: catRenderAnimeTrailer, textParam: "title", required: []string{"title"}, params: []catalogParam{catAnimeTitleP}},
	),
}

var catalogComicDomain = catalogDomain{
	command: "komik", aliases: []string{"apikomik"}, title: "Komik",
	detailTap: "detail", detailFlag: "source",
	detailOK: catalogSet(catalogComicSources[1:]...),
	ops: catalogOps(
		catalogOp{name: "search", route: "/v1/comic/search", desc: "Cari judul", kind: catRenderList, textParam: "q", required: []string{"q"}, params: []catalogParam{catQParam, catComicSrcP}},
		catalogOp{name: "list", route: "/v1/comic/list", desc: "Daftar komik", kind: catRenderList, params: []catalogParam{catComicModeP}},
		catalogOp{name: "detail", route: "/v1/comic/detail", desc: "Detail dan daftar bab", kind: catRenderComicDetail, idOrURL: true, params: []catalogParam{catComicIDP, catAnimeURLP, catComicSrcP}},
		catalogOp{name: "chapter", route: "/v1/comic/chapter", desc: "Halaman satu bab", kind: catRenderComicChapter, required: []string{"id", "chapter"}, params: []catalogParam{catComicChapterIDP, catComicChP}},
	),
}

var catalogMovieDomain = catalogDomain{
	command: "film", aliases: []string{"apifilm"}, title: "Film",
	detailTap: "detail", detailFlag: "source",
	detailOK: catalogSet("moviebox", "hurawatch"),
	ops: catalogOps(
		catalogOp{name: "search", route: "/v1/movie/search", desc: "Cari judul", kind: catRenderList, textParam: "q", required: []string{"q"}, params: []catalogParam{catQParam, catMovieSrcP}},
		catalogOp{name: "list", route: "/v1/movie/list", desc: "Daftar film", kind: catRenderList, params: []catalogParam{catMovieModeP}},
		catalogOp{name: "detail", route: "/v1/movie/detail", desc: "Detail dan daftar episode", kind: catRenderMovieDetail, idOrURL: true, params: []catalogParam{catMovieIDP, catAnimeURLP, catMovieDetailSrcP}},
		catalogOp{name: "sources", route: "/v1/movie/sources", desc: "Tautan nonton", kind: catRenderMovieSources, required: []string{"id"}, params: []catalogParam{catMovieSourceIDP, catMovieSeasonP, catMovieEpP}},
	),
}

var catalogDramaDomain = catalogDomain{
	command: "drama", aliases: []string{"apidrama"}, title: "Drama",
	detailTap: "detail", detailFlag: "platform",
	detailOK: catalogSet(catalogDramaPlats...),
	ops: catalogOps(
		catalogOp{name: "search", route: "/v1/drama/search", desc: "Cari judul", kind: catRenderList, textParam: "q", required: []string{"q"}, params: []catalogParam{catQParam, catDramaPlatP}},
		catalogOp{name: "trending", route: "/v1/drama/trending", desc: "Sedang tren", kind: catRenderList, params: []catalogParam{catDramaPlatP}},
		catalogOp{name: "latest", route: "/v1/drama/latest", desc: "Rilis terbaru", kind: catRenderList, params: []catalogParam{catDramaPlatP}},
		catalogOp{name: "recommended", route: "/v1/drama/recommended", desc: "Rekomendasi", kind: catRenderList, params: []catalogParam{catDramaPlatP}},
		catalogOp{name: "detail", route: "/v1/drama/detail", desc: "Detail dan daftar episode", kind: catRenderDramaDetail, idOrURL: true, params: []catalogParam{catDramaIDP, catAnimeURLP, catDramaPlatP}},
	),
}

func catalogOpsNames(m map[string]catalogOp) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// catalogUsageLines exposes the handler-owned usageHint syntax as display-only
// route metadata, with search first so the most common query keeps its shape.
func catalogUsageLines(c *catalogDomain) []string {
	names := catalogOpsNames(c.ops)
	lines := make([]string, 0, len(names))
	add := func(name string) {
		if op, ok := c.ops[name]; ok {
			usage := "{c}" + c.command + " " + name
			if op.textParam != "" {
				usage += " <" + op.textParam + ">"
			}
			for _, required := range op.required {
				if required != op.textParam {
					usage += " --" + required + " <" + required + ">"
				}
			}
			if op.idOrURL {
				usage += " --id <id>"
			}
			if op.kind == catRenderAnimeSources {
				usage += " --title <title> --episode <episode>"
			}
			lines = append(lines, usage+" — "+op.desc)
		}
	}
	if _, ok := c.ops["search"]; ok {
		add("search")
	}
	for _, name := range names {
		if name != "search" {
			add(name)
		}
	}
	return lines
}

// RegisterRhinAPICatalogCommands wires the four R9 catalog commands. Cost is
// owned by the parent cost table; this lane only declares routes and handlers.
func RegisterRhinAPICatalogCommands(reg *dispatch.Registry, deps *Deps) error {
	domains := []*catalogDomain{&catalogAnimeDomain, &catalogComicDomain, &catalogMovieDomain, &catalogDramaDomain}
	for _, d := range domains {
		domain := d
		desc := "Cari dan lihat " + domain.command
		if err := reg.Register(dispatch.RouteSpec{
			Name:         domain.command,
			Aliases:      domain.aliases,
			Category:     "rhinapi",
			Description:  desc,
			FreeMenuArgs: []string{"", "menu", "help", "ops"},
			Usage:        catalogUsageLines(domain),
			Handler:      domain.handler(deps),
		}); err != nil {
			return err
		}
	}
	return nil
}

func (c *catalogDomain) picker(deps *Deps) *RhinAPIPicker {
	if deps == nil {
		return nil
	}
	return deps.RhinAPIPicker
}

func (c *catalogDomain) usageHint(prefix string) string {
	lines := []string{uiBold("Cara Pakai")}
	for _, name := range catalogOpsNames(c.ops) {
		lines = append(lines, uiItem(uiCommand(prefix+c.command+" "+name)+" · "+c.ops[name].desc))
	}
	return strings.Join(lines, "\n")
}

func (c *catalogDomain) handler(deps *Deps) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		tokens := append([]string(nil), env.Args...)
		if len(tokens) == 0 && strings.TrimSpace(env.RawArgs) != "" {
			tokens = strings.Fields(env.RawArgs)
		}
		if len(tokens) == 0 {
			return c.showMenu(ctx, cc, deps, prefix)
		}
		name := strings.ToLower(strings.TrimSpace(tokens[0]))
		if name == "menu" || name == "help" || name == "ops" {
			return c.showMenu(ctx, cc, deps, prefix)
		}
		op, ok := c.ops[name]
		if !ok {
			return &dispatch.UsageError{Message: prefix + c.command + " ga punya opsi " + clampRunes(name, 32) + " nih.\n" + c.usageHint(prefix)}
		}
		req, err := parseCatalogArgs(prefix+c.command+" ", op, tokens[1:])
		if err != nil {
			return err
		}
		return c.runOp(ctx, cc, deps, prefix+c.command+" ", op, req)
	}
}

func (c *catalogDomain) showMenu(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, prefix string) error {
	picker := c.picker(deps)
	if picker == nil {
		return &dispatch.UsageError{Message: "menunya belum nyala nih, coba lagi bentar ya."}
	}
	if err := picker.Show(ctx, cc, c.title, c.menuPages(prefix)); err != nil {
		return err
	}
	// The exact menu triggers are exempted from cost by RouteSpec.FreeMenuArgs.
	return nil
}

// menuPages builds the free static entry experience: browse modes first, a
// copyable search syntax page (WhatsApp lists cannot collect free text), and an
// anime schedule day picker. No provider is fetched until an action is tapped.
func (c *catalogDomain) menuPages(prefix string) []RhinAPIPage {
	searchExample := prefix + c.command + " search <judul>"
	mode := func(label, purpose, args string) RhinAPIChoice {
		return RhinAPIChoice{Title: label, Description: purpose, Command: c.command, RawArgs: args}
	}
	var choices []RhinAPIChoice
	switch c.command {
	case "anime":
		choices = []RhinAPIChoice{
			mode("Rekomendasi", "Anime pilihan", "list --mode recommended"),
			mode("Populer", "Paling banyak ditonton", "list --mode popular"), //nolint:misspell // Indonesian label
			mode("Sedang Tayang", "Anime musim ini", "list --mode ongoing"),
			mode("Film Anime", "Anime layar lebar", "list --mode movie"),
			mode("Episode Terbaru", "Episode yang baru rilis", "latest"),
			{Title: "Jadwal Rilis", Description: "Jadwal tayang per hari", Jump: 3},
		}
	case "komik":
		choices = []RhinAPIChoice{
			mode("Terbaru", "Komik yang baru diperbarui", "list --mode latest"),
			mode("Populer", "Paling banyak dibaca", "list --mode popular"), //nolint:misspell // Indonesian label
			mode("Rekomendasi", "Komik pilihan", "list --mode recommended"),
			mode("Beranda", "Sorotan halaman utama", "list --mode home"),
		}
	case "film":
		choices = []RhinAPIChoice{
			mode("Beranda", "Sorotan halaman utama", "list --mode home"),
			mode("Sedang Tren", "Paling ramai saat ini", "list --mode trending"),
			mode("Peringkat", "Urutan film teratas", "list --mode ranking"),
			mode("Film", "Daftar film layar lebar", "list --mode movies"),
			mode("Serial TV", "Daftar serial berseri", "list --mode tv"),
			mode("Drama Korea", "Serial dan film Korea", "list --mode kdrama"),
			mode("Indonesia", "Film dan serial lokal", "list --mode indo"),
			mode("Hollywood", "Film produksi Amerika", "list --mode hollywood"),
		}
	case "drama":
		choices = []RhinAPIChoice{
			mode("Sedang Tren", "Paling ramai saat ini", "trending"),
			mode("Terbaru", "Drama yang baru rilis", "latest"),
			mode("Rekomendasi", "Drama pilihan", "recommended"),
		}
	}
	choices = append(choices, RhinAPIChoice{Title: "Cari Judul", Description: "Cara mencari lewat judul", Jump: 2})
	home := uiJoin("Pilih yang mau dilihat.", uiNote("Mengambil data baru memakai 1 kredit. Membuka hasil yang sudah ada gratis."))
	search := commandUsage("Cari "+c.title+" lewat judul.", searchExample)
	pages := []RhinAPIPage{
		{Body: home, Choices: append([]RhinAPIChoice(nil), choices...)},
		{Body: search, Choices: []RhinAPIChoice{{Title: "Kembali", Description: "Buka pilihan awal", Jump: 1}}},
	}
	if c.command == "anime" {
		var days []RhinAPIChoice
		for _, day := range []string{"senin", "selasa", "rabu", "kamis", "jumat", "sabtu", "minggu"} {
			days = append(days, mode(resultCardLabel(day), "Anime yang tayang hari "+resultCardLabel(day), "schedule --day "+day))
		}
		days = append(days, RhinAPIChoice{Title: "Kembali", Description: "Buka pilihan awal", Jump: 1})
		pages = append(pages, RhinAPIPage{
			Body:    uiJoin("Pilih hari rilis.", uiNote("Mengambil jadwal baru memakai 1 kredit.")),
			Choices: days,
		})
	}
	return pages
}

type catalogRequest struct {
	params url.Values
	flags  map[string]string
}

func parseCatalogArgs(prefix string, op catalogOp, tokens []string) (catalogRequest, error) {
	r := catalogRequest{params: url.Values{}, flags: map[string]string{}}
	var free []string
	for i := 0; i < len(tokens); {
		t := tokens[i]
		if strings.HasPrefix(t, "--") {
			name := strings.TrimPrefix(t, "--")
			def, ok := op.param(name)
			if name == "" || !ok {
				return r, &dispatch.UsageError{Message: prefix + "opsi --" + clampRunes(name, 32) + " ga didukung buat " + op.name + "."}
			}
			if _, dup := r.flags[name]; dup {
				return r, &dispatch.UsageError{Message: prefix + "opsi --" + name + " ditulis dua kali nih."}
			}
			i++
			var vals []string
			for i < len(tokens) && !strings.HasPrefix(tokens[i], "--") {
				vals = append(vals, tokens[i])
				i++
			}
			if len(vals) == 0 {
				return r, &dispatch.UsageError{Message: prefix + "opsi --" + name + " butuh nilai nih."}
			}
			val, err := catalogValidateParam(def, strings.Join(vals, " "))
			if err != nil {
				return r, &dispatch.UsageError{Message: prefix + "opsi --" + name + " " + err.Error()}
			}
			r.flags[name] = val
			r.params.Set(name, val)
			continue
		}
		if op.textParam == "" {
			return r, &dispatch.UsageError{Message: prefix + "argumen bebas ga didukung buat " + op.name + ". pakai opsi ya."}
		}
		free = append(free, t)
		i++
	}
	if len(free) > 0 {
		def, ok := op.param(op.textParam)
		if !ok {
			return r, &dispatch.UsageError{Message: prefix + op.name + " ga nerima teks bebas nih."}
		}
		val, err := catalogValidateParam(def, strings.Join(free, " "))
		if err != nil {
			return r, &dispatch.UsageError{Message: prefix + op.name + ": " + err.Error()}
		}
		r.flags[op.textParam] = val
		r.params.Set(op.textParam, val)
	}
	for _, req := range op.required {
		if strings.TrimSpace(r.params.Get(req)) == "" {
			return r, &dispatch.UsageError{Message: prefix + op.name + " butuh " + req + " nih."}
		}
	}
	if op.idOrURL && r.params.Get("id") == "" && r.params.Get("url") == "" {
		return r, &dispatch.UsageError{Message: prefix + op.name + " butuh --id atau --url nih."}
	}
	if op.idOrURL && r.params.Get("id") != "" && r.params.Get("url") != "" {
		return r, &dispatch.UsageError{Message: prefix + op.name + " isi salah satu aja: --id atau --url."}
	}
	switch op.route {
	case "/v1/anime/sources":
		if r.params.Get("server") == "" && (r.params.Get("title") == "" || r.params.Get("episode") == "") {
			return r, &dispatch.UsageError{Message: prefix + op.name + " butuh --server, atau --title dan --episode ya."}
		}
	case "/v1/movie/sources":
		if strings.HasPrefix(r.params.Get("id"), catalogTVIDPrefix) && (r.params.Get("season") == "" || r.params.Get("episode") == "") {
			return r, &dispatch.UsageError{Message: prefix + op.name + " serial TV butuh --season dan --episode ya."}
		}
		if (r.params.Get("season") == "") != (r.params.Get("episode") == "") {
			return r, &dispatch.UsageError{Message: prefix + op.name + " butuh --season dan --episode bareng ya."}
		}
	}
	return r, nil
}

func catalogValidateParam(def catalogParam, val string) (string, error) {
	val = strings.TrimSpace(val)
	if val == "" {
		return "", errors.New("ga boleh kosong")
	}
	if utf8.RuneCountInString(val) > def.maxLen {
		return "", fmt.Errorf("maksimal %d karakter ya", def.maxLen)
	}
	if (def.name == "url" || def.name == "id" && strings.Contains(val, "://")) &&
		(len(val) > 2048 || publicURL(val) == "") {
		return "", errors.New("link-nya harus URL http/https publik yang valid")
	}
	if len(def.enum) > 0 {
		val = strings.ToLower(val)
		for _, allowed := range def.enum {
			if val == allowed {
				return val, nil
			}
		}
		return "", errors.New("nilainya ga dikenal")
	}
	return val, nil
}

func catalogFetch(ctx context.Context, deps *Deps, route string, params url.Values, out any) (rhinapi.Meta, error) {
	if deps == nil || deps.RhinAPI == nil {
		return rhinapi.Meta{}, fmt.Errorf("%w: katalog tidak terkonfigurasi", rhinapi.ErrNotConfigured)
	}
	meta, err := deps.RhinAPI.Get(ctx, route, params, catalogResponseMaxByte, out)
	if err == nil {
		return meta, nil
	}
	var apiErr *rhinapi.Error
	if errors.As(err, &apiErr) && (apiErr.Code == "not_found" || apiErr.Status == 404) {
		return meta, fmt.Errorf("%w: %v", errCatalogEmpty, err)
	}
	return meta, fmt.Errorf("rhinapi catalog %s: %w", route, err)
}

func catalogFetchError(err error, prefix, opName string) error {
	switch {
	case errors.Is(err, errCatalogEmpty):
		return &dispatch.UsageError{Message: prefix + opName + " ga nemu hasil nih. coba kata kunci lain atau pilih mode di menu ya."}
	case errors.Is(err, rhinapi.ErrNotConfigured):
		return &dispatch.UsageError{Message: "layanannya belum nyala nih, coba lagi bentar ya."}
	default:
		return providerFailureNote(err)
	}
}

func catalogIsEmpty(v any) bool {
	rv := reflect.ValueOf(v)
	return !rv.IsValid() || (rv.Kind() == reflect.Pointer && rv.IsNil()) || rv.IsZero()
}

func (c *catalogDomain) runOp(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, prefix string, op catalogOp, req catalogRequest) error {
	switch op.kind {
	case catRenderList:
		var data catalogItemData
		meta, err := catalogFetch(ctx, deps, op.route, req.params, &data)
		if err != nil {
			return catalogFetchError(err, prefix, op.name)
		}
		if len(data.Items) == 0 {
			return catalogFetchError(errCatalogEmpty, prefix, op.name)
		}
		return c.deliver(ctx, cc, deps, c.listPage(op, meta, req.flags, data))
	case catRenderAnimeDetail:
		var data catalogAnimeDetail
		meta, err := catalogFetch(ctx, deps, op.route, req.params, &data)
		if err != nil {
			return catalogFetchError(err, prefix, op.name)
		}
		if catalogIsEmpty(data) {
			return catalogFetchError(errCatalogEmpty, prefix, op.name)
		}
		return c.deliver(ctx, cc, deps, c.animeDetailPage(op, meta, req.flags, data))
	case catRenderAnimeEpisode:
		var data catalogAnimeEpisode
		meta, err := catalogFetch(ctx, deps, op.route, req.params, &data)
		if err != nil {
			return catalogFetchError(err, prefix, op.name)
		}
		if catalogIsEmpty(data) {
			return catalogFetchError(errCatalogEmpty, prefix, op.name)
		}
		return c.deliver(ctx, cc, deps, c.animeEpisodePage(op, meta, req.flags, data))
	case catRenderAnimeBatch:
		var data catalogAnimeBatch
		meta, err := catalogFetch(ctx, deps, op.route, req.params, &data)
		if err != nil {
			return catalogFetchError(err, prefix, op.name)
		}
		if catalogIsEmpty(data) {
			return catalogFetchError(errCatalogEmpty, prefix, op.name)
		}
		return c.deliver(ctx, cc, deps, c.animeBatchPage(op, meta, req.flags, data))
	case catRenderAnimeSources:
		var data catalogAnimeSources
		meta, err := catalogFetch(ctx, deps, op.route, req.params, &data)
		if err != nil {
			return catalogFetchError(err, prefix, op.name)
		}
		if catalogIsEmpty(data) {
			return catalogFetchError(errCatalogEmpty, prefix, op.name)
		}
		return c.deliver(ctx, cc, deps, c.animeSourcesPage(op, meta, req.flags, data))
	case catRenderAnimeTrailer:
		var data catalogAnimeTrailer
		meta, err := catalogFetch(ctx, deps, op.route, req.params, &data)
		if err != nil {
			return catalogFetchError(err, prefix, op.name)
		}
		if catalogIsEmpty(data) {
			return catalogFetchError(errCatalogEmpty, prefix, op.name)
		}
		return c.deliver(ctx, cc, deps, c.animeTrailerPage(op, meta, req.flags, data))
	case catRenderComicDetail:
		var data catalogComicDetail
		meta, err := catalogFetch(ctx, deps, op.route, req.params, &data)
		if err != nil {
			return catalogFetchError(err, prefix, op.name)
		}
		if catalogIsEmpty(data) {
			return catalogFetchError(errCatalogEmpty, prefix, op.name)
		}
		return c.deliver(ctx, cc, deps, c.comicDetailPage(op, meta, req.flags, data))
	case catRenderComicChapter:
		var data catalogComicChapter
		meta, err := catalogFetch(ctx, deps, op.route, req.params, &data)
		if err != nil {
			return catalogFetchError(err, prefix, op.name)
		}
		if catalogIsEmpty(data) {
			return catalogFetchError(errCatalogEmpty, prefix, op.name)
		}
		return c.deliver(ctx, cc, deps, c.comicChapterPage(op, meta, req.flags, data))
	case catRenderMovieDetail:
		var data catalogMovieDetail
		meta, err := catalogFetch(ctx, deps, op.route, req.params, &data)
		if err != nil {
			return catalogFetchError(err, prefix, op.name)
		}
		if catalogIsEmpty(data) {
			return catalogFetchError(errCatalogEmpty, prefix, op.name)
		}
		return c.deliver(ctx, cc, deps, c.movieDetailPage(prefix, op, meta, req.flags, data))
	case catRenderMovieSources:
		var data catalogMovieSources
		meta, err := catalogFetch(ctx, deps, op.route, req.params, &data)
		if err != nil {
			return catalogFetchError(err, prefix, op.name)
		}
		if catalogIsEmpty(data) {
			return catalogFetchError(errCatalogEmpty, prefix, op.name)
		}
		return c.deliver(ctx, cc, deps, c.movieSourcesPage(op, meta, req.flags, data))
	case catRenderDramaDetail:
		var data catalogDramaDetail
		meta, err := catalogFetch(ctx, deps, op.route, req.params, &data)
		if err != nil {
			return catalogFetchError(err, prefix, op.name)
		}
		if catalogIsEmpty(data) {
			return catalogFetchError(errCatalogEmpty, prefix, op.name)
		}
		return c.deliver(ctx, cc, deps, c.dramaDetailPage(op, meta, req.flags, data))
	default:
		return &dispatch.UsageError{Message: prefix + op.name + " belum nyala nih, coba lagi bentar ya."}
	}
}

// --- pagination + links -------------------------------------------------

type catalogSegment struct {
	text   string
	choice *RhinAPIChoice
	card   *rhinapiCard
	cta    *interactive.CTA
}

type catalogPaginator struct {
	title    string
	header   []string
	segments []catalogSegment
	// ctas optionally attaches one validated external action to every page.
	ctas []interactive.CTA
	// kind names the rows ("Judul", "Episode", "Bab") in list headings.
	kind string
}

// catalogMaxDirectLinks is how many links stay buttons on the page itself; a
// longer set becomes a list.
const catalogMaxDirectLinks = 3

// withDirectLinks turns a short set of links into buttons, so opening one never
// needs a second message.
func (p catalogPaginator) withDirectLinks() catalogPaginator {
	seen := make(map[string]bool)
	direct := make([]interactive.CTA, 0, catalogMaxDirectLinks)
	add := func(cta interactive.CTA) {
		if !seen[cta.URL] {
			seen[cta.URL] = true
			direct = append(direct, cta)
		}
	}
	for _, cta := range p.ctas {
		add(cta)
	}
	rest := make([]catalogSegment, 0, len(p.segments))
	for _, seg := range p.segments {
		if seg.cta != nil {
			add(*seg.cta)
			continue
		}
		rest = append(rest, seg)
	}
	if len(direct) > catalogMaxDirectLinks {
		return p
	}
	p.ctas, p.segments = direct, rest
	return p
}

func (p catalogPaginator) pages() ([]RhinAPIPage, error) {
	if len(p.segments) == 0 {
		p.segments = []catalogSegment{{text: "- ga ada hasil"}}
	}
	const limit = rhinapiPickMaxBody
	body := func(rows []string) string { return uiCard(p.title, rows...) }
	var pages []RhinAPIPage
	rows := append([]string(nil), p.header...)
	choices := make([]RhinAPIChoice, 0, rhinapiPickMaxChoices)
	var cards []rhinapiCard
	p = p.withDirectLinks()
	seenLinks := make(map[string]bool)
	for _, cta := range p.ctas {
		seenLinks[cta.URL] = true
	}
	flush := func() {
		page := RhinAPIPage{
			Body:    body(rows),
			Choices: append([]RhinAPIChoice(nil), choices...),
			CTAs:    append([]interactive.CTA(nil), p.ctas...),
			Kind:    p.kind,
		}
		if len(rows) == 0 && len(choices) > 0 {
			page.Body = fmt.Sprintf("%d pilihan tersedia. Pilih satu untuk melihat rincian.", len(choices))
		}
		if len(cards) >= 2 && len(cards) <= rhinapiCardMaxCards {
			page.Cards = append([]rhinapiCard(nil), cards...)
		}
		pages = append(pages, page)
		rows = append([]string(nil), p.header...)
		choices = choices[:0]
		cards = nil
	}
	for _, seg := range p.segments {
		if seg.cta != nil {
			if seenLinks[seg.cta.URL] {
				continue
			}
			seenLinks[seg.cta.URL] = true
			choices = append(choices, RhinAPIChoice{Title: seg.cta.Text, Detail: &RhinAPIDetail{Body: uiJoin(uiBold(seg.cta.Text), "Ketuk tombol di bawah untuk membukanya."), CTAs: []interactive.CTA{*seg.cta}}})
			continue
		}
		trial := append(append([]string(nil), rows...), seg.text)
		if utf8.RuneCountInString(body(trial)) > limit || len(choices) >= rhinapiPickMaxChoices {
			flush()
			trial = append(append([]string(nil), rows...), seg.text)
			if utf8.RuneCountInString(body(trial)) > limit {
				return nil, errors.New("rhinapi catalog: baris terlalu besar untuk satu halaman")
			}
		}
		rows = append(rows, seg.text)
		if seg.choice != nil {
			choices = append(choices, *seg.choice)
		}
		if seg.card != nil {
			cards = append(cards, *seg.card)
		}
	}
	flush()
	if len(pages) > rhinapiPickMaxPages {
		return nil, &dispatch.UsageError{Message: "hasilnya kebanyakan buat ditampilin nih."}
	}
	return pages, nil
}

func (c *catalogDomain) deliver(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, p catalogPaginator) error {
	picker := c.picker(deps)
	if picker == nil {
		return &dispatch.UsageError{Message: "menunya belum nyala nih, coba lagi bentar ya."}
	}
	pages, err := p.pages()
	if err != nil {
		return err
	}
	return picker.Show(ctx, cc, p.title, pages)
}

func catalogHeader(op catalogOp, meta rhinapi.Meta, flags map[string]string) []string {
	_ = meta // provider identity stays in logs, never in user cards
	// List pages keep their query context; detail pages render the real facts
	// in the body, so echoing --id/--title/--source here only duplicates them.
	if op.kind != catRenderList {
		return nil
	}
	var rows []string
	switch op.name {
	case "latest":
		rows = append(rows, uiFact("Kategori", "Terbaru"))
	case "trending":
		rows = append(rows, uiFact("Kategori", "Sedang Tren"))
	case "recommended":
		rows = append(rows, uiFact("Kategori", "Rekomendasi"))
	}
	keys := make([]string, 0, len(flags))
	for k := range flags {
		if k == "id" || k == "url" || k == "source" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		value := flags[k]
		switch k {
		case "mode", "platform":
			value = catalogModeLabel(value)
		case "day":
			value = resultCardLabel(value)
		}
		rows = append(rows, uiFact(catalogLabel(k), value))
	}
	return rows
}

// catalogModeLabel names one list mode the way the menu does.
func catalogModeLabel(mode string) string {
	labels := map[string]string{
		"latest": "Terbaru", "popular": "Populer", "recommended": "Rekomendasi", "home": "Beranda", //nolint:misspell // Indonesian label
		"trending": "Sedang Tren", "ranking": "Peringkat", "movies": "Film", "movie": "Film Anime",
		"tv": "Serial TV", "kdrama": "Drama Korea", "indo": "Indonesia", "hollywood": "Hollywood",
		"ongoing": "Sedang Tayang", "genre": "Genre",
	}
	if label, ok := labels[mode]; ok {
		return label
	}
	return resultCardLabel(mode)
}

// catalogTypeLabel names a provider media type without raw casing.
func catalogTypeLabel(kind string) string {
	kind = strings.TrimSpace(strings.ReplaceAll(kind, "_", " "))
	switch strings.ToLower(kind) {
	case "tv", "ova", "ona":
		return strings.ToUpper(kind)
	case "movie", "movies":
		return "Film"
	case "series", "tv series", "tv show":
		return "Serial TV"
	}
	return infoTitleCase(kind)
}

func catalogLabel(k string) string {
	labels := map[string]string{
		"q": "Pencarian", "title": "Judul", "id": "ID", "url": "URL", "source": "Sumber",
		"platform": "Platform", "mode": "Kategori", "day": "Hari", "server": "Server",
		"episode": "Episode", "season": "Musim", "chapter": "Bab", "fields": "Fields",
	}
	if v, ok := labels[k]; ok {
		return v
	}
	return k
}

// catalogFieldLabels are the provider fields worth showing; see infoFieldLabels.
var catalogFieldLabels = map[string]string{
	"source": "Sumber", "title": "Judul", "episode": "Episode", "posted_at": "Diterbitkan",
	"published_at": "Diterbitkan", "year": "Tahun", "rating": "Rating", "status": "Status",
	"type": "Jenis", "genres": "Genre", "total_episodes": "Total episode",
	"total_chapters": "Total bab", "release_date": "Rilis", "aired": "Tayang",
	"duration": "Durasi", "studio": "Studio", "author": "Penulis", "artist": "Artis",
	"album": "Album", "score": "Skor", "synonyms": "Nama lain", "description": "Deskripsi",
	"license": "Lisensi", "poster": "Poster", "url": "Tautan", "youtube_id": "YouTube ID", "matched_title": "Judul cocok",
	"scanlation_group": "Penerjemah", "attribution": "Sumber data", // MangaDex requires both credits
	"director": "Sutradara", "cast": "Pemeran", "countries": "Negara", "runtime": "Durasi", "tagline": "Slogan",
	"original_title": "Judul asli", "title_english": "Judul Inggris", "japanese": "Judul Jepang",
	"synopsis": "Sinopsis", "studios": "Studio", "producers": "Produser", "authors": "Penulis", "artists": "Artis",
	"start_date": "Mulai tayang", "end_date": "Selesai tayang", "release_day": "Hari tayang",
	"next_episode": "Episode berikutnya", "number_of_seasons": "Jumlah musim", "volumes": "Jumlah volume", "volume": "Volume",
	"trailer": "Cuplikan", "trailer_url": "Cuplikan",
}

// catalogFieldLabel maps provider field keys to Indonesian labels; raw
// snake_case keys never reach a user card.
func catalogFieldLabel(k string) string {
	if v, ok := catalogFieldLabels[strings.ToLower(strings.TrimSpace(k))]; ok {
		return v
	}
	key := strings.ReplaceAll(strings.TrimSpace(k), "_", " ")
	if key == "" {
		return "Keterangan"
	}
	r := []rune(key)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// catalogDuplicateFieldKeys are already rendered by the typed body renderer;
// appending them again only produces raw duplicate lines.
var catalogDuplicateFieldKeys = map[string]bool{
	"id": true, "title": true, "source": true, "episode": true, "url": true,
	"poster": true, "chapter": true, "platform": true, "season": true, "status": true,
	"youtube_id": true, "youtube_url": true, "matched_title": true, "type": true,
	"name": true, "provider": true, "server": true, "number": true,
	"uploader": true, "host": true, "domain": true, "mirror": true, "sumber": true,
}

func catalogSecretKey(k string) bool {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "key", "api_key", "apikey", "token", "secret", "password", "cookie", "authorization", "auth":
		return true
	}
	return false
}

// fieldText turns a JSON list of names or of people into prose and drops any
// other raw JSON.
func fieldText(v string) string {
	v = strings.TrimSpace(v)
	var list []any
	if strings.HasPrefix(v, "[") && json.Unmarshal([]byte(v), &list) == nil {
		names := make([]string, 0, len(list))
		for _, e := range list {
			name, _ := e.(string)
			if person, ok := e.(map[string]any); ok {
				name, _ = person["name"].(string)
				if role, _ := person["character"].(string); name != "" && role != "" {
					name += " (" + role + ")"
				}
			}
			if name == "" {
				return ""
			}
			names = append(names, name)
		}
		return strings.Join(names, ", ")
	}
	if strings.HasPrefix(v, "{") && json.Valid([]byte(v)) {
		return ""
	}
	return v
}

func catalogAppendFields(p *catalogPaginator, f catalogFields) {
	if len(f) == 0 {
		return
	}
	keys := make([]string, 0, len(f))
	for k := range f {
		lk := strings.ToLower(strings.TrimSpace(k))
		if _, known := catalogFieldLabels[lk]; !known || catalogSecretKey(k) || catalogDuplicateFieldKeys[lk] {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := strings.TrimSpace(decodeProviderText(fieldText(f[k].String())))
		if rhinapiPlaceholderValue(v) {
			continue
		}
		if _, err := strconv.Atoi(v); err == nil && strings.EqualFold(k, "runtime") {
			v += " menit"
		}
		if strings.HasPrefix(v, "https://") || strings.HasPrefix(v, "http://") {
			if seg, ok := catalogLinkSegment(catalogFieldLabel(k), v); ok {
				p.segments = append(p.segments, seg)
			}
			continue
		}
		p.segments = append(p.segments, catalogSegment{text: "  " + uiFact(catalogFieldLabel(k), uiMetadata(k, v))})
	}
}

func catalogSafeArg(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > catalogMaxArgBytes {
		return false
	}
	for _, r := range v {
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
			return false
		}
	}
	if strings.Contains(v, "://") {
		u, err := url.Parse(v)
		if err != nil || u.Host == "" || u.User != nil || download.ValidatePublicURL(v) != nil {
			return false
		}
	}
	return true
}

func catalogPathSegment(v string, maxLen int) bool {
	v = strings.TrimSpace(v)
	if v == "" || v == "." || v == ".." || len(v) > maxLen {
		return false
	}
	for _, r := range v {
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == '?' || r == '#' {
			return false
		}
	}
	return true
}

func catalogValidRawArgs(raw string) bool {
	if len(raw) > rhinapiPickMaxRawArgs {
		return false
	}
	for _, tok := range strings.Fields(raw) {
		if len(tok) > catalogMaxArgBytes {
			return false
		}
	}
	return true
}

func (c *catalogDomain) rawChoice(opName, title, raw string) (RhinAPIChoice, bool) {
	raw = opName + " " + strings.TrimSpace(raw)
	if !catalogValidRawArgs(raw) {
		return RhinAPIChoice{}, false
	}
	label := strings.TrimSpace(title)
	if label == "" {
		label = opName
	}
	return RhinAPIChoice{Title: label, Command: c.command, RawArgs: raw}, true
}

func (c *catalogDomain) detailChoice(flags map[string]string, id, itemURL, title string) (RhinAPIChoice, bool) {
	value, param := "", "id"
	switch {
	case publicURL(itemURL) != "":
		value, param = itemURL, "url"
	case publicURL(id) != "":
		value, param = id, "url"
	case catalogSafeArg(id):
		value = id
	default:
		return RhinAPIChoice{}, false
	}
	raw := "--" + param + " " + value
	if flag := flags[c.detailFlag]; flag != "" && c.detailOK[flag] {
		raw += " --" + c.detailFlag + " " + flag
	}
	return c.rawChoice(c.detailTap, title, raw)
}

func (c *catalogDomain) detailChoiceAllowed(concrete string) bool {
	return concrete == "" || c.detailOK[concrete]
}

func (c *catalogDomain) detailSourceSuffix(concrete string) string {
	if concrete != "" && c.detailOK[concrete] {
		return " --source " + concrete
	}
	return ""
}

func catalogFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func catalogLinkSegment(label, raw string) (catalogSegment, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return catalogSegment{}, false
	}
	safe := publicURL(raw)
	if safe != "" {
		return catalogSegment{cta: &interactive.CTA{Text: label, URL: safe}}, true
	}
	// Don't expose unsafe destinations as links or text.
	return catalogSegment{text: uiFact(label, "Tautan belum dapat dibuka. Coba hasil lain.")}, true
}

func catalogMirrorSegments(mirrors []catalogMirror) []catalogSegment {
	out := make([]catalogSegment, 0, len(mirrors))
	for _, m := range mirrors {
		label := "Tautan"
		if q := m.Quality.String(); q != "" {
			label += " " + q
		}
		if f := m.Format.String(); f != "" {
			label += " " + f
		}
		if seg, ok := catalogLinkSegment(label, m.URL.String()); ok {
			out = append(out, seg)
		}
	}
	return out
}

func catalogCTAs(rawURL, label string) []interactive.CTA {
	safe := publicURL(rawURL)
	if safe == "" {
		return nil
	}
	return []interactive.CTA{{Text: label, URL: safe}}
}

func catalogMirrorCTA(mirrors []catalogMirror, label string) []interactive.CTA {
	for _, m := range mirrors {
		if ctas := catalogCTAs(m.URL.String(), label); len(ctas) > 0 {
			return ctas
		}
	}
	return nil
}

// catalogTVIDPrefix marks a RhinAPI series id (movie ids are bare numbers).
const catalogTVIDPrefix = "tv-"

const catalogLinkNote = "_Tautan dibuka di luar WhatsApp. Tidak ada unduhan otomatis._"

// --- renderers ---------------------------------------------------------

func (c *catalogDomain) listPage(op catalogOp, meta rhinapi.Meta, flags map[string]string, data catalogItemData) catalogPaginator {
	p := catalogPaginator{title: c.title, kind: "Judul", header: catalogHeader(op, meta, flags)}
	concrete := flags[c.detailFlag]
	for _, it := range data.Items {
		title := catalogFirstNonEmpty(catalogText(it.Title).String(), "(tanpa judul)")
		row := uiItem(title)
		var facts []string
		if ep := strings.TrimSpace(it.Episode.String()); ep != "" {
			if strings.HasPrefix(strings.ToLower(ep), "episode") {
				row += " · " + ep
				facts = append(facts, uiFact("Episode", ep))
			} else {
				row += " · Eps " + ep
				facts = append(facts, uiFact("Episode", ep))
			}
		}
		if typ := strings.TrimSpace(it.Type.String()); typ != "" {
			pretty := catalogTypeLabel(typ)
			row += " · " + pretty
			facts = append(facts, uiFact("Tipe", pretty))
		}
		if rating := strings.TrimSpace(it.Rating.String()); rating != "" {
			row += " · Rating " + uiMetric(rating)
			facts = append(facts, uiFact("Rating", uiMetric(rating)))
		}
		if day := strings.TrimSpace(it.Day.String()); day != "" {
			row += " · " + day
			facts = append(facts, uiFact("Hari", day))
		}
		var choice *RhinAPIChoice
		if c.detailChoiceAllowed(concrete) {
			if ch, ok := c.detailChoice(flags, it.ID.String(), it.URL.String(), "Buka Detail"); ok {
				choice = &ch
			}
		}
		var card *rhinapiCard
		if choice != nil {
			chunks := resultCardChunks(strings.Join(facts, "\n"))
			body := chunks[0]
			card = &rhinapiCard{Title: title, Body: body}
			if safe := publicURL(it.URL.String()); safe != "" {
				card.CTAURL = safe
				card.CTALabel = "Buka Halaman"
			}
			if poster := publicURL(it.Poster.String()); poster != "" {
				card.MediaURLs = []string{poster}
			}
		}
		// Keep the URL and any billable action on the same cached record.
		detail := &RhinAPIDetail{CTAs: catalogCTAs(it.URL.String(), "Buka Halaman")}
		if choice != nil {
			detail.Choices = []RhinAPIChoice{*choice}
		}
		if it.Poster.String() != it.URL.String() {
			detail.CTAs = append(detail.CTAs, catalogCTAs(it.Poster.String(), "Lihat Poster")...)
		}
		var fields catalogPaginator
		catalogAppendFields(&fields, it.Fields)
		for _, field := range fields.segments {
			if field.cta != nil {
				detail.CTAs = append(detail.CTAs, *field.cta)
			} else {
				facts = append(facts, field.text)
			}
		}
		detail.Body = uiCard(title, facts...)
		if len(detail.Choices) == 0 && len(detail.CTAs) == 0 && len(facts) == 0 {
			p.segments = append(p.segments, catalogSegment{text: row})
			continue
		}
		p.segments = append(p.segments, catalogSegment{choice: &RhinAPIChoice{Title: title, Detail: detail}, card: card})
	}
	return p
}

func (c *catalogDomain) animeDetailPage(op catalogOp, meta rhinapi.Meta, flags map[string]string, d catalogAnimeDetail) catalogPaginator {
	p := catalogPaginator{title: c.title, kind: "Episode", header: catalogHeader(op, meta, flags)}
	p.ctas = append(catalogCTAs(d.URL.String(), "Buka Halaman"), catalogCTAs(d.Poster.String(), "Lihat Poster")...)
	for _, fact := range [][2]string{
		{"Judul", d.Title.String()}, {"Judul Jepang", d.JapaneseTitle.String()},
		{"Status", d.Status.String()}, {"Rating", d.Rating.String()}, {"Tipe", catalogTypeLabel(d.Type.String())},
		{"Episode", d.EpisodeCount.String()}, {"Durasi", d.Duration.String()},
		{"Rilis", d.ReleaseDate.String()}, {"Studio", d.Studio.String()},
		{"Produser", d.Producer.String()}, {"Sinopsis", d.Synopsis.String()},
		{"Genre", strings.Join(plainTexts(d.Genres), ", ")},
	} {
		if fact[1] != "" {
			p.segments = append(p.segments, catalogSegment{text: uiFact(fact[0], uiMetadata(fact[0], fact[1]))})
		}
	}
	concrete := flags["source"]
	if c.detailChoiceAllowed(concrete) && catalogSafeArg(d.ID.String()) {
		if ch, ok := c.rawChoice("batch", "Batch "+d.Title.String(), "--id "+d.ID.String()+c.detailSourceSuffix(concrete)); ok {
			p.segments = append(p.segments, catalogSegment{text: "- Buka batch episode", choice: &ch})
		}
	}
	p.addEpisodes(d.Episodes, c, concrete)
	catalogAppendFields(&p, d.Fields)
	p.segments = append(p.segments, catalogSegment{text: catalogLinkNote})
	return p
}

// Only anime episodes have an executable child route. Links are cached beside
// their episode, never as an unrelated second row or a paid action on open.
func (p *catalogPaginator) addEpisodes(episodes []catalogRef, anime *catalogDomain, source string) {
	for i, ep := range episodes {
		number := ep.Number.String()
		title := catalogFirstNonEmpty(ep.Title.String(), "Episode "+fallback(number, strconv.Itoa(i+1)))
		var facts []string
		if number != "" && !catalogHasNumber(title, number) {
			facts = append(facts, uiFact("Episode", number))
		}
		if date := uiDate(ep.Date.String()); date != "" {
			facts = append(facts, uiFact("Tanggal", date))
		}
		detail := &RhinAPIDetail{Body: uiCard(title, facts...)}
		detail.CTAs = append(catalogCTAs(ep.StreamURL.String(), "Tonton Episode"), catalogCTAs(ep.DownloadURL.String(), "Unduh Episode")...)
		if anime != nil && anime.detailChoiceAllowed(source) && catalogSafeArg(ep.ID.String()) {
			if ch, ok := anime.rawChoice("episode", "Buka Episode", "--id "+ep.ID.String()+anime.detailSourceSuffix(source)); ok {
				detail.Choices = []RhinAPIChoice{ch}
			}
		}
		if len(detail.CTAs) == 0 && len(detail.Choices) == 0 && len(facts) == 0 {
			p.segments = append(p.segments, catalogSegment{text: uiItem(title)})
			continue
		}
		p.segments = append(p.segments, catalogSegment{choice: &RhinAPIChoice{Title: title, Detail: detail}})
	}
}

// catalogHasNumber reports a whole-number match, so "Bagian 12" does not hide
// episode 1.
func catalogHasNumber(title, number string) bool {
	return slices.Contains(strings.FieldsFunc(title, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '.'
	}), number)
}

func (p *catalogPaginator) adjacent(kind, prev, next string) {
	for _, item := range [][2]string{{kind + " Sebelumnya", prev}, {kind + " Berikutnya", next}} {
		if strings.Contains(item[1], "://") {
			p.ctas = append(p.ctas, catalogCTAs(item[1], item[0])...)
		} else if item[1] != "" && catalogPathSegment(item[1], 32) && strings.Trim(item[1], "0123456789.") == "" {
			p.segments = append(p.segments, catalogSegment{text: uiFact(item[0], item[1])})
		}
	}
}

func (c *catalogDomain) animeEpisodePage(op catalogOp, meta rhinapi.Meta, flags map[string]string, d catalogAnimeEpisode) catalogPaginator {
	p := catalogPaginator{title: c.title, kind: "Tautan", header: catalogHeader(op, meta, flags)}
	p.ctas = catalogCTAs(d.StreamURL.String(), "Buka Episode")
	for _, fact := range [][2]string{
		{"Episode", d.Title.String()}, {"Anime", d.AnimeTitle.String()},
	} {
		if fact[1] != "" {
			p.segments = append(p.segments, catalogSegment{text: uiFact(fact[0], uiMetadata(fact[0], fact[1]))})
		}
	}
	if seg, ok := catalogLinkSegment("Stream", d.StreamURL.String()); ok {
		p.segments = append(p.segments, seg)
	}
	if seg, ok := catalogLinkSegment("Anime", d.AnimeURL.String()); ok {
		p.segments = append(p.segments, seg)
	}
	p.segments = append(p.segments, catalogMirrorSegments(d.Mirrors)...)
	p.segments = append(p.segments, catalogMirrorSegments(d.Downloads)...)
	p.adjacent("Episode", d.Prev.String(), d.Next.String())
	catalogAppendFields(&p, d.Fields)
	p.segments = append(p.segments, catalogSegment{text: catalogLinkNote})
	return p
}

func (c *catalogDomain) animeBatchPage(op catalogOp, meta rhinapi.Meta, flags map[string]string, d catalogAnimeBatch) catalogPaginator {
	p := catalogPaginator{title: c.title, kind: "Tautan", header: catalogHeader(op, meta, flags)}
	seen := map[string]bool{}
	addFact := func(label, value string) {
		value = strings.TrimSpace(decodeProviderText(value))
		if value == "" || rhinapiPlaceholderValue(value) || seen[value] {
			return
		}
		seen[value] = true
		p.segments = append(p.segments, catalogSegment{text: uiFact(label, value)})
	}
	addFact("Judul", d.Title.String())
	p.ctas = catalogCTAs(d.Poster.String(), "Lihat Poster")
	if seg, ok := catalogLinkSegment("Anime", d.AnimeURL.String()); ok {
		p.segments = append(p.segments, seg)
	}
	for _, batch := range d.Downloads {
		label := catalogFirstNonEmpty(batch.Quality.String(), "Paket")
		if len(batch.Links) == 0 {
			p.segments = append(p.segments, catalogSegment{text: uiFact(label, "Tautan belum tersedia.")})
		}
		for index, link := range batch.Links {
			linkLabel := fmt.Sprintf("Unduh %s · %d", label, index+1)
			if seg, ok := catalogLinkSegment(linkLabel, link.URL.String()); ok {
				p.segments = append(p.segments, seg)
			}
		}
	}
	catalogAppendFields(&p, d.Fields)
	p.segments = append(p.segments, catalogSegment{text: catalogLinkNote})
	return p
}

func (c *catalogDomain) animeSourcesPage(op catalogOp, meta rhinapi.Meta, flags map[string]string, d catalogAnimeSources) catalogPaginator {
	p := catalogPaginator{title: c.title, kind: "Tautan", header: catalogHeader(op, meta, flags)}
	p.ctas = catalogMirrorCTA(d.Items, "Buka Tautan")
	for _, pair := range [][2]string{{"Judul", flags["title"]}, {"Episode", flags["episode"]}} {
		if v := strings.TrimSpace(decodeProviderText(pair[1])); v != "" {
			p.segments = append(p.segments, catalogSegment{text: uiFact(pair[0], v)})
		}
	}
	p.segments = append(p.segments, catalogMirrorSegments(d.Items)...)
	catalogAppendFields(&p, d.Fields)
	p.segments = append(p.segments, catalogSegment{text: catalogLinkNote})
	return p
}

func (c *catalogDomain) animeTrailerPage(op catalogOp, meta rhinapi.Meta, flags map[string]string, d catalogAnimeTrailer) catalogPaginator {
	p := catalogPaginator{title: c.title, kind: "Tautan", header: catalogHeader(op, meta, flags)}
	for _, fact := range [][2]string{{"Judul", d.Title.String()}, {"Cocok dengan", d.MatchedTitle.String()}} {
		if fact[1] != "" {
			p.segments = append(p.segments, catalogSegment{text: uiFact(fact[0], uiMetadata(fact[0], fact[1]))})
		}
	}
	trailer := d.YouTubeURL.String()
	if id := d.YouTubeID.String(); trailer == "" && len(id) == 11 && strings.Trim(id, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz-_") == "" {
		trailer = "https://www.youtube.com/watch?v=" + id
	}
	p.ctas = catalogCTAs(trailer, "Tonton Cuplikan")
	catalogAppendFields(&p, d.Fields)
	return p
}

func (c *catalogDomain) comicDetailPage(op catalogOp, meta rhinapi.Meta, flags map[string]string, d catalogComicDetail) catalogPaginator {
	p := catalogPaginator{title: c.title, kind: "Bab", header: catalogHeader(op, meta, flags)}
	p.ctas = append(catalogCTAs(d.URL.String(), "Buka Halaman"), catalogCTAs(d.Poster.String(), "Lihat Poster")...)
	for _, fact := range [][2]string{
		{"Judul", d.Title.String()}, {"Status", d.Status.String()}, {"Jenis", catalogTypeLabel(d.Type.String())},
		{"Genre", strings.Join(plainTexts(d.Genres), ", ")}, {"Sinopsis", d.Synopsis.String()},
	} {
		if fact[1] != "" {
			p.segments = append(p.segments, catalogSegment{text: uiFact(fact[0], uiMetadata(fact[0], fact[1]))})
		}
	}
	for i, ch := range catalogComicChapters(d) {
		number := catalogComicChapterNumber(ch)
		title := catalogFirstNonEmpty(ch.Title.String(), "Bab "+fallback(number, strconv.Itoa(i+1)))
		row := uiItem(title)
		var choice *RhinAPIChoice
		if catalogPathSegment(d.ID.String(), 128) && catalogPathSegment(number, 32) {
			if tapped, ok := c.rawChoice("chapter", title, "--id "+d.ID.String()+" --chapter "+number); ok {
				choice = &tapped
				row = ""
			}
		}
		p.segments = append(p.segments, catalogSegment{text: row, choice: choice})
	}
	return p
}

// catalogComicChapters accepts both the documented chapters[] key and the
// episodes[] key returned by live providers.
func catalogComicChapters(d catalogComicDetail) []catalogRef {
	out := append([]catalogRef(nil), d.Chapters...)
	seen := make(map[string]struct{}, len(out))
	for _, ch := range out {
		if id := strings.TrimSpace(ch.ID.String()); id != "" {
			seen[id] = struct{}{}
		}
	}
	for _, ch := range d.Episodes {
		id := strings.TrimSpace(ch.ID.String())
		if id != "" {
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
		}
		out = append(out, ch)
	}
	return out
}

func catalogComicChapterNumber(ch catalogRef) string {
	if number := strings.TrimSpace(ch.Number.String()); number != "" {
		return number
	}
	if title := strings.TrimSpace(ch.Title.String()); strings.HasPrefix(strings.ToLower(title), "chapter") {
		if number := strings.TrimSpace(title[len("chapter"):]); number != "" {
			return number
		}
	}
	id := strings.TrimSpace(ch.ID.String())
	if i := strings.LastIndex(strings.ToLower(id), "-chapter-"); i >= 0 {
		return strings.TrimSpace(id[i+len("-chapter-"):])
	}
	return ""
}

func (c *catalogDomain) comicChapterPage(op catalogOp, meta rhinapi.Meta, flags map[string]string, d catalogComicChapter) catalogPaginator {
	p := catalogPaginator{title: c.title, kind: "Halaman", header: catalogHeader(op, meta, flags)}
	if len(d.Pages) == 1 {
		p.ctas = catalogCTAs(d.Pages[0].String(), "Buka Halaman")
	}
	seen := map[string]bool{}
	addFact := func(label, value string) {
		value = strings.TrimSpace(decodeProviderText(value))
		if value == "" || rhinapiPlaceholderValue(value) || seen[value] {
			return
		}
		seen[value] = true
		p.segments = append(p.segments, catalogSegment{text: uiFact(label, value)})
	}
	addFact("Judul", d.Title.String())
	addFact("Bab", d.Chapter.String())
	for i, page := range d.Pages {
		label := fmt.Sprintf("Baca Gambar %d", i+1)
		if seg, ok := catalogLinkSegment(label, page.String()); ok {
			p.segments = append(p.segments, seg)
			continue
		}
		// Keep a trace of every page even when the upstream URL is unsafe.
		p.segments = append(p.segments, catalogSegment{text: uiFact(label, "Tautan belum dapat dibuka.")})
	}
	p.adjacent("Bab", d.Prev.String(), d.Next.String())
	catalogAppendFields(&p, d.Fields)
	return p
}

func (c *catalogDomain) movieDetailPage(prefix string, op catalogOp, meta rhinapi.Meta, flags map[string]string, d catalogMovieDetail) catalogPaginator {
	p := catalogPaginator{title: c.title, kind: "Episode", header: catalogHeader(op, meta, flags)}
	p.ctas = append(catalogCTAs(d.URL.String(), "Buka Halaman"), catalogCTAs(d.Poster.String(), "Lihat Poster")...)
	for _, fact := range [][2]string{
		{"Judul", d.Title.String()}, {"Status", d.Status.String()}, {"Rating", d.Rating.String()},
		{"Rilis", d.ReleaseDate.String()}, {"Genre", strings.Join(plainTexts(d.Genres), ", ")},
		{"Sinopsis", d.Synopsis.String()},
	} {
		if fact[1] != "" {
			p.segments = append(p.segments, catalogSegment{text: uiFact(fact[0], uiMetadata(fact[0], fact[1]))})
		}
	}
	if catalogSafeArg(d.ID.String()) && len(d.ID.String()) <= 64 {
		args, text := "--id "+d.ID.String(), "- Lihat server video"
		if strings.HasPrefix(d.ID.String(), catalogTVIDPrefix) {
			// A series has no server list of its own, only one per episode.
			text = "- Lihat server video musim 1 episode 1\n  Episode lain: " + prefix + "sources " + args + " --season 2 --episode 3"
			args += " --season 1 --episode 1"
		}
		if ch, ok := c.rawChoice("sources", "Server "+d.Title.String(), args); ok {
			p.segments = append(p.segments, catalogSegment{text: text, choice: &ch})
		}
	}
	p.addEpisodes(d.Episodes, nil, "")
	p.segments = append(p.segments, catalogSegment{text: catalogLinkNote})
	return p
}

func (c *catalogDomain) movieSourcesPage(op catalogOp, meta rhinapi.Meta, flags map[string]string, d catalogMovieSources) catalogPaginator {
	p := catalogPaginator{title: c.title, kind: "Tautan", header: catalogHeader(op, meta, flags)}
	p.ctas = catalogMirrorCTA(d.Items, "Buka Tautan")
	for _, fact := range [][2]string{
		{"Jenis", catalogTypeLabel(d.MediaType.String())},
		{"Musim", d.Season.String()}, {"Episode", d.Episode.String()},
	} {
		if fact[1] != "" {
			p.segments = append(p.segments, catalogSegment{text: uiFact(fact[0], uiMetadata(fact[0], fact[1]))})
		}
	}
	p.segments = append(p.segments, catalogMirrorSegments(d.Items)...)
	catalogAppendFields(&p, d.Fields)
	p.segments = append(p.segments, catalogSegment{text: catalogLinkNote})
	return p
}

func (c *catalogDomain) dramaDetailPage(op catalogOp, meta rhinapi.Meta, flags map[string]string, d catalogDramaDetail) catalogPaginator {
	p := catalogPaginator{title: c.title, kind: "Episode", header: catalogHeader(op, meta, flags)}
	p.ctas = append(catalogCTAs(d.URL.String(), "Buka Halaman"), catalogCTAs(d.Poster.String(), "Lihat Poster")...)
	for _, fact := range [][2]string{
		{"Judul", d.Title.String()},
		{"Genre", strings.Join(plainTexts(d.Genres), ", ")},
		{"Sinopsis", d.Synopsis.String()},
	} {
		if fact[1] != "" {
			p.segments = append(p.segments, catalogSegment{text: uiFact(fact[0], uiMetadata(fact[0], fact[1]))})
		}
	}
	p.addEpisodes(d.Episodes, nil, "")
	return p
}

func plainTexts(vals []catalogText) []string {
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if s := strings.TrimSpace(v.String()); s != "" {
			out = append(out, s)
		}
	}
	return out
}
