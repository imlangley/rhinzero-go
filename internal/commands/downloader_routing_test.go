package commands

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/wa"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

// sentRAMDoc records one in-memory document send (name, mime, optional caption,
// payload bytes). The downloader now delivers every document as RAM, never as a
// streamed path.
type sentRAMDoc struct {
	name    string
	mime    string
	caption string
	data    []byte
}

// routingMedia adds the document send surfaces to the shared fake so the routing
// policy can be exercised without an upload or a socket.
type routingMedia struct {
	*fakeMedia
	docs   []sentRAMDoc
	docErr error
}

func (m *routingMedia) SendDocument(_ context.Context, _, _, fileName, mime string, data []byte) error {
	m.docs = append(m.docs, sentRAMDoc{name: fileName, mime: mime, data: data})
	return m.docErr
}

func (m *routingMedia) SendDocumentCaption(_ context.Context, _, _, fileName, mime, caption string, data []byte) error {
	m.docs = append(m.docs, sentRAMDoc{name: fileName, mime: mime, caption: caption, data: data})
	return m.docErr
}

func writeSparseFile(t *testing.T, path string, size int64, header []byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(header); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeFakeMP4(t *testing.T, path string, size int64) {
	t.Helper()
	header := make([]byte, 12)
	copy(header[4:], "ftypisom")
	writeSparseFile(t, path, size, header)
}

// withPassthroughPrepare makes the video preparation seam a copy for test
// harnesses whose downloaded fixture is not a real video.
func withPassthroughPrepare(t *testing.T) {
	t.Helper()
	withFakePrepareVideo(t, func(_ context.Context, in, out string) (bool, string, error) {
		data, err := os.ReadFile(in)
		if err != nil {
			return false, "", err
		}
		if err := os.WriteFile(out, data, 0o600); err != nil {
			return false, "", err
		}
		return true, out, nil
	})
}

func writeSparseMP4(t *testing.T, path string, size int64) {
	t.Helper()
	writeFakeMP4(t, path, size)
}

// writeFakeM4A writes a sparse M4A-branded header so the payload sniffs as
// audio/mp4 for wa.ValidateInlineAudio.
func writeFakeM4A(t *testing.T, path string, size int64) {
	t.Helper()
	header := make([]byte, 12)
	copy(header[4:], "ftypM4A ")
	writeSparseFile(t, path, size, header)
}

// TestAudioInlineUnder16MiB (historical name; the cap is now the shared inline
// cap) proves supported audio at or below the inline cap still ships as an
// audio message.
func TestAudioInlineUnder16MiB(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "song.m4a")
	writeFakeM4A(t, path, 2048)
	media := &routingMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	if err := d.sendYtResult(context.Background(), "chat", "q", path, planAudioM4A, download.PlatformSoundCloud, downloadRefSource{}); err != nil {
		t.Fatalf("sendYtResult: %v", err)
	}
	if len(media.audios) != 1 || len(media.docs) != 0 {
		t.Fatalf("audio sends = %d, documents = %d", len(media.audios), len(media.docs))
	}
}

// TestAudioOver16MiBShipsDocument (historical name; the boundary is now the
// shared inline cap) proves a larger audio file keeps its original name and
// MIME as a document instead of an oversized inline send.
func TestAudioOver16MiBShipsDocument(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "song.m4a")
	writeFakeM4A(t, path, maxInlineAudioBytes+1)
	media := &routingMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	if err := d.sendYtResult(context.Background(), "chat", "q", path, planAudioM4A, download.PlatformSoundCloud, downloadRefSource{}); err != nil {
		t.Fatalf("sendYtResult: %v", err)
	}
	if len(media.audios) != 0 {
		t.Fatalf("oversized audio was sent inline: %d", len(media.audios))
	}
	if len(media.docs) != 1 || media.docs[0].name != "song.m4a" || media.docs[0].mime != "audio/mp4" {
		t.Fatalf("documents = %+v, want song.m4a audio/mp4", media.docs)
	}
}

