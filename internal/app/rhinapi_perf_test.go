package app

// rhinapi_perf_test.go - adapter-side benchmarks for the boundary after a
// RhinAPI handler returns: SendImage assembly via the fake send seam and the
// internal-stage staging path (no upload, no send). All payloads are synthetic
// and bounded; no DB, socket, provider or production state is touched.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"log/slog"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow/types"
)

func rhinAPIPerfImage(tb testing.TB, w, h int, asJPEG bool) []byte {
	tb.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(((x/8 + y/8) * 8) & 0xff),
				G: uint8((x / 4) & 0xff),
				B: uint8((y / 4) & 0xff),
				A: 0xff,
			})
		}
	}
	var buf bytes.Buffer
	var err error
	if asJPEG {
		err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 82})
	} else {
		err = png.Encode(&buf, img)
	}
	if err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

type rhinAPIPerfMediaSink struct {
	calls int
	kind  wapkg.MediaKind
	size  int
	mime  string
	data  []byte
}

func (s *rhinAPIPerfMediaSink) fn(_ context.Context, _ types.JID, spec wapkg.MediaSpec) (wapkg.SendResult, error) {
	s.calls++
	s.kind = spec.Kind
	s.size = len(spec.Data)
	s.mime = spec.MimeType
	s.data = spec.Data
	return wapkg.SendResult{ID: "wamid.perf"}, nil
}

// rhinAPIPerfAdmittedContext uses the real dispatcher, outside the timer, to
// obtain the same admitted handler context the adapter sees in production.
func rhinAPIPerfAdmittedContext(b *testing.B) context.Context {
	b.Helper()
	reg := dispatch.NewRegistry()
	var captured context.Context
	if err := reg.Register(dispatch.RouteSpec{
		Name: "sticker",
		Handler: func(hctx context.Context, cc *dispatch.CommandContext) error {
			captured = hctx
			// Dispatch reports ResultFailed unless the handler leaves effect
			// evidence; mirror the real admitted fixture (bot_actions_test.go).
			cc.MarkEffect()
			return nil
		},
	}); err != nil {
		b.Fatal(err)
	}
	d := &dispatch.Dispatcher{
		Router:  reg.Freeze(),
		Credits: credits.NewService(nil),
		Owner:   func(string, string) bool { return true },
		Deduper: ingest.NewDeduper(0, 0, 0),
		Reply:   noopReply{},
		Config:  func() bool { return true },
		Logger:  slog.New(slog.DiscardHandler),
	}
	env := ingest.Envelope{
		ChatJID:   botActionChat,
		MessageID: "rhinapi-perf-in",
		SenderJID: botActionRequester,
		Command:   "sticker",
		Kind:      ingest.KindMessage,
	}
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		b.Fatalf("admitted dispatch = %v", got)
	}
	if captured == nil {
		b.Fatal("dispatcher did not capture a handler context")
	}
	return captured
}

func rhinAPIPerfStageContext(b *testing.B) (context.Context, *ai.ArtifactRegistry) {
	b.Helper()
	reg := newStageRegistry()
	ctx := ai.WithArtifactRegistry(rhinAPIPerfAdmittedContext(b), reg)
	ctx = ai.WithArtifactCapture(ctx, []string{"image", "video"})
	return ai.WithInternalStage(ctx), reg
}

