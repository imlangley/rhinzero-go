package wa

// rhinapi_perf_test.go - bot-side media preparation benchmarks after the
// RhinAPI handler returns: thumbnail derivation, leaf build against the
// upload seam, picker assembly and SendProto marshal/send seams. No network,
// no real WA socket, no production state. Native FFmpeg is opt-in only.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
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

func rhinAPIPerfCheckThumb(tb testing.TB, thumb []byte) {
	tb.Helper()
	if len(thumb) == 0 || thumb[0] != 0xff {
		tb.Fatal("thumbnail is not a JPEG")
	}
	if len(thumb) > maxThumbnailBytes {
		tb.Fatalf("thumbnail %d bytes exceeds %d", len(thumb), maxThumbnailBytes)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(thumb))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > thumbnailEdge || cfg.Height > thumbnailEdge {
		tb.Fatalf("thumbnail config = %+v, %v", cfg, err)
	}
	if err := validateJPEGThumbnail(MediaKindImage, thumb); err != nil {
		tb.Fatalf("thumbnail validation: %v", err)
	}
}

// rhinAPIPerfThumbGolden logs a setup-only digest of the exact bytes and pixels
// so baseline runs can compare output quality across changes.
func rhinAPIPerfThumbGolden(tb testing.TB, thumb []byte) {
	tb.Helper()
	img, err := jpeg.Decode(bytes.NewReader(thumb))
	if err != nil {
		tb.Fatalf("thumbnail decode for golden: %v", err)
	}
	bounds := img.Bounds()
	var pixels bytes.Buffer
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, g, b, a := img.At(x, y).RGBA()
			pixels.Write([]byte{byte(r >> 8), byte(g >> 8), byte(b >> 8), byte(a >> 8)})
		}
	}
	bytesSum := sha256.Sum256(thumb)
	pixelSum := sha256.Sum256(pixels.Bytes())
	tb.Logf("thumbnail golden %dx%d bytes=%d bytes_sha256=%x pixels_sha256=%x",
		bounds.Dx(), bounds.Dy(), len(thumb), bytesSum, pixelSum)
}

func rhinAPIPerfThumbLoopCheck(tb testing.TB, thumb []byte, wantLen int) {
	tb.Helper()
	if len(thumb) != wantLen || len(thumb) < 4 || thumb[0] != 0xff || thumb[1] != 0xd8 ||
		thumb[len(thumb)-2] != 0xff || thumb[len(thumb)-1] != 0xd9 {
		tb.Fatalf("thumbnail = %d bytes, header=%x, want %d bytes of valid JPEG", len(thumb), thumb[:min(len(thumb), 2)], wantLen)
	}
}

type rhinAPIPerfUpload struct {
	calls   int
	appInfo whatsmeow.MediaType
	size    int
	resp    whatsmeow.UploadResponse
}

func (u *rhinAPIPerfUpload) fn(_ context.Context, plaintext []byte, appInfo whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	u.calls++
	u.appInfo = appInfo
	u.size = len(plaintext)
	return u.resp, nil
}

func rhinAPIPerfUploadResponse() whatsmeow.UploadResponse {
	return whatsmeow.UploadResponse{URL: "https://mm.invalid/u", DirectPath: "/p", FileLength: 7}
}

type rhinAPIPerfSend struct {
	calls int
	id    types.MessageID
	msg   *waE2E.Message
}

func (s *rhinAPIPerfSend) fn(_ context.Context, _ types.JID, msg *waE2E.Message, _ *whatsmeow.SendRequestExtra) (SendResult, error) {
	s.calls++
	s.msg = msg
	return SendResult{ID: s.id}, nil
}

func rhinAPIPerfVideoFixture() []byte {
	return []byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'm', 'p', '4', '2', 0, 0, 0, 0, 'm', 'p', '4', '2', 'i', 's', 'o', 'm'}
}

