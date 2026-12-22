// rhinapi_perf_test.go — baseline, bot-side benchmarks for the RhinAPI
// command families integrated in b169898. Every row runs the *registered*
// route handler through a frozen dispatch router with an in-memory fake
// gateway transport and bounded fake senders; no WA, network, credits,
// secrets or services are involved.
//
// Run with: go test ./internal/commands -run '^$' -bench BenchmarkRhinAPIPerfCommands -benchmem
// No environment flag is required. The fake gateway answers every request
// locally, so the benchmark is safe to run by default.
//
// The measured boundary is the command handler plus router lookup, argument
// parse, request construction, JSON decode, picker rendering and reply
// formatting. Dispatcher guards/credit finalization are NOT exercised (the
// handler is called directly); these are deliberately out of scope here.
package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// ---------------------------------------------------------------------------
// Canonical, tiny, synthetic fixtures (copied from the focused offline tests).
// These are static strings; no provider output, credentials or user data.
// ---------------------------------------------------------------------------

const (
	perfInfoBody   = `{"data":{"items":[{"title":"Hasil","text":"Isi","name":"Nama","description":"Deskripsi"}]}}`
	perfImageBody  = `{"data":{"items":[{"title":"Hasil","url":"https://images.invalid/a.jpg"}],"has_more":false}}`
	perfImageSafe  = `{"data":{"items":[{"title":"Hasil","url":"https://images.invalid/a.jpg","fields":{"rating":"s"}}],"has_more":false}}`
	perfStalkBody  = `{"data":{"platform":"github","username":"user","verified":"no","followers":3},"meta":{"provider":"synthetic"}}`
	perfCariBody   = `{"data":{"source":"synthetic","items":[{"title":"Hasil","url":"https://example.invalid/a","fields":{"license":"CC-BY"}}]}}`
	perfVideoBody  = `{"data":{"source":"youtube","items":[{"title":"Hasil","url":"https://example.invalid/v"}]}}`
	perfKBBIBody   = `{"data":{"title":"Kata","definitions":["Arti"],"source":"KBBI"}}`
	perfQuizBodyFm = `{"data":{"type":%q,"question":"2+2?","answers":["empat"]}}`
)

// perfRhinAPIRoundTripper is an in-memory http.RoundTripper. It never touches
// the network and never reads credentials or config.
type perfRhinAPIRoundTripper func(*http.Request) (*http.Response, error)

func (f perfRhinAPIRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

// perfRhinAPIResponse picks a canonical body from the request path. An
// explicit override is used for variants whose provider payload differs
// (e.g. yande/konachan require an explicit safe rating).
func perfRhinAPIResponse(r *http.Request, png []byte, override string) *http.Response {
	if override != "" {
		return rhinAPIJSONResponse(r, http.StatusOK, override)
	}
	switch path := r.URL.Path; {
	case path == "/v1/tools/qr":
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"image/png"}},
			Body:       io.NopCloser(bytes.NewReader(png)),
			Request:    r,
		}
	case path == "/v1/games/quiz":
		typ := r.URL.Query().Get("type")
		if typ == "" {
			typ = "asahotak"
		}
		return rhinAPIJSONResponse(r, http.StatusOK, fmt.Sprintf(perfQuizBodyFm, typ))
	case path == "/v1/search/image":
		return rhinAPIJSONResponse(r, http.StatusOK, perfImageBody)
	case path == "/v1/profile/public":
		return rhinAPIJSONResponse(r, http.StatusOK, perfStalkBody)
	case path == "/v1/search/catalog":
		return rhinAPIJSONResponse(r, http.StatusOK, perfCariBody)
	case path == "/v1/search/video":
		return rhinAPIJSONResponse(r, http.StatusOK, perfVideoBody)
	case path == "/v1/search/dictionary":
		return rhinAPIJSONResponse(r, http.StatusOK, perfKBBIBody)
	case strings.HasPrefix(path, "/v1/anime"), strings.HasPrefix(path, "/v1/comic"),
		strings.HasPrefix(path, "/v1/movie"), strings.HasPrefix(path, "/v1/drama"):
		return rhinAPIJSONResponse(r, http.StatusOK,
			`{"ok":true,"meta":{"provider":"unit-test","request_id":"req-cat"},"data":`+catFixture+`}`)
	case strings.HasPrefix(path, "/v1/games"):
		return rhinAPIJSONResponse(r, http.StatusOK, rhinAPIGameFixture)
	default: // every /v1/info/* and tools route decodes into rhinapiInfoData.
		return rhinAPIJSONResponse(r, http.StatusOK, perfInfoBody)
	}
}

