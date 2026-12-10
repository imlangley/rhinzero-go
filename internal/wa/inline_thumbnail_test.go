package wa

import (
	"bytes"
	"context"
	"errors"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func TestInlineThumbnailWire(t *testing.T) {
	thumb := jpegThumbnailFixture(t)
	for _, kind := range []MediaKind{MediaKindImage, MediaKindVideo} {
		t.Run(string(kind), func(t *testing.T) {
			msg := buildMediaMessage(MediaSpec{Kind: kind, Caption: "unchanged", JPEGThumbnail: thumb}, whatsmeow.UploadResponse{})
			wire, err := proto.Marshal(msg)
			if err != nil {
				t.Fatal(err)
			}
			decoded := proto.Clone(msg)
			proto.Reset(decoded)
			if err := proto.Unmarshal(wire, decoded); err != nil {
				t.Fatal(err)
			}
			var got []byte
			if kind == MediaKindImage {
				got = msg.GetImageMessage().GetJPEGThumbnail()
			} else {
				got = msg.GetVideoMessage().GetJPEGThumbnail()
			}
			if !bytes.Equal(got, thumb) || !proto.Equal(msg, decoded) {
				t.Fatal("inline media lost JPEG preview on the wire")
			}
		})
	}
}

func TestInlineThumbnailPrepareSuppliedImage(t *testing.T) {
	thumb := jpegThumbnailFixture(t)
	up := &fakeUpload{resp: whatsmeow.UploadResponse{FileLength: 9}}
	msg, err := prepareMedia(context.Background(), MediaSpec{
		Kind: MediaKindImage, Data: pngFixture(t), Caption: "unchanged", JPEGThumbnail: thumb,
	}, up.fn)
	if err != nil {
		t.Fatal(err)
	}
	if up.calls != 1 || !bytes.Equal(msg.GetImageMessage().GetJPEGThumbnail(), thumb) || msg.GetImageMessage().GetCaption() != "unchanged" {
		t.Fatal("prepare did not preserve a valid inline thumbnail/caption")
	}
}

// An image bubble without a caller preview gets one derived from the real
// pixels, while the uploaded payload and caption stay byte-identical.
func TestInlineThumbnailAutoImage(t *testing.T) {
	data := pngFixture(t)
	up := &fakeUpload{resp: whatsmeow.UploadResponse{FileLength: uint64(len(data))}}
	msg, err := prepareMedia(context.Background(), MediaSpec{
		Kind: MediaKindImage, Data: data, MimeType: "image/png", Caption: "unchanged",
	}, up.fn)
	if err != nil {
		t.Fatal(err)
	}
	thumb := msg.GetImageMessage().GetJPEGThumbnail()
	if len(thumb) == 0 || validateJPEGThumbnail(MediaKindImage, thumb) != nil {
		t.Fatalf("generated image thumbnail is not a bounded JPEG (%d bytes)", len(thumb))
	}
	if up.calls != 1 || !bytes.Equal(up.data, data) || msg.GetImageMessage().GetCaption() != "unchanged" {
		t.Fatal("thumbnail generation changed the uploaded payload or caption")
	}
}

// A video that cannot yield a real frame must fail before the upload; there is
// no grey no-thumbnail fallback to send.
func TestInlineThumbnailVideoFailurePreUpload(t *testing.T) {
	up := &fakeUpload{}
	_, err := prepareMedia(context.Background(), MediaSpec{
		Kind: MediaKindVideo, MimeType: "video/mp4",
		Data: []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"),
	}, up.fn)
	if err == nil || up.calls != 0 {
		t.Fatalf("invalid video err = %v, upload calls = %d; want pre-upload thumbnail failure", err, up.calls)
	}
}

// A canceled caller must surface as a pre-upload thumbnail error, never a
// silent upload without a preview.
func TestInlineThumbnailCanceledPreUpload(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	up := &fakeUpload{}
	_, err := prepareMedia(ctx, MediaSpec{
		Kind: MediaKindImage, Data: pngFixture(t), MimeType: "image/png",
	}, up.fn)
	if !errors.Is(err, context.Canceled) || up.calls != 0 {
		t.Fatalf("err = %v, upload calls = %d; want canceled before upload", err, up.calls)
	}
}

// inlineThumbnailVideoFixture builds a tiny real clip. It skips only when the
// runner binary is unavailable; once resolved, a fixture failure is fatal so a
// broken harness cannot hide behind Skip.
func inlineThumbnailVideoFixture(t *testing.T) []byte {
	t.Helper()
	runner := ffmpeg.NewRunner()
	if !runner.Available() {
		t.Skip("ffmpeg not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out := filepath.Join(t.TempDir(), "clip.mp4")
	cmd := exec.CommandContext(ctx, runner.Bin, "-hide_banner", "-nostdin", "-y", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=c=red:s=160x120:d=0.5:r=10",
		"-c:v", "mpeg4", "-q:v", "2", "-pix_fmt", "yuv420p", "-threads", "1",
		"-movflags", "+faststart", out)
	if err := cmd.Run(); err != nil {
		t.Fatalf("build MP4 fixture: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A real short clip gets a decoded frame, not a placeholder: the fixture is a
// solid red clip and the thumbnail's centre pixel must stay red. The GIF,
// caption, quote and streaming sidecar must survive the generated preview.
func TestInlineThumbnailAutoVideo(t *testing.T) {
	data := inlineThumbnailVideoFixture(t)
	quote := &ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "QUOTED-1", Participant: "628111@s.whatsapp.net"}
	sidecar := []byte("real-upload-sidecar")
	up := &fakeUpload{resp: whatsmeow.UploadResponse{
		FileLength: uint64(len(data)), URL: "https://media.example/v", DirectPath: "/v", StreamingSidecar: sidecar,
	}}
	msg, err := prepareMedia(context.Background(), MediaSpec{
		Kind: MediaKindVideo, Data: data, MimeType: "video/mp4", Caption: "unchanged",
		GifPlayback: true, Quote: quote,
	}, up.fn)
	if err != nil {
		t.Fatal(err)
	}
	vm := msg.GetVideoMessage()
	thumb := vm.GetJPEGThumbnail()
	if len(thumb) == 0 || validateJPEGThumbnail(MediaKindVideo, thumb) != nil {
		t.Fatalf("generated video thumbnail is not a bounded JPEG (%d bytes)", len(thumb))
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(thumb))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > thumbnailEdge || cfg.Height > thumbnailEdge {
		t.Fatalf("generated video thumbnail dimensions = %dx%d, err=%v", cfg.Width, cfg.Height, err)
	}
	img, err := jpeg.Decode(bytes.NewReader(thumb))
	if err != nil {
		t.Fatal(err)
	}
	bounds := img.Bounds()
	r, g, b, _ := img.At(bounds.Dx()/2, bounds.Dy()/2).RGBA()
	if r < 0x8000 || g > 0x4000 || b > 0x4000 {
		t.Fatalf("thumbnail centre = r=%d g=%d b=%d, want the real red frame", r, g, b)
	}
	if !vm.GetGifPlayback() || vm.GetCaption() != "unchanged" {
		t.Fatalf("video flags = gif:%v caption:%q, want preserved", vm.GetGifPlayback(), vm.GetCaption())
	}
	if ci := vm.GetContextInfo(); ci.GetStanzaID() != "QUOTED-1" || ci.GetParticipant() != "628111@s.whatsapp.net" {
		t.Fatalf("video quote = %+v, want preserved", ci)
	}
	if !bytes.Equal(vm.GetStreamingSidecar(), sidecar) {
		t.Fatal("video streaming sidecar not preserved")
	}
	if up.calls != 1 || !bytes.Equal(up.data, data) {
		t.Fatal("thumbnail generation changed the uploaded video")
	}
}

// Supplied previews on inline image/video are validated before upload; a
// truncated, malformed or oversize JPEG never reaches the upload seam.
func TestInlineThumbnailInvalidSuppliedInlinePreUpload(t *testing.T) {
	valid := jpegThumbnailFixture(t)
	cases := []struct {
		name  string
		thumb []byte
	}{
		{"truncated", valid[:len(valid)-1]},
		{"malformed", []byte{0xff, 0xd8, 0xff, 0}},
		{"oversize", append([]byte{0xff, 0xd8, 0xff}, make([]byte, maxThumbnailBytes)...)},
	}
	inline := []struct {
		kind MediaKind
		data []byte
		mime string
	}{
		{MediaKindImage, pngFixture(t), "image/png"},
		{MediaKindVideo, []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"), "video/mp4"},
	}
	for _, base := range inline {
		for _, tc := range cases {
			t.Run(string(base.kind)+"/"+tc.name, func(t *testing.T) {
				up := &fakeUpload{}
				_, err := prepareMedia(context.Background(), MediaSpec{
					Kind: base.kind, Data: base.data, MimeType: base.mime, JPEGThumbnail: tc.thumb,
				}, up.fn)
				if err == nil || up.calls != 0 {
					t.Fatalf("err = %v, upload calls = %d; want pre-upload validation failure", err, up.calls)
				}
			})
		}
	}
}

// A supplied preview short-circuits ensureThumbnail; the shared prepare path
// must still refuse an already-canceled caller before upload.
func TestInlineThumbnailCanceledSuppliedPreUpload(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	up := &fakeUpload{}
	_, err := prepareMedia(ctx, MediaSpec{
		Kind: MediaKindImage, Data: pngFixture(t), MimeType: "image/png",
		JPEGThumbnail: jpegThumbnailFixture(t),
	}, up.fn)
	if !errors.Is(err, context.Canceled) || up.calls != 0 {
		t.Fatalf("err = %v, upload calls = %d; want canceled before upload", err, up.calls)
	}
}

// A missing ffmpeg binary must surface as a wrapped pre-upload error, not a
// silent upload without a preview.
func TestInlineThumbnailVideoMissingFFmpegPreUpload(t *testing.T) {
	t.Setenv("FFMPEG_BINARY", "rhinzero-thumbnail-missing-ffmpeg")
	up := &fakeUpload{}
	_, err := prepareMedia(context.Background(), MediaSpec{
		Kind: MediaKindVideo, MimeType: "video/mp4",
		Data: []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"),
	}, up.fn)
	if err == nil || up.calls != 0 {
		t.Fatalf("missing ffmpeg err = %v, upload calls = %d", err, up.calls)
	}
	if !errors.Is(err, exec.ErrNotFound) && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want exec.ErrNotFound or os.ErrNotExist preserved", err)
	}
}

// Opt-in real sample: set RHINZERO_THUMBNAIL_VIDEO_FIXTURE to a local video path
// to verify the generated preview and preserved send fields on actual bytes.
func TestInlineThumbnailOptInSampleVideo(t *testing.T) {
	sample := strings.TrimSpace(os.Getenv("RHINZERO_THUMBNAIL_VIDEO_FIXTURE"))
	if sample == "" {
		t.Skip("RHINZERO_THUMBNAIL_VIDEO_FIXTURE not set")
	}
	data, err := os.ReadFile(sample)
	if err != nil {
		t.Fatalf("read sample video: %v", err)
	}
	quote := &ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "QUOTED-1", Participant: "628111@s.whatsapp.net"}
	sidecar := []byte("sample-sidecar")
	var uploads, sends int
	var sent *waE2E.Message
	s := &Sender{
		upload: func(_ context.Context, plaintext []byte, appInfo whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
			uploads++
			if appInfo != whatsmeow.MediaVideo {
				t.Fatalf("upload appInfo = %v, want MediaVideo", appInfo)
			}
			if !bytes.Equal(plaintext, data) {
				t.Fatal("upload payload was changed")
			}
			return whatsmeow.UploadResponse{
				URL: "https://media.example/v", DirectPath: "/v", FileLength: uint64(len(data)), StreamingSidecar: sidecar,
			}, nil
		},
		send: func(_ context.Context, _ types.JID, msg *waE2E.Message, _ *whatsmeow.SendRequestExtra) (SendResult, error) {
			sends++
			sent = proto.Clone(msg).(*waE2E.Message)
			return SendResult{ID: "ack"}, nil
		},
	}
	res, err := s.SendMedia(context.Background(), types.NewJID("120363021212121212", types.GroupServer), MediaSpec{
		Kind: MediaKindVideo, Data: data, MimeType: "video/mp4", Caption: "caption",
		GifPlayback: true, Quote: quote,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ID != "ack" || uploads != 1 || sends != 1 || sent == nil {
		t.Fatalf("result = %+v, uploads=%d sends=%d sent=%v", res, uploads, sends, sent != nil)
	}
	wire, err := proto.Marshal(sent)
	if err != nil {
		t.Fatal(err)
	}
	var decoded waE2E.Message
	if err := proto.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	vm := decoded.GetVideoMessage()
	thumb := vm.GetJPEGThumbnail()
	if len(thumb) == 0 {
		t.Fatal("sample video produced no thumbnail")
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(thumb))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > thumbnailEdge || cfg.Height > thumbnailEdge {
		t.Fatalf("sample thumbnail dimensions = %dx%d, err=%v", cfg.Width, cfg.Height, err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(thumb)); err != nil {
		t.Fatalf("sample thumbnail is not a valid JPEG: %v", err)
	}
	if vm.GetCaption() != "caption" || !vm.GetGifPlayback() {
		t.Fatalf("sample video fields = caption:%q gif:%v", vm.GetCaption(), vm.GetGifPlayback())
	}
	if ci := vm.GetContextInfo(); ci.GetStanzaID() != "QUOTED-1" || ci.GetParticipant() != "628111@s.whatsapp.net" {
		t.Fatalf("sample quote = %+v", ci)
	}
	if !bytes.Equal(vm.GetStreamingSidecar(), sidecar) {
		t.Fatal("sample streaming sidecar not preserved")
	}
	t.Logf("real sample: %d input bytes -> %d-byte JPEG %dx%d; uploads=%d sends=%d; payload/caption/quote/flags preserved",
		len(data), len(thumb), cfg.Width, cfg.Height, uploads, sends)
}
