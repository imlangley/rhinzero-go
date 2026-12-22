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
	"sort"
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
		catalogOp{name: "search", route: "/v1/anime/search", desc: "cari judul", kind: catRenderList, textParam: "q", required: []string{"q"}, params: []catalogParam{catQParam, catAnimeSrcP}},
		catalogOp{name: "latest", route: "/v1/anime/latest", desc: "episode terbaru", kind: catRenderList, params: []catalogParam{catAnimeSrcP}},
		catalogOp{name: "schedule", route: "/v1/anime/schedule", desc: "jadwal rilis", kind: catRenderList, params: []catalogParam{catAnimeDayP, catAnimeSrcP}},
		catalogOp{name: "list", route: "/v1/anime/list", desc: "daftar anime", kind: catRenderList, params: []catalogParam{catAnimeModeP, catAnimeSrcP}},
		catalogOp{name: "detail", route: "/v1/anime/detail", desc: "detail + episode", kind: catRenderAnimeDetail, idOrURL: true, params: []catalogParam{catAnimeIDP, catAnimeURLP, catAnimeSrcP}},
		catalogOp{name: "episode", route: "/v1/anime/episode", desc: "mirror episode", kind: catRenderAnimeEpisode, required: []string{"id"}, params: []catalogParam{catAnimeIDP, catAnimeSrcP}},
		catalogOp{name: "batch", route: "/v1/anime/batch", desc: "kumpulan episode", kind: catRenderAnimeBatch, required: []string{"id"}, params: []catalogParam{catAnimeIDP, catAnimeSrcP}},
		catalogOp{name: "sources", route: "/v1/anime/sources", desc: "server video", kind: catRenderAnimeSources, params: []catalogParam{catAnimeSrvP, catAnimeTitleP, catAnimeEpP, catAnimeSrcP}},
		catalogOp{name: "trailer", route: "/v1/anime/trailer", desc: "trailer YouTube", kind: catRenderAnimeTrailer, textParam: "title", required: []string{"title"}, params: []catalogParam{catAnimeTitleP}},
	),
}

var catalogComicDomain = catalogDomain{
	command: "komik", aliases: []string{"apikomik"}, title: "Komik",
	detailTap: "detail", detailFlag: "source",
	detailOK: catalogSet(catalogComicSources[1:]...),
	ops: catalogOps(
		catalogOp{name: "search", route: "/v1/comic/search", desc: "cari judul", kind: catRenderList, textParam: "q", required: []string{"q"}, params: []catalogParam{catQParam, catComicSrcP}},
		catalogOp{name: "list", route: "/v1/comic/list", desc: "daftar komik", kind: catRenderList, params: []catalogParam{catComicModeP}},
		catalogOp{name: "detail", route: "/v1/comic/detail", desc: "detail + chapter", kind: catRenderComicDetail, idOrURL: true, params: []catalogParam{catComicIDP, catAnimeURLP, catComicSrcP}},
		catalogOp{name: "chapter", route: "/v1/comic/chapter", desc: "halaman chapter", kind: catRenderComicChapter, required: []string{"id", "chapter"}, params: []catalogParam{catComicChapterIDP, catComicChP}},
	),
}

var catalogMovieDomain = catalogDomain{
	command: "film", aliases: []string{"apifilm"}, title: "Film",
	detailTap: "detail", detailFlag: "source",
	detailOK: catalogSet("moviebox", "hurawatch"),
	ops: catalogOps(
		catalogOp{name: "search", route: "/v1/movie/search", desc: "cari judul", kind: catRenderList, textParam: "q", required: []string{"q"}, params: []catalogParam{catQParam, catMovieSrcP}},
		catalogOp{name: "list", route: "/v1/movie/list", desc: "daftar film", kind: catRenderList, params: []catalogParam{catMovieModeP}},
		catalogOp{name: "detail", route: "/v1/movie/detail", desc: "detail + episode", kind: catRenderMovieDetail, idOrURL: true, params: []catalogParam{catMovieIDP, catAnimeURLP, catMovieDetailSrcP}},
		catalogOp{name: "sources", route: "/v1/movie/sources", desc: "server video", kind: catRenderMovieSources, required: []string{"id"}, params: []catalogParam{catMovieSourceIDP, catMovieSeasonP, catMovieEpP}},
	),
}