// perfSink adapts the bounded benchSink to InteractiveSender by reusing its
// single Send slot; no append log, so repeated iterations cannot grow RAM.
type perfSink struct {
	*benchSink
}

func (s *perfSink) SendInteractive(ctx context.Context, chat string, msg *waE2E.Message) error {
	return s.Send(ctx, chat, msg)
}

// ---------------------------------------------------------------------------
// Harness: reuse the repo's bounded local benchmark fixture/sink so the fake
// messenger never grows across iterations.
// ---------------------------------------------------------------------------

type perfRhinAPIHarness struct {
	deps        *Deps
	mainRouter  *dispatch.Router
	quizRouter  *dispatch.Router
	imageRouter *dispatch.Router
	quiz        *rhinapiQuiz
	search      *fakeSearchClient
	sink        *benchSink
	calls       int
	respBody    string
}

func newPerfRhinAPIHarness(b *testing.B) *perfRhinAPIHarness {
	b.Helper()
	fx := newLocalBenchFixture(b)
	png := localTinyPNG(b)
	sink := &benchSink{}
	psink := &perfSink{benchSink: sink}
	fx.deps.InteractiveSender = psink
	fx.deps.Media = sink

	h := &perfRhinAPIHarness{deps: fx.deps, sink: sink}
	client, err := rhinapi.New("https://rhinapi.invalid", "unit-test-key", &http.Client{
		Transport: perfRhinAPIRoundTripper(func(r *http.Request) (*http.Response, error) {
			h.calls++
			return perfRhinAPIResponse(r, png, h.respBody), nil
		}),
	})
	if err != nil {
		b.Fatalf("rhinapi.New: %v", err)
	}
	fx.deps.RhinAPI = client
	h.mainRouter = fx.router

	// Quiz gets its own router so the round store can be cleared between
	// iterations (a real adapter would keep one store for the process).
	reg := dispatch.NewRegistry()
	q := newRhinAPIQuiz(fx.deps)
	if err := q.register(reg); err != nil {
		b.Fatalf("quiz.register: %v", err)
	}
	h.quiz, h.quizRouter = q, reg.Freeze()

	// The four new image sources are wired through the real registration path
	// with a fake SearchClient; images are served from RAM.
	imgReg := dispatch.NewRegistry()
	sc := &fakeSearchClient{
		results:         []search.Result{{URL: "https://images.invalid/a.jpg", Title: "Hasil"}},
		imageBytes:      png,
		imageBytesByURL: map[string][]byte{"https://images.invalid/a.jpg": png},
	}
	if err := RegisterRhinAPIImageSearchCommands(imgReg, fx.deps, sc); err != nil {
		b.Fatalf("RegisterRhinAPIImageSearchCommands: %v", err)
	}
	h.search, h.imageRouter = sc, imgReg.Freeze()
	return h
}

func perfEnv(cmd string, args []string) ingest.Envelope {
	return ingest.Envelope{
		Command:   cmd,
		RawArgs:   strings.Join(args, " "),
		Args:      args,
		ChatJID:   userJID,
		SenderJID: userJID,
		MessageID: "rhinapi-perf",
		Prefix:    ".",
		Kind:      ingest.KindMessage,
	}
}

