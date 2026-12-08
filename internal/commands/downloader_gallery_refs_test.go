package commands

// downloader_gallery_refs_test.go — production send-path coverage for the W4
// per-item result references. These drive the real send entry
// (sendDownloadResolution / sendDownloadAudio) with a fake engine result and an
// adapter that ACKs sends like the waAdapter (a ref is captured only on success),
// so the ordinal/kind/source and the ambiguous/partial "no capture" rules are
// exercised beyond the pure builder.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/wa"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

// refSend is one acknowledged send observed by the fake adapter.
type refSend struct {
	channel string
	caption string
	refs    []dispatch.ResultRef
}

// refMedia is a non-captioned adapter: it records refs only when a send
// succeeds (the ACK gate) and never implements the captioned/album/carousel
// seams, so the default gallery path is sequential.
type refMedia struct {
	*fakeMedia
	sends       []refSend
	textErr     error
	imageErr    error
	videoErr    error
	audioErr    error
	docErr      error
	imageCalls  int
	imageFailAt int
}

func (m *refMedia) record(channel, caption string, ctx context.Context) {
	refs, _ := dispatch.ResultRefs(ctx)
	m.sends = append(m.sends, refSend{channel: channel, caption: caption, refs: refs})
}

func (m *refMedia) ReplyText(ctx context.Context, _, _, _, text string) error {
	if m.textErr != nil {
		return m.textErr
	}
	m.record("text", text, ctx)
	return nil
}

func (m *refMedia) SendImage(ctx context.Context, _, _, caption string, img []byte) error {
	m.imageCalls++
	if m.imageFailAt > 0 && m.imageCalls == m.imageFailAt {
		return errors.New("image send failed")
	}
	if m.imageErr != nil {
		return m.imageErr
	}
	m.record("image", caption, ctx)
	return nil
}

func (m *refMedia) SendVideo(ctx context.Context, _, _, caption string, video []byte) error {
	if m.videoErr != nil {
		return m.videoErr
	}
	m.record("video", caption, ctx)
	return nil
}

func (m *refMedia) SendAudio(ctx context.Context, _, _ string, audio []byte, ptt bool) error {
	if m.audioErr != nil {
		return m.audioErr
	}
	m.record("audio", "", ctx)
	return nil
}

func (m *refMedia) SendDocument(ctx context.Context, _, _, fileName, mime string, data []byte) error {
	if m.docErr != nil {
		return m.docErr
	}
	m.record("document", "", ctx)
	return nil
}

// captionedDocMedia adds only the captioned-document seam.
type captionedDocMedia struct{ *refMedia }

func (m *captionedDocMedia) SendDocumentCaption(ctx context.Context, _, _, fileName, mime, caption string, data []byte) error {
	if m.docErr != nil {
		return m.docErr
	}
	m.record("document", caption, ctx)
	return nil
}

// captionedAudioMedia adds only the captioned-audio seam (caption+audio in one
// adapter call). The production path must NOT use it when a ref is present.
type captionedAudioMedia struct{ *refMedia }

func (m *captionedAudioMedia) SendAudioCaption(ctx context.Context, _, _, caption string, audio []byte, ptt bool) error {
	if m.audioErr != nil {
		return m.audioErr
	}
	m.record("text", caption, dispatch.WithoutResultRefs(ctx))
	m.record("audio", "", ctx)
	return nil
}

// carouselRefMedia adds the upload/leaf seam so the carousel path is chosen.
type carouselRefMedia struct{ *refMedia }

func (m *carouselRefMedia) PrepareMediaLeaf(_ context.Context, kind string, _ []byte) (*waE2E.Message, error) {
	if kind == "video" {
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{URL: protoString2("https://cdn/card.mp4")}}, nil
	}
	return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{URL: protoString2("https://cdn/card.jpg")}}, nil
}

// albumRefMedia adds the album seam and records the refs the production code
// handed to the album send.
type albumRefMedia struct {
	*refMedia
	result  wa.AlbumResult
	err     error
	called  bool
	gotRefs []dispatch.ResultRef
}

func (m *albumRefMedia) SendAlbum(ctx context.Context, _ types.JID, _ []wa.AlbumSource) (wa.AlbumResult, error) {
	m.called = true
	m.gotRefs, _ = dispatch.ResultRefs(ctx)
	return m.result, m.err
}

const refGalleryChat = "120363000000000077@g.us"
const refGallerySource = "https://source.example/post/123"

