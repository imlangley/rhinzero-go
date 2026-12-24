package commands

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

// Fixtures below preserve the exact real payload keys/types recorded by the
// 2026-12-17 read-only RhinAPI probes; personal values are replaced with
// synthetic placeholders and the service's "by rhinzu" empty-slot placeholder
// is kept where the live service emits it.

func TestRhinAPIStalkSplitCommandsAndRealProfileShapes(t *testing.T) {
	reg := dispatch.NewRegistry()
	deps := &Deps{RhinAPIPicker: NewRhinAPIPicker(&Deps{})}
	var gotQuery url.Values
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotQuery = r.URL.Query()
		if gotQuery.Get("platform") == "freefire" {
			return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"platform":"freefire","username":"123456789","name":"Player Dua","bio":"by rhinzu","level":"5","region":"BR","server":"Brazil (BR)"},"meta":{"provider":"vamx"}}`), nil
		}
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"platform":"mlbb","username":"34032190","name":"Player Satu","bio":"by rhinzu","server":"2048","region":"ID"},"meta":{"provider":"prexzy"}}`), nil
	}))
	if err := RegisterRhinAPIResearchCommands(reg, deps); err != nil {
		t.Fatal(err)
	}
	router := reg.Freeze()
	invoke := func(command string, args ...string) (*pickerTestMessenger, error) {
		t.Helper()
		route, ok := router.Lookup(command)
		if !ok {
			t.Fatalf("route %q missing", command)
		}
		reply := &pickerTestMessenger{}
		env := pickerEnvelope("chat@s.whatsapp.net", "sender@s.whatsapp.net")
		env.Command, env.Args, env.RawArgs = command, args, strings.Join(args, " ")
		cc := &dispatch.CommandContext{Envelope: env, Reply: reply}
		return reply, route.Spec.Handler(context.Background(), cc)
	}
	for _, target := range rhinapiStalkTargets {
		if route, ok := router.Lookup(target.command); !ok || route.Spec.Name != target.command || route.Spec.Hidden {
			t.Fatalf("stalk command %q registration = %+v ok=%v", target.command, route, ok)
		} else if got := strings.Join(route.Spec.Usage, "\n"); got != rhinapiStalkUsage("{c}", target) {
			t.Fatalf("stalk command %q tutorial = %q, want handler-owned syntax", target.command, got)
		}
	}
	if route, ok := router.Lookup("stalk"); !ok || !route.Spec.Hidden {
		t.Fatalf("legacy stalk must stay registered and hidden: %+v ok=%v", route, ok)
	}

	// No-arg per-platform command gives its exact format and makes no request.
	gotQuery = nil
	if _, err := invoke("cekmlbb"); err == nil || !strings.Contains(err.Error(), ".cekmlbb <id> <server>") {
		t.Fatalf("cekmlbb missing args err = %v", err)
	}
	if gotQuery != nil {
		t.Fatal("no-arg cekmlbb called API")
	}
	// Social command rejects a stray zone instead of sending it.
	if _, err := invoke("cekgithub", "golang", "2048"); err == nil {
		t.Fatal("social cek command accepted zone")
	}
	if gotQuery != nil {
		t.Fatal("social zone rejection called API")
	}

	reply, err := invoke("cekmlbb", "34032190", "2048")
	if err != nil {
		t.Fatalf("cekmlbb: %v", err)
	}
	if gotQuery.Get("platform") != "mlbb" || gotQuery.Get("username") != "34032190" || gotQuery.Get("zone") != "2048" {
		t.Fatalf("stalkmlbb query = %v", gotQuery)
	}
	joined := strings.Join(reply.replies, "\n")
	if !strings.Contains(joined, "Player Satu") || !strings.Contains(joined, "*Server*: 2048") || strings.Contains(joined, "by rhinzu") {
		t.Fatalf("stalkmlbb reply = %q", joined)
	}

	// Legacy hidden `.stalk <platform> <username> [zone]` still works.
	if _, err := invoke("stalk", "mlbb", "34032190", "2048"); err != nil {
		t.Fatalf("legacy stalk: %v", err)
	}
	if gotQuery.Get("platform") != "mlbb" || gotQuery.Get("zone") != "2048" {
		t.Fatalf("legacy stalk query = %v", gotQuery)
	}

	// Game platform with optional zone works without zone and renders both
	// provider region and server fields (real vamx shape).
	reply, err = invoke("cekfreefire", "123456789")
	if err != nil {
		t.Fatalf("cekfreefire: %v", err)
	}
	if gotQuery.Get("platform") != "freefire" || gotQuery.Has("zone") {
		t.Fatalf("stalkfreefire query = %v", gotQuery)
	}
	joined = strings.Join(reply.replies, "\n")
	if !strings.Contains(joined, "Brazil (BR)") || !strings.Contains(joined, "BR") || strings.Contains(joined, "by rhinzu") {
		t.Fatalf("stalkfreefire reply = %q", joined)
	}
}