// BenchmarkRhinAPIPerfImageThumbnail measures the real decode+fit+JPEG ladder
// on synthetic small/medium PNG and JPEG payloads. A sample is fully validated
// and its byte/pixel digest logged once; the loop only checks the deterministic
// JPEG envelope and size.
func BenchmarkRhinAPIPerfImageThumbnail(b *testing.B) {
	cases := []struct {
		name string
		data []byte
	}{
		{"png-small", rhinAPIPerfImage(b, 128, 96, false)},
		{"png-medium", rhinAPIPerfImage(b, 640, 480, false)},
		{"jpeg-small", rhinAPIPerfImage(b, 128, 96, true)},
		{"jpeg-medium", rhinAPIPerfImage(b, 640, 480, true)},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			want, err := imageThumbnailJPEG(tc.data)
			if err != nil {
				b.Fatal(err)
			}
			rhinAPIPerfCheckThumb(b, want)
			rhinAPIPerfThumbGolden(b, want)
			b.ReportAllocs()
			for b.Loop() {
				got, err := imageThumbnailJPEG(tc.data)
				if err != nil {
					b.Fatal(err)
				}
				rhinAPIPerfThumbLoopCheck(b, got, len(want))
			}
		})
	}
}

// BenchmarkRhinAPIPerfPrepareMediaImage covers the full pure prepare path:
// oversize normalize, MIME/dimension validation, thumbnail derivation (or the
// caller-supplied preview) and leaf build against the in-memory upload seam.
func BenchmarkRhinAPIPerfPrepareMediaImage(b *testing.B) {
	small := rhinAPIPerfImage(b, 128, 96, false)
	medium := rhinAPIPerfImage(b, 640, 480, true)
	thumb, err := imageThumbnailJPEG(small)
	if err != nil {
		b.Fatal(err)
	}
	rhinAPIPerfCheckThumb(b, thumb)
	cases := []struct {
		name string
		spec MediaSpec
	}{
		{"derive-png-small", MediaSpec{Kind: MediaKindImage, Data: small, MimeType: "image/png", Caption: "cap"}},
		{"derive-jpeg-medium", MediaSpec{Kind: MediaKindImage, Data: medium, MimeType: "image/jpeg", Caption: "cap"}},
		{"supplied-thumb-png-small", MediaSpec{Kind: MediaKindImage, Data: small, MimeType: "image/png", JPEGThumbnail: thumb}},
		{"supplied-thumb-jpeg-medium", MediaSpec{Kind: MediaKindImage, Data: medium, MimeType: "image/jpeg", JPEGThumbnail: thumb}},
	}
	ctx := context.Background()
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			up := &rhinAPIPerfUpload{resp: rhinAPIPerfUploadResponse()}
			msg, err := prepareMedia(ctx, tc.spec, up.fn)
			if err != nil {
				b.Fatal(err)
			}
			im := msg.GetImageMessage()
			if im == nil || im.GetURL() != up.resp.URL || len(im.GetJPEGThumbnail()) == 0 {
				b.Fatalf("sample leaf = %+v", im)
			}
			wantThumb := tc.spec.JPEGThumbnail
			if len(wantThumb) == 0 {
				wantThumb, err = imageThumbnailJPEG(tc.spec.Data)
				if err != nil {
					b.Fatal(err)
				}
			}
			if !bytes.Equal(im.GetJPEGThumbnail(), wantThumb) {
				b.Fatal("sample leaf thumbnail differs from the expected ladder")
			}
			rhinAPIPerfCheckThumb(b, wantThumb)
			rhinAPIPerfThumbGolden(b, wantThumb)
			thumbLen := len(wantThumb)
			calls := up.calls
			b.ReportAllocs()
			for b.Loop() {
				got, err := prepareMedia(ctx, tc.spec, up.fn)
				if err != nil {
					b.Fatal(err)
				}
				calls++
				if up.calls != calls || up.appInfo != whatsmeow.MediaImage || up.size != len(tc.spec.Data) {
					b.Fatalf("upload calls=%d appInfo=%v size=%d", up.calls, up.appInfo, up.size)
				}
				leaf := got.GetImageMessage()
				if leaf == nil || leaf.GetURL() != up.resp.URL {
					b.Fatalf("leaf = %+v, want thumbnail %d bytes", leaf, thumbLen)
				}
				rhinAPIPerfThumbLoopCheck(b, leaf.GetJPEGThumbnail(), thumbLen)
			}
		})
	}
}