// TestYtmp3StaysDocument pins the v1 export shape: .ytmp3 is always a document.
func TestYtmp3StaysDocument(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "song.mp3")
	if err := os.WriteFile(path, append([]byte("ID3"), make([]byte, 512)...), 0o600); err != nil {
		t.Fatal(err)
	}
	media := &routingMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	if err := d.sendYtResult(context.Background(), "chat", "q", path, planAudioMP3Doc, download.PlatformYouTube, downloadRefSource{}); err != nil {
		t.Fatalf("sendYtResult: %v", err)
	}
	if len(media.audios) != 0 || len(media.docs) != 1 || media.docs[0].mime != "audio/mpeg" {
		t.Fatalf("audios=%d docs=%+v, want one MP3 document", len(media.audios), media.docs)
	}
}

// TestOversizedPNGShipsOriginalDocument proves a PNG above the inline cap is
// sent as the original document — original PNG bytes and MIME, and the JPEG
// compressor is never invoked (operator 2026-12-06).
func TestOversizedPNGShipsOriginalDocument(t *testing.T) {
	origCompress := compressDownloadImage
	compressDownloadImage = func(context.Context, []byte, int64) ([]byte, error) {
		t.Fatal("oversized PNG was routed to the JPEG compressor")
		return nil, nil
	}
	t.Cleanup(func() { compressDownloadImage = origCompress })

	dir := t.TempDir()
	path := filepath.Join(dir, "huge.png")
	writeSparseFile(t, path, maxInlineImageBytes+1, []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	media := &routingMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	if err := d.sendDownloadMediaFile(context.Background(), "chat", "q", path, "caption", downloadRefSource{}); err != nil {
		t.Fatalf("sendDownloadMediaFile: %v", err)
	}
	if len(media.images) != 0 {
		t.Fatalf("oversized PNG was sent inline: %d", len(media.images))
	}
	if len(media.docs) != 1 || len(media.docs[0].data) != int(maxInlineImageBytes)+1 {
		t.Fatalf("documents = %+v, want the original PNG bytes in RAM", media.docs)
	}
	if media.docs[0].mime != "image/png" {
		t.Fatalf("document mime = %q, want image/png (format preserved)", media.docs[0].mime)
	}
}

// TestImageAboveCompressionCapSkipsToDocument (historical name; the gate is now
// the shared inline cap plus the conversion safety cap) proves a still that
// needs a decode and is above the conversion safety cap is never read into RAM:
// it ships as a document from its path.
func TestImageAboveCompressionCapSkipsToDocument(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "massive.gif")
	writeSparseFile(t, path, maxImageCompressBytes+1, []byte("GIF89a"))
	d := &Deps{TempDir: t.TempDir()}

	item, err := d.classifyDownloadFile(context.Background(), path)
	if err != nil {
		t.Fatalf("classifyDownloadFile: %v", err)
	}
	if item.kind != wa.MediaKindDocument {
		t.Fatalf("kind = %v, want document (no read of a >64 MiB source)", item.kind)
	}
}