func TestRhinAPIGameDataRealShapesAndValidation(t *testing.T) {
	t.Run("mlbb build real fields", func(t *testing.T) {
		body := `{"data":{"mode":"build","items":[{"title":"Sun","rating":"5.46","day":"counter_heroes","fields":{"score":"5.46"}}]},"meta":{"request_id":"req","provider":"jere","attempts":1}}`
		deps, msgr := gameDataDeps(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			return rhinAPIJSONResponse(r, http.StatusOK, body), nil
		}))
		g := &rhinAPIGameData{deps: deps}
		if err := g.mlbbCmd()(context.Background(), gameDataCC("build layla", msgr)); err != nil {
			t.Fatalf("handler: %v", err)
		}
		got := msgr.replies[0]
		for _, want := range []string{"Sun", "*Peringkat*: 5,46", "*Grup*: counter_heroes"} {
			if !strings.Contains(got, want) {
				t.Errorf("build reply missing %q: %s", want, got)
			}
		}
		if strings.Contains(got, "jere") {
			t.Errorf("build reply leaked provider attribution: %s", got)
		}
	})
	t.Run("mlbb tier real fields", func(t *testing.T) {
		body := `{"data":{"mode":"tier","items":[{"title":"Sun","rating":"976.73","fields":{"ban_rate":"52.49","score":"976.73"}}]},"meta":{"request_id":"req","provider":"jere","attempts":1}}`
		deps, msgr := gameDataDeps(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			return rhinAPIJSONResponse(r, http.StatusOK, body), nil
		}))
		g := &rhinAPIGameData{deps: deps}
		if err := g.mlbbCmd()(context.Background(), gameDataCC("tier", msgr)); err != nil {
			t.Fatalf("handler: %v", err)
		}
		got := msgr.replies[0]
		for _, want := range []string{"*Tingkat pemblokiran*: 52,5%", "*Peringkat*: 976,73"} {
			if !strings.Contains(got, want) {
				t.Errorf("tier reply missing %q: %s", want, got)
			}
		}
	})
	t.Run("game catalog source field names", func(t *testing.T) {
		cases := []struct {
			source, body string
			wants        []string
		}{
			{"pokemon", `{"data":{"source":"pokemon","items":[{"id":"25","title":"pikachu","type":"electric","fields":{"abilities":"static","base_experience":"112","height":"4","types":"electric","weight":"60"}}]},"meta":{"request_id":"req","provider":"pokeapi","attempts":1}}`, []string{"*Kemampuan*: static", "*Pengalaman dasar*: 112", "*Tipe*: electric"}},
			{"dragonball", `{"data":{"source":"dragonball","items":[{"id":"1","title":"Goku","type":"Saiyan","fields":{"affiliation":"Z Fighter","gender":"Male","ki":"60.000.000","maxki":"90 Sextillion","race":"Saiyan"}}]},"meta":{"request_id":"req","provider":"dragonball","attempts":1}}`, []string{"*Afiliasi*: Z Fighter", "*Gender*: Male", "*Ki*: 60.000.000", "*Ki maksimum*: 90 Sextillion", "*Ras*: Saiyan"}},
			{"giveaway", `{"data":{"source":"giveaway","items":[{"id":"3887","title":"Giveaway","fields":{"end_date":"2026-12-25","platforms":"PC","status":"Active","type":"Game","worth":"$29.99"}}]},"meta":{"request_id":"req","provider":"gamerpower","attempts":1}}`, []string{"*Berakhir*: 25 Desember 2026", "*Platform*: PC", "*Nilai*: $29.99"}},
			{"free-game", `{"data":{"source":"free-game","items":[{"id":"540","title":"Overwatch","fields":{"developer":"Blizzard Entertainment","genre":"Shooter","platform":"PC (Windows)","publisher":"Activision Blizzard","release_date":"2022-10-04"}}]},"meta":{"request_id":"req","provider":"freetogame","attempts":1}}`, []string{"*Pengembang*: Blizzard Entertainment", "*Genre*: Shooter", "*Rilis*: 4 Oktober 2022"}},
		}
		for _, tc := range cases {
			t.Run(tc.source, func(t *testing.T) {
				deps, msgr := gameDataDeps(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					return rhinAPIJSONResponse(r, http.StatusOK, tc.body), nil
				}))
				g := &rhinAPIGameData{deps: deps}
				raw := tc.source
				if tc.source == "pokemon" || tc.source == "dragonball" {
					raw += " pika"
				}
				if err := g.gameCatalogCmd()(context.Background(), gameDataCC(raw, msgr)); err != nil {
					t.Fatalf("handler: %v", err)
				}
				got := msgr.replies[0]
				for _, want := range tc.wants {
					if !strings.Contains(got, want) {
						t.Errorf("reply missing %q: %s", want, got)
					}
				}
			})
		}
	})
	t.Run("validation mirrors gateway before fetch", func(t *testing.T) {
		for _, tc := range []struct {
			name, raw string
			mlbb      bool
		}{
			{"build without hero", "build", true},
			{"counter without hero", "counter", true},
			{"synergy without hero", "synergy", true},
			{"q on giveaway", "giveaway --q promo", false},
			{"q on free-game", "free-game --q rpg", false},
			{"platform on pokemon", "pokemon --platform pc", false},
			{"platform on dragonball", "dragonball goku --platform pc", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				calls := 0
				deps, msgr := gameDataDeps(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					calls++
					return rhinAPIJSONResponse(r, http.StatusOK, rhinAPIGameFixture), nil
				}))
				g := &rhinAPIGameData{deps: deps}
				var err error
				if tc.mlbb {
					err = g.mlbbCmd()(context.Background(), gameDataCC(tc.raw, msgr))
				} else {
					err = g.gameCatalogCmd()(context.Background(), gameDataCC(tc.raw, msgr))
				}
				var usage *dispatch.UsageError
				if !errors.As(err, &usage) {
					t.Fatalf("err = %v, want UsageError", err)
				}
				if calls != 0 {
					t.Fatalf("calls = %d, want 0", calls)
				}
			})
		}
	})
}

