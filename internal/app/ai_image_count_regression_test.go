package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai/actions"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// actionBySource resolves one catalog descriptor by source, since the package
// no longer exposes a Lookup helper. Test-only; the loop is local to this file.
func actionBySource(t *testing.T, source string) actions.Descriptor {
	t.Helper()
	for _, d := range actions.All() {
		if d.Source == source {
			return d
		}
	}
	t.Fatalf("missing action %q", source)
	return actions.Descriptor{}
}

// ── hermetic search transport ──────────────────────────────────────────────

// searchTransport answers every provider call with a fixture that has more
// rows than MaxAmount, so the child's own bound (not the fixture) decides the
// real send count. Image/video bytes are real decodable/sniffable fixtures.
//
// Shared operations go through the canonical RhinAPI gateway: the fake
// gateway handler serves search.image / search.video / download.social /
// random.item and records each request's path+query; Fetch only downloads
// candidate media bytes. total() and param() read the recorded gateway requests.
type searchTransport struct {
	mu   sync.Mutex
	urls []string // captured candidate-media fetches, oldest first

	png, mp4 []byte
	mp4Set   bool

	muReq sync.Mutex
	reqs  []gatewayRequest
	calls int
}

type gatewayRequest struct {
	method string
	path   string
	query  url.Values
}

func newSearchTransport(t *testing.T) *searchTransport {
	t.Helper()
	return &searchTransport{png: bridgePNG(t)}
}

// attach wires canonical gateway operations through an in-memory RhinAPI
// client and uses Fetch only for candidate media bytes.
func (s *searchTransport) attach(t *testing.T, a *App) {
	t.Helper()
	a.pending.search.RhinAPI = newAppRhinAPITestClient(t, func(w http.ResponseWriter, r *http.Request) {
		s.muReq.Lock()
		s.reqs = append(s.reqs, gatewayRequest{method: r.Method, path: r.URL.Path, query: r.URL.Query()})
		s.calls++
		s.muReq.Unlock()
		s.serveGateway(w, r)
	})
	a.pending.search.Fetch = s.fetch
}

func (s *searchTransport) gatewayCalls() int {
	s.muReq.Lock()
	defer s.muReq.Unlock()
	return s.calls
}

func (s *searchTransport) total() int { return s.gatewayCalls() }

// param returns the first recorded gateway param matching (sub, key): sub
// matches the gateway path ("search/image") or a distinctive (source,key)
// discriminator ("source=pinterest"); key selects the query value.
func (s *searchTransport) param(sub, key string) string {
	if sub == "" || strings.Contains(sub, "=") {
		if v := s.gatewayParam(sub, key); v != "" {
			return v
		}
	}
	// For a path fragment, a gateway match wins; otherwise retain the
	// fetch-URL fallback used by media-download fixture assertions.
	if sub != "" && !strings.Contains(sub, "=") {
		if v := s.gatewayParam(sub, key); v != "" {
			return v
		}
	}
	// Captured fetch URL match.
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, raw := range s.urls {
		if !strings.Contains(raw, sub) {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		return u.Query().Get(key)
	}
	return ""
}

func (s *searchTransport) gatewayParam(sub, key string) string {
	s.muReq.Lock()
	defer s.muReq.Unlock()
	for _, req := range s.reqs {
		if sub != "" && strings.Contains(req.path, sub) && req.query.Has(key) {
			return req.query.Get(key)
		}
		if sub == "source="+req.query.Get("source") || sub == "platform="+req.query.Get("platform") {
			return req.query.Get(key)
		}
	}
	return ""
}

func (s *searchTransport) serveGateway(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	write := func(status int, provider string, data map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": data,
			"meta": map[string]any{"provider": provider},
		})
	}
	switch r.URL.Path {
	case "/v1/search/image":
		items := searchImageFixtureItems(q.Get("source"), q)
		write(http.StatusOK, map[string]string{
			"openverse": "openverse", "danbooru": "danbooru", "safebooru": "safebooru",
			"pinterest": "pinterest", "google": "google",
		}[q.Get("source")], map[string]any{"items": items, "returned": len(items), "page": 1, "limit": 50})
	case "/v1/random/item":
		source := q.Get("source")
		provider := map[string]string{"waifu": "waifu-im", "neko": "nekosapi"}[source]
		count, _ := strconv.Atoi(q.Get("count"))
		items := randomFixtureItems(source, count)
		if count <= 1 {
			write(http.StatusOK, provider, map[string]any{
				"source": source, "image_url": items[0]["image_url"].(string),
				"url": items[0]["url"].(string), "fields": items[0]["fields"],
			})
			return
		}
		write(http.StatusOK, provider, map[string]any{"source": source, "items": items, "returned": len(items)})
	case "/v1/search/video":
		items := make([]map[string]any, 12)
		for i := range items {
			items[i] = map[string]any{"title": "pin", "url": fmt.Sprintf("https://pin.example/%02d", i)}
		}
		write(http.StatusOK, "pinterest", map[string]any{"items": items, "returned": len(items)})
	case "/v1/download/social":
		write(http.StatusOK, "pinterest", map[string]any{
			"platform": "pinterest", "url": q.Get("url"),
			"medias": []map[string]any{{"type": "video", "format": "mp4", "url": "https://vid.example/v.mp4"}},
		})
	default:
		write(http.StatusNotFound, "", map[string]any{})
	}
}

