package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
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
type searchTransport struct {
	mu   sync.Mutex
	urls []string

	png, mp4                                    []byte
	openverse, safebooru, danbooru, waifu, neko []byte
	pinterest, pins, pinDownload, google        []byte
}

func newSearchTransport(t *testing.T) *searchTransport {
	t.Helper()
	urls := func(prefix string, n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("https://img.example/%s-%02d.png", prefix, i)
		}
		return out
	}
	pins := make([]map[string]string, 12)
	for i := range pins {
		pins[i] = map[string]string{"link": fmt.Sprintf("https://pin.example/%02d", i), "title": "pin"}
	}
	safebooru := make([]map[string]any, 12)
	danbooru := make([]map[string]any, 12)
	waifu := make([]map[string]any, 12)
	neko := make([]map[string]any, 12)
	openverse := make([]map[string]any, 12)
	for i := 0; i < 12; i++ {
		safebooru[i] = map[string]any{"id": i, "sample_url": fmt.Sprintf("https://img.example/safe-%02d.png", i), "tags": "sakura"}
		danbooru[i] = map[string]any{"id": i, "file_url": fmt.Sprintf("https://img.example/dan-%02d.png", i), "rating": "g", "score": 1, "tag_string": "sakura"}
		waifu[i] = map[string]any{"id": i, "url": fmt.Sprintf("https://img.example/waifu-%02d.png", i), "isNsfw": false, "artists": []map[string]string{{"name": "a"}}}
		neko[i] = map[string]any{"id": i, "url": fmt.Sprintf("https://img.example/neko-%02d.png", i), "rating": "safe"}
		openverse[i] = map[string]any{"url": fmt.Sprintf("https://img.example/open-%02d.png", i), "title": "sakura"}
	}
	return &searchTransport{
		png: bridgePNG(t),
		// 24-byte MP4 container header: passes the app's ftyp guard; the test
		// asserts delivery count, not playback.
		mp4:         []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"),
		openverse:   mustJSON(t, map[string]any{"results": openverse}),
		safebooru:   mustJSON(t, safebooru),
		danbooru:    mustJSON(t, danbooru),
		waifu:       mustJSON(t, map[string]any{"items": waifu}),
		neko:        mustJSON(t, neko),
		pinterest:   mustJSON(t, map[string]any{"data": urls("pin", 20)}),
		pins:        mustJSON(t, map[string]any{"data": map[string]any{"pins": pins}}),
		pinDownload: mustJSON(t, map[string]any{"data": map[string]any{"videos": map[string]any{"720p": map[string]string{"url": "https://vid.example/v.mp4"}}}}),
		google:      mustJSON(t, map[string]any{"data": urls("gis", 12)}),
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("fixture JSON: %v", err)
	}
	return raw
}

func (s *searchTransport) fetch(_ context.Context, req search.Request) ([]byte, error) {
	s.mu.Lock()
	s.urls = append(s.urls, req.URL)
	s.mu.Unlock()
	switch {
	case strings.Contains(req.URL, "/api/search/pinterest-image"):
		return s.pinterest, nil
	case strings.Contains(req.URL, "/api/search/pinterest-video"):
		return s.pins, nil
	case strings.Contains(req.URL, "/api/downloader/pinterest"):
		return s.pinDownload, nil
	case strings.Contains(req.URL, "/api/search/google-image"):
		return s.google, nil
	case strings.Contains(req.URL, "api.openverse.org"):
		return s.openverse, nil
	case strings.Contains(req.URL, "safebooru.org"):
		return s.safebooru, nil
	case strings.Contains(req.URL, "danbooru.donmai.us"):
		return s.danbooru, nil
	case strings.Contains(req.URL, "api.waifu.im"):
		return s.waifu, nil
	case strings.Contains(req.URL, "api.nekosapi.com"):
		return s.neko, nil
	case strings.Contains(req.URL, "vid.example"):
		return s.mp4, nil
	default:
		return s.png, nil
	}
}

func (s *searchTransport) total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.urls)
}

func (s *searchTransport) param(sub, key string) string {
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
	for _, source := range []string{"googleimage", "pinterest", "neko", "pixiv_safe", "image_source_chooser"} {
		t.Run(source, func(t *testing.T) {
			args := `{"query":"sakura"}`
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
	sources := []string{
		"pinterest", "pinterestvideo", "googleimage", "safebooru", "danbooru",
		"waifu", "neko", "openimg", "pixiv_safe", "pixiv_nsfw",
	}
	for _, source := range sources {
		t.Run(source, func(t *testing.T) {
			req, err := actionBySource(t, source).Build(json.RawMessage(`{"query":"sakura","amount":10}`))
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			inv := aiActionInvocation(req)
			if inv.RawArgs != "--geser 10 sakura" {
				t.Fatalf("raw args=%q", inv.RawArgs)
			}
			if len(inv.Args) != 3 || inv.Args[0] != "--geser" || inv.Args[1] != "10" || inv.Args[2] != "sakura" {
				t.Fatalf("args=%q", inv.Args)
			}
			req, err = actionBySource(t, source).Build(json.RawMessage(`{"query":"sakura"}`))
			if err != nil {
				t.Fatalf("Build absent: %v", err)
			}
			if got := aiActionInvocation(req).RawArgs; got != "--geser 1 sakura" {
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
	a.pending.search.Fetch = tr.fetch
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
			a, replies, media, tr, event := runSearchCountTurn(t, "count-open-"+tc.name, "action_openimg", tc.args)
			assertSearchCountTurn(t, a, replies, media, tr, event, tc.want, -1)
			if got := tr.param("api.openverse.org", "page_size"); got != tc.count {
				t.Fatalf("provider page_size=%q, want %q", got, tc.count)
			}
			if got := tr.param("api.openverse.org", "q"); got != "sakura" {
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
		{"safebooru", "action_safebooru", `{"query":"sakura","amount":10}`, 10, -1,
			"safebooru.org", "limit", "10", "safebooru.org", "tags", "sakura"},
		{"danbooru", "action_danbooru", `{"query":"sakura","amount":10}`, 10, -1,
			"danbooru.donmai.us", "limit", "10", "danbooru.donmai.us", "tags", "rating:general sakura"},
		{"waifu", "action_waifu", `{"query":"sakura","amount":10}`, 10, -1,
			"api.waifu.im", "limit", "10", "api.waifu.im", "included_tags", "sakura"},
		{"neko", "action_neko", `{"query":"sakura","amount":10}`, 10, -1,
			"api.nekosapi.com", "limit", "10", "", "", ""},
		{"pinterest", "action_pinterest", `{"query":"sakura","amount":10}`, 10, -1,
			"", "", "", "/api/search/pinterest-image", "query", "sakura"},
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
		})
	}
}

func TestAIImageSearchCountGoogleBlocked(t *testing.T) {
	_, _, media, tr, _ := runSearchCountTurn(t, "count-gis", "action_googleimage", `{"query":"sakura","amount":10}`)
	if got := media.count(func(m *bridgeMedia) int { return m.images }); got != 10 {
		t.Fatalf("google images sent=%d, want 10", got)
	}
	if got := tr.param("/api/search/google-image", "query"); got != "sakura" {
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
	a.pending.search.Fetch = tr.fetch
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
	if got := tr.param("/api/search/pinterest-video", "query"); got != "sakura" {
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
	a.pending.search.Fetch = tr.fetch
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
	if got := tr.param("/api/search/pinterest-image", "query"); got != "sakura" {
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
	a.pending.search.Fetch = tr.fetch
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
	if got := tr.param("/api/search/pinterest-image", "query"); got != "sakura" {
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