func TestRhinAPIInfoRealShapesAndValidation(t *testing.T) {
	newInfo := func(body string, calls *int) *dispatch.Router {
		deps := &Deps{RhinAPIPicker: NewRhinAPIPicker(&Deps{})}
		deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if calls != nil {
				*calls++
			}
			return rhinAPIJSONResponse(r, http.StatusOK, body), nil
		}))
		return infoTestRouter(t, deps)
	}
	cases := []struct {
		name, body string
		args       []string
		wants      []string
	}{
		{"quran", `{"data":{"mode":"surah","title":"Al-Fatihah","translation":"Pembukaan","items":[{"number":"1","text":"Bismillah","translation":"Dengan nama Allah"}]}}`, []string{"surah", "1"}, []string{"Al-Fatihah", "Pembukaan", "Dengan nama Allah"}},
		{"islami", `{"data":{"type":"doa","title":"Doa Keseharian","items":[{"id":"doa-1","title":"Doa Bangun Tidur"}]}}`, []string{"doa"}, []string{"Daftar Doa", "Doa Bangun Tidur"}},
		{"primbon", `{"data":{"title":"zodiak","type":"zodiak","fields":{"zodiak":"Ramalan Capricorn sintetis"}}}`, []string{"--type", "zodiak", "--date", "1990-01-01"}, []string{"Ramalan Capricorn sintetis"}},
		{"berita", `{"data":{"source":"tribunnews","items":[{"title":"Judul Berita","published_at":"2026-12-17 23:18:33"}]}}`, []string{"tribunnews"}, []string{"Judul Berita", "17 Desember 2026 · 23.18"}},
		{"lokasi", `{"data":{"mode":"country","items":[{"title":"Malaysia","day":"neighbors"}]}}`, []string{"country", "Malaysia"}, []string{"*Negara tetangga*: Malaysia"}},
		{"random", `{"data":{"source":"meal","title":"Banana den Forno","text":"Resep sederhana","url":"https://93.184.216.34/meal","fields":{"strcategory":"Dessert"}}}`, []string{"meal"}, []string{"Banana den Forno", "Resep sederhana", "https://93.184.216.34/meal", "*Kategori*: Dessert"}},
		{"random", `{"data":{"title":"Kimetsu","artist":"Sabito","text":"Kutipan","source":"anime-quote"}}`, []string{"anime-quote"}, []string{"Kimetsu", "*Artis*: Sabito", "Kutipan"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			router := newInfo(tc.body, &calls)
			reply := &pickerTestMessenger{}
			if err := infoTestCall(t, context.Background(), router, tc.name, tc.args, reply, false); err != nil {
				t.Fatalf("handler: %v", err)
			}
			reply.result(t, tc.wants)
			if calls != 1 {
				t.Fatalf("calls = %d, want 1", calls)
			}
		})
	}
	validations := []struct {
		name string
		args []string
	}{
		{"cuaca", []string{"--q", "Jakarta", "--adm4", "31.71.01.1001"}},
		{"cuaca", []string{"Yogyakarta", "--q", "Jakarta"}},
		{"cuaca", []string{"31.71.01.1001", "Jakarta"}},
		{"krl", []string{"--from", "A"}},
		{"shalat", []string{"--mode", "cities", "--city", "Jakarta"}},
		{"quran", []string{"--mode", "surah"}},
		{"quran", []string{"--mode", "search"}},
		{"hadis", []string{"--mode", "hadith"}},
		{"primbon", []string{"--type", "zodiak"}},
		{"random", []string{"cat", "2"}},
		{"random", []string{"cat", "--tags", "cute"}},
	}
	for _, tc := range validations {
		t.Run("invalid "+tc.name, func(t *testing.T) {
			calls := 0
			router := newInfo(`{"data":{"items":[]}}`, &calls)
			err := infoTestCall(t, context.Background(), router, tc.name, tc.args, &pickerTestMessenger{}, false)
			var usage *dispatch.UsageError
			if !errors.As(err, &usage) {
				t.Fatalf("err = %v, want UsageError", err)
			}
			if calls != 0 {
				t.Fatalf("calls = %d, want 0", calls)
			}
		})
	}
}