// searchImageFixtureItems builds canonical search.image items with more rows
// than MaxAmount; each item's fields carry the real direct image URL so the
// command layer's own trim/count decides the sends.
func searchImageFixtureItems(source string, q url.Values) []map[string]any {
	urlFor := func(i int) string {
		switch source {
		case "danbooru":
			return fmt.Sprintf("https://img.example/dan-%02d.png", i)
		case "openverse":
			return fmt.Sprintf("https://img.example/open-%02d.png", i)
		case "pinterest":
			return fmt.Sprintf("https://i.pinimg.com/pin-%02d.jpg", i)
		case "google":
			return fmt.Sprintf("https://img.example/gis-%02d.png", i)
		default:
			return fmt.Sprintf("https://img.example/%s-%02d.png", source, i)
		}
	}
	items := make([]map[string]any, 12)
	for i := range items {
		img := urlFor(i)
		fields := map[string]any{"image_url": img, "source_url": img, "width": 100, "height": 100}
		switch source {
		case "danbooru":
			fields["rating"] = "g"
			fields["score"] = 1
		case "openverse":
			fields["provider"] = "flickr"
			fields["license"] = "by"
			fields["license_version"] = "4.0"
		}
		itemURL := img
		if source == "safebooru" {
			itemURL = fmt.Sprintf("https://safebooru.org/index.php?page=post&s=view&id=%d", i)
			fields["sample_url"] = img
			fields["source_url"] = itemURL
			fields["rating"] = 0
		}
		items[i] = map[string]any{
			"id": strconv.Itoa(i), "title": "sakura", "url": itemURL, "poster": img,
			"fields": fields,
		}
	}
	return items
}

func randomFixtureItems(source string, count int) []map[string]any {
	if count < 1 {
		count = 1
	}
	items := make([]map[string]any, count)
	for i := range items {
		img := fmt.Sprintf("https://img.example/%s-%02d.png", source, i)
		items[i] = map[string]any{
			"image_url": img,
			"url":       fmt.Sprintf("https://pixiv.example/%s/%d", source, i),
			"fields":    map[string]any{"source": source, "artist": "a", "id": strconv.Itoa(i), "rating": "safe", "nsfw": false},
		}
	}
	return items
}

func (s *searchTransport) fetch(_ context.Context, req search.Request) ([]byte, error) {
	s.mu.Lock()
	s.urls = append(s.urls, req.URL)
	s.mu.Unlock()
	switch {
	case strings.Contains(req.URL, "vid.example"):
		if s.mp4Set {
			return s.mp4, nil
		}
		return []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"), nil
	default:
		// Candidate image bytes (pin/img.example) and any other guarded
		// download: one real PNG fixture.
		return s.png, nil
	}
}

// ── bridge mapping (all advertised sources, including the blocked-inbound pixiv) ──

