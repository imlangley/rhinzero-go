package commands

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func newMediaHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.deps.Env = &config.Env{AuthDir: filepath.Join(t.TempDir(), "auth")}
	if err := os.MkdirAll(h.deps.Env.AuthDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return h
}

func tinyMenuPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// tinyMP4 is a minimal ISO-BMFF header: box size + "ftyp" + isom brand.
func tinyMP4() []byte {
	return []byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0, 0, 0, 1, 'i', 's', 'o', 'm'}
}

func mediaDownload(media []byte, mime string) DownloadMediaFunc {
	return func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return media, mime, nil
	}
}

func storedMenuMedia(t *testing.T, h *harness) (string, []byte) {
	t.Helper()
	kind, data, ok := h.deps.menuMedia()
	if !ok {
		t.Fatal("stored menu media missing")
	}
	return kind, data
}

// TestSetThumbDetectsImageAndVideo pins ADDENDUM 4: one handler, kind decided
// by the payload itself, .setvideo behaving identically, and exactly one
// authoritative record at a time.
func TestSetThumbDetectsImageAndVideo(t *testing.T) {
	h := newMediaHarness(t)
	h.deps.DownloadMedia = mediaDownload(tinyMenuPNG(t), "image/png")

	if err := invokeUX(t, h, uxEnvelope("setthumb"), true); err != nil {
		t.Fatal(err)
	}
	if out := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(out, "(gambar)") {
		t.Fatalf("image reply = %q", out)
	}
	kind, jpg := storedMenuMedia(t, h)
	if kind != menuMediaImage {
		t.Fatalf("stored kind = %q", kind)
	}
	if !bytes.HasPrefix(jpg, []byte{0xFF, 0xD8}) {
		t.Fatal("stored image is not a JPEG re-encode")
	}

	// A real MP4 replaces the image (caller MIME is a lie on purpose).
	h.deps.DownloadMedia = mediaDownload(tinyMP4(), "image/png")
	if err := invokeUX(t, h, uxEnvelope("setthumb"), true); err != nil {
		t.Fatal(err)
	}
	if out := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(out, "(video)") {
		t.Fatalf("video reply = %q", out)
	}
	kind, data := storedMenuMedia(t, h)
	if kind != menuMediaVideo || !bytes.Equal(data, tinyMP4()) {
		t.Fatalf("stored video kind=%q bytes=%d", kind, len(data))
	}

	// The .setvideo alias shares the handler; an image still stores as image.
	h.deps.DownloadMedia = mediaDownload(tinyMenuPNG(t), "image/png")
	if err := invokeUX(t, h, uxEnvelope("setvideo"), true); err != nil {
		t.Fatal(err)
	}
	if out := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(out, "(gambar)") {
		t.Fatalf("setvideo image reply = %q", out)
	}
	if kind, _, ok := h.deps.menuMedia(); !ok || kind != menuMediaImage {
		t.Fatalf("image missing after setvideo: kind=%q ok=%v", kind, ok)
	}
}

// TestSetThumbBoundsKeepPreviousMedia proves oversize, undecodable and
// wrong-container inputs are usage outcomes that leave the previous media
// intact.
func TestSetThumbBoundsKeepPreviousMedia(t *testing.T) {
	h := newMediaHarness(t)
	h.deps.DownloadMedia = mediaDownload(tinyMenuPNG(t), "image/png")
	if err := invokeUX(t, h, uxEnvelope("setthumb"), true); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(menuMediaPath(h.deps.Env.AuthDir))
	if err != nil {
		t.Fatal(err)
	}

	oversizeImage := make([]byte, menuImageInputCap+1)
	cases := []struct {
		name string
		data []byte
		mime string
	}{
		{"oversize image", oversizeImage, "image/png"},
		{"oversize video", make([]byte, menuVideoCap+1), "video/mp4"},
		{"undecodable image", []byte("not an image"), "image/png"},
		{"not media", []byte("hello"), "application/pdf"},
		{"bare mime video", []byte("fake-mp4-bytes"), "video/mp4"},
	}
	for _, tc := range cases {
		h.deps.DownloadMedia = mediaDownload(tc.data, tc.mime)
		route, _ := h.router.Lookup("setthumb")
		env := uxEnvelope("setthumb")
		cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming("setthumb", observability.ChatDM), IsOwner: true, Reply: h.msgr}
		err := route.Spec.Handler(context.Background(), cc)
		usage := requireUsage(t, err)
		if usage.Message == "" {
			t.Fatalf("%s: empty usage hint", tc.name)
		}
		after, err := os.ReadFile(menuMediaPath(h.deps.Env.AuthDir))
		if err != nil {
			t.Fatalf("%s: previous media lost: %v", tc.name, err)
		}
		if !bytes.Equal(before, after) {
			t.Fatalf("%s: previous media changed", tc.name)
		}
	}
}

