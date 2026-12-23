// rhinapi_media_tools_test.go — focused wire proofs for the R5a media-tool
// migration: canonical RhinAPI routes/params, one staging upload, honest local
// caps, typed service errors, and no legacy dual-network fallback.
package commands

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func rhinAPIBinaryResponse(r *http.Request, status int, contentType string, body []byte) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", contentType)
	h.Set("X-Request-ID", "req-binary")
	h.Set("X-Rhin-Provider", "termai")
	h.Set("X-Rhin-Attempts", "1")
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Request:    r,
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
}

// setRhinAPI swaps the harness client for a focused fake while still recording
// every request/body for assertions.
func (h *mediaToolsHarness) setRhinAPI(t *testing.T, transport http.RoundTripper) {
	t.Helper()
	h.m.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body []byte
		if r.Body != nil {
			var err error
			body, err = io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		rec := rhinAPIRequestRecord{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: body}
		h.rhinRequests = append(h.rhinRequests, rec)
		if r.Method == http.MethodPost {
			h.postBodies = append(h.postBodies, body)
		}
		return transport.RoundTrip(r)
	}))
}

func (rec rhinAPIRequestRecord) query() url.Values {
	q, _ := url.ParseQuery(rec.Query)
	return q
}

func rhinAPICanonicalJSON(data string) string {
	return `{"data":` + data + `,"meta":{"request_id":"req-test","provider":"termai","attempts":1,"cached":false,"latency_ms":1}}`
}

func TestRhinAPIMediaToolsImageRoutes(t *testing.T) {
	cases := []struct {
		name       string
		cmd        string
		args       string
		wantPath   string
		wantQuery  map[string]string
		wantImages int
		wantReply  string
	}{
		{
			name: "removebg", cmd: "removebg", wantPath: "/v1/ai/image-edit",
			wantQuery:  map[string]string{"style": "removebg", "image_url": "https://cdn.termai.cc/f/upload.png"},
			wantImages: 1,
		},
		{
			name: "remini", cmd: "remini", wantPath: "/v1/ai/image-edit",
			wantQuery:  map[string]string{"style": "remini", "image_url": "https://cdn.termai.cc/f/upload.png"},
			wantImages: 1,
		},
		{
			name: "enhance default", cmd: "enhance", wantPath: "/v1/ai/image-edit",
			wantQuery: map[string]string{"style": "enhance", "enhance_type": "stdx4",
				"image_url": "https://cdn.termai.cc/f/upload.png"},
			wantImages: 1,
		},
		{
			name: "enhance explicit", cmd: "enhance", args: "cf", wantPath: "/v1/ai/image-edit",
			wantQuery: map[string]string{"style": "enhance", "enhance_type": "cf",
				"image_url": "https://cdn.termai.cc/f/upload.png"},
			wantImages: 1,
		},
		{
			name: "img2prompt", cmd: "img2prompt", wantPath: "/v1/ai/image-text",
			wantQuery: map[string]string{"mode": "prompt", "image_url": "https://cdn.termai.cc/f/upload.png"},
			wantReply: "a small red square",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			cc := h.cc(tc.cmd, ingest.MediaImage, tc.args)
			var err error
			switch tc.cmd {
			case "removebg":
				err = h.m.removeBgCmd()(context.Background(), cc)
			case "remini":
				err = h.m.reminiCmd()(context.Background(), cc)
			case "enhance":
				err = h.m.enhanceCmd()(context.Background(), cc)
			case "img2prompt":
				err = h.m.img2PromptCmd()(context.Background(), cc)
			}
			if err != nil {
				t.Fatalf("%s: %v", tc.cmd, err)
			}
			if len(h.rhinRequests) != 2 {
				t.Fatalf("RhinAPI requests = %+v, want upload + service", h.rhinRequests)
			}
			up, svc := h.rhinRequests[0], h.rhinRequests[1]
			if up.Method != http.MethodPost || up.Path != "/v1/tools/tourl" || up.Query != "" {
				t.Fatalf("upload request = %+v, want POST /v1/tools/tourl without query", up)
			}
			if !bytes.Equal(up.Body, toolPNG()) {
				t.Fatalf("upload body = %d bytes, want the raw image bytes", len(up.Body))
			}
			if svc.Method != http.MethodGet || svc.Path != tc.wantPath {
				t.Fatalf("service request = %+v, want GET %s", svc, tc.wantPath)
			}
			q := svc.query()
			for k, want := range tc.wantQuery {
				if got := q.Get(k); got != want {
					t.Errorf("%s query %s = %q, want %q", tc.cmd, k, got, want)
				}
			}
			if h.gets != 0 {
				t.Fatalf("legacy provider GETs = %d, want 0", h.gets)
			}
			if len(h.media.images) != tc.wantImages {
				t.Fatalf("images sent = %d, want %d", len(h.media.images), tc.wantImages)
			}
			if tc.wantReply != "" {
				if len(h.msgr.replies) != 1 || h.msgr.replies[0] != tc.wantReply {
					t.Fatalf("replies = %q, want %q", h.msgr.replies, tc.wantReply)
				}
			}
		})
	}
}