// BenchmarkRhinAPIPerfPrepareMediaVideoWithThumbnail exercises video leaf
// assembly without invoking FFmpeg: a valid preview is supplied, so the native
// extraction branch is deliberately not taken.
func BenchmarkRhinAPIPerfPrepareMediaVideoWithThumbnail(b *testing.B) {
	thumb, err := imageThumbnailJPEG(rhinAPIPerfImage(b, 64, 48, false))
	if err != nil {
		b.Fatal(err)
	}
	rhinAPIPerfCheckThumb(b, thumb)
	rhinAPIPerfThumbGolden(b, thumb)
	data := rhinAPIPerfVideoFixture()
	spec := MediaSpec{Kind: MediaKindVideo, Data: data, MimeType: "video/mp4", Caption: "cap", JPEGThumbnail: thumb}
	ctx := context.Background()
	up := &rhinAPIPerfUpload{resp: rhinAPIPerfUploadResponse()}
	if _, err := prepareMedia(ctx, spec, up.fn); err != nil {
		b.Fatalf("sample prepare: %v", err)
	}
	calls := up.calls
	b.ReportAllocs()
	for b.Loop() {
		msg, err := prepareMedia(ctx, spec, up.fn)
		if err != nil {
			b.Fatal(err)
		}
		calls++
		if up.calls != calls || up.appInfo != whatsmeow.MediaVideo || up.size != len(data) {
			b.Fatalf("upload calls=%d appInfo=%v size=%d", up.calls, up.appInfo, up.size)
		}
		leaf := msg.GetVideoMessage()
		if leaf == nil || leaf.GetURL() != up.resp.URL || !bytes.Equal(leaf.GetJPEGThumbnail(), thumb) {
			b.Fatalf("video leaf = %+v", leaf)
		}
	}
}

// BenchmarkRhinAPIPerfPrepareMediaVideoNativeThumbnail is opt-in: the fixture
// is built by FFmpeg once, outside the timer, and every iteration runs the real
// frame extraction on the exact production prepare path. No native tool is run
// unless the parent sets RHINAPI_PERF_NATIVE.
func BenchmarkRhinAPIPerfPrepareMediaVideoNativeThumbnail(b *testing.B) {
	if os.Getenv("RHINAPI_PERF_NATIVE") == "" {
		b.Skip("RHINAPI_PERF_NATIVE not set")
	}
	data := thumbnailClip(b)
	spec := MediaSpec{Kind: MediaKindVideo, Data: data, MimeType: "video/mp4"}
	ctx := context.Background()
	up := &rhinAPIPerfUpload{resp: rhinAPIPerfUploadResponse()}
	msg, err := prepareMedia(ctx, spec, up.fn)
	if err != nil {
		b.Fatalf("sample prepare: %v", err)
	}
	rhinAPIPerfCheckThumb(b, msg.GetVideoMessage().GetJPEGThumbnail())
	rhinAPIPerfThumbGolden(b, msg.GetVideoMessage().GetJPEGThumbnail())
	calls := up.calls
	b.ReportAllocs()
	for b.Loop() {
		got, err := prepareMedia(ctx, spec, up.fn)
		if err != nil {
			b.Fatal(err)
		}
		calls++
		if up.calls != calls || up.appInfo != whatsmeow.MediaVideo || up.size != len(data) {
			b.Fatalf("upload calls=%d appInfo=%v size=%d", up.calls, up.appInfo, up.size)
		}
		leaf := got.GetVideoMessage()
		if leaf == nil || len(leaf.GetJPEGThumbnail()) == 0 || leaf.GetURL() != up.resp.URL {
			b.Fatalf("native video leaf = %+v", leaf)
		}
	}
}

// BenchmarkRhinAPIPerfPickerHeaderWithPreparedLeaf measures the picker seam
// that consumes an uploaded media leaf: real builder plus the SendProto wire
// check. Leaf preparation is outside the timer and covered by the benchmarks
// above, so this number is purely assembly/serialization.
func BenchmarkRhinAPIPerfPickerHeaderWithPreparedLeaf(b *testing.B) {
	up := &rhinAPIPerfUpload{resp: rhinAPIPerfUploadResponse()}
	leaf, err := prepareMedia(context.Background(), MediaSpec{
		Kind: MediaKindImage, Data: rhinAPIPerfImage(b, 320, 240, false), MimeType: "image/png",
	}, up.fn)
	if err != nil {
		b.Fatal(err)
	}
	rhinAPIPerfCheckThumb(b, leaf.GetImageMessage().GetJPEGThumbnail())
	rhinAPIPerfThumbGolden(b, leaf.GetImageMessage().GetJPEGThumbnail())
	header := interactive.ListHeaderMedia{Image: leaf.GetImageMessage()}
	sections := []interactive.ListSection{{Title: "Umum", Rows: []interactive.ListRow{{Title: "Buka", RowID: "buka"}}}}
	quick := []interactive.QuickReply{{Title: "Lanjut", ID: "lanjut"}}
	ctas := []interactive.CTA{{Text: "Sumber", URL: "https://example.invalid/source"}}
	b.ReportAllocs()
	for b.Loop() {
		msg, err := interactive.BuildListMessageWithHeader("Rhinzu", "Pilih", "Buka", "", header, sections, quick, ctas, "Menu")
		if err != nil {
			b.Fatal(err)
		}
		if len(msg.GetViewOnceMessage().GetMessage().GetInteractiveMessage().GetNativeFlowMessage().GetButtons()) < 2 {
			b.Fatal("picker actions missing")
		}
		wire, err := proto.Marshal(msg)
		if err != nil || len(wire) == 0 {
			b.Fatalf("marshal = %d bytes, %v", len(wire), err)
		}
	}
}