// TestSetThumbRejectsLongVideo uses the trusted envelope duration: a known
// duration above 60 s is refused, and the previous media survives.
func TestSetThumbRejectsLongVideo(t *testing.T) {
	h := newMediaHarness(t)
	h.deps.DownloadMedia = mediaDownload(tinyMP4(), "video/mp4")
	route, _ := h.router.Lookup("setthumb")
	env := uxEnvelope("setthumb")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4", Seconds: 61}
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming("setthumb", observability.ChatDM), IsOwner: true, Reply: h.msgr}
	if err := route.Spec.Handler(context.Background(), cc); err == nil {
		t.Fatal("61 s video accepted")
	}
	if _, _, ok := h.deps.menuMedia(); ok {
		t.Fatal("rejected video was stored anyway")
	}
}

// TestSetThumbResetAndOwnerOnly covers the reset subcommand, the owner-only
// route contract and a truthful failed reset (media must not be claimed gone
// while it is still there).
func TestSetThumbResetAndOwnerOnly(t *testing.T) {
	h := newMediaHarness(t)
	route, ok := h.router.Lookup("setthumb")
	if !ok {
		t.Fatal("setthumb not registered")
	}
	if !route.Spec.OwnerOnly {
		t.Fatal("setthumb must be owner-only")
	}
	if _, ok := h.router.Lookup("setvideo"); !ok {
		t.Fatal("setvideo alias not registered")
	}

	h.deps.DownloadMedia = mediaDownload(tinyMenuPNG(t), "image/png")
	if err := invokeUX(t, h, uxEnvelope("setthumb"), true); err != nil {
		t.Fatal(err)
	}
	if err := invokeUX(t, h, uxEnvelope("setthumb", "reset"), true); err != nil {
		t.Fatal(err)
	}
	if out := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(out, "udah gua reset") {
		t.Fatalf("reset reply = %q", out)
	}
	if _, _, ok := h.deps.menuMedia(); ok {
		t.Fatal("reset left media behind")
	}

	// A reset that cannot remove the record must not claim success.
	dir := filepath.Join(h.deps.Env.AuthDir, "menu-media.bin")
	if err := os.MkdirAll(filepath.Join(dir, "locked"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := invokeUX(t, h, uxEnvelope("setthumb", "reset"), true); err != nil {
		t.Fatal(err)
	}
	if out := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(out, "gagal reset media menu") {
		t.Fatalf("failed reset claimed success: %q", out)
	}
}

// TestMenuConsumesStoredMedia pins how .menu uses the stored media: the live
// picker is the only bubble, and the small full menu rides `.allmenu` as the
// stored media's caption instead of a second text message.
func TestMenuConsumesStoredMedia(t *testing.T) {
	h := newMediaHarness(t)
	h.deps.DownloadMedia = mediaDownload(tinyMenuPNG(t), "image/png")
	if err := invokeUX(t, h, uxEnvelope("setthumb"), true); err != nil {
		t.Fatal(err)
	}
	h.msgr.replies = nil

	media := &menuMediaTestMessenger{}
	h.deps.Media = media
	var sent int
	h.deps.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
		sent++
		return nil
	})

	if err := invokeUX(t, h, uxEnvelope("menu"), true); err != nil {
		t.Fatal(err)
	}
	// This fake has no PrepareMediaLeaf seam; the production adapter embeds
	// media in the header, so the command must not add a standalone media bubble.
	if sent != 1 || len(media.images) != 0 || len(h.msgr.replies) != 0 {
		t.Fatalf("menu deliveries: interactive=%d images=%d text=%v", sent, len(media.images), h.msgr.replies)
	}

	// .allmenu: the complete small menu fits the caption bound, so the media
	// send is the entire delivery.
	if err := invokeUX(t, h, uxEnvelope("allmenu"), true); err != nil {
		t.Fatal(err)
	}
	if len(media.images) != 1 || !strings.Contains(media.images[0], "*Umum*") {
		t.Fatalf("allmenu lost the full menu from its media caption: %v", media.images)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("allmenu added a secondary text bubble: %v", h.msgr.replies)
	}

	// A failed caption-media send is ambiguous: report the cause, do not
	// follow it with a second delivery of the same menu.
	h2 := newMediaHarness(t)
	h2.deps.DownloadMedia = mediaDownload(tinyMenuPNG(t), "image/png")
	if err := invokeUX(t, h2, uxEnvelope("setthumb"), true); err != nil {
		t.Fatal(err)
	}
	h2.msgr.replies = nil
	failing := &menuMediaTestMessenger{failAll: true}
	h2.deps.Media = failing
	if err := invokeUX(t, h2, uxEnvelope("allmenu"), true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ambiguous caption-media send error = %v", err)
	}
	if len(h2.msgr.replies) != 0 {
		t.Fatalf("ambiguous allmenu media send was replayed as text: %v", h2.msgr.replies)
	}

	// No stored media: no media send; the interactive picker is still one bubble.
	h3 := newMediaHarness(t)
	plain := &menuMediaTestMessenger{}
	h3.deps.Media = plain
	if err := invokeUX(t, h3, uxEnvelope("menu"), true); err != nil {
		t.Fatal(err)
	}
	if len(plain.images) != 0 {
		t.Fatal("menu sent media with nothing stored")
	}
}

