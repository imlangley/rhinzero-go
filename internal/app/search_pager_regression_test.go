package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

type appRhinAPITransportFunc func(*http.Request) (*http.Response, error)

func (f appRhinAPITransportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// newAppRhinAPITestClient serves synthetic RhinAPI responses in-memory through
// the public client constructor; no listener or network is opened.
func newAppRhinAPITestClient(t *testing.T, handler http.HandlerFunc) *rhinapi.Client {
	t.Helper()
	rt := appRhinAPITransportFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		handler(rec, r)
		resp := rec.Result()
		resp.Request = r
		return resp, nil
	})
	c, err := rhinapi.New("http://rhinapi.test:8090", "synthetic-rhinapi-key", &http.Client{Transport: rt})
	if err != nil {
		t.Fatalf("rhinapi test client: %v", err)
	}
	return c
}

// pagerMedia is the image surface the search family needs. It deliberately
// implements neither GalleryAlbumMessenger nor menuHeaderPreparer, so the batch
// takes the sequential path the phone saw (one image per pin).
type pagerMedia struct {
	images   [][]byte
	captions []string
}

func (m *pagerMedia) SendSticker(context.Context, string, string, []byte) error { return nil }
func (m *pagerMedia) SendImage(ctx context.Context, _, _, caption string, img []byte) error {
	m.images = append(m.images, img)
	m.captions = append(m.captions, caption)
	dispatch.RecordEffect(ctx)
	return nil
}
func (m *pagerMedia) SendVideo(context.Context, string, string, string, []byte) error { return nil }
func (m *pagerMedia) SendAudio(context.Context, string, string, []byte, bool) error   { return nil }

var _ commands.MediaMessenger = (*pagerMedia)(nil)

// pagerPNG returns a visually distinct image per index so a page can be told
// apart by its bytes after the still normalizer re-encodes it.
func pagerPNG(t *testing.T, i int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.NRGBA{R: uint8(10 + i*17), G: uint8(200 - i*9), B: uint8(40 + i*5), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png %d: %v", i, err)
	}
	return buf.Bytes()
}

// pagerTap builds the exact inbound a phone sends for a native-flow quick_reply
// tap.
func pagerTap(id, chat, sender, buttonID string) *events.Message {
	chatJID, _ := types.ParseJID(chat)
	senderJID, _ := types.ParseJID(sender)
	params, _ := json.Marshal(map[string]string{"id": buttonID})
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chatJID, Sender: senderJID},
			ID:            id,
			Timestamp:     time.Unix(1700000000, 0),
		},
		Message: &waE2E.Message{
			InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
				Body: &waE2E.InteractiveResponseMessage_Body{Text: proto.String("Lagi")},
				InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
					NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
						Name:       proto.String("quick_reply"),
						ParamsJSON: proto.String(string(params)),
						Version:    proto.Int32(3),
					},
				},
			},
		},
	}
}

// pagerButtonID decodes the quick-reply id labelled title from the pager bubble.
func pagerButtonID(t *testing.T, msg *waE2E.Message, title string) string {
	t.Helper()
	leaf, _ := ingest.UnwrapMessage(msg)
	for _, b := range leaf.GetInteractiveMessage().GetNativeFlowMessage().GetButtons() {
		var params struct {
			DisplayText string `json:"display_text"`
			ID          string `json:"id"`
		}
		if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &params); err != nil {
			t.Fatalf("button params: %v", err)
		}
		if params.DisplayText == title {
			return params.ID
		}
	}
	return ""
}