func BenchmarkRhinAPIPerfSendProtoText(b *testing.B) {
	to := types.JID{User: "120363000000000021", Server: "g.us"}
	msg := &waE2E.Message{Conversation: proto.String("hasil rhinapi")}
	sink := &rhinAPIPerfSend{id: "wamid.perf"}
	s := &Sender{send: sink.fn}
	ctx := context.Background()
	calls := 0
	b.ReportAllocs()
	for b.Loop() {
		res, err := s.SendProto(ctx, to, msg, nil)
		if err != nil || res.ID != sink.id {
			b.Fatalf("send = %+v, %v", res, err)
		}
		calls++
		if sink.calls != calls || sink.msg != msg {
			b.Fatalf("send seam calls=%d msg=%p", sink.calls, sink.msg)
		}
	}
}

func BenchmarkRhinAPIPerfSendProtoList(b *testing.B) {
	to := types.JID{User: "120363000000000021", Server: "g.us"}
	sections := []interactive.ListSection{{Title: "Umum", Rows: []interactive.ListRow{{Title: "Buka", RowID: "buka"}}}}
	msg, err := interactive.BuildListMessage("Rhinzu", "Pilih", "Buka", "", sections, "Menu")
	if err != nil {
		b.Fatal(err)
	}
	sink := &rhinAPIPerfSend{id: "wamid.perf"}
	s := &Sender{send: sink.fn}
	ctx := context.Background()
	calls := 0
	b.ReportAllocs()
	for b.Loop() {
		res, err := s.SendProto(ctx, to, msg, nil)
		if err != nil || res.ID != sink.id {
			b.Fatalf("send = %+v, %v", res, err)
		}
		calls++
		if sink.calls != calls || sink.msg.GetViewOnceMessage().GetMessage().GetInteractiveMessage() == nil {
			b.Fatalf("send seam calls=%d or list lost", sink.calls)
		}
	}
}

// BenchmarkRhinAPIPerfSendMediaFakeTransport is the fullest offline boundary:
// Sender.SendMedia = prepare (thumbnail+leaf against fake upload) followed by
// SendProto's marshal and fake send. Real media encryption, upload, socket and
// ACK remain outside this measurement.
func BenchmarkRhinAPIPerfSendMediaFakeTransport(b *testing.B) {
	to := types.JID{User: "120363000000000021", Server: "g.us"}
	data := rhinAPIPerfImage(b, 640, 480, false)
	spec := MediaSpec{Kind: MediaKindImage, Data: data, MimeType: "image/png", Caption: "cap"}
	wantThumb, err := imageThumbnailJPEG(data)
	if err != nil {
		b.Fatal(err)
	}
	rhinAPIPerfCheckThumb(b, wantThumb)
	rhinAPIPerfThumbGolden(b, wantThumb)
	up := &rhinAPIPerfUpload{resp: rhinAPIPerfUploadResponse()}
	sink := &rhinAPIPerfSend{id: "wamid.perf"}
	s := &Sender{upload: up.fn, send: sink.fn}
	ctx := context.Background()
	calls := 0
	b.ReportAllocs()
	for b.Loop() {
		res, err := s.SendMedia(ctx, to, spec)
		if err != nil || res.ID != sink.id {
			b.Fatalf("send media = %+v, %v", res, err)
		}
		calls++
		if up.calls != calls || sink.calls != calls || up.appInfo != whatsmeow.MediaImage || up.size != len(data) {
			b.Fatalf("upload=%d send=%d appInfo=%v size=%d", up.calls, sink.calls, up.appInfo, up.size)
		}
		sentImage := sink.msg.GetImageMessage()
		if sentImage == nil || !bytes.Equal(sentImage.GetJPEGThumbnail(), wantThumb) {
			b.Fatal("sent proto lost its image leaf or exact thumbnail bytes")
		}
	}
}