func TestAIActionSearchAmountBounds(t *testing.T) {
	cases := []struct {
		name string
		cfg  string
		want int
		ok   bool
	}{
		{"present_ten", `{"amount":10}`, 10, true},
		{"present_clamped", `{"amount":99}`, search.MaxAmount, true},
		{"present_zero_clamps_one", `{"amount":0}`, 1, true},
		{"present_negative_clamps_one", `{"amount":-3}`, 1, true},
		{"absent", `{"query":"sakura"}`, 0, false},
		{"empty", `{}`, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := aiActionSearchAmount(actions.Request{Config: json.RawMessage(tc.cfg)})
			if got != tc.want || ok != tc.ok {
				t.Fatalf("amount=%d ok=%v, want %d/%v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestAIActionSearchAmountDefaultsOneForAISearch(t *testing.T) {
	for _, source := range []string{"image_search", "image_source_chooser"} {
		t.Run(source, func(t *testing.T) {
			args := `{"source":"pinterest","query":"sakura"}`
			if source == "image_source_chooser" {
				args = `{"msg":"pilih source","query":"sakura"}`
			}
			req, err := actionBySource(t, source).Build(json.RawMessage(args))
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			if got, ok := aiActionSearchAmount(req); !ok || got != 1 {
				t.Fatalf("amount=%d ok=%v, want the AI one-image default", got, ok)
			}
		})
	}
	// A non-search action keeps its own command default; the bridge must not
	// inject --geser into it.
	req, err := actionBySource(t, "sticker").Build(json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("Build sticker: %v", err)
	}
	if got, ok := aiActionSearchAmount(req); ok {
		t.Fatalf("non-search amount=%d ok=%v, want no injection", got, ok)
	}
}

func TestAIActionSearchAmountMappedSources(t *testing.T) {
	cases := []struct{ action, source, rest string }{
		{"pinterestvideo", "", "sakura"},
		{"image_search", "pinterest", "-pinterest sakura"},
		{"image_search", "google", "-google sakura"},
		{"image_search", "safebooru", "-safebooru sakura"},
		{"image_search", "pixiv", "-pixiv sakura"},
		{"image_search", "openverse", "-openverse sakura"},
		{"image_search", "neko", "sakura"},
	}
	for _, tc := range cases {
		t.Run(tc.action+"_"+tc.source, func(t *testing.T) {
			build := func(extra string) actions.Request {
				args := `{"query":"sakura"` + extra + "}"
				if tc.source != "" {
					args = `{"source":"` + tc.source + `","query":"sakura"` + extra + "}"
				}
				req, err := actionBySource(t, tc.action).Build(json.RawMessage(args))
				if err != nil {
					t.Fatalf("Build: %v", err)
				}
				return req
			}
			inv := aiActionInvocation(build(`,"amount":10`))
			if inv.RawArgs != "--geser 10 "+tc.rest || strings.Join(inv.Args, " ") != inv.RawArgs {
				t.Fatalf("raw args=%q args=%q", inv.RawArgs, inv.Args)
			}
			if got := aiActionInvocation(build("")).RawArgs; got != "--geser 1 "+tc.rest {
				t.Fatalf("absent amount raw args=%q, want the AI one-image default", got)
			}
		})
	}
}

// ── actual inbound sends ───────────────────────────────────────────────────

func runSearchCountTurn(t *testing.T, id, source, actionArgs string) (*App, *captureReply, *bridgeMedia, *searchTransport, *events.Message) {
	t.Helper()
	a, replies, media := bridgeApp(t)
	tr := newSearchTransport(t)
	tr.attach(t, a)
	bridgeWireAction(t, a, bridgeActionCall(t, source, actionArgs))
	event := dmEvent(id, passiveUser, passiveUser, "kirim banyak gambar sakura")
	bridgeDispatch(t, a, event)
	return a, replies, media, tr, event
}

func assertSearchCountTurn(t *testing.T, a *App, replies *captureReply, media *bridgeMedia, tr *searchTransport, event *events.Message, images, videos int) {
	t.Helper()
	if images >= 0 {
		if got := media.count(func(m *bridgeMedia) int { return m.images }); got != images {
			t.Fatalf("images sent=%d, want %d", got, images)
		}
	}
	if videos >= 0 {
		if got := media.count(func(m *bridgeMedia) int { return m.videos }); got != videos {
			t.Fatalf("videos sent=%d, want %d", got, videos)
		}
	}
	if len(replies.texts) != 0 {
		t.Fatalf("text preamble/reply=%q", replies.texts)
	}
	rows := passiveLedger(t, a)
	if len(rows) != 2 || rows[0].Status != "committed" || rows[1].Status != "committed" {
		t.Fatalf("ledger=%+v", rows)
	}
	fetches := tr.total()
	sent := media.count(func(m *bridgeMedia) int { return m.images + m.videos })
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
		t.Fatalf("replay=%v", got)
	}
	if tr.total() != fetches || media.count(func(m *bridgeMedia) int { return m.images + m.videos }) != sent || len(passiveLedger(t, a)) != 2 {
		t.Fatal("redelivery refetched, resent, or recharged")
	}
}

func TestAIImageSearchCountOpenverse(t *testing.T) {
	cases := []struct {
		name  string
		args  string
		want  int
		count string
	}{
		{"explicit_ten", `{"query":"sakura","amount":10}`, 10, "10"},
		{"clamped_99", `{"query":"sakura","amount":99}`, 10, "10"},
		{"default_absent", `{"query":"sakura"}`, 1, "1"},
		{"legacy_query_flag", `{"query":"sakura --geser 7"}`, 7, "7"},
		{"field_wins_over_legacy", `{"query":"sakura --geser 2","amount":10}`, 10, "10"},
		{"present_zero_clamps_one", `{"query":"sakura","amount":0}`, 1, "1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, replies, media, tr, event := runSearchCountTurn(t, "count-open-"+tc.name, "action_image_search", strings.Replace(tc.args, "{", `{"source":"openverse",`, 1))
			assertSearchCountTurn(t, a, replies, media, tr, event, tc.want, -1)
			if got := tr.param("source=openverse", "limit"); got != tc.count {
				t.Fatalf("provider limit=%q, want %q", got, tc.count)
			}
			if got := tr.param("source=openverse", "source"); got != "openverse" {
				t.Fatalf("provider source=%q, want openverse", got)
			}
			if got := tr.param("source=openverse", "q"); got != "sakura" {
				t.Fatalf("provider q=%q, want clean query", got)
			}
		})
	}
}

func TestAIImageSearchCountAllSources(t *testing.T) {
	cases := []struct {
		name     string
		source   string
		args     string
		images   int
		videos   int
		countSub string
		countKey string
		want     string
		querySub string
		queryKey string
		wantQ    string
	}{
		{"safebooru", "action_image_search", `{"source":"safebooru","query":"sakura","amount":10}`, 10, -1,
			"source=safebooru", "limit", "10", "source=safebooru", "q", "sakura"},
		{"danbooru", "action_image_search", `{"source":"danbooru","query":"sakura","amount":10}`, 10, -1,
			"source=danbooru", "limit", "10", "source=danbooru", "q", "sakura"},
		{"waifu", "action_image_search", `{"source":"waifu","query":"sakura","amount":10}`, 10, -1,
			"source=waifu", "count", "10", "source=waifu", "tags", "sakura"},
		{"neko", "action_image_search", `{"source":"neko","query":"sakura","amount":10}`, 10, -1,
			"source=neko", "count", "10", "", "", ""},
		{"pinterest", "action_image_search", `{"source":"pinterest","query":"sakura","amount":10}`, 10, -1,
			"", "", "", "source=pinterest", "q", "sakura"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, replies, media, tr, event := runSearchCountTurn(t, "count-"+tc.name, tc.source, tc.args)
			assertSearchCountTurn(t, a, replies, media, tr, event, tc.images, tc.videos)
			if tc.countSub != "" {
				if got := tr.param(tc.countSub, tc.countKey); got != tc.want {
					t.Fatalf("provider %s=%q, want %q", tc.countKey, got, tc.want)
				}
			}
			if tc.querySub != "" {
				if got := tr.param(tc.querySub, tc.queryKey); got != tc.wantQ {
					t.Fatalf("provider %s=%q, want %q", tc.queryKey, got, tc.wantQ)
				}
			}
			if tc.name == "safebooru" {
				if got := tr.param("source=safebooru", "safety"); got != "sfw" {
					t.Fatalf("Safebooru safety=%q, want sfw", got)
				}
			}
		})
	}
}

func TestAIImageSearchCountGoogleBlocked(t *testing.T) {
	_, _, media, tr, _ := runSearchCountTurn(t, "count-gis", "action_image_search", `{"source":"google","query":"sakura","amount":10}`)
	if got := media.count(func(m *bridgeMedia) int { return m.images }); got != 10 {
		t.Fatalf("google images sent=%d, want 10", got)
	}
	if got := tr.param("source=google", "source"); got != "google" {
		t.Fatalf("google provider source=%q, want google", got)
	}
	if got := tr.param("source=google", "q"); got != "sakura" {
		t.Fatalf("google provider query=%q, want clean query", got)
	}
}

type bridgeCarouselMedia struct {
	*bridgeMedia
	leaves int
}

func (m *bridgeCarouselMedia) PrepareMediaLeaf(_ context.Context, kind string, _ []byte) (*waE2E.Message, error) {
	if kind != "video" {
		return nil, fmt.Errorf("prepare leaf kind=%q, want video", kind)
	}
	m.leaves++
	return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{URL: proto.String("https://cdn.test/card.mp4")}}, nil
}

type effectInteractive struct{ sent []*waE2E.Message }

func (e *effectInteractive) SendInteractive(ctx context.Context, _ string, msg *waE2E.Message) error {
	e.sent = append(e.sent, msg)
	dispatch.RecordEffect(ctx)
	return nil
}

func bridgeVideoMP4(t *testing.T) []byte {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("SKIP (ffmpeg unavailable): pinvid normalization not exercised")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("SKIP (ffprobe unavailable): pinvid normalization not exercised")
	}
	out := filepath.Join(t.TempDir(), "fixture.mp4")
	cmd := exec.Command(ffmpeg, "-hide_banner", "-nostdin", "-y", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-f", "mp4", out)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("generate video fixture: %v: %s", err, stderr.String())
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read video fixture: %v", err)
	}
	return data
}