func writeRefGalleryPNG(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, tinySearchPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeRefGalleryZip(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("PK\x03\x04document"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func galleryResolution(paths ...string) downloadResolution {
	return downloadResolution{
		plan:         planVideo,
		galleryPaths: paths,
		meta:         download.MediaMetadata{Title: "Album"},
		platform:     download.PlatformInstagram,
	}
}

// TestGalleryRefsSequentialACK: the sequential path sends each item separately
// and attaches exactly that item's stable ordinal reference.
func TestGalleryRefsSequentialACK(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	dir := t.TempDir()
	a := writeRefGalleryPNG(t, dir, "a.png")
	b := writeRefGalleryPNG(t, dir, "b.png")
	m := &refMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: m, TempDir: t.TempDir()}

	if err := d.sendDownloadResolution(context.Background(), refGalleryChat, "q", galleryResolution(a, b), refGallerySource); err != nil {
		t.Fatalf("sendDownloadResolution: %v", err)
	}
	if len(m.sends) != 2 || m.sends[0].channel != "image" || m.sends[1].channel != "image" {
		t.Fatalf("sends = %+v", m.sends)
	}
	for i, send := range m.sends {
		if len(send.refs) != 1 || send.refs[0].ItemOrdinal != i+1 || send.refs[0].Kind != "image" ||
			send.refs[0].SourceURL != refGallerySource {
			t.Fatalf("item %d refs = %+v", i+1, send.refs)
		}
	}
	if m.sends[0].caption == "" || m.sends[1].caption != "" {
		t.Fatalf("captions = %q/%q, want first only", m.sends[0].caption, m.sends[1].caption)
	}
}

// TestGalleryRefsCarouselACK: one stanza carries every card, so all item refs
// anchor to that single acknowledged message with their stable ordinals.
func TestGalleryRefsCarouselACK(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	dir := t.TempDir()
	a := writeRefGalleryPNG(t, dir, "a.png")
	b := writeRefGalleryPNG(t, dir, "b.png")
	m := &carouselRefMedia{refMedia: &refMedia{fakeMedia: &fakeMedia{}}}
	d := &Deps{Media: m, TempDir: t.TempDir()}
	var carousel []refSend
	d.InteractiveSender = interactiveSenderFunc(func(ctx context.Context, _ string, _ *waE2E.Message) error {
		refs, _ := dispatch.ResultRefs(ctx)
		carousel = append(carousel, refSend{channel: "carousel", refs: refs})
		return nil
	})

	if err := d.sendDownloadResolution(context.Background(), refGalleryChat, "q", galleryResolution(a, b), refGallerySource); err != nil {
		t.Fatalf("sendDownloadResolution: %v", err)
	}
	if len(carousel) != 1 || len(carousel[0].refs) != 2 {
		t.Fatalf("carousel sends = %+v", carousel)
	}
	for i, ref := range carousel[0].refs {
		if ref.ItemOrdinal != i+1 || ref.Kind != "image" || ref.SourceURL != refGallerySource {
			t.Fatalf("carousel ref %d = %+v", i+1, ref)
		}
	}
}

// TestGalleryRefsAlbumACK: the album send receives one ref per child with the
// stable ordinal; the real adapter pairs child i to ref i.
func TestGalleryRefsAlbumACK(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "album")
	dir := t.TempDir()
	a := writeRefGalleryPNG(t, dir, "a.png")
	b := writeRefGalleryPNG(t, dir, "b.png")
	m := &albumRefMedia{
		refMedia: &refMedia{fakeMedia: &fakeMedia{}},
		result:   wa.AlbumResult{ParentID: "parent", IDs: []types.MessageID{"c1", "c2"}, Sent: 2},
	}
	d := &Deps{Media: m, TempDir: t.TempDir()}

	if err := d.sendDownloadResolution(context.Background(), refGalleryChat, "q", galleryResolution(a, b), refGallerySource); err != nil {
		t.Fatalf("sendDownloadResolution: %v", err)
	}
	if !m.called || len(m.gotRefs) != 2 {
		t.Fatalf("album called=%v refs=%+v", m.called, m.gotRefs)
	}
	for i, ref := range m.gotRefs {
		if ref.ItemOrdinal != i+1 || ref.Kind != "image" || ref.SourceURL != refGallerySource {
			t.Fatalf("album ref %d = %+v", i+1, ref)
		}
	}
}

// TestGalleryRefsDocumentACK: a batch containing a document is sequential and
// the document item's ref kind is "document".
func TestGalleryRefsDocumentACK(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	dir := t.TempDir()
	png := writeRefGalleryPNG(t, dir, "a.png")
	zip := writeRefGalleryZip(t, dir, "b.zip")
	m := &refMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: m, TempDir: t.TempDir()}

	if err := d.sendDownloadResolution(context.Background(), refGalleryChat, "q", galleryResolution(png, zip), refGallerySource); err != nil {
		t.Fatalf("sendDownloadResolution: %v", err)
	}
	if len(m.sends) != 2 || m.sends[0].channel != "image" || m.sends[1].channel != "document" {
		t.Fatalf("sends = %+v", m.sends)
	}
	if m.sends[0].refs[0].Kind != "image" || m.sends[1].refs[0].Kind != "document" ||
		m.sends[1].refs[0].ItemOrdinal != 2 {
		t.Fatalf("document refs = %+v", m.sends)
	}
}

