package commands

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow/types"
)

// galleryAlbumExec fabricates two finished files so the real GalleryDLRunner
// ordering/collection code runs without a provider, binary or socket.
type galleryAlbumExec struct{ names []string }

func (f *galleryAlbumExec) Run(_ context.Context, opts download.ExecOptions) (string, string, error) {
	for i, name := range f.names {
		var buf bytes.Buffer
		img := image.NewRGBA(image.Rect(0, 0, 2, 2))
		c := color.RGBA{A: 255}
		if i == 0 {
			c.R = 255
		} else {
			c.G = 255
		}
		for y := 0; y < 2; y++ {
			for x := 0; x < 2; x++ {
				img.Set(x, y, c)
			}
		}
		if err := png.Encode(&buf, img); err != nil {
			return "", "", err
		}
		if err := os.WriteFile(filepath.Join(opts.Dir, name), buf.Bytes(), 0o600); err != nil {
			return "", "", err
		}
	}
	return "", "", nil
}

func withGalleryExec(t *testing.T, names []string) {
	t.Helper()
	prev := downloadExec
	downloadExec = func() download.ExecRunner { return &galleryAlbumExec{names: names} }
	t.Cleanup(func() { downloadExec = prev })
}

// recordingGalleryAlbum is the explicit capability the gallery fanout trusts
// in tests. The production adapter does not implement it yet.
type recordingGalleryAlbum struct {
	*fakeMedia
	calls  int
	jid    string
	specs  []wa.MediaSpec
	result wa.AlbumResult
	err    error
}

func (a *recordingGalleryAlbum) SendAlbum(ctx context.Context, to types.JID, sources []wa.AlbumSource) (wa.AlbumResult, error) {
	a.calls++
	a.jid = to.String()
	for _, source := range sources {
		spec, err := source(ctx)
		if err != nil {
			return a.result, err
		}
		a.specs = append(a.specs, spec)
	}
	result := a.result
	if a.err == nil {
		result.Sent = len(sources)
	}
	return result, a.err
}

const galleryAlbumChat = "120363021212121212@g.us"

func TestGalleryAlbumCapabilityReplacesFanout(t *testing.T) {
	withGalleryExec(t, []string{"item_1.png", "item_2.png"})
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	dir := t.TempDir()

	if err := d.sendGalleryDownload(context.Background(), &galleryAlbumExec{names: []string{"item_1.png", "item_2.png"}}, galleryAlbumChat, "", "https://example.com/p", dir, download.GalleryDLOptions{}); err != nil {
		t.Fatalf("sendGalleryDownload: %v", err)
	}
	if media.calls != 1 || media.jid != galleryAlbumChat {
		t.Fatalf("album calls=%d jid=%q, want 1/%s", media.calls, media.jid, galleryAlbumChat)
	}
	if len(media.specs) != 2 {
		t.Fatalf("album sources = %d, want 2", len(media.specs))
	}
	for i, spec := range media.specs {
		if spec.Kind != wa.MediaKindImage || spec.MimeType != "image/png" || len(spec.Data) == 0 {
			t.Fatalf("source %d = %+v, want verified image", i, spec)
		}
	}
	if len(media.images) != 0 || len(media.videos) != 0 {
		t.Fatalf("sequential fanout still ran: images=%d videos=%d", len(media.images), len(media.videos))
	}
}

func TestGalleryAlbumPreSendFailureFallsBackSequentially(t *testing.T) {
	withGalleryExec(t, []string{"item_1.png", "item_2.png"})
	boom := errors.New("prepare failed")
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}, err: boom}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	if err := d.sendGalleryDownload(context.Background(), &galleryAlbumExec{names: []string{"item_1.png", "item_2.png"}}, galleryAlbumChat, "", "https://example.com/p", t.TempDir(), download.GalleryDLOptions{}); err != nil {
		t.Fatalf("sendGalleryDownload: %v", err)
	}
	if media.calls != 1 {
		t.Fatalf("album calls = %d, want 1", media.calls)
	}
	if len(media.images) != 2 || len(media.videos) != 0 {
		t.Fatalf("fallback images=%d videos=%d, want 2/0", len(media.images), len(media.videos))
	}
}

func TestGalleryAlbumPartialFailureDoesNotResend(t *testing.T) {
	withGalleryExec(t, []string{"item_1.png", "item_2.png"})
	boom := errors.New("child send failed")
	media := &recordingGalleryAlbum{
		fakeMedia: &fakeMedia{},
		result:    wa.AlbumResult{ParentID: "PARENT-1", Sent: 1},
		err:       boom,
	}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	err := d.sendGalleryDownload(context.Background(), &galleryAlbumExec{names: []string{"item_1.png", "item_2.png"}}, galleryAlbumChat, "", "https://example.com/p", t.TempDir(), download.GalleryDLOptions{})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want album cause", err)
	}
	if media.calls != 1 {
		t.Fatalf("album calls = %d, want 1", media.calls)
	}
	if len(media.images) != 0 || len(media.videos) != 0 {
		t.Fatalf("fallback replayed delivered items: images=%d videos=%d", len(media.images), len(media.videos))
	}
}

func TestGalleryAlbumAmbiguousParentDoesNotResend(t *testing.T) {
	withGalleryExec(t, []string{"item_1.png", "item_2.png"})
	boom := errors.New("parent ack timeout")
	media := &recordingGalleryAlbum{
		fakeMedia: &fakeMedia{},
		result:    wa.AlbumResult{SendAttempted: true},
		err:       boom,
	}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	err := d.sendGalleryDownload(context.Background(), &galleryAlbumExec{names: []string{"item_1.png", "item_2.png"}}, galleryAlbumChat, "", "https://example.com/p", t.TempDir(), download.GalleryDLOptions{})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want album cause", err)
	}
	if media.calls != 1 {
		t.Fatalf("album calls = %d, want 1", media.calls)
	}
	if len(media.images) != 0 || len(media.videos) != 0 {
		t.Fatalf("ambiguous parent replayed items: images=%d videos=%d", len(media.images), len(media.videos))
	}
}

func TestGallerySingletonStaysSequential(t *testing.T) {
	withGalleryExec(t, []string{"item_1.png"})
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	if err := d.sendGalleryDownload(context.Background(), &galleryAlbumExec{names: []string{"item_1.png"}}, galleryAlbumChat, "", "https://example.com/p", t.TempDir(), download.GalleryDLOptions{}); err != nil {
		t.Fatalf("sendGalleryDownload: %v", err)
	}
	if media.calls != 0 {
		t.Fatalf("singleton invoked album %d times", media.calls)
	}
	if len(media.images) != 1 || len(media.videos) != 0 {
		t.Fatalf("singleton images=%d videos=%d, want 1/0", len(media.images), len(media.videos))
	}
}