func TestRhinAPICatalogRealShapesAndValidation(t *testing.T) {
	raw := `{"id":"i-may-be-a-sickly-mom","title":"Judul Komik","poster":"https://93.184.216.34/p.jpg","synopsis":"Sinopsis","genres":["Fantasy","Romance"],"type":"Manhwa","episodes":[{"id":"i-may-be-a-sickly-mom-chapter-54","title":"Chapter 54"},{"id":"i-may-be-a-sickly-mom-chapter-53","title":"Chapter 53"}]}`
	var d catalogComicDetail
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatal(err)
	}
	p := catalogComicDomain.comicDetailPage(catalogComicDomain.ops["detail"], rhinapi.Meta{Provider: "synthetic"}, nil, d)
	var body strings.Builder
	var chapterChoice *RhinAPIChoice
	var titles []string
	for _, seg := range p.segments {
		body.WriteString(seg.text)
		body.WriteString("\n")
		if seg.choice != nil && chapterChoice == nil {
			chapterChoice = seg.choice
		}
		if seg.choice != nil {
			titles = append(titles, seg.choice.Title)
		}
	}
	if strings.Join(titles, "|") != "Chapter 54|Chapter 53" || strings.Contains(body.String(), "Chapter 5") {
		t.Fatalf("chapter labels must be present only in ordered rows: %q", titles)
	}
	for _, want := range []string{"Judul Komik", "*Jenis*: Manhwa", "Fantasy, Romance"} {
		if !strings.Contains(body.String(), want) {
			t.Errorf("comic detail missing %q: %s", want, body.String())
		}
	}
	if chapterChoice == nil || chapterChoice.Command != "komik" || !strings.Contains(chapterChoice.RawArgs, "--chapter 54") {
		t.Fatalf("chapter tap = %+v, want .komik --chapter 54", chapterChoice)
	}

	// Movie/drama detail fields present in live payloads are rendered.
	movie := catalogMovieDetail{Title: catalogText("Film"), Rating: catalogText("6.813"), ReleaseDate: catalogText("2026-12-16")}
	mp := catalogMovieDomain.movieDetailPage(".film ", catalogMovieDomain.ops["detail"], rhinapi.Meta{Provider: "synthetic"}, nil, movie)
	var movieBody strings.Builder
	for _, seg := range mp.segments {
		movieBody.WriteString(seg.text)
		movieBody.WriteString("\n")
	}
	for _, want := range []string{"*Rating*: 6,813", "*Rilis*: 16 Desember 2026"} {
		if !strings.Contains(movieBody.String(), want) {
			t.Errorf("movie detail missing %q: %s", want, movieBody.String())
		}
	}
	drama := catalogDramaDetail{Title: catalogText("Drama"), Platform: catalogText("dramabox"), Genres: []catalogText{"Mafia", "Cinta"}}
	dp := catalogDramaDomain.dramaDetailPage(catalogDramaDomain.ops["detail"], rhinapi.Meta{Provider: "synthetic"}, nil, drama)
	var dramaBody strings.Builder
	for _, seg := range dp.segments {
		dramaBody.WriteString(seg.text)
		dramaBody.WriteString("\n")
	}
	if !strings.Contains(dramaBody.String(), "Mafia, Cinta") {
		t.Errorf("drama detail missing genres: %s", dramaBody.String())
	}

	// Detail buttons work without an explicit source (auto provider), matching
	// the live no-source detail calls that succeeded.
	page := catalogAnimeDomain.listPage(catalogAnimeDomain.ops["search"], rhinapi.Meta{Provider: "synthetic"}, nil, catalogItemData{Items: []catalogItem{{ID: catalogText("1piece-sub-indo"), Title: catalogText("One Piece")}}})
	hasChoice := false
	for _, seg := range page.segments {
		if seg.choice != nil {
			hasChoice = true
			if seg.choice.Detail == nil || len(seg.choice.Detail.Choices) != 1 || seg.choice.Command != "" {
				t.Fatal("missing cached entry with one distinct action")
			}
			action := seg.choice.Detail.Choices[0]
			if action.Command != "anime" || !strings.Contains(action.RawArgs, "--id 1piece-sub-indo") || strings.Contains(action.RawArgs, "--source") {
				t.Fatalf("auto detail choice = %+v", action)
			}
		}
	}
	if !hasChoice {
		t.Fatal("anime list has no detail choice without --source")
	}

	parseCases := []struct {
		name   string
		op     catalogOp
		tokens []string
		wantOK bool
	}{
		{"detail both id url", catalogAnimeDomain.ops["detail"], []string{"--id", "x", "--url", "https://93.184.216.34/a"}, false},
		{"detail id", catalogAnimeDomain.ops["detail"], []string{"--id", "x"}, true},
		{"sources title only", catalogAnimeDomain.ops["sources"], []string{"--title", "X"}, false},
		{"sources title episode", catalogAnimeDomain.ops["sources"], []string{"--title", "X", "--episode", "1"}, true},
		{"sources server", catalogAnimeDomain.ops["sources"], []string{"--server", "moedesu"}, true},
		{"movie sources season only", catalogMovieDomain.ops["sources"], []string{"--id", "123", "--season", "1"}, false},
		{"movie sources season episode", catalogMovieDomain.ops["sources"], []string{"--id", "123", "--season", "1", "--episode", "2"}, true},
	}
	for _, tc := range parseCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseCatalogArgs(".", tc.op, tc.tokens)
			if (err == nil) != tc.wantOK {
				t.Fatalf("parseCatalogArgs(%v) err=%v wantOK=%v", tc.tokens, err, tc.wantOK)
			}
			if !tc.wantOK {
				var usage *dispatch.UsageError
				if !errors.As(err, &usage) {
					t.Fatalf("err = %v, want UsageError", err)
				}
			}
		})
	}
}