func TestAIImageSearchPinvidCarousel(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	a, replies, base := bridgeApp(t)
	media := &bridgeCarouselMedia{bridgeMedia: base}
	a.pending.cmdDeps.Media = media
	interactive := &effectInteractive{}
	a.pending.cmdDeps.InteractiveSender = interactive
	tr := newSearchTransport(t)
	tr.mp4 = bridgeVideoMP4(t)
	tr.mp4Set = true
	tr.attach(t, a)
	bridgeWireAction(t, a, bridgeActionCall(t, "action_pinterestvideo", `{"query":"sakura","amount":10}`))
	event := dmEvent("count-pinvid", passiveUser, passiveUser, "kirim video sakura")
	bridgeDispatch(t, a, event)

	if got := media.leaves; got != 10 {
		t.Fatalf("prepared video leaves=%d, want 10", got)
	}
	if got := media.count(func(m *bridgeMedia) int { return m.videos }); got != 0 {
		t.Fatalf("standalone videos sent=%d, want none (one carousel)", got)
	}
	if len(interactive.sent) != 1 {
		t.Fatalf("interactive stanzas=%d, want exactly one carousel", len(interactive.sent))
	}
	cards := interactive.sent[0].GetInteractiveMessage().GetCarouselMessage().GetCards()
	if len(cards) != 10 {
		t.Fatalf("cards=%d, want 10", len(cards))
	}
	for i, card := range cards {
		if card.GetHeader().GetVideoMessage() == nil {
			t.Fatalf("card %d has no video header", i)
		}
	}
	if got := tr.param("platform=pinterest", "q"); got != "sakura" {
		t.Fatalf("pinvid provider query=%q, want clean query", got)
	}
	if len(replies.texts) != 0 {
		t.Fatalf("text bubbles=%q, want none", replies.texts)
	}
	assertSearchCountTurn(t, a, replies, media.bridgeMedia, tr, event, -1, 0)
}