func TestRhinAPIMediaToolsReminiProcessingTimeMetadata(t *testing.T) {
	for _, tc := range []struct {
		name        string
		header      string
		wantCaption string
	}{
		{"present", "1.23s", "Response Time: 1.23s"},
		{"absent", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/v1/ai/image-edit" {
					resp := rhinAPIBinaryResponse(r, http.StatusOK, "image/png", toolPNG())
					if tc.header != "" {
						resp.Header.Set("X-Rhin-Processing-Time", tc.header)
					}
					return resp, nil
				}
				return h.routeRhinAPI(r), nil
			}))
			cc := h.cc("remini", ingest.MediaImage, "")
			if err := h.m.reminiCmd()(context.Background(), cc); err != nil {
				t.Fatalf("remini: %v", err)
			}
			if len(h.media.imageCaptions) != 1 || h.media.imageCaptions[0] != tc.wantCaption {
				t.Fatalf("captions = %q, want %q", h.media.imageCaptions, tc.wantCaption)
			}
		})
	}
}

func TestRhinAPIMediaToolsObjectDetectionRouteAndBounds(t *testing.T) {
	h := newMediaToolsHarness(t)
	captioner := &captionMedia{}
	h.m.deps.Media = captioner
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/detect" {
			return rhinAPIJSONResponse(r, http.StatusOK,
				`{"data":{"mode":"object","status":"ok","image_url":"https://cdn.termai.cc/obj.png","items":[`+
					`{"label":"cat","score":0.91,"bounds":{"x":1,"y":2}},`+
					`{"label":"dog","score":0.5}]},"meta":{"request_id":"req-detect","provider":"termai"}}`), nil
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("objectdetection", ingest.MediaImage, "")
	if err := h.m.objectDetectionCmd()(context.Background(), cc); err != nil {
		t.Fatalf("objectdetection: %v", err)
	}
	if len(h.rhinRequests) != 2 || h.rhinRequests[0].Path != "/v1/tools/tourl" ||
		h.rhinRequests[1].Method != http.MethodGet || h.rhinRequests[1].Path != "/v1/ai/detect" {
		t.Fatalf("RhinAPI requests = %+v, want upload then detect", h.rhinRequests)
	}
	q := h.rhinRequests[1].query()
	if q.Get("mode") != "object" || q.Get("image_url") != "https://cdn.termai.cc/f/upload.png" {
		t.Fatalf("detect query = %v", q)
	}
	caption := captioner.lastCaption
	for _, want := range []string{"*Hasil Deteksi*", "- *Jumlah objek*:", "*Objek 1*", "- *Nama*: cat", "- *Tingkat kecocokan*: 91%", "- *Posisi*: x 1, y 2", "*Objek 2*", "- *Nama*: dog"} {
		if !strings.Contains(caption, want) {
			t.Fatalf("caption missing %q:\n%s", want, caption)
		}
	}
	for _, banned := range []string{"lebar", "tinggi"} {
		if strings.Contains(caption, banned) {
			t.Fatalf("caption must omit absent bounds coordinates: found %q\n%s", banned, caption)
		}
	}
	if len(captioner.images) != 1 {
		t.Fatalf("images sent = %d, want 1", len(captioner.images))
	}
}