func TestCatalogUsageMetadataIncludesRequiredArguments(t *testing.T) {
	for _, tc := range []struct {
		domain *catalogDomain
		want   string
	}{
		{&catalogAnimeDomain, "{c}anime search <q>"},
		{&catalogAnimeDomain, "{c}anime episode --id <id>"},
		{&catalogAnimeDomain, "{c}anime sources --title <title> --episode <episode>"},
		{&catalogComicDomain, "{c}komik chapter --id <id> --chapter <chapter>"},
		{&catalogMovieDomain, "{c}film detail --id <id>"},
	} {
		if lines := strings.Join(catalogUsageLines(tc.domain), "\n"); !strings.Contains(lines, tc.want) {
			t.Errorf("catalog usage missing required syntax %q:\n%s", tc.want, lines)
		}
	}
}

func TestRhinAPICatalogOpCounting(t *testing.T) {
	// Guard against silently changing the catalog op inventory when renaming
	// commands; each domain must keep exactly its registered operations.
	if got := len(catalogAnimeDomain.ops); got != 9 {
		t.Fatalf("anime ops = %d, want 9", got)
	}
	if got := len(catalogComicDomain.ops); got != 4 {
		t.Fatalf("comic ops = %d, want 4", got)
	}
	if got := len(catalogMovieDomain.ops); got != 4 {
		t.Fatalf("movie ops = %d, want 4", got)
	}
	if got := len(catalogDramaDomain.ops); got != 5 {
		t.Fatalf("drama ops = %d, want 5", got)
	}
}