// TestAIImageSourceChooserPreservesLegacyCount pins V1's chooser behaviour: the
// count rides in the pending query as --geser and survives source selection.
// The chooser itself has no amount field; adding one needs the output owner.
func TestAIImageSourceChooserPreservesLegacyCount(t *testing.T) {
	a, replies, media := bridgeApp(t)
	interactive := &captureInteractive{}
	a.pending.cmdDeps.InteractiveSender = interactive
	tr := newSearchTransport(t)
	tr.attach(t, a)
	bridgeWireAction(t, a, bridgeActionCall(t, "action_image_source_chooser",
		`{"msg":"pilih source","query":"sakura --geser 7"}`))
	bridgeDispatch(t, a, dmEvent("chooser-count", passiveUser, passiveUser, "kirim 7 gambar sakura"))
	if len(interactive.sent) != 1 {
		t.Fatalf("chooser sent=%d", len(interactive.sent))
	}
	leaf, _ := ingest.UnwrapMessage(interactive.sent[0])
	var params struct {
		Sections []struct {
			Rows []struct {
				ID string `json:"id"`
			} `json:"rows"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(leaf.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()[0].GetButtonParamsJSON()), &params); err != nil {
		t.Fatalf("chooser params: %v", err)
	}
	if len(params.Sections) == 0 || len(params.Sections[0].Rows) == 0 {
		t.Fatal("chooser omitted rows")
	}
	click := dmEvent("chooser-count-click", passiveUser, passiveUser, "")
	click.Message = &waE2E.Message{ListResponseMessage: &waE2E.ListResponseMessage{
		SingleSelectReply: &waE2E.ListResponseMessage_SingleSelectReply{SelectedRowID: proto.String(params.Sections[0].Rows[0].ID)},
	}}
	bridgeDispatch(t, a, click)
	if got := media.count(func(m *bridgeMedia) int { return m.images }); got != 7 {
		t.Fatalf("selected source sent %d images, want legacy count 7", got)
	}
	if got := tr.param("source=pinterest", "q"); got != "sakura" {
		t.Fatalf("selected provider query=%q, want clean query", got)
	}
	if len(replies.texts) != 0 {
		t.Fatalf("chooser flow sent extra text=%q", replies.texts)
	}
}

// TestAIImageSourceChooserExplicitCount proves the structured amount survives
// the picker: the bridge folds it into the trusted pending query (winning over
// any legacy --geser) and the selected source sends exactly N.
func TestAIImageSourceChooserExplicitCount(t *testing.T) {
	a, replies, media := bridgeApp(t)
	interactive := &captureInteractive{}
	a.pending.cmdDeps.InteractiveSender = interactive
	tr := newSearchTransport(t)
	tr.attach(t, a)
	bridgeWireAction(t, a, bridgeActionCall(t, "action_image_source_chooser",
		`{"msg":"pilih source dulu","query":"sakura","amount":10}`))
	bridgeDispatch(t, a, dmEvent("chooser-amount", passiveUser, passiveUser, "kirim 10 gambar sakura"))
	if len(interactive.sent) != 1 {
		t.Fatalf("chooser sent=%d", len(interactive.sent))
	}
	leaf, _ := ingest.UnwrapMessage(interactive.sent[0])
	var params struct {
		Sections []struct {
			Rows []struct {
				ID string `json:"id"`
			} `json:"rows"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(leaf.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()[0].GetButtonParamsJSON()), &params); err != nil {
		t.Fatalf("chooser params: %v", err)
	}
	if len(params.Sections) == 0 || len(params.Sections[0].Rows) == 0 {
		t.Fatal("chooser omitted rows")
	}
	click := dmEvent("chooser-amount-click", passiveUser, passiveUser, "")
	click.Message = &waE2E.Message{ListResponseMessage: &waE2E.ListResponseMessage{
		SingleSelectReply: &waE2E.ListResponseMessage_SingleSelectReply{SelectedRowID: proto.String(params.Sections[0].Rows[0].ID)},
	}}
	bridgeDispatch(t, a, click)
	if got := media.count(func(m *bridgeMedia) int { return m.images }); got != 10 {
		t.Fatalf("selected source sent %d images, want 10", got)
	}
	if got := tr.param("source=pinterest", "q"); got != "sakura" {
		t.Fatalf("selected provider query=%q, want clean query", got)
	}
	if len(replies.texts) != 0 {
		t.Fatalf("chooser flow sent extra text=%q", replies.texts)
	}
	rows := passiveLedger(t, a)
	if len(rows) != 2 || rows[0].Status != "committed" || rows[1].Status != "committed" {
		t.Fatalf("ledger=%+v", rows)
	}
	if got := a.HandleInboundMessage(context.Background(), click); got != dispatch.ResultDuplicate {
		t.Fatalf("replay=%v", got)
	}
	if media.count(func(m *bridgeMedia) int { return m.images }) != 10 || len(passiveLedger(t, a)) != 2 {
		t.Fatal("replayed picker re-ran the search or charged again")
	}
}