// TestGalleryRefsNoCaptureOnAmbiguousOrPartial: an ambiguous carousel send, a
// partial album, and a failed sequential item never capture a mismatched ref.
func TestGalleryRefsNoCaptureOnAmbiguousOrPartial(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	dir := t.TempDir()
	a := writeRefGalleryPNG(t, dir, "a.png")
	b := writeRefGalleryPNG(t, dir, "b.png")

	// Ambiguous carousel: no acknowledged id -> no capture.
	cm := &carouselRefMedia{refMedia: &refMedia{fakeMedia: &fakeMedia{}}}
	cd := &Deps{Media: cm, TempDir: t.TempDir()}
	carouselSends := 0
	cd.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
		carouselSends++
		return errors.New("carousel ack timeout")
	})
	if err := cd.sendDownloadResolution(context.Background(), refGalleryChat, "q", galleryResolution(a, b), refGallerySource); err == nil {
		t.Fatal("ambiguous carousel returned nil")
	}
	if carouselSends != 1 || len(cm.sends) != 0 {
		t.Fatalf("ambiguous carousel sent=%d refs=%+v", carouselSends, cm.sends)
	}

	// Partial album: production returns the partial error and never falls back
	// to sequential, so no per-item send (and thus no ref) is captured.
	t.Setenv("RHINZERO_BATCH_STYLE", "album")
	am := &albumRefMedia{
		refMedia: &refMedia{fakeMedia: &fakeMedia{}},
		result:   wa.AlbumResult{SendAttempted: true, Sent: 1},
		err:      errors.New("album partial"),
	}
	ad := &Deps{Media: am, TempDir: t.TempDir()}
	if err := ad.sendDownloadResolution(context.Background(), refGalleryChat, "q", galleryResolution(a, b), refGallerySource); !errors.Is(err, download.ErrAlbumPartial) {
		t.Fatalf("partial album err = %v, want ErrAlbumPartial", err)
	}
	if len(am.sends) != 0 {
		t.Fatalf("partial album fell through to sequential sends: %+v", am.sends)
	}

	// Sequential partial: the first ACK keeps its ref, the failed second does not.
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	sm := &refMedia{fakeMedia: &fakeMedia{}, imageFailAt: 2}
	sd := &Deps{Media: sm, TempDir: t.TempDir()}
	if err := sd.sendDownloadResolution(context.Background(), refGalleryChat, "q", galleryResolution(a, b), refGallerySource); !errors.Is(err, download.ErrMediaPartial) {
		t.Fatalf("partial sequential err = %v, want ErrMediaPartial", err)
	}
	if len(sm.sends) != 1 || sm.sends[0].refs[0].ItemOrdinal != 1 {
		t.Fatalf("partial sequential sends = %+v, want only item 1", sm.sends)
	}
}

// TestDownloadItemRefKindFollowsClassification proves the ref kind follows the
// ACTUAL delivered kind (a video downgraded to a document is "document") and a
// real filename is used when metadata is empty.
func TestDownloadItemRefKindFollowsClassification(t *testing.T) {
	for _, tc := range []struct {
		kind wa.MediaKind
		want string
	}{
		{wa.MediaKindImage, "image"},
		{wa.MediaKindVideo, "video"},
		{wa.MediaKindDocument, "document"},
	} {
		item := downloadItem{kind: tc.kind, fileName: "file.bin", path: "/tmp/file.bin"}
		ref := downloadItemRef(item, downloadRefSource{source: refGallerySource})
		if ref == nil || ref.Kind != tc.want || ref.Summary != "file.bin" || ref.SourceURL != refGallerySource {
			t.Fatalf("kind %v ref = %+v", tc.kind, ref)
		}
	}
	item := downloadItem{kind: wa.MediaKindDocument, fileName: "clip.mp4", path: "/tmp/clip.mp4"}
	if ref := downloadItemRef(item, downloadRefSource{title: "Real Title", source: refGallerySource}); ref == nil || ref.Summary != "Real Title" {
		t.Fatalf("title not preferred: %+v", ref)
	}
}