func (h *perfRhinAPIHarness) routerFor(kind string) *dispatch.Router {
	switch kind {
	case "quiz":
		return h.quizRouter
	case "image":
		return h.imageRouter
	default:
		return h.mainRouter
	}
}

func (h *perfRhinAPIHarness) invoke(router *dispatch.Router, cmd string, args []string) error {
	route, ok := router.Lookup(cmd)
	if !ok {
		return fmt.Errorf("route %q not registered", cmd)
	}
	return route.Spec.Handler(context.Background(), &dispatch.CommandContext{
		Envelope: perfEnv(cmd, args),
		IsOwner:  true,
		Reply:    h.sink,
	})
}

// perfAcceptErr treats a no-message UsageError as the menu path: the handler
// intentionally emits no text there, but it does render a picker. Any other
// error means a command failed or hit a guard and must fail the benchmark.
func perfAcceptErr(err error) bool {
	if err == nil {
		return true
	}
	var usage *dispatch.UsageError
	return errors.As(err, &usage) && strings.TrimSpace(usage.Message) == ""
}

func perfResetSink(s *benchSink) {
	s.replies, s.reacts, s.revokes, s.sends, s.media = 0, 0, 0, 0, 0
	s.lastText, s.lastProto, s.lastMedia, s.lastKind = "", nil, nil, ""
}

func perfResetPicker(p *RhinAPIPicker) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.sessions = make(map[string]*rhinapiSession)
	p.tokens = make(map[string]*rhinapiToken)
	p.bytes = 0
	p.mu.Unlock()
}

func perfResetQuiz(q *rhinapiQuiz) {
	if q == nil {
		return
	}
	q.store.mu.Lock()
	q.store.rounds = make(map[string]*rhinapiQuizRound)
	q.store.mu.Unlock()
}

// ---------------------------------------------------------------------------
// Table-driven command benchmark.
// ---------------------------------------------------------------------------

type rhinapiPerfCase struct {
	name           string
	router         string // "" main, "quiz", "image"
	cmd            string
	args           []string
	body           string
	wantCalls      int // RhinAPI gateway requests per invocation
	wantMedia      int // bounded fake-sender media sends per invocation
	wantImageFetch int // guarded SearchClient.Image fetches per invocation
	resetQuiz      bool
	keepPicker     bool
	seed           func(*perfRhinAPIHarness) // re-create state outside the timer
}

func (h *perfRhinAPIHarness) resetState(tc rhinapiPerfCase) {
	h.calls = 0
	h.respBody = tc.body
	perfResetSink(h.sink)
	if !tc.keepPicker {
		perfResetPicker(h.deps.RhinAPIPicker)
	}
	if h.search != nil {
		h.search.mu.Lock()
		h.search.calls = h.search.calls[:0]
		h.search.mu.Unlock()
	}
	if tc.resetQuiz {
		perfResetQuiz(h.quiz)
	}
}