func TestRhinAPIMediaToolsWireAuthAndNoKeyInQuery(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if got := r.Header.Get("Authorization"); got != "Bearer synthetic-rhinapi-key" {
			t.Errorf("Authorization = %q, want RhinAPI bearer", got)
		}
		if strings.Contains(r.URL.RawQuery, "synthetic-rhinapi-key") || r.URL.Query().Has("key") {
			t.Errorf("key leaked into query: %q", r.URL.RawQuery)
		}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/tools/tourl" {
			if got := r.Header.Get("Content-Type"); got != "application/octet-stream" {
				t.Errorf("upload Content-Type = %q", got)
			}
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("removebg", ingest.MediaImage, "")
	if err := h.m.removeBgCmd()(context.Background(), cc); err != nil {
		t.Fatalf("removebg: %v", err)
	}
	if len(h.rhinRequests) != 2 || len(h.media.images) != 1 {
		t.Fatalf("requests=%d images=%d, want 2/1", len(h.rhinRequests), len(h.media.images))
	}
}

func TestRhinAPIMediaToolsImg2PromptServiceErrorNoRetry(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/image-text" {
			return rhinAPIJSONResponse(r, http.StatusTooManyRequests,
				`{"error":{"code":"rate_limited","message":"SECRET","retryable":true,"outcome_unknown":false},"meta":{"request_id":"req-429"}}`), nil
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("img2prompt", ingest.MediaImage, "")
	err := h.m.img2PromptCmd()(context.Background(), cc)
	requireNotUsage(t, err)
	if !cc.MediaFailed() || len(h.msgr.replies) != 0 {
		t.Fatalf("failed=%v replies=%v", cc.MediaFailed(), h.msgr.replies)
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests || apiErr.Code != "rate_limited" {
		t.Fatalf("err = %v, want typed rate_limited RhinAPI error", err)
	}
	if len(h.rhinRequests) != 2 {
		t.Fatalf("RhinAPI calls = %d, want upload + one service call (no retry)", len(h.rhinRequests))
	}
}

func TestRhinAPIMediaToolsAudioRoutes(t *testing.T) {
	for _, tc := range []struct {
		cmd       string
		mode      string
		wantReply string
	}{
		{"whatmusic", "whatmusic", "Nadin, Hati"},
		{"transcribe", "transcribe", "halo dunia"},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			cc := h.cc(tc.cmd, ingest.MediaAudio, "")
			var err error
			if tc.cmd == "whatmusic" {
				err = h.m.whatMusicCmd()(context.Background(), cc)
			} else {
				err = h.m.transcribeCmd()(context.Background(), cc)
			}
			if err != nil {
				t.Fatalf("%s: %v", tc.cmd, err)
			}
			if len(h.rhinRequests) != 1 {
				t.Fatalf("RhinAPI requests = %+v, want one POST", h.rhinRequests)
			}
			req := h.rhinRequests[0]
			if req.Method != http.MethodPost || req.Path != "/v1/ai/audio" || req.query().Get("mode") != tc.mode {
				t.Fatalf("audio request = %+v, want POST /v1/ai/audio mode=%s", req, tc.mode)
			}
			if string(req.Body) != "ID3audio-bytes" {
				t.Fatalf("audio body = %q, want raw audio bytes", req.Body)
			}
			if len(h.msgr.replies) != 1 || h.msgr.replies[0] != tc.wantReply {
				t.Fatalf("replies = %q, want %q", h.msgr.replies, tc.wantReply)
			}
			if len(h.media.images)+len(h.media.videos)+len(h.media.audios)+len(h.media.stickers) != 0 {
				t.Fatal("audio text route sent media")
			}
		})
	}
}