// BenchmarkRhinAPIPerfAdapterSendImageFakeTransport measures adapter assembly
// (quote resolution, oversize policy, spec handoff) without a WA socket. The
// upload, thumbnail and proto marshal costs are covered in internal/wa.
func BenchmarkRhinAPIPerfAdapterSendImageFakeTransport(b *testing.B) {
	cases := []struct {
		name string
		data []byte
		mime string
	}{
		{"png-small", rhinAPIPerfImage(b, 128, 96, false), "image/png"},
		{"png-medium", rhinAPIPerfImage(b, 640, 480, false), "image/png"},
		{"jpeg-medium", rhinAPIPerfImage(b, 640, 480, true), "image/jpeg"},
	}
	ctx := context.Background()
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			sample := &rhinAPIPerfMediaSink{}
			sampleW := &waAdapter{sendMedia: sample.fn}
			if err := sampleW.SendImage(ctx, botActionChat, "", "cap", tc.data); err != nil {
				b.Fatal(err)
			}
			if sample.calls != 1 || sample.kind != wapkg.MediaKindImage || sample.size != len(tc.data) || sample.mime != tc.mime || !bytes.Equal(sample.data, tc.data) {
				b.Fatalf("sample spec calls=%d kind=%q size=%d mime=%q data=%p", sample.calls, sample.kind, sample.size, sample.mime, sample.data)
			}
			sum := sha256.Sum256(sample.data)
			b.Logf("spec golden mime=%s bytes_sha256=%x bytes=%d", sample.mime, sum, len(sample.data))
			sink := &rhinAPIPerfMediaSink{}
			w := &waAdapter{sendMedia: sink.fn}
			calls := 0
			b.ReportAllocs()
			for b.Loop() {
				if err := w.SendImage(ctx, botActionChat, "", "cap", tc.data); err != nil {
					b.Fatal(err)
				}
				calls++
				if sink.calls != calls || sink.kind != wapkg.MediaKindImage || sink.size != len(tc.data) || sink.mime != tc.mime || sink.data[len(sink.data)-1] != tc.data[len(tc.data)-1] {
					b.Fatalf("send seam calls=%d kind=%q size=%d mime=%q", sink.calls, sink.kind, sink.size, sink.mime)
				}
			}
		})
	}
}

// BenchmarkRhinAPIPerfAdapterSendImageStage measures the real internal-stage
// path: the exact produced bytes are captured into the turn registry and the
// network send seam is never reached.
func BenchmarkRhinAPIPerfAdapterSendImageStage(b *testing.B) {
	cases := []struct {
		name string
		data []byte
		mime string
	}{
		{"small", rhinAPIPerfImage(b, 128, 96, false), "image/png"},
		{"medium", rhinAPIPerfImage(b, 640, 480, true), "image/jpeg"},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			sampleCtx, sampleReg := rhinAPIPerfStageContext(b)
			sampleSink := &rhinAPIPerfMediaSink{}
			sampleW := &waAdapter{sendMedia: sampleSink.fn}
			if err := sampleW.SendImage(sampleCtx, botActionChat, "", "cap", tc.data); err != nil {
				b.Fatalf("sample stage send: %v", err)
			}
			if sampleSink.calls != 0 {
				b.Fatalf("sample stage reached fake send %d times", sampleSink.calls)
			}
			art, ok := sampleReg.TakeNewestMatching(botActionChat, botActionRequester, time.Now(),
				func(k ai.ArtifactKind) bool { return k == ai.ArtifactImage })
			if !ok {
				b.Fatal("no staged image sample")
			}
			if !bytes.Equal(art.Bytes, tc.data) || art.Mime != tc.mime {
				b.Fatalf("staged sample = id=%q kind=%q mime=%q bytes=%d", art.ID, art.Kind, art.Mime, len(art.Bytes))
			}
			sum := sha256.Sum256(art.Bytes)
			b.Logf("stage golden mime=%s bytes_sha256=%x bytes=%d", art.Mime, sum, len(art.Bytes))

			ctx, reg := rhinAPIPerfStageContext(b)
			sink := &rhinAPIPerfMediaSink{}
			w := &waAdapter{sendMedia: sink.fn}
			calls := 0
			b.ReportAllocs()
			for b.Loop() {
				if err := w.SendImage(ctx, botActionChat, "", "cap", tc.data); err != nil {
					b.Fatal(err)
				}
				calls++
				if sink.calls != 0 || reg.Revision() != calls {
					b.Fatalf("send calls=%d registry revision=%d want 0/%d", sink.calls, reg.Revision(), calls)
				}
			}
		})
	}
}