func (h *perfRhinAPIHarness) runCase(b *testing.B, tc rhinapiPerfCase) {
	b.Run(tc.name, func(b *testing.B) {
		router := h.routerFor(tc.router)
		if h.search != nil {
			h.search.mu.Lock()
			h.search.imageCalls = 0
			h.search.mu.Unlock()
		}

		// Preflight outside the timer: fail fast if the row is an error/no-work
		// path rather than a real happy path.
		h.resetState(tc)
		if tc.seed != nil {
			tc.seed(h)
		}
		h.resetState(tc)
		if err := h.invoke(router, tc.cmd, tc.args); !perfAcceptErr(err) {
			b.Fatalf("preflight %s %v: %v", tc.cmd, tc.args, err)
		}
		if h.calls != tc.wantCalls {
			b.Fatalf("preflight %s %v: gateway calls=%d, want %d", tc.cmd, tc.args, h.calls, tc.wantCalls)
		}
		if h.sink.outputCount() == 0 {
			b.Fatalf("preflight %s %v: no output (error/no-work path)", tc.cmd, tc.args)
		}
		if tc.wantMedia > 0 && h.sink.media < tc.wantMedia {
			b.Fatalf("preflight %s %v: media=%d, want >=%d", tc.cmd, tc.args, h.sink.media, tc.wantMedia)
		}
		if tc.wantImageFetch > 0 && perfImageCalls(h.search) < tc.wantImageFetch {
			b.Fatalf("preflight %s %v: image fetches=%d, want >=%d", tc.cmd, tc.args, perfImageCalls(h.search), tc.wantImageFetch)
		}

		b.ReportAllocs()
		b.ResetTimer()
		totalCalls, totalOutputs, totalMedia := 0, 0, 0
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			h.resetState(tc)
			if tc.seed != nil {
				tc.seed(h)
			}
			h.resetState(tc)
			b.StartTimer()
			if err := h.invoke(router, tc.cmd, tc.args); !perfAcceptErr(err) {
				b.StopTimer()
				b.Fatalf("iteration %d %s %v: %v", i, tc.cmd, tc.args, err)
			}
			b.StopTimer()
			if h.calls != tc.wantCalls {
				b.Fatalf("iteration %d %s %v: gateway calls=%d, want %d", i, tc.cmd, tc.args, h.calls, tc.wantCalls)
			}
			if h.sink.outputCount() == 0 {
				b.Fatalf("iteration %d %s %v: no output (error/no-work path)", i, tc.cmd, tc.args)
			}
			if tc.wantMedia > 0 && h.sink.media < tc.wantMedia {
				b.Fatalf("iteration %d %s %v: media=%d, want >=%d", i, tc.cmd, tc.args, h.sink.media, tc.wantMedia)
			}
			totalCalls += h.calls
			totalOutputs += h.sink.outputCount()
			totalMedia += h.sink.media
		}
		b.StopTimer()
		if totalCalls != tc.wantCalls*b.N {
			b.Fatalf("%s: gateway calls=%d, want %d", tc.name, totalCalls, tc.wantCalls*b.N)
		}
		if totalOutputs < b.N {
			b.Fatalf("%s: outputs=%d, want >=%d", tc.name, totalOutputs, b.N)
		}
		if totalMedia < tc.wantMedia*b.N {
			b.Fatalf("%s: media=%d, want >=%d", tc.name, totalMedia, tc.wantMedia*b.N)
		}
		if tc.wantImageFetch > 0 && perfImageCalls(h.search) < tc.wantImageFetch*(b.N+1) {
			b.Fatalf("%s: image fetches=%d, want >=%d", tc.name, perfImageCalls(h.search), tc.wantImageFetch*(b.N+1))
		}
	})
}