func TestRhinAPIMediaToolsAudioMissingCanonicalFieldsFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		cmd  string
		data string
	}{
		{"whatmusic-empty", "whatmusic", `{"mode":"whatmusic","title":"","artist":""}`},
		{"transcribe-empty", "transcribe", `{"mode":"transcribe","text":"  "}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/v1/ai/audio" {
					return rhinAPIJSONResponse(r, http.StatusOK, rhinAPICanonicalJSON(tc.data)), nil
				}
				return h.routeRhinAPI(r), nil
			}))
			cc := h.cc(tc.cmd, ingest.MediaAudio, "")
			var err error
			if tc.cmd == "whatmusic" {
				err = h.m.whatMusicCmd()(context.Background(), cc)
			} else {
				err = h.m.transcribeCmd()(context.Background(), cc)
			}
			requireNotUsage(t, err)
			if !cc.MediaFailed() || len(h.msgr.replies) != 0 {
				t.Fatalf("failed=%v replies=%v, want failure with no fabricated reply", cc.MediaFailed(), h.msgr.replies)
			}
		})
	}
}

func TestRhinAPIMediaToolsAudioOversizeUsageBeforePost(t *testing.T) {
	oversize := make([]byte, rhinAPIAudioMaxInput+1)
	for _, tc := range []struct {
		cmd string
		run func(h *mediaToolsHarness) dispatch.HandlerFunc
	}{
		{"whatmusic", (*mediaToolsHarness).whatMusic},
		{"transcribe", (*mediaToolsHarness).transcribe},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			h.m.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
				h.downloads++
				return oversize, "audio/mpeg", nil
			}
			cc := h.cc(tc.cmd, ingest.MediaAudio, "")
			hint := requireUsage(t, tc.run(h)(context.Background(), cc))
			for _, want := range []string{"kompres", tc.cmd} {
				if !strings.Contains(hint.Message, want) {
					t.Fatalf("hint = %q, want %q", hint.Message, want)
				}
			}
			if len(h.rhinRequests) != 0 || cc.MediaFailed() || len(h.msgr.replies) != 0 {
				t.Fatalf("oversize audio did work: requests=%d failed=%v replies=%v",
					len(h.rhinRequests), cc.MediaFailed(), h.msgr.replies)
			}
		})
	}
}

func TestRhinAPIMediaToolsAudioTypedErrorNoRetry(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/audio" {
			return rhinAPIJSONResponse(r, http.StatusServiceUnavailable,
				`{"error":{"code":"upstream_unavailable","message":"SECRET","retryable":false,"outcome_unknown":true},"meta":{"request_id":"req-503"}}`), nil
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("transcribe", ingest.MediaAudio, "")
	err := h.m.transcribeCmd()(context.Background(), cc)
	requireNotUsage(t, err)
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || !apiErr.OutcomeUnknown || apiErr.Code != "upstream_unavailable" {
		t.Fatalf("err = %v, want typed outcome_unknown RhinAPI error", err)
	}
	if len(h.rhinRequests) != 1 || !cc.MediaFailed() || len(h.msgr.replies) != 0 {
		t.Fatalf("requests=%d failed=%v replies=%v, want one POST and failure",
			len(h.rhinRequests), cc.MediaFailed(), h.msgr.replies)
	}
}

func TestRhinAPIMediaToolsNGLRouteAndCaps(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      string
		wantText  string
		wantEmoji string
		wantBG    string
	}{
		{"defaults", "halo", "halo", "ios", "light"},
		{"flags", "halo --emoji=whatsapp --backgroundColor=dark", "halo", "whatsapp", "dark"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			cc := h.cc("ngl", ingest.MediaNone, tc.args)
			if err := h.m.nglCmd()(context.Background(), cc); err != nil {
				t.Fatalf("ngl: %v", err)
			}
			if len(h.rhinRequests) != 1 {
				t.Fatalf("RhinAPI requests = %+v, want one GET", h.rhinRequests)
			}
			req := h.rhinRequests[0]
			if req.Method != http.MethodGet || req.Path != "/v1/maker/chat" {
				t.Fatalf("ngl request = %+v, want GET /v1/maker/chat", req)
			}
			q := req.query()
			for k, want := range map[string]string{
				"style": "ngl", "text": tc.wantText, "emoji_type": tc.wantEmoji, "background": tc.wantBG,
			} {
				if got := q.Get(k); got != want {
					t.Errorf("ngl query %s = %q, want %q", k, got, want)
				}
			}
			if h.gets != 0 || len(h.media.images) != 1 {
				t.Fatalf("legacy gets=%d images=%d, want 0/1", h.gets, len(h.media.images))
			}
		})
	}

	for _, tc := range []struct {
		name string
		cmd  string
		args string
	}{
		{"ngl-text-cap", "ngl", strings.Repeat("a", rhinAPIMakerChatMaxText+1)},
		{"ngl-emoji-cap", "ngl", "halo --emoji=" + strings.Repeat("e", rhinAPIMakerOptionMaxLen+1)},
		{"ngl-background-cap", "ngl", "halo --backgroundColor=" + strings.Repeat("b", rhinAPIMakerOptionMaxLen+1)},
		{"brat-text-cap", "brat", strings.Repeat("a", rhinAPIMakerBratMaxText+1)},
		{"brat-emoji-cap", "brat", "halo --emoji=" + strings.Repeat("e", rhinAPIMakerOptionMaxLen+1)},
		{"bratv-text-cap", "bratv", strings.Repeat("a", rhinAPIMakerBratMaxText+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			cc := h.cc(tc.cmd, ingest.MediaNone, tc.args)
			var err error
			switch tc.cmd {
			case "ngl":
				err = h.m.nglCmd()(context.Background(), cc)
			case "brat":
				err = h.m.bratCmd()(context.Background(), cc)
			default:
				err = h.m.bratvCmd()(context.Background(), cc)
			}
			_ = requireUsage(t, err)
			if len(h.rhinRequests) != 0 || cc.MediaFailed() || len(h.media.images)+len(h.media.stickers) != 0 {
				t.Fatalf("over-cap %s did work: requests=%d failed=%v", tc.cmd, len(h.rhinRequests), cc.MediaFailed())
			}
		})
	}
}

func TestRhinAPIMediaToolsBratBratvRoutes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cmd       string
		args      string
		wantText  string
		wantHD    string
		wantAnim  string
		wantEmoji string
	}{
		{"brat", "brat", "halo --emoji=whatsapp", "halo", "false", "0", "whatsapp"},
		{"brathd", "brathd", "halo", "halo", "true", "0", "ios"},
		{"bratv", "bratv", "halo dunia", "halo dunia", "false", "1", "ios"},
		{"bratvidhd", "bratvidhd", "halo dunia", "halo dunia", "true", "1", "ios"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			cc := h.cc(tc.cmd, ingest.MediaNone, tc.args)
			var err error
			if tc.cmd == "brat" || tc.cmd == "brathd" {
				err = h.m.bratCmd()(context.Background(), cc)
			} else {
				err = h.m.bratvCmd()(context.Background(), cc)
			}
			if err != nil {
				t.Fatalf("%s: %v", tc.cmd, err)
			}
			if len(h.rhinRequests) != 1 {
				t.Fatalf("RhinAPI requests = %+v, want one GET", h.rhinRequests)
			}
			req := h.rhinRequests[0]
			if req.Method != http.MethodGet || req.Path != "/v1/maker/brat" {
				t.Fatalf("brat request = %+v, want GET /v1/maker/brat", req)
			}
			q := req.query()
			for k, want := range map[string]string{
				"text": tc.wantText, "hd": tc.wantHD, "animated": tc.wantAnim, "emoji_type": tc.wantEmoji,
			} {
				if got := q.Get(k); got != want {
					t.Errorf("brat query %s = %q, want %q", k, got, want)
				}
			}
			if h.gets != 0 || len(h.media.stickers) != 1 || len(h.media.images) != 0 {
				t.Fatalf("legacy gets=%d stickers=%d images=%d, want 0/1/0",
					h.gets, len(h.media.stickers), len(h.media.images))
			}
		})
	}
}

func TestRhinAPIMediaToolsVideoEnhanceRoute(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("vhd", ingest.MediaVideo, "")
	if err := h.m.videoEnhanceCmd()(context.Background(), cc); err != nil {
		t.Fatalf("vhd: %v", err)
	}
	if len(h.rhinRequests) != 1 {
		t.Fatalf("RhinAPI requests = %+v, want one POST", h.rhinRequests)
	}
	req := h.rhinRequests[0]
	if req.Method != http.MethodPost || req.Path != "/v1/ai/video-enhance" || req.Query != "" {
		t.Fatalf("vhd request = %+v, want POST /v1/ai/video-enhance without query", req)
	}
	if !bytes.Equal(req.Body, toolVideo()) {
		t.Fatal("vhd POST body must be the raw video bytes")
	}
	if h.gets != 0 || len(h.media.videos) != 1 {
		t.Fatalf("legacy gets=%d videos=%d, want 0/1", h.gets, len(h.media.videos))
	}
}

func TestRhinAPIMediaToolsVideoEnhanceServiceCapUsageBeforePost(t *testing.T) {
	h := newMediaToolsHarness(t)
	video := append(append([]byte{}, toolVideo()...), make([]byte, rhinAPIVideoEnhanceMaxInput+1-len(toolVideo()))...)
	h.m.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		h.downloads++
		return video, "video/mp4", nil
	}
	cc := h.cc("vhd", ingest.MediaVideo, "")
	hint := requireUsage(t, h.m.videoEnhanceCmd()(context.Background(), cc))
	for _, want := range []string{"kompres", "vhd"} {
		if !strings.Contains(hint.Message, want) {
			t.Fatalf("hint = %q, want %q", hint.Message, want)
		}
	}
	if len(h.rhinRequests) != 0 || cc.MediaFailed() || len(h.media.videos) != 0 {
		t.Fatalf("over-cap video did work: requests=%d failed=%v videos=%d",
			len(h.rhinRequests), cc.MediaFailed(), len(h.media.videos))
	}
}

func TestRhinAPIMediaToolsVideoEnhanceTimeoutNote(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.m.videoEnhanceLimit = 10 * time.Millisecond
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/video-enhance" {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("vhd", ingest.MediaVideo, "")
	err := h.m.videoEnhanceCmd()(context.Background(), cc)
	note := vhdFailureNote(t, err)
	if !strings.Contains(note.Note, "kelamaan") || !note.ExplainNoop {
		t.Fatalf("timeout note = %+v, want honest timeout note", note)
	}
	if !errors.Is(err, context.DeadlineExceeded) || !cc.MediaFailed() || len(h.media.videos) != 0 {
		t.Fatalf("timeout err=%v failed=%v videos=%d", err, cc.MediaFailed(), len(h.media.videos))
	}
	if len(h.rhinRequests) != 1 {
		t.Fatalf("RhinAPI calls = %d, want one POST", len(h.rhinRequests))
	}
}

func TestRhinAPIMediaToolsVideoEnhanceTypedErrorPreservesOutcome(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/video-enhance" {
			return rhinAPIJSONResponse(r, http.StatusServiceUnavailable,
				`{"error":{"code":"upstream_unavailable","message":"SECRET","retryable":false,"outcome_unknown":true},"meta":{"request_id":"req-503"}}`), nil
		}
		return h.routeRhinAPI(r), nil
	}))
	cc := h.cc("vhd", ingest.MediaVideo, "")
	err := h.m.videoEnhanceCmd()(context.Background(), cc)
	note := vhdFailureNote(t, err)
	for _, banned := range []string{"SECRET", "fixture-key", "https://"} {
		if strings.Contains(note.Note, banned) {
			t.Fatalf("note leaked %q: %q", banned, note.Note)
		}
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || !apiErr.OutcomeUnknown || apiErr.Status != http.StatusServiceUnavailable {
		t.Fatalf("err = %v, want typed outcome_unknown RhinAPI error", err)
	}
	if len(h.rhinRequests) != 1 || !cc.MediaFailed() || len(h.media.videos) != 0 {
		t.Fatalf("requests=%d failed=%v videos=%d, want one POST and failure",
			len(h.rhinRequests), cc.MediaFailed(), len(h.media.videos))
	}
}

func TestRhinAPIMediaToolsNilClientNoWorkBeforeDownload(t *testing.T) {
	for _, tc := range []struct {
		name string
		cmd  string
		kind ingest.MediaKind
		args string
	}{
		{"removebg", "removebg", ingest.MediaImage, ""},
		{"remini", "remini", ingest.MediaImage, ""},
		{"enhance", "enhance", ingest.MediaImage, ""},
		{"objectdetection", "objectdetection", ingest.MediaImage, ""},
		{"img2prompt", "img2prompt", ingest.MediaImage, ""},
		{"whatmusic", "whatmusic", ingest.MediaAudio, ""},
		{"transcribe", "transcribe", ingest.MediaAudio, ""},
		{"vhd", "vhd", ingest.MediaVideo, ""},
		{"ngl", "ngl", ingest.MediaNone, "halo"},
		{"brat", "brat", ingest.MediaNone, "halo"},
		{"bratv", "bratv", ingest.MediaNone, "halo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			h.m.deps.RhinAPI = nil
			cc := h.cc(tc.cmd, tc.kind, tc.args)
			var err error
			switch tc.cmd {
			case "removebg":
				err = h.m.removeBgCmd()(context.Background(), cc)
			case "remini":
				err = h.m.reminiCmd()(context.Background(), cc)
			case "enhance":
				err = h.m.enhanceCmd()(context.Background(), cc)
			case "objectdetection":
				err = h.m.objectDetectionCmd()(context.Background(), cc)
			case "img2prompt":
				err = h.m.img2PromptCmd()(context.Background(), cc)
			case "whatmusic":
				err = h.m.whatMusicCmd()(context.Background(), cc)
			case "transcribe":
				err = h.m.transcribeCmd()(context.Background(), cc)
			case "vhd":
				err = h.m.videoEnhanceCmd()(context.Background(), cc)
			case "ngl":
				err = h.m.nglCmd()(context.Background(), cc)
			case "brat":
				err = h.m.bratCmd()(context.Background(), cc)
			case "bratv":
				err = h.m.bratvCmd()(context.Background(), cc)
			}
			hint := requireUsage(t, err)
			if !strings.Contains(hint.Message, "fitur ini belum aktif") {
				t.Fatalf("nil RhinAPI hint = %q, want feature-unavailable usage", hint.Message)
			}
			for _, banned := range []string{"RHINAPI", "API_KEY", "XTERM"} {
				if strings.Contains(hint.Message, banned) {
					t.Fatalf("hint leaked env name %q: %q", banned, hint.Message)
				}
			}
			if h.downloads != 0 || len(h.rhinRequests) != 0 || h.gets != 0 || len(h.postBodies) != 0 {
				t.Fatalf("nil RhinAPI did work: downloads=%d requests=%d gets=%d posts=%d",
					h.downloads, len(h.rhinRequests), h.gets, len(h.postBodies))
			}
			if cc.MediaFailed() || len(h.media.images)+len(h.media.videos)+len(h.media.audios)+len(h.media.stickers) != 0 {
				t.Fatalf("nil RhinAPI failed=%v media=%d, want no failure and no media",
					cc.MediaFailed(), len(h.media.images)+len(h.media.videos)+len(h.media.audios)+len(h.media.stickers))
			}
		})
	}
}

func TestRhinAPIMediaToolsMigratedRoutesDoNotUseLegacySeams(t *testing.T) {
	for _, tc := range []struct {
		name string
		cmd  string
		kind ingest.MediaKind
		args string
	}{
		{"removebg", "removebg", ingest.MediaImage, ""},
		{"remini", "remini", ingest.MediaImage, ""},
		{"enhance", "enhance", ingest.MediaImage, ""},
		{"objectdetection", "objectdetection", ingest.MediaImage, ""},
		{"img2prompt", "img2prompt", ingest.MediaImage, ""},
		{"whatmusic", "whatmusic", ingest.MediaAudio, ""},
		{"transcribe", "transcribe", ingest.MediaAudio, ""},
		{"vhd", "vhd", ingest.MediaVideo, ""},
		{"ngl", "ngl", ingest.MediaNone, "halo"},
		{"brat", "brat", ingest.MediaNone, "halo"},
		{"bratv", "bratv", ingest.MediaNone, "halo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			h.m.u.ud.fetchGet = func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
				if tc.cmd == "objectdetection" && strings.Contains(rawURL, "cdn.termai.cc/obj.png") {
					return toolPNG(), nil
				}
				t.Fatalf("legacy GET seam called for migrated route: %s", rawURL)
				return nil, errors.New("legacy GET")
			}
			cc := h.cc(tc.cmd, tc.kind, tc.args)
			var err error
			switch tc.cmd {
			case "removebg":
				err = h.m.removeBgCmd()(context.Background(), cc)
			case "remini":
				err = h.m.reminiCmd()(context.Background(), cc)
			case "enhance":
				err = h.m.enhanceCmd()(context.Background(), cc)
			case "objectdetection":
				err = h.m.objectDetectionCmd()(context.Background(), cc)
			case "img2prompt":
				err = h.m.img2PromptCmd()(context.Background(), cc)
			case "whatmusic":
				err = h.m.whatMusicCmd()(context.Background(), cc)
			case "transcribe":
				err = h.m.transcribeCmd()(context.Background(), cc)
			case "vhd":
				err = h.m.videoEnhanceCmd()(context.Background(), cc)
			case "ngl":
				err = h.m.nglCmd()(context.Background(), cc)
			case "brat":
				err = h.m.bratCmd()(context.Background(), cc)
			case "bratv":
				err = h.m.bratvCmd()(context.Background(), cc)
			}
			if err != nil {
				t.Fatalf("%s: %v", tc.cmd, err)
			}
			if len(h.rhinRequests) == 0 {
				t.Fatalf("%s made no RhinAPI request", tc.cmd)
			}
		})
	}
}