// TestDownloaderAPIBundlePerItemRefs: an API result that carries a video AND an
// audio track gets a per-item reference for BOTH, not just the gallery item.
func TestDownloaderAPIBundlePerItemRefs(t *testing.T) {
	dir := t.TempDir()
	video := filepath.Join(dir, "clip.mp4")
	writeFakeMP4(t, video, 4096)
	withFakePrepareVideo(t, func(_ context.Context, in, _ string) (bool, string, error) {
		return true, in, nil
	})
	audio := filepath.Join(dir, "track.m4a")
	writeFakeM4A(t, audio, 2048)

	m := &refMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: m, TempDir: t.TempDir()}
	res := downloadResolution{
		plan: planVideo,
		apiResult: &download.APIResult{
			Items: []download.APIItem{
				{Mode: download.ModeVideo, Path: video},
				{Mode: download.ModeAudio, Path: audio},
			},
			Metadata: download.MediaMetadata{Title: "Bundle"},
		},
		platform: download.PlatformTikTok,
	}
	if err := d.sendDownloadResolution(context.Background(), refGalleryChat, "q", res, refGallerySource); err != nil {
		t.Fatalf("sendDownloadResolution: %v", err)
	}
	if len(m.sends) != 2 || m.sends[0].channel != "video" || m.sends[1].channel != "audio" {
		t.Fatalf("bundle sends = %+v", m.sends)
	}
	if m.sends[0].refs[0].Kind != "video" || m.sends[1].refs[0].Kind != "audio" {
		t.Fatalf("bundle refs = %+v", m.sends)
	}
	for _, s := range m.sends {
		if len(s.refs) != 1 || s.refs[0].SourceURL != refGallerySource {
			t.Fatalf("bundle ref source = %+v", s.refs)
		}
	}
}

// TestDownloaderAudioCaptionRefNotDuplicated: a caption stanza never carries the
// content reference; the audio/document content send does. Covers captioned
// audio, captioned document, and a non-captioned document adapter.
func TestDownloaderAudioCaptionRefNotDuplicated(t *testing.T) {
	dir := t.TempDir()
	m4a := filepath.Join(dir, "song.m4a")
	writeFakeM4A(t, m4a, 2048)
	mp3 := filepath.Join(dir, "song.mp3")
	if err := os.WriteFile(mp3, append([]byte("ID3"), make([]byte, 512)...), 0o600); err != nil {
		t.Fatal(err)
	}
	src := downloadRefSource{source: refGallerySource}
	ctx := dispatch.ResultRefsContext(context.Background(), []dispatch.ResultRef{{
		Kind: "image", ItemOrdinal: 7, Summary: "earlier declared ref",
	}})

	// Captioned audio adapter: must split caption (no ref) from audio (ref).
	am := &captionedAudioMedia{refMedia: &refMedia{fakeMedia: &fakeMedia{}}}
	ad := &Deps{Media: am, TempDir: t.TempDir()}
	if err := ad.sendDownloadAudio(ctx, "chat", "q", m4a, planAudioM4A, "caption card", src); err != nil {
		t.Fatalf("audio: %v", err)
	}
	if len(am.sends) != 2 || am.sends[0].channel != "text" || len(am.sends[0].refs) != 0 ||
		am.sends[1].channel != "audio" || am.sends[1].refs[0].Kind != "audio" {
		t.Fatalf("captioned audio sends = %+v", am.sends)
	}
	for _, s := range am.sends {
		if s.channel == "audio-caption" {
			t.Fatal("captioned audio combined the caption and content ref")
		}
	}

	// Captioned document (mp3) adapter: one stanza carries the ref.
	dm := &captionedDocMedia{refMedia: &refMedia{fakeMedia: &fakeMedia{}}}
	dd := &Deps{Media: dm, TempDir: t.TempDir()}
	if err := dd.sendDownloadAudio(ctx, "chat", "q", mp3, planAudioMP3Doc, "caption card", src); err != nil {
		t.Fatalf("mp3 doc: %v", err)
	}
	if len(dm.sends) != 1 || dm.sends[0].channel != "document" || dm.sends[0].refs[0].Kind != "document" {
		t.Fatalf("captioned doc sends = %+v", dm.sends)
	}

	// Non-captioned document adapter: caption text has no ref, document has it.
	pm := &refMedia{fakeMedia: &fakeMedia{}}
	pd := &Deps{Media: pm, TempDir: t.TempDir()}
	if err := pd.sendDownloadAudio(ctx, "chat", "q", mp3, planAudioMP3Doc, "caption card", src); err != nil {
		t.Fatalf("plain mp3 doc: %v", err)
	}
	if len(pm.sends) != 2 || pm.sends[0].channel != "text" || len(pm.sends[0].refs) != 0 ||
		pm.sends[1].channel != "document" || pm.sends[1].refs[0].Kind != "document" {
		t.Fatalf("plain doc sends = %+v", pm.sends)
	}
}