func perfImageCalls(sc *fakeSearchClient) int {
	if sc == nil {
		return 0
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.imageCalls
}

func perfArgSlug(args []string) string {
	if len(args) == 0 {
		return "menu"
	}
	s := strings.Join(args, "-")
	s = strings.NewReplacer(" ", "-", "--", "", "/", "-", ":", "-").Replace(s)
	if s == "" {
		return "args"
	}
	return s
}

func perfCase(name, cmd string, args []string, calls int) rhinapiPerfCase {
	return rhinapiPerfCase{name: name, cmd: cmd, args: args, wantCalls: calls}
}

// ---- info / religi / radio / random / qr / whois / aksara ------------------

func perfInfoCases() []rhinapiPerfCase {
	names := []string{
		"cuaca", "gempa", "libur", "krl", "tv", "berita", "shalat", "quran",
		"hadis", "islami", "kitab", "lokasi", "bola", "kripto", "primbon",
		"radio", "random", "whois", "aksara", "qr",
	}
	// Additional mode/source variants on top of the canonical accepted args.
	extra := map[string][][]string{
		"shalat": {{"cities"}, {"schedule", "Jakarta"}, {"--mode", "schedule", "--city", "Jakarta", "--date", "2026-01-01"}},
		"quran":  {{"surah-list"}, {"surah", "1"}, {"tafsir", "1"}, {"--mode", "search", "--q", "rahman"}, {"daily"}},
		"hadis":  {{"books"}, {"hadith", "1", "1"}, {"--mode", "search", "--q", "rahman"}},
		"islami": {{"doa"}, {"wirid"}, {"khutbah"}, {"maulid"}, {"tahlil"}},
		"lokasi": {{"country", "Indonesia"}, {"city", "Jakarta"}, {"postal", "12345"}},
		"bola":   {{"tv"}, {"live"}},
		"primbon": {
			{"--type", "zodiak", "--date", "2000-01-01"},
			{"--type", "artinama", "--name", "Budi"},
			{"--type", "tafsirmimpi", "--q", "ular"},
			{"--type", "nomorhoki", "--date", "2000-01-01"},
			{"--type", "ramalanjodoh", "--name", "Budi", "--partner", "Ani"},
			{"--type", "ramalanjodohbali", "--name", "Budi", "--partner", "Ani"},
			{"--type", "rejeki-hoki-weton", "--date", "2000-01-01"},
			{"--type", "sifat-usaha-bisnis", "--name", "Budi"},
			{"--type", "kecocokan-nama-pasangan", "--name", "Budi", "--partner", "Ani"},
		},
		"berita": {{"kompas"}, {"cnn"}, {"antara"}, {"liputan6"}, {"cnbc"},
			{"merdeka"}, {"tribunnews"}, {"suara"}, {"sindonews"}, {"jkt48"}, {"anime"}},
		"random": {{"--source", "anime-quote"}, {"--source", "cat"}, {"--source", "meal"},
			{"--source", "cat", "--count", "2"}},
		"aksara": {{"l2j", "Halo"}, {"j2l", "Halo"}, {"latin-jawa", "Halo"}, {"jawa-latin", "Halo"}},
		"radio":  {{"--tag", "news"}, {"--q", "jakarta"}, {"--tag", "music"}},
		"qr":     {{"Halo"}},
	}
	out := make([]rhinapiPerfCase, 0, 90)
	for _, name := range names {
		sets := extra[name]
		if len(sets) == 0 {
			sets = [][]string{infoArgs(name)}
		}
		for _, args := range sets {
			tc := perfCase("command/info/"+name+"/"+perfArgSlug(args), name, args, 1)
			if name == "qr" {
				tc.wantMedia = 1
			}
			out = append(out, tc)
		}
	}
	return out
}

// ---- research: stalk18, catalog14, dictionary, carivideo -------------------

func perfResearchCases() []rhinapiPerfCase {
	out := make([]rhinapiPerfCase, 0, len(rhinapiResearchPlatforms)+len(rhinapiResearchCatalogSources)+4)
	for _, platform := range rhinapiResearchPlatforms {
		out = append(out, perfCase("command/research/stalk/"+platform, "stalk",
			[]string{platform, "user"}, 1))
	}
	for _, source := range rhinapiResearchCatalogSources {
		out = append(out, perfCase("command/research/cari/"+source, "cari",
			[]string{source, "query"}, 1))
	}
	out = append(out,
		perfCase("command/research/kbbi", "kbbi", []string{"kata"}, 1),
		perfCase("command/research/carivideo", "carivideo", []string{"youtube", "lagu"}, 1),
	)
	return out
}

// ---- catalog: anime / comic / movie / drama ops, sources, platforms --------

func perfCatalogCases() []rhinapiPerfCase {
	// Every registered operation (same args as the focused wire tests).
	ops := []struct {
		cmd  string
		args []string
	}{
		{"anime", []string{"search", "naruto", "--source", "otakudesu"}},
		{"anime", []string{"latest", "--source", "samehadaku"}},
		{"anime", []string{"schedule", "--day", "senin", "--source", "anichin"}},
		{"anime", []string{"list", "--mode", "popular", "--source", "oploverz"}},
		{"anime", []string{"detail", "--id", "x", "--source", "auratail"}},
		{"anime", []string{"episode", "--id", "e1", "--source", "donghua"}},
		{"anime", []string{"batch", "--id", "x", "--source", "animasu"}},
		{"anime", []string{"sources", "--title", "Naruto", "--episode", "1", "--source", "auto"}},
		{"anime", []string{"trailer", "Boruto"}},
		{"komik", []string{"search", "manga", "--source", "komikindo"}},
		{"komik", []string{"list", "--mode", "latest"}},
		{"komik", []string{"detail", "--id", "manga", "--source", "shinigami"}},
		{"komik", []string{"chapter", "--id", "manga", "--chapter", "1"}},
		{"film", []string{"search", "film", "--source", "imdb"}},
		{"film", []string{"list", "--mode", "trending"}},
		{"film", []string{"detail", "--id", "123", "--source", "moviebox"}},
		{"film", []string{"sources", "--id", "123", "--season", "1", "--episode", "2"}},
		{"drama", []string{"search", "drama", "--platform", "pinedrama"}},
		{"drama", []string{"trending", "--platform", "dramabox"}},
		{"drama", []string{"latest", "--platform", "reelshort"}},
		{"drama", []string{"recommended", "--platform", "shortmax"}},
		{"drama", []string{"detail", "--id", "x", "--platform", "goodshort"}},
	}
	out := make([]rhinapiPerfCase, 0, 80)
	for _, op := range ops {
		out = append(out, perfCase("command/catalog/"+op.cmd+"/op-"+perfArgSlug(op.args),
			op.cmd, op.args, 1))
	}
	// Every approved source/platform option on a representative operation.
	for _, src := range catalogAnimeSourceValues {
		if src == "auto" {
			continue
		}
		out = append(out, perfCase("command/catalog/apianime/source-"+src, "anime",
			[]string{"latest", "--source", src}, 1))
	}
	for _, src := range catalogComicSources {
		out = append(out, perfCase("command/catalog/apikomik/source-"+src, "komik",
			[]string{"search", "N", "--source", src}, 1))
	}
	for _, src := range catalogMovieSourceValues {
		if src == "auto" {
			continue
		}
		out = append(out, perfCase("command/catalog/apifilm/source-"+src, "film",
			[]string{"search", "film", "--source", src}, 1))
	}
	for _, plat := range catalogDramaPlats {
		out = append(out, perfCase("command/catalog/apidrama/platform-"+plat, "drama",
			[]string{"search", "N", "--platform", plat}, 1))
	}
	return out
}

// ---- quiz29 plus answer/cancel ---------------------------------------------

func perfQuizStartCase(typ string) rhinapiPerfCase {
	return rhinapiPerfCase{
		name: "command/quiz/start/" + typ, router: "quiz", cmd: "kuis",
		args: []string{typ}, wantCalls: 1, resetQuiz: true,
	}
}

func perfQuizCases() []rhinapiPerfCase {
	out := make([]rhinapiPerfCase, 0, len(rhinapiQuizTypes)+4)
	for _, typ := range rhinapiQuizTypes {
		out = append(out, perfQuizStartCase(typ))
	}
	seed := func(h *perfRhinAPIHarness) {
		// Re-seed a fresh active round through the real route before the
		// measured answer/cancel; the seed's gateway call is zeroed by
		// resetState before the timed invocation.
		perfResetQuiz(h.quiz)
		_ = h.invoke(h.quizRouter, "kuis", []string{"asahotak"})
	}
	out = append(out,
		rhinapiPerfCase{name: "command/quiz/answer", router: "quiz", cmd: "jawab",
			args: []string{"empat"}, wantCalls: 0, seed: seed},
		rhinapiPerfCase{name: "command/quiz/cancel", router: "quiz", cmd: "batalkuis",
			args: []string{}, wantCalls: 0, seed: seed},
	)
	return out
}

// ---- game modes -------------------------------------------------------------

func perfGameCases() []rhinapiPerfCase {
	out := make([]rhinapiPerfCase, 0, len(gameDataMLBBModes)+len(gameDataCatalogSources))
	for _, mode := range gameDataMLBBModes {
		out = append(out, perfCase("command/game/mlbb/"+mode, "mlbb", []string{mode}, 1))
	}
	for _, source := range gameDataCatalogSources {
		out = append(out, perfCase("command/game/source/"+source, "kataloggame", []string{source, "hero"}, 1))
	}
	return out
}

// ---- four new image sources -------------------------------------------------

func perfImageCases() []rhinapiPerfCase {
	cases := []struct{ source, body string }{
		{"bing", perfImageBody},
		{"wallpaper", perfImageBody},
		{"yande", perfImageSafe},
		{"konachan", perfImageSafe},
	}
	out := make([]rhinapiPerfCase, 0, len(cases))
	for _, c := range cases {
		out = append(out, rhinapiPerfCase{
			name: "command/image/" + c.source, router: "image", cmd: "carigambar",
			args: []string{c.source, "kucing", "--album"}, body: c.body,
			wantCalls: 1, wantMedia: 1, wantImageFetch: 1,
		})
	}
	return out
}

// ---- no-fetch menus ---------------------------------------------------------

func perfMenuCases() []rhinapiPerfCase {
	out := []rhinapiPerfCase{
		{name: "command/menu/stalk", cmd: "stalk", args: []string{}},
		{name: "command/menu/cari", cmd: "cari", args: []string{}},
		{name: "command/menu/carivideo", cmd: "carivideo", args: []string{}},
		{name: "command/menu/apianime", cmd: "anime", args: []string{}},
		{name: "command/menu/apikomik", cmd: "komik", args: []string{}},
		{name: "command/menu/apifilm", cmd: "film", args: []string{}},
		{name: "command/menu/apidrama", cmd: "drama", args: []string{}},
		{name: "command/menu/kuis", router: "quiz", cmd: "kuis", args: []string{}},
		{name: "command/menu/mlbbapi", cmd: "mlbb", args: []string{}},
		{name: "command/menu/gameapi", cmd: "kataloggame", args: []string{}},
		{name: "command/menu/carigambar", router: "image", cmd: "carigambar", args: []string{}},
		{name: "command/menu/cuaca", cmd: "cuaca", args: []string{}},
		{name: "command/menu/quran", cmd: "quran", args: []string{}},
		{name: "command/menu/random", cmd: "random", args: []string{}},
		{name: "command/menu/aksara", cmd: "aksara", args: []string{}},
	}
	return out
}

// ---------------------------------------------------------------------------
// Hot pure phases (decode / normalize / picker rendering), kept separate so a
// regression can be attributed without confusing it with gateway time.
// ---------------------------------------------------------------------------

func benchPerfPhases(b *testing.B) {
	b.Run("phase/info-decode", func(b *testing.B) {
		body := []byte(perfInfoBody)
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			b.Fatalf("info decode envelope: %v", err)
		}
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			var out rhinapiInfoData
			if err := json.Unmarshal(env.Data, &out); err != nil {
				b.Fatalf("info decode: %v", err)
			}
			if len(out.Items) == 0 {
				b.Fatal("info decode: empty items")
			}
		}
	})
	b.Run("phase/quiz-normalize", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if quizNormalizeAnswer("  Empat!! ") == "" {
				b.Fatal("quiz normalize: empty answer")
			}
		}
	})
	b.Run("phase/picker-render", func(b *testing.B) {
		view := rhinapiPickView{
			body: "Isi halaman",
			sections: []rhinapiPickSection{{title: "Pilihan", rows: []rhinapiRowState{{
				title: "Pilih", token: "tok",
				inv: dispatch.NestedInvocation{Command: "stalk", RawArgs: "github user"},
			}}}},
		}
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			msg, err := rhinapiListMessage("rhinapi", "Perf", view, "")
			if err != nil || msg == nil {
				b.Fatalf("picker render: msg=%v err=%v", msg, err)
			}
		}
	})
}