// TestImageConversionCanceledPropagates proves a canceled context during image
// conversion is returned, not swallowed into a document fallback.
func TestImageConversionCanceledPropagates(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "animated.gif")
	// Convert checks the context before decoding, so a header is enough.
	if err := os.WriteFile(path, []byte("GIF89a"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &Deps{TempDir: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.classifyDownloadImage(ctx, path, "animated.gif", "image/gif", 6); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// galleryRoutingMedia adds the carousel leaf and album seams so a document in a
// gallery batch can prove neither batch parent is attempted.
type galleryRoutingMedia struct {
	leafMu sync.Mutex // cards are prepared in parallel
	*routingMedia
	leaves     int
	albumCalls int
}

func (m *galleryRoutingMedia) PrepareMediaLeaf(_ context.Context, kind string, _ []byte) (*waE2E.Message, error) {
	m.leafMu.Lock()
	defer m.leafMu.Unlock()
	m.leaves++
	if kind == "video" {
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{URL: protoString2("https://cdn/card.mp4")}}, nil
	}
	return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{URL: protoString2("https://cdn/card.jpg")}}, nil
}

func (m *galleryRoutingMedia) SendAlbum(_ context.Context, _ types.JID, sources []wa.AlbumSource) (wa.AlbumResult, error) {
	m.albumCalls++
	return wa.AlbumResult{SendAttempted: true, Sent: len(sources)}, nil
}

func TestGalleryWithDocumentSkipsAlbumAndCarousel(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	dir := t.TempDir()
	png := filepath.Join(dir, "a.png")
	if err := os.WriteFile(png, tinySearchPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(dir, "b.mp4")
	writeFakeMP4(t, video, 4096)
	withFakePrepareVideo(t, func(_ context.Context, in, _ string) (bool, string, error) {
		return false, in, nil
	})
	media := &galleryRoutingMedia{routingMedia: &routingMedia{fakeMedia: &fakeMedia{}}}
	sent := 0
	d := &Deps{Media: media, TempDir: t.TempDir()}
	d.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
		sent++
		return nil
	})

	if err := d.sendPreparedGallery(context.Background(), "chat", "q", []string{png, video}, nil, download.MediaMetadata{}, download.PlatformTikTok, ""); err != nil {
		t.Fatalf("sendPreparedGallery: %v", err)
	}
	if sent != 0 || media.leaves != 0 || media.albumCalls != 0 {
		t.Fatalf("batch parent attempted: interactive=%d leaves=%d album=%d", sent, media.leaves, media.albumCalls)
	}
	if len(media.images) != 1 || len(media.docs) != 1 {
		t.Fatalf("sequential sends: images=%d docs=%d", len(media.images), len(media.docs))
	}
	if media.imageCaptions[0] == "" || media.docs[0].caption != "" {
		t.Fatalf("captions = %q/%q, want the first item only", media.imageCaptions[0], media.docs[0].caption)
	}
}

func TestGalleryDocumentFirstCarriesCaption(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	dir := t.TempDir()
	png := filepath.Join(dir, "a.png")
	if err := os.WriteFile(png, tinySearchPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(dir, "b.mp4")
	writeFakeMP4(t, video, 4096)
	withFakePrepareVideo(t, func(_ context.Context, in, _ string) (bool, string, error) {
		return false, in, nil
	})
	media := &galleryRoutingMedia{routingMedia: &routingMedia{fakeMedia: &fakeMedia{}}}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	if err := d.sendPreparedGallery(context.Background(), "chat", "q", []string{video, png}, nil, download.MediaMetadata{}, download.PlatformTikTok, ""); err != nil {
		t.Fatalf("sendPreparedGallery: %v", err)
	}
	if len(media.docs) != 1 || len(media.images) != 1 {
		t.Fatalf("sequential sends: docs=%d images=%d", len(media.docs), len(media.images))
	}
	if media.docs[0].caption == "" || media.imageCaptions[0] != "" {
		t.Fatalf("captions = %q/%q, want the document first only", media.docs[0].caption, media.imageCaptions[0])
	}
}

// TestDocumentLargeSourceDeliversRAM proves a large document is read into RAM
// once and sent through the shared SendDocument surface; no file-streaming seam
// is used.
func TestDocumentLargeSourceDeliversRAM(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.zip")
	writeSparseFile(t, path, 20<<20, []byte("PK\x03\x04"))
	media := &routingMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	if err := d.sendDownloadDocumentFile(context.Background(), "chat", "q", path, "archive.zip", "application/zip", "caption", nil); err != nil {
		t.Fatalf("sendDownloadDocumentFile: %v", err)
	}
	if len(media.docs) != 1 || media.docs[0].name != "archive.zip" || len(media.docs[0].data) != 20<<20 {
		t.Fatalf("documents = %+v, want the archive bytes in RAM", media.docs)
	}
}
