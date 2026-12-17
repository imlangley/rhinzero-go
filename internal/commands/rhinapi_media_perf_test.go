package commands

// Baseline-only benchmark harness for RhinAPI-backed command handlers.
// No production code is touched. Every call goes through the real handler and
// the real RhinAPI client with an in-memory RoundTripper; there is no network,
// no WA session and no private config.

import (
	"bytes"
	"context"
	"image"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/HugoSmits86/nativewebp"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

type mediaPerfHarness struct {
	m       *mediaToolsRegistry
	media   *fakeMedia
	msgr    *captureMessenger
	gets    int
	raj     int
	reqs    []rhinAPIRequestRecord
	png     []byte
	video   []byte
	sticker []byte
}

func newMediaPerfHarness(b *testing.B) *mediaPerfHarness {
	b.Helper()
	media := &fakeMedia{}
	msgr := &captureMessenger{}
	sticker, err := mediaPerfStickerWebP()
	if err != nil {
		b.Fatalf("webp fixture: %v", err)
	}
	h := &mediaPerfHarness{media: media, msgr: msgr, png: toolPNG(), video: toolVideo(), sticker: sticker}
	deps := &Deps{
		Media: media,
		DownloadMedia: func(_ context.Context, env ingest.Envelope) ([]byte, string, error) {
			h.raj++
			switch env.Media.Kind {
			case ingest.MediaAudio, ingest.MediaVoiceNote:
				return []byte("ID3audio-bytes"), "audio/mpeg", nil
			case ingest.MediaVideo, ingest.MediaGif:
				return h.video, "video/mp4", nil
			default:
				return h.png, "image/png", nil
			}
		},
		Env: &config.Env{XTermAPIKey: "perf-xterm-key", XTermAPIURL: "http://93.184.216.34"},
		ProviderLookup: func(context.Context, string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		},
	}
	rh, err := rhinapi.New("http://rhinapi.test:8090", "perf-key", &http.Client{
		Transport: rhinAPIRoundTripFunc(h.routeRhinAPI),
	})
	if err != nil {
		b.Fatalf("rhinapi client: %v", err)
	}
	deps.RhinAPI = rh
	h.m = newMediaToolsRegistry(deps)
	h.m.u.ud.fetchGet = func(_ context.Context, raw string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		h.gets++
		if strings.HasSuffix(raw, ".mp4") {
			return h.video, nil
		}
		return h.png, nil
	}
	return h
}

func (h *mediaPerfHarness) reset() {
	h.gets = 0
	h.raj = 0
	h.reqs = h.reqs[:0]
	h.media.images = h.media.images[:0]
	h.media.imageCaptions = h.media.imageCaptions[:0]
	h.media.videos = h.media.videos[:0]
	h.media.audios = h.media.audios[:0]
	h.media.stickers = h.media.stickers[:0]
	h.media.replies = h.media.replies[:0]
	h.media.reactions = h.media.reactions[:0]
	h.msgr.replies = h.msgr.replies[:0]
	h.msgr.replyMeta = h.msgr.replyMeta[:0]
}

func (h *mediaPerfHarness) cc(cmd string, kind ingest.MediaKind, args string) *dispatch.CommandContext {
	return &dispatch.CommandContext{
		Envelope: ingest.Envelope{
			ChatJID: "c", MessageID: "m", SenderJID: "628@s.whatsapp.net",
			Command: cmd, RawArgs: args, Args: strings.Fields(args),
			Media: ingest.MediaInfo{Kind: kind, MimeType: "image/png"},
		},
		Reply: h.msgr,
	}
}

func (h *mediaPerfHarness) routeRhinAPI(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		var err error
		body, err = io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
	}
	h.reqs = append(h.reqs, rhinAPIRequestRecord{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: body,
	})
	switch r.URL.Path {
	case "/v1/tools/tourl":
		return rhinAPIJSONResponse(r, http.StatusOK, rhinAPIUploadJSON("https://93.184.216.34/dl/perf/x.png", "perf")), nil
	case "/v1/ai/image-edit", "/v1/maker/chat", "/v1/maker/image", "/v1/maker/text-effect":
		return rhinAPIBinaryResponse(r, http.StatusOK, "image/png", h.png), nil
	case "/v1/maker/brat":
		return rhinAPIBinaryResponse(r, http.StatusOK, "image/webp", h.sticker), nil
	case "/v1/ai/video-enhance", "/v1/ai/video-compress":
		return rhinAPIBinaryResponse(r, http.StatusOK, "video/mp4", h.video), nil
	case "/v1/ai/detect":
		if r.URL.Query().Get("mode") == "ai-text" {
			return rhinAPIJSONResponse(r, http.StatusOK, rhinAPICanonicalJSON(`{"mode":"ai-text","status":"ok","verdict":"human","text":"baseline text","items":[{"label":"ai","score":0.1}]}`)), nil
		}
		return rhinAPIJSONResponse(r, http.StatusOK, rhinAPICanonicalJSON(`{"status":"ok","image_url":"https://93.184.216.34/dl/perf/out.png","items":[{"label":"object","score":0.99}]}`)), nil
	case "/v1/ai/image-text", "/v1/ai/translate":
		return rhinAPIJSONResponse(r, http.StatusOK, rhinAPICanonicalJSON(`{"text":"baseline text"}`)), nil
	case "/v1/ai/audio":
		if r.URL.Query().Get("mode") == "whatmusic" {
			return rhinAPIJSONResponse(r, http.StatusOK, rhinAPICanonicalJSON(`{"title":"Song","artist":"Artist"}`)), nil
		}
		return rhinAPIJSONResponse(r, http.StatusOK, rhinAPICanonicalJSON(`{"text":"baseline transcript"}`)), nil
	case "/v1/tools/transcript":
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"title":"t","channel":"c","text":"","lines":[{"start":"0","duration":"1","text":"hello"}]}}`), nil
	default:
		return rhinAPIJSONResponse(r, http.StatusNotFound, `{"error":"unmapped benchmark route"}`), nil
	}
}

var (
	mediaPerfWebPOnce sync.Once
	mediaPerfWebPData []byte
	mediaPerfWebPErr  error
)

// mediaPerfStickerWebP is a valid 512x512 static WebP so brat/bratv take the
// in-process webp fast path (no cwebp/ffmpeg process during timing).
func mediaPerfStickerWebP() ([]byte, error) {
	mediaPerfWebPOnce.Do(func() {
		var buf bytes.Buffer
		img := image.NewNRGBA(image.Rect(0, 0, 512, 512))
		if err := nativewebp.Encode(&buf, img, nil); err != nil {
			mediaPerfWebPErr = err
			return
		}
		mediaPerfWebPData = buf.Bytes()
	})
	return mediaPerfWebPData, mediaPerfWebPErr
}

type mediaPerfCase struct {
	name     string
	handler  func(h *mediaPerfHarness) dispatch.HandlerFunc
	cc       func(h *mediaPerfHarness) *dispatch.CommandContext
	requests int
	outputs  int
}

func mediaPerfRun(b *testing.B, tc mediaPerfCase) {
	b.Helper()
	b.Run(tc.name, func(b *testing.B) {
		h := newMediaPerfHarness(b)
		hf := tc.handler(h)
		cc := tc.cc(h)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			h.reset()
			if err := hf(context.Background(), cc); err != nil {
				b.Fatalf("handler: %v", err)
			}
		}
		b.StopTimer()
		if len(h.reqs) != tc.requests {
			b.Fatalf("RhinAPI requests = %d, want %d", len(h.reqs), tc.requests)
		}
		out := len(h.media.images) + len(h.media.videos) + len(h.media.audios) +
			len(h.media.stickers) + len(h.media.replies) + len(h.msgr.replies)
		if out != tc.outputs {
			b.Fatalf("outputs = %d, want %d (images=%d videos=%d stickers=%d replies=%d msgr=%d)",
				out, tc.outputs, len(h.media.images), len(h.media.videos),
				len(h.media.stickers), len(h.media.replies), len(h.msgr.replies))
		}
	})
}

func mediaPerfImageCC(cmd, args string) func(*mediaPerfHarness) *dispatch.CommandContext {
	return func(h *mediaPerfHarness) *dispatch.CommandContext {
		return h.cc(cmd, ingest.MediaImage, args)
	}
}

func BenchmarkRhinAPIPerfMediaTools(b *testing.B) {
	cases := []mediaPerfCase{
		{"brat", func(h *mediaPerfHarness) dispatch.HandlerFunc { return h.m.bratCmd() },
			mediaPerfImageCC("brat", "benchmark"), 1, 1},
		{"bratv", func(h *mediaPerfHarness) dispatch.HandlerFunc { return h.m.bratvCmd() },
			mediaPerfImageCC("bratvid", "benchmark"), 1, 1},
		{"ngl", func(h *mediaPerfHarness) dispatch.HandlerFunc { return h.m.nglCmd() },
			mediaPerfImageCC("ngl", "benchmark"), 1, 1},
		{"removebg", func(h *mediaPerfHarness) dispatch.HandlerFunc { return h.m.removeBgCmd() },
			mediaPerfImageCC("removebg", ""), 2, 1},
		{"remini", func(h *mediaPerfHarness) dispatch.HandlerFunc { return h.m.reminiCmd() },
			mediaPerfImageCC("remini", ""), 2, 1},
		{"enhance", func(h *mediaPerfHarness) dispatch.HandlerFunc { return h.m.enhanceCmd() },
			mediaPerfImageCC("enhance", ""), 2, 1},
		{"vhd", func(h *mediaPerfHarness) dispatch.HandlerFunc { return h.m.videoEnhanceCmd() },
			func(h *mediaPerfHarness) *dispatch.CommandContext { return h.cc("vhd", ingest.MediaVideo, "") }, 1, 1},
		{"object_detection", func(h *mediaPerfHarness) dispatch.HandlerFunc { return h.m.objectDetectionCmd() },
			mediaPerfImageCC("objectdetection", ""), 2, 1},
		{"img2prompt", func(h *mediaPerfHarness) dispatch.HandlerFunc { return h.m.img2PromptCmd() },
			mediaPerfImageCC("img2prompt", ""), 2, 1},
		{"transcribe", func(h *mediaPerfHarness) dispatch.HandlerFunc { return h.m.transcribeCmd() },
			func(h *mediaPerfHarness) *dispatch.CommandContext { return h.cc("transcribe", ingest.MediaAudio, "") }, 1, 1},
		{"whatmusic", func(h *mediaPerfHarness) dispatch.HandlerFunc { return h.m.whatMusicCmd() },
			func(h *mediaPerfHarness) *dispatch.CommandContext { return h.cc("whatmusic", ingest.MediaAudio, "") }, 1, 1},
		{"offline_pinkgreen", func(h *mediaPerfHarness) dispatch.HandlerFunc {
			h.m.applyFilter = func(context.Context, []byte, string) ([]byte, error) { return h.png, nil }
			return h.m.pinkGreenCmd()
		}, mediaPerfImageCC("pinkgreen", ""), 0, 1},
	}
	for _, tc := range cases {
		mediaPerfRun(b, tc)
	}
}

func BenchmarkRhinAPIPerfMediaNew(b *testing.B) {
	newM := func(h *mediaPerfHarness) *rhinapiNewMedia {
		return &rhinapiNewMedia{mediaToolsRegistry: h.m}
	}
	cases := []mediaPerfCase{
		{"ocr", func(h *mediaPerfHarness) dispatch.HandlerFunc { return newM(h).aiTextCmd("ocr", ocrUsage) },
			mediaPerfImageCC("ocr", ""), 2, 1},
		{"describe", func(h *mediaPerfHarness) dispatch.HandlerFunc { return newM(h).aiTextCmd("describe", describeUsage) },
			mediaPerfImageCC("deskripsikan", ""), 2, 1},
		{"translate", func(h *mediaPerfHarness) dispatch.HandlerFunc { return newM(h).translateCmd() },
			func(h *mediaPerfHarness) *dispatch.CommandContext {
				return h.cc("terjemahkan", ingest.MediaNone, "en halo dunia")
			}, 1, 1},
		{"detect_text", func(h *mediaPerfHarness) dispatch.HandlerFunc { return newM(h).detectTextCmd() },
			func(h *mediaPerfHarness) *dispatch.CommandContext {
				return h.cc("deteksaiteks", ingest.MediaNone, "benchmark teks")
			}, 1, 1},
		{"edit_filter", func(h *mediaPerfHarness) dispatch.HandlerFunc { return newM(h).imageEditCmd("filter", editFilterUsage) },
			func(h *mediaPerfHarness) *dispatch.CommandContext {
				return h.cc("editfilter", ingest.MediaImage, "glow")
			}, 2, 1},
		{"colorize", func(h *mediaPerfHarness) dispatch.HandlerFunc { return newM(h).imageEditCmd("colorize", colorizeUsage) },
			mediaPerfImageCC("colorize", ""), 2, 1},
		{"unblur", func(h *mediaPerfHarness) dispatch.HandlerFunc { return newM(h).imageEditCmd("unblur", unblurUsage) },
			mediaPerfImageCC("unblur", ""), 2, 1},
		{"clay", func(h *mediaPerfHarness) dispatch.HandlerFunc { return newM(h).imageEditCmd("clay", clayUsage) },
			mediaPerfImageCC("clay", ""), 2, 1},
		{"zombie", func(h *mediaPerfHarness) dispatch.HandlerFunc { return newM(h).imageEditCmd("zombie", zombieUsage) },
			mediaPerfImageCC("zombie", ""), 2, 1},
		{"baby_two_uploads", func(h *mediaPerfHarness) dispatch.HandlerFunc { return newM(h).babyCmd() },
			func(h *mediaPerfHarness) *dispatch.CommandContext {
				cc := h.cc("baby", ingest.MediaImage, "girl")
				cc.Envelope.Quoted = &ingest.QuotedMessage{Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}}
				return cc
			}, 3, 1},
		{"video_compress", func(h *mediaPerfHarness) dispatch.HandlerFunc { return newM(h).compressVideoCmd() },
			func(h *mediaPerfHarness) *dispatch.CommandContext { return h.cc("kompresvideo", ingest.MediaVideo, "") }, 1, 1},
		{"subtitle_youtube", func(h *mediaPerfHarness) dispatch.HandlerFunc { return newM(h).subtitleCmd() },
			func(h *mediaPerfHarness) *dispatch.CommandContext {
				return h.cc("subtitleyt", ingest.MediaNone, "https://www.youtube.com/watch?v=dQw4w9WgXcQ")
			}, 1, 1},
		{"canvas", func(h *mediaPerfHarness) dispatch.HandlerFunc { return newM(h).canvasCmd() },
			func(h *mediaPerfHarness) *dispatch.CommandContext { return h.cc("canvas", ingest.MediaNone, "welcome") }, 1, 1},
		{"igqc", func(h *mediaPerfHarness) dispatch.HandlerFunc { return newM(h).chatQCCmd("igqc", igqcUsage) },
			func(h *mediaPerfHarness) *dispatch.CommandContext { return h.cc("igqc", ingest.MediaNone, "benchmark") }, 1, 1},
		{"ttqc", func(h *mediaPerfHarness) dispatch.HandlerFunc { return newM(h).chatQCCmd("ttqc", ttqcUsage) },
			func(h *mediaPerfHarness) *dispatch.CommandContext { return h.cc("ttqc", ingest.MediaNone, "benchmark") }, 1, 1},
		{"textpro", func(h *mediaPerfHarness) dispatch.HandlerFunc { return newM(h).textEffectCmd("textpro", textProUsage) },
			func(h *mediaPerfHarness) *dispatch.CommandContext {
				return h.cc("textpro", ingest.MediaNone, "https://textpro.me/x-1.html halo")
			}, 1, 1},
		{"photooxy", func(h *mediaPerfHarness) dispatch.HandlerFunc {
			return newM(h).textEffectCmd("photooxy", photoOxyUsage)
		},
			func(h *mediaPerfHarness) *dispatch.CommandContext {
				return h.cc("photooxy", ingest.MediaNone, "https://photooxy.com/x-1.html halo")
			}, 1, 1},
		{"ephoto360", func(h *mediaPerfHarness) dispatch.HandlerFunc {
			return newM(h).textEffectCmd("ephoto360", ephoto360Usage)
		},
			func(h *mediaPerfHarness) *dispatch.CommandContext {
				return h.cc("ephoto360", ingest.MediaNone, "https://ephoto360.com/x-1.html halo")
			}, 1, 1},
	}
	for _, tc := range cases {
		mediaPerfRun(b, tc)
	}
}

func BenchmarkRhinAPIPerfCanvasStyles(b *testing.B) {
	for _, style := range canvasStyles {
		style := style
		b.Run("style_"+strings.ReplaceAll(style, "-", "_"), func(b *testing.B) {
			h := newMediaPerfHarness(b)
			m := &rhinapiNewMedia{mediaToolsRegistry: h.m}
			hf := m.canvasCmd()
			cc := h.cc("canvas", ingest.MediaNone, style)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				h.reset()
				if err := hf(context.Background(), cc); err != nil {
					b.Fatalf("canvas %s: %v", style, err)
				}
			}
			b.StopTimer()
			if len(h.reqs) != 1 || len(h.media.images) != 1 {
				b.Fatalf("canvas %s requests=%d images=%d, want 1/1", style, len(h.reqs), len(h.media.images))
			}
		})
	}
}

func BenchmarkRhinAPIPerfUploadAlias(b *testing.B) {
	aliases := []struct {
		name     string
		provider string
	}{
		{"tourl", "termaicdn"},
		{"termaicdn", "termaicdn"},
		{"upload", "termaicdn"},
		{"cdn", "termaicdn"},
		{"catbox", "catbox"},
		{"tmpfile", "tmpfiles"},
		{"tmpfiles", "tmpfiles"},
	}
	for _, a := range aliases {
		b.Run(a.name, func(b *testing.B) {
			h := newMediaPerfHarness(b)
			msgr := &captureMessenger{}
			deps := &Deps{
				DownloadMedia: func(context.Context, ingest.Envelope) ([]byte, string, error) {
					return h.png, "image/png", nil
				},
				RhinAPI:        h.m.deps.RhinAPI,
				ProviderLookup: h.m.deps.ProviderLookup,
			}
			u := &utilRegistry{deps: deps, ud: newUtilDeps(deps)}
			hf := u.uploadCmd(a.provider)
			cc := &dispatch.CommandContext{
				Envelope: ingest.Envelope{
					ChatJID: "c", MessageID: "m", SenderJID: "628@s.whatsapp.net",
					Command: a.name, Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"},
				},
				Reply: msgr,
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				msgr.replies = msgr.replies[:0]
				h.reqs = h.reqs[:0]
				if err := hf(context.Background(), cc); err != nil {
					b.Fatalf("upload: %v", err)
				}
			}
			b.StopTimer()
			if len(h.reqs) != 1 || len(msgr.replies) != 1 {
				b.Fatalf("requests=%d replies=%d, want 1 upload request and one reply", len(h.reqs), len(msgr.replies))
			}
		})
	}
}