// TestPinLagiTapServesTheNextPins drives the "Lagi shows the same 1-5 again"
// complaint: .pin runs through the real dispatcher, the emitted pager id is fed
// back as a real native-flow tap, and the second batch must show pins 6-10. The
// provider fake rotates its second response, which is a POSSIBLE re-scrape
// failure mode (not an observed production payload): Pinterest takes no page
// parameter, so a re-fetch of page 2 CAN re-serve page 1 from a reordered pool.
func TestPinLagiTapServesTheNextPins(t *testing.T) {
	a, replies := e2eApp(t)
	const (
		owner = "628999999999@s.whatsapp.net"
		chat  = "6281111111111@s.whatsapp.net"
	)
	a.Env.BotOwnerNumbers = []string{owner}
	if err := a.ConfigMgr.Update(func(c *config.FileConfig) error {
		c.Cfg.BatchStyle = "album" // the phone's pager bubble, not the carousel
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// One distinct image per pin URL.
	urls := make([]string, 12)
	images := make(map[string][]byte, len(urls))
	for i := range urls {
		urls[i] = fmt.Sprintf("https://i.pinimg.com/%02d.jpg", i)
		images[urls[i]] = pagerPNG(t, i)
	}
	// A live re-scrape returns the same pool rotated: slots 6-10 of the second
	// response are exactly page 1's pins.
	rotated := append(append([]string{}, urls[5:]...), urls[:5]...)
	pinterestCalls := 0
	sc := a.pending.search
	sc.RhinAPI = newAppRhinAPITestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/search/image" ||
			r.URL.Query().Get("q") != "kucing" || r.URL.Query().Get("source") != "pinterest" {
			t.Errorf("unexpected service request %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		if r.URL.Query().Has("key") || strings.Contains(r.URL.RawQuery, "synthetic-rhinapi-key") ||
			r.Header.Get("Authorization") != "Bearer synthetic-rhinapi-key" {
			t.Errorf("service auth wrong: auth=%q query=%q", r.Header.Get("Authorization"), r.URL.RawQuery)
		}
		list := urls
		if pinterestCalls > 0 {
			list = rotated
		}
		pinterestCalls++
		items := make([]map[string]any, 0, len(list))
		for i, u := range list {
			source := fmt.Sprintf("https://pinpage.example/%02d", i)
			items = append(items, map[string]any{
				"title": fmt.Sprintf("Pin %02d", i),
				"url":   source,
				"fields": map[string]any{
					"image_url":  u,
					"source_url": source,
				},
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"items": items}})
	})
	sc.Fetch = func(_ context.Context, req search.Request) ([]byte, error) {
		if img, ok := images[req.URL]; ok {
			return img, nil
		}
		return nil, fmt.Errorf("unexpected fetch %q", req.URL)
	}

	media := &pagerMedia{}
	interactive := &captureInteractive{}
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	deps.Media = media
	deps.InteractiveSender = interactive

	if got := a.HandleInboundMessage(context.Background(), dmEvent("PIN-PAGE-1", chat, owner, ".pin kucing")); got != dispatch.ResultOK {
		t.Fatalf(".pin dispatch = %v", got)
	}
	if len(media.images) != 5 || len(interactive.sent) != 1 {
		t.Fatalf("page 1 images=%d interactive=%d, want 5/1", len(media.images), len(interactive.sent))
	}
	if pinterestCalls != 1 {
		t.Fatalf("page 1 service calls = %d, want 1", pinterestCalls)
	}
	if !strings.Contains(media.captions[0], "1-5") {
		t.Fatalf("page 1 caption = %q, want the 1-5 range", media.captions[0])
	}
	nextID := pagerButtonID(t, interactive.sent[0], "Lagi")
	if nextID == "" {
		t.Fatal("page 1 pager has no Lagi button")
	}
	page1 := append([][]byte(nil), media.images...)

	if got := a.HandleInboundMessage(context.Background(), pagerTap("PIN-TAP-1", chat, owner, nextID)); got != dispatch.ResultOK {
		t.Fatalf("Lagi tap dispatch = %v", got)
	}
	if len(media.images) != 10 {
		t.Fatalf("after tap images=%d, want 10", len(media.images))
	}
	if pinterestCalls != 1 {
		t.Fatalf("Lagi tap called service again: calls=%d, want cached pool", pinterestCalls)
	}
	if len(interactive.sent) != 2 {
		t.Fatalf("after tap interactive=%d, want the page-2 pager", len(interactive.sent))
	}
	if !strings.Contains(media.captions[5], "6-10") {
		t.Fatalf("page 2 caption = %q, want the 6-10 range", media.captions[5])
	}
	for i, got := range media.images[5:] {
		for j, prev := range page1 {
			if bytes.Equal(got, prev) {
				t.Fatalf("page 2 image %d repeats page 1 image %d: Lagi re-served page 1", i, j)
			}
		}
	}
	if got := pagerButtonID(t, interactive.sent[1], "Sebelumnya"); got != "" {
		t.Fatal("page 2 pager still offers a redundant Sebelumnya button")
	}
	if got := pagerButtonID(t, interactive.sent[1], "Lagi"); got == "" {
		t.Fatal("page 2 pager lost the Lagi button")
	}
	if len(replies.texts) != 0 {
		t.Fatalf("paging sent extra text bubbles: %v", replies.texts)
	}
}