// Cached picker detail: seed one full-list session with a semantic cached
// detail choice, then measure only the free detail tap handler. Detail tokens
// are reusable and never fetch or charge.
func benchPerfCachedNav(b *testing.B, h *perfRhinAPIHarness) {
	b.Run("detail/cached-pick", func(b *testing.B) {
		ctx := context.Background()
		cc := &dispatch.CommandContext{
			Envelope: perfEnv("rhinapi_pick", nil),
			IsOwner:  true,
			Reply:    h.sink,
		}
		pages := []RhinAPIPage{
			{Body: "Halaman satu", Choices: []RhinAPIChoice{{Title: "Rincian", Jump: 2}}},
			{Body: "Halaman dua", Choices: []RhinAPIChoice{{Title: "A", Command: "cari", RawArgs: "github query"}}},
		}
		if err := h.deps.RhinAPIPicker.Show(ctx, cc, "Perf Detail", pages); err != nil {
			b.Fatalf("seed picker: %v", err)
		}
		token := ""
		h.deps.RhinAPIPicker.mu.Lock()
		for t, entry := range h.deps.RhinAPIPicker.tokens {
			if !entry.action && !entry.cards && entry.view > 0 {
				token = t
				break
			}
		}
		h.deps.RhinAPIPicker.mu.Unlock()
		if token == "" {
			b.Fatal("seed picker: no cached detail token")
		}

		args := []string{token}
		h.resetState(rhinapiPerfCase{keepPicker: true})
		if err := h.invoke(h.mainRouter, "rhinapi_pick", args); err != nil {
			b.Fatalf("preflight cached pick: %v", err)
		}
		if h.calls != 0 || h.sink.outputCount() == 0 {
			b.Fatalf("preflight cached pick: calls=%d outputs=%d", h.calls, h.sink.outputCount())
		}

		b.ReportAllocs()
		b.ResetTimer()
		outputs := 0
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			h.resetState(rhinapiPerfCase{keepPicker: true})
			b.StartTimer()
			if err := h.invoke(h.mainRouter, "rhinapi_pick", args); err != nil {
				b.StopTimer()
				b.Fatalf("iteration %d cached pick: %v", i, err)
			}
			b.StopTimer()
			if h.calls != 0 || h.sink.outputCount() == 0 {
				b.Fatalf("iteration %d cached pick: calls=%d outputs=%d", i, h.calls, h.sink.outputCount())
			}
			outputs += h.sink.outputCount()
		}
		b.StopTimer()
		if outputs < b.N {
			b.Fatalf("cached pick: outputs=%d, want >=%d", outputs, b.N)
		}
	})
}

func BenchmarkRhinAPIPerfCommands(b *testing.B) {
	h := newPerfRhinAPIHarness(b)

	benchPerfPhases(b)

	cases := make([]rhinapiPerfCase, 0, 220)
	cases = append(cases, perfInfoCases()...)
	cases = append(cases, perfResearchCases()...)
	cases = append(cases, perfCatalogCases()...)
	cases = append(cases, perfQuizCases()...)
	cases = append(cases, perfGameCases()...)
	cases = append(cases, perfImageCases()...)
	cases = append(cases, perfMenuCases()...)
	for _, tc := range cases {
		h.runCase(b, tc)
	}
	benchPerfCachedNav(b, h)
}