// BenchmarkRhinAPIPerfAdapterPrepareMediaLeafStage covers the picker-header
// leaf seam in its no-upload stage form: the leaf is locally built with truthful
// MIME and no fabricated url/key, which a picker can embed without a send.
func BenchmarkRhinAPIPerfAdapterPrepareMediaLeafStage(b *testing.B) {
	w := &waAdapter{}
	imageData := rhinAPIPerfImage(b, 320, 240, false)
	b.Run("image", func(b *testing.B) {
		sampleCtx, sampleReg := rhinAPIPerfStageContext(b)
		if _, err := w.PrepareMediaLeaf(sampleCtx, "image", imageData); err != nil {
			b.Fatalf("sample image leaf: %v", err)
		}
		art, ok := sampleReg.TakeNewestMatching(botActionChat, botActionRequester, time.Now(),
			func(k ai.ArtifactKind) bool { return k == ai.ArtifactImage })
		if !ok {
			b.Fatal("no staged image sample")
		}
		if !bytes.Equal(art.Bytes, imageData) || art.Mime != "image/png" {
			b.Fatalf("staged image sample = id=%q kind=%q mime=%q bytes=%d", art.ID, art.Kind, art.Mime, len(art.Bytes))
		}
		sum := sha256.Sum256(art.Bytes)
		b.Logf("leaf stage golden image bytes_sha256=%x bytes=%d", sum, len(art.Bytes))

		ctx, reg := rhinAPIPerfStageContext(b)
		revision := 0
		b.ReportAllocs()
		for b.Loop() {
			leaf, err := w.PrepareMediaLeaf(ctx, "image", imageData)
			if err != nil {
				b.Fatal(err)
			}
			img := leaf.GetImageMessage()
			if img == nil || img.GetMimetype() != "image/png" || img.GetURL() != "" || len(img.GetMediaKey()) != 0 {
				b.Fatalf("image leaf = %+v", img)
			}
			revision++
			if reg.Revision() != revision {
				b.Fatalf("registry revision = %d, want %d", reg.Revision(), revision)
			}
		}
	})
	b.Run("video", func(b *testing.B) {
		sampleCtx, sampleReg := rhinAPIPerfStageContext(b)
		if _, err := w.PrepareMediaLeaf(sampleCtx, "video", mp4Payload); err != nil {
			b.Fatalf("sample video leaf: %v", err)
		}
		art, ok := sampleReg.TakeNewestMatching(botActionChat, botActionRequester, time.Now(),
			func(k ai.ArtifactKind) bool { return k == ai.ArtifactVideo })
		if !ok {
			b.Fatal("no staged video sample")
		}
		if !bytes.Equal(art.Bytes, mp4Payload) || art.Mime != "video/mp4" {
			b.Fatalf("staged video sample = id=%q kind=%q mime=%q bytes=%d", art.ID, art.Kind, art.Mime, len(art.Bytes))
		}
		sum := sha256.Sum256(art.Bytes)
		b.Logf("leaf stage golden video bytes_sha256=%x bytes=%d", sum, len(art.Bytes))

		ctx, reg := rhinAPIPerfStageContext(b)
		revision := 0
		b.ReportAllocs()
		for b.Loop() {
			leaf, err := w.PrepareMediaLeaf(ctx, "video", mp4Payload)
			if err != nil {
				b.Fatal(err)
			}
			video := leaf.GetVideoMessage()
			if video == nil || video.GetMimetype() != "video/mp4" || video.GetURL() != "" || len(video.GetMediaKey()) != 0 {
				b.Fatalf("video leaf = %+v", video)
			}
			revision++
			if reg.Revision() != revision {
				b.Fatalf("video registry revision = %d, want %d", reg.Revision(), revision)
			}
		}
	})
}