var catalogDramaDomain = catalogDomain{
	command: "drama", aliases: []string{"apidrama"}, title: "Drama",
	detailTap: "detail", detailFlag: "platform",
	detailOK: catalogSet(catalogDramaPlats...),
	ops: catalogOps(
		catalogOp{name: "search", route: "/v1/drama/search", desc: "cari judul", kind: catRenderList, textParam: "q", required: []string{"q"}, params: []catalogParam{catQParam, catDramaPlatP}},
		catalogOp{name: "trending", route: "/v1/drama/trending", desc: "sedang tren", kind: catRenderList, params: []catalogParam{catDramaPlatP}},
		catalogOp{name: "latest", route: "/v1/drama/latest", desc: "terbaru", kind: catRenderList, params: []catalogParam{catDramaPlatP}},
		catalogOp{name: "recommended", route: "/v1/drama/recommended", desc: "rekomendasi", kind: catRenderList, params: []catalogParam{catDramaPlatP}},
		catalogOp{name: "detail", route: "/v1/drama/detail", desc: "detail + episode", kind: catRenderDramaDetail, idOrURL: true, params: []catalogParam{catDramaIDP, catAnimeURLP, catDramaPlatP}},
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
		desc := "katalog " + domain.command + " (" + strings.Join(catalogOpsNames(domain.ops), "/") + ")"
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
	lines := []string{"cara pake:"}
	for _, name := range catalogOpsNames(c.ops) {
		lines = append(lines, "  "+prefix+c.command+" "+name+" — "+c.ops[name].desc)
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
	mode := func(label, args string) RhinAPIChoice {
		return RhinAPIChoice{Title: label, Command: c.command, RawArgs: args}
	}
	var choices []RhinAPIChoice
	switch c.command {
	case "anime":
		choices = []RhinAPIChoice{
			mode("Rekomendasi", "list --mode recommended"),
			mode("Populer", "list --mode popular"), //nolint:misspell // Indonesian label
			mode("Sedang tayang", "list --mode ongoing"),
			mode("Film anime", "list --mode movie"),
			mode("Episode terbaru", "latest"),
			{Title: "Jadwal rilis", Jump: 3},
		}
	case "komik":
		choices = []RhinAPIChoice{
			mode("Terbaru", "list --mode latest"),
			mode("Populer", "list --mode popular"), //nolint:misspell // Indonesian label
			mode("Rekomendasi", "list --mode recommended"),
			mode("Home", "list --mode home"),
		}
	case "film":
		choices = []RhinAPIChoice{
			mode("Home", "list --mode home"),
			mode("Trending", "list --mode trending"),
			mode("Ranking", "list --mode ranking"),
			mode("Film", "list --mode movies"),
			mode("TV", "list --mode tv"),
			mode("Kdrama", "list --mode kdrama"),
			mode("Indo", "list --mode indo"),
			mode("Hollywood", "list --mode hollywood"),
		}
	case "drama":
		choices = []RhinAPIChoice{
			mode("Trending", "trending"),
			mode("Terbaru", "latest"),
			mode("Rekomendasi", "recommended"),
		}
	}
	choices = append(choices, RhinAPIChoice{Title: "Cari judul", Jump: 2})
	home := uiCard(c.title,
		"pilih mode di bawah, atau salin contoh pencarian ya:",
		uiCommand(searchExample),
		"_1 kredit tiap ambil data; pindah halaman gratis._",
	)
	search := uiCard("Cari "+c.title,
		"pilih salah satu: salin command di bawah terus ganti <judul> ya.",
		uiCommand(searchExample),
		"_tiap pencarian ngambil data baru (1 kredit)._",
	)
	pages := []RhinAPIPage{
		{Body: home, Choices: append([]RhinAPIChoice(nil), choices...)},
		{Body: search, Choices: []RhinAPIChoice{{Title: "Kembali", Jump: 1}}},
	}
	if c.command == "anime" {
		var days []RhinAPIChoice
		for _, day := range []string{"senin", "selasa", "rabu", "kamis", "jumat", "sabtu", "minggu"} {
			days = append(days, mode(resultCardLabel(day), "schedule --day "+day))
		}
		days = append(days, RhinAPIChoice{Title: "Kembali", Jump: 1})
		pages = append(pages, RhinAPIPage{
			Body:    uiCard("Jadwal Anime", "pilih hari rilis ya.", "_1 kredit tiap ambil data._"),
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
		(len(val) > 2048 || catalogSafeURL(val) == "") {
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
		return c.deliver(ctx, cc, deps, c.movieDetailPage(op, meta, req.flags, data))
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
}

type catalogPaginator struct {
	title    string
	header   []string
	segments []catalogSegment
	// ctas optionally attaches one validated external action to every page.
	ctas []interactive.CTA
	// maxBody optionally caps one page below the picker hard limit; long link
	// lists (e.g. comic chapter pages) use it to paginate instead of one dump.
	maxBody int
}

func (p catalogPaginator) pages() ([]RhinAPIPage, error) {
	if len(p.segments) == 0 {
		p.segments = []catalogSegment{{text: "- ga ada hasil"}}
	}
	limit := p.maxBody
	if limit <= 0 || limit > rhinapiPickMaxBody {
		limit = rhinapiPickMaxBody
	}
	body := func(rows []string) string { return uiCard(p.title, rows...) }
	var pages []RhinAPIPage
	rows := append([]string(nil), p.header...)
	choices := make([]RhinAPIChoice, 0, rhinapiPickMaxChoices)
	var cards []rhinapiCard
	flush := func() {
		page := RhinAPIPage{
			Body:    body(rows),
			Choices: append([]RhinAPIChoice(nil), choices...),
			CTAs:    append([]interactive.CTA(nil), p.ctas...),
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
	rows := []string{uiFact("Operasi", catalogOperationLabel(op.name))}
	// List pages keep their query context; detail pages render the real facts
	// in the body, so echoing --id/--title/--source here only duplicates them.
	if op.kind != catRenderList {
		return rows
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
		rows = append(rows, uiFact(catalogLabel(k), flags[k]))
	}
	return rows
}

func catalogOperationLabel(name string) string {
	labels := map[string]string{
		"search": "Cari", "latest": "Terbaru", "schedule": "Jadwal", "list": "Daftar",
		"detail": "Detail", "episode": "Episode", "batch": "Batch", "sources": "Sumber",
		"chapter": "Chapter", "trailer": "Trailer", "trending": "Trending",
		"recommended": "Rekomendasi",
	}
	if label, ok := labels[name]; ok {
		return label
	}
	return name
}

func catalogLabel(k string) string {
	labels := map[string]string{
		"q": "Cari", "title": "Judul", "id": "ID", "url": "URL", "source": "Sumber",
		"platform": "Platform", "mode": "Mode", "day": "Hari", "server": "Server",
		"episode": "Episode", "season": "Musim", "chapter": "Chapter", "fields": "Fields",
	}
	if v, ok := labels[k]; ok {
		return v
	}
	return k
}

// catalogFieldLabel maps provider field keys to Indonesian labels; raw
// snake_case keys never reach a user card.
func catalogFieldLabel(k string) string {
	labels := map[string]string{
		"source": "Sumber", "title": "Judul", "episode": "Episode", "posted_at": "Diterbitkan",
		"published_at": "Diterbitkan", "year": "Tahun", "rating": "Rating", "status": "Status",
		"type": "Jenis", "genres": "Genre", "total_episodes": "Total episode",
		"total_chapters": "Total chapter", "release_date": "Rilis", "aired": "Tayang",
		"duration": "Durasi", "studio": "Studio", "author": "Penulis", "artist": "Artis",
		"album": "Album", "score": "Skor", "synonyms": "Nama lain", "description": "Deskripsi",
		"license": "Lisensi", "poster": "Poster", "url": "Tautan", "youtube_id": "YouTube ID", "matched_title": "Judul cocok",
	}
	if v, ok := labels[strings.ToLower(strings.TrimSpace(k))]; ok {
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

func catalogAppendFields(p *catalogPaginator, f catalogFields) {
	if len(f) == 0 {
		return
	}
	keys := make([]string, 0, len(f))
	for k := range f {
		if catalogSecretKey(k) || catalogDuplicateFieldKeys[strings.ToLower(strings.TrimSpace(k))] {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := strings.TrimSpace(decodeProviderText(f[k].String()))
		if rhinapiPlaceholderValue(v) {
			continue
		}
		p.segments = append(p.segments, catalogSegment{text: "  " + uiFact(catalogFieldLabel(k), clampRunes(v, 300))})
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

func catalogSafeURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 {
		return ""
	}
	for _, r := range raw {
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
			return ""
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || download.ValidatePublicURL(raw) != nil {
		return ""
	}
	return raw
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
	return RhinAPIChoice{Title: clampRunes(label, rhinapiPickRowTitle), Command: c.command, RawArgs: raw}, true
}

func (c *catalogDomain) detailChoice(flags map[string]string, id, itemURL, title string) (RhinAPIChoice, bool) {
	value, param := "", "id"
	switch {
	case catalogSafeURL(itemURL) != "":
		value, param = itemURL, "url"
	case catalogSafeURL(id) != "":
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
	safe := catalogSafeURL(raw)
	if safe != "" {
		return catalogSegment{text: "  " + label + ": " + safe}, true
	}
	// Unsafe/long URL: keep it visible as plain text, never as a tap target.
	var clean strings.Builder
	for _, r := range raw {
		if r >= 0x20 && r != 0x7f {
			clean.WriteRune(r)
		}
	}
	return catalogSegment{text: "  " + label + ": " + clampRunes(clean.String(), 256) + " (tautannya belum tervalidasi)"}, true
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
	safe := catalogSafeURL(rawURL)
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

const catalogLinkNote = "_tautan eksternal; bot ga ngunduh atau muter otomatis._"

// --- renderers ---------------------------------------------------------

func (c *catalogDomain) listPage(op catalogOp, meta rhinapi.Meta, flags map[string]string, data catalogItemData) catalogPaginator {
	p := catalogPaginator{title: c.title, header: catalogHeader(op, meta, flags)}
	concrete := flags[c.detailFlag]
	for i, it := range data.Items {
		title := catalogFirstNonEmpty(catalogText(it.Title).String(), "(tanpa judul)")
		row := fmt.Sprintf("%d. %s", i+1, title)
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
			pretty := infoTitleCase(strings.ReplaceAll(typ, "_", " "))
			row += " · " + pretty
			facts = append(facts, uiFact("Tipe", pretty))
		}
		if rating := strings.TrimSpace(it.Rating.String()); rating != "" {
			row += " · Rating " + rating
			facts = append(facts, uiFact("Rating", rating))
		}
		if day := strings.TrimSpace(it.Day.String()); day != "" {
			row += " · " + day
			facts = append(facts, uiFact("Hari", day))
		}
		var choice *RhinAPIChoice
		if c.detailChoiceAllowed(concrete) {
			if ch, ok := c.detailChoice(flags, it.ID.String(), it.URL.String(), fmt.Sprintf("Detail #%d", i+1)); ok {
				choice = &ch
			}
		}
		var card *rhinapiCard
		if choice != nil {
			chunks := resultCardChunks(strings.Join(facts, "\n"))
			body := chunks[0]
			card = &rhinapiCard{Title: title, Body: body}
			if safe := catalogSafeURL(it.URL.String()); safe != "" {
				card.CTAURL = safe
				card.CTALabel = "Buka halaman"
			}
			if poster := catalogSafeURL(it.Poster.String()); poster != "" {
				card.MediaURLs = []string{poster}
			}
		}
		p.segments = append(p.segments, catalogSegment{text: row, choice: choice, card: card})
		if seg, ok := catalogLinkSegment("Tautan", it.URL.String()); ok {
			p.segments = append(p.segments, seg)
		}
		catalogAppendFields(&p, it.Fields)
	}
	return p
}

func (c *catalogDomain) animeDetailPage(op catalogOp, meta rhinapi.Meta, flags map[string]string, d catalogAnimeDetail) catalogPaginator {
	p := catalogPaginator{title: c.title, header: catalogHeader(op, meta, flags)}
	p.ctas = catalogCTAs(d.URL.String(), "Buka halaman")
	for _, fact := range [][2]string{
		{"Judul", d.Title.String()}, {"Judul Jepang", d.JapaneseTitle.String()},
		{"Status", d.Status.String()}, {"Rating", d.Rating.String()}, {"Tipe", d.Type.String()},
		{"Episode", d.EpisodeCount.String()}, {"Durasi", d.Duration.String()},
		{"Rilis", d.ReleaseDate.String()}, {"Studio", d.Studio.String()},
		{"Produser", d.Producer.String()}, {"Sinopsis", d.Synopsis.String()},
		{"Genre", strings.Join(plainTexts(d.Genres), ", ")},
	} {
		if fact[1] != "" {
			p.segments = append(p.segments, catalogSegment{text: uiFact(fact[0], fact[1])})
		}
	}
	concrete := flags["source"]
	if c.detailChoiceAllowed(concrete) && catalogSafeArg(d.ID.String()) {
		if ch, ok := c.rawChoice("batch", "Batch "+d.Title.String(), "--id "+d.ID.String()+c.detailSourceSuffix(concrete)); ok {
			p.segments = append(p.segments, catalogSegment{text: "- Buka batch episode", choice: &ch})
		}
	}
	for i, ep := range d.Episodes {
		row := fmt.Sprintf("%d. %s", i+1, catalogFirstNonEmpty(ep.Title.String(), "#"+ep.Number.String(), ep.ID.String()))
		if ep.Number.String() != "" {
			row += " · #" + ep.Number.String()
		}
		if ep.Date.String() != "" {
			row += " · " + ep.Date.String()
		}
		var choice *RhinAPIChoice
		if c.detailChoiceAllowed(concrete) && catalogSafeArg(ep.ID.String()) {
			if ch, ok := c.rawChoice("episode", catalogFirstNonEmpty(ep.Title.String(), ep.Number.String()), "--id "+ep.ID.String()+c.detailSourceSuffix(concrete)); ok {
				choice = &ch
			}
		}
		p.segments = append(p.segments, catalogSegment{text: row, choice: choice})
		if seg, ok := catalogLinkSegment("Tautan", ep.StreamURL.String()); ok {
			p.segments = append(p.segments, seg)
		}
		if seg, ok := catalogLinkSegment("Tautan", ep.DownloadURL.String()); ok {
			p.segments = append(p.segments, seg)
		}
	}
	catalogAppendFields(&p, d.Fields)
	p.segments = append(p.segments, catalogSegment{text: catalogLinkNote})
	return p
}

func (c *catalogDomain) animeEpisodePage(op catalogOp, meta rhinapi.Meta, flags map[string]string, d catalogAnimeEpisode) catalogPaginator {
	p := catalogPaginator{title: c.title, header: catalogHeader(op, meta, flags)}
	p.ctas = catalogCTAs(d.StreamURL.String(), "Buka episode")
	for _, fact := range [][2]string{
		{"Episode", d.Title.String()}, {"Anime", d.AnimeTitle.String()},
		{"ID anime", d.AnimeID.String()},
	} {
		if fact[1] != "" {
			p.segments = append(p.segments, catalogSegment{text: uiFact(fact[0], fact[1])})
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
	if prev := d.Prev.String(); prev != "" {
		p.segments = append(p.segments, catalogSegment{text: uiFact("Sebelumnya", prev)})
	}
	if next := d.Next.String(); next != "" {
		p.segments = append(p.segments, catalogSegment{text: uiFact("Berikutnya", next)})
	}
	catalogAppendFields(&p, d.Fields)
	p.segments = append(p.segments, catalogSegment{text: catalogLinkNote})
	return p
}

func (c *catalogDomain) animeBatchPage(op catalogOp, meta rhinapi.Meta, flags map[string]string, d catalogAnimeBatch) catalogPaginator {
	p := catalogPaginator{title: c.title, header: catalogHeader(op, meta, flags)}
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
	addFact("ID anime", d.AnimeID.String())
	addFact("ID", d.ID.String())
	if seg, ok := catalogLinkSegment("Anime", d.AnimeURL.String()); ok {
		p.segments = append(p.segments, seg)
	}
	for _, batch := range d.Downloads {
		label := catalogFirstNonEmpty(batch.Quality.String(), "batch")
		if batch.Size.String() != "" {
			label += " · " + batch.Size.String()
		}
		p.segments = append(p.segments, catalogSegment{text: "- " + label})
		for _, link := range batch.Links {
			linkLabel := catalogFirstNonEmpty(link.Provider.String(), "tautan")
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
	p := catalogPaginator{title: c.title, header: catalogHeader(op, meta, flags)}
	p.ctas = catalogMirrorCTA(d.Items, "Buka tautan")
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
	p := catalogPaginator{title: c.title, header: catalogHeader(op, meta, flags)}
	for _, fact := range [][2]string{{"Judul", d.Title.String()}, {"Cocok dengan", d.MatchedTitle.String()}, {"YouTube ID", d.YouTubeID.String()}} {
		if fact[1] != "" {
			p.segments = append(p.segments, catalogSegment{text: uiFact(fact[0], fact[1])})
		}
	}
	if seg, ok := catalogLinkSegment("YouTube", d.YouTubeURL.String()); ok {
		p.segments = append(p.segments, seg)
	}
	catalogAppendFields(&p, d.Fields)
	return p
}

func (c *catalogDomain) comicDetailPage(op catalogOp, meta rhinapi.Meta, flags map[string]string, d catalogComicDetail) catalogPaginator {
	p := catalogPaginator{title: c.title, header: catalogHeader(op, meta, flags)}
	p.ctas = catalogCTAs(d.URL.String(), "Buka halaman")
	for _, fact := range [][2]string{
		{"Judul", d.Title.String()}, {"Status", d.Status.String()}, {"Jenis", d.Type.String()},
		{"Genre", strings.Join(plainTexts(d.Genres), ", ")}, {"Sinopsis", d.Synopsis.String()},
		{"ID", d.ID.String()},
	} {
		if fact[1] != "" {
			p.segments = append(p.segments, catalogSegment{text: uiFact(fact[0], fact[1])})
		}
	}
	for i, ch := range catalogComicChapters(d) {
		number := catalogComicChapterNumber(ch)
		row := fmt.Sprintf("%d. %s", i+1, catalogFirstNonEmpty(ch.Title.String(), "Chapter "+number, ch.ID.String()))
		if number != "" {
			row += " · #" + number
		}
		var choice *RhinAPIChoice
		if catalogPathSegment(d.ID.String(), 128) && catalogPathSegment(number, 32) {
			if tapped, ok := c.rawChoice("chapter", catalogFirstNonEmpty(ch.Title.String(), number), "--id "+d.ID.String()+" --chapter "+number); ok {
				choice = &tapped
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
	p := catalogPaginator{title: c.title, header: catalogHeader(op, meta, flags)}
	if len(d.Pages) > 0 {
		p.ctas = catalogCTAs(d.Pages[0].String(), "Buka halaman")
	}
	if len(d.Pages) > 20 {
		// Long chapter link lists paginate instead of dumping dozens of URLs
		// into one WhatsApp bubble.
		p.maxBody = 2000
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
	addFact("Chapter", d.Chapter.String())
	addFact("ID", d.ID.String())
	addFact("Komik", d.ComicSlug.String())
	for i, page := range d.Pages {
		label := fmt.Sprintf("Halaman %d", i+1)
		if seg, ok := catalogLinkSegment(label, page.String()); ok {
			p.segments = append(p.segments, seg)
			continue
		}
		// Keep a trace of every page even when the upstream URL is unsafe.
		p.segments = append(p.segments, catalogSegment{text: "  " + label + ": tautannya ga aman"})
	}
	if prev := d.Prev.String(); prev != "" {
		p.segments = append(p.segments, catalogSegment{text: uiFact("Sebelumnya", prev)})
	}
	if next := d.Next.String(); next != "" {
		p.segments = append(p.segments, catalogSegment{text: uiFact("Berikutnya", next)})
	}
	catalogAppendFields(&p, d.Fields)
	return p
}

func (c *catalogDomain) movieDetailPage(op catalogOp, meta rhinapi.Meta, flags map[string]string, d catalogMovieDetail) catalogPaginator {
	p := catalogPaginator{title: c.title, header: catalogHeader(op, meta, flags)}
	p.ctas = catalogCTAs(d.URL.String(), "Buka halaman")
	for _, fact := range [][2]string{
		{"Judul", d.Title.String()}, {"Status", d.Status.String()}, {"Rating", d.Rating.String()},
		{"Rilis", d.ReleaseDate.String()}, {"Genre", strings.Join(plainTexts(d.Genres), ", ")},
		{"Sinopsis", d.Synopsis.String()}, {"ID", d.ID.String()},
	} {
		if fact[1] != "" {
			p.segments = append(p.segments, catalogSegment{text: uiFact(fact[0], fact[1])})
		}
	}
	if catalogSafeArg(d.ID.String()) && len(d.ID.String()) <= 64 {
		if ch, ok := c.rawChoice("sources", "Server "+d.Title.String(), "--id "+d.ID.String()); ok {
			p.segments = append(p.segments, catalogSegment{text: "- Lihat server video", choice: &ch})
		}
	}
	for i, ep := range d.Episodes {
		row := fmt.Sprintf("%d. %s", i+1, catalogFirstNonEmpty(ep.Title.String(), "#"+ep.Number.String(), ep.ID.String()))
		if ep.Number.String() != "" {
			row += " · #" + ep.Number.String()
		}
		if ep.Date.String() != "" {
			row += " · " + ep.Date.String()
		}
		p.segments = append(p.segments, catalogSegment{text: row})
		if seg, ok := catalogLinkSegment("Tautan", ep.StreamURL.String()); ok {
			p.segments = append(p.segments, seg)
		}
		if seg, ok := catalogLinkSegment("Tautan", ep.DownloadURL.String()); ok {
			p.segments = append(p.segments, seg)
		}
	}
	p.segments = append(p.segments, catalogSegment{text: catalogLinkNote})
	return p
}

func (c *catalogDomain) movieSourcesPage(op catalogOp, meta rhinapi.Meta, flags map[string]string, d catalogMovieSources) catalogPaginator {
	p := catalogPaginator{title: c.title, header: catalogHeader(op, meta, flags)}
	p.ctas = catalogMirrorCTA(d.Items, "Buka tautan")
	for _, fact := range [][2]string{
		{"ID", d.ID.String()}, {"Jenis", d.MediaType.String()},
		{"Musim", d.Season.String()}, {"Episode", d.Episode.String()},
	} {
		if fact[1] != "" {
			p.segments = append(p.segments, catalogSegment{text: uiFact(fact[0], fact[1])})
		}
	}
	p.segments = append(p.segments, catalogMirrorSegments(d.Items)...)
	catalogAppendFields(&p, d.Fields)
	p.segments = append(p.segments, catalogSegment{text: catalogLinkNote})
	return p
}

func (c *catalogDomain) dramaDetailPage(op catalogOp, meta rhinapi.Meta, flags map[string]string, d catalogDramaDetail) catalogPaginator {
	p := catalogPaginator{title: c.title, header: catalogHeader(op, meta, flags)}
	p.ctas = catalogCTAs(d.URL.String(), "Buka halaman")
	for _, fact := range [][2]string{
		{"Judul", d.Title.String()},
		{"Genre", strings.Join(plainTexts(d.Genres), ", ")},
		{"Sinopsis", d.Synopsis.String()}, {"ID", d.ID.String()},
	} {
		if fact[1] != "" {
			p.segments = append(p.segments, catalogSegment{text: uiFact(fact[0], fact[1])})
		}
	}
	for i, ep := range d.Episodes {
		row := fmt.Sprintf("%d. %s", i+1, catalogFirstNonEmpty(ep.Title.String(), "#"+ep.Number.String(), ep.ID.String()))
		if ep.Number.String() != "" {
			row += " · #" + ep.Number.String()
		}
		if ep.Date.String() != "" {
			row += " · " + ep.Date.String()
		}
		p.segments = append(p.segments, catalogSegment{text: row})
	}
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