// TestMenuHeaderMediaEmbedded proves the prepare seam embeds the stored media
// into the picker header instead of sending a second message.
func TestMenuHeaderMediaEmbedded(t *testing.T) {
	h := newMediaHarness(t)
	h.deps.DownloadMedia = mediaDownload(tinyMenuPNG(t), "image/png")
	if err := invokeUX(t, h, uxEnvelope("setthumb"), true); err != nil {
		t.Fatal(err)
	}
	media := &headerSeamMessenger{menuMediaTestMessenger: menuMediaTestMessenger{}}
	h.deps.Media = media
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := invokeUX(t, h, uxEnvelope("menu"), true); err != nil {
		t.Fatal(err)
	}
	if !media.prepared {
		t.Fatal("prepare seam not called")
	}
	if len(media.images) != 0 {
		t.Fatal("media sent twice: header and standalone")
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d", len(sent))
	}
	hdr := menuInteractive(sent[0]).GetHeader()
	pm := hdr.GetProductMessage()
	if !hdr.GetHasMediaAttachment() || pm == nil {
		t.Fatalf("header product missing: media=%v attachment=%v", hdr.GetProductMessage() != nil, hdr.GetHasMediaAttachment())
	}
	if got := pm.GetProduct().GetProductImage().GetDirectPath(); got != "/prepared" {
		t.Fatalf("product image = %q, want the prepared stored-media leaf", got)
	}
}

// headerSeamMessenger adds the interactive header prepare seam.
type headerSeamMessenger struct {
	menuMediaTestMessenger
	prepared bool
}

func (m *headerSeamMessenger) PrepareMediaLeaf(_ context.Context, kind string, data []byte) (*waE2E.Message, error) {
	m.prepared = true
	if kind != menuMediaImage {
		return nil, errors.New("unexpected kind")
	}
	return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg"), DirectPath: proto.String("/prepared")}}, nil
}

// TestSetThumbMissingMediaIsUsage pins the no-media input path. invokeUX
// answers UsageError inline, so the handler is called directly here.
func TestSetThumbMissingMediaIsUsage(t *testing.T) {
	h := newMediaHarness(t)
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return nil, "", errors.New("no media")
	}
	route, _ := h.router.Lookup("setthumb")
	cc := &dispatch.CommandContext{Envelope: uxEnvelope("setthumb"), Timer: observability.StartTiming("setthumb", observability.ChatDM), IsOwner: true, Reply: h.msgr}
	err := route.Spec.Handler(context.Background(), cc)
	if err == nil {
		t.Fatal("expected a usage error without media")
	}
	if requireUsage(t, err).Message == "" {
		t.Fatal("empty usage hint")
	}
}
