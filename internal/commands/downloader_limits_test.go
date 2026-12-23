package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/wa"
)

// pngHeader returns one real encoded PNG so image.DecodeConfig accepts a sparse
// file padded to any size above it.
func pngHeader(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// streamingDocMedia adds the optional streaming document surface to the routing
// fake so a document above the RAM cap can be exercised without buffering it.
type streamingDocMedia struct {
	*routingMedia
	streams   []streamedDoc
	streamErr error
}

type streamedDoc struct {
	fileName string
	mime     string
	caption  string
	size     int64
	head     []byte
}

func (m *streamingDocMedia) SendDocumentReader(_ context.Context, _, _, fileName, mime, caption string, src io.Reader, size int64) error {
	head := make([]byte, 8)
	n, _ := io.ReadFull(src, head)
	m.streams = append(m.streams, streamedDoc{fileName: fileName, mime: mime, caption: caption, size: size, head: head[:n]})
	return m.streamErr
}

// TestInlineCapIsInclusiveForImages proves an image exactly at the inline cap
// still ships inline and one byte over ships as the original document.
func TestInlineCapIsInclusiveForImages(t *testing.T) {
	dir := t.TempDir()
	header := pngHeader(t)
	d := &Deps{TempDir: t.TempDir()}

	at := filepath.Join(dir, "at.png")
	writeSparseFile(t, at, maxInlineImageBytes, header)
	item, err := d.classifyDownloadFile(context.Background(), at)
	if err != nil {
		t.Fatalf("classify at cap: %v", err)
	}
	if item.kind != wa.MediaKindImage {
		t.Fatalf("image at the inline cap classified as %v, want image", item.kind)
	}

	over := filepath.Join(dir, "over.png")
	writeSparseFile(t, over, maxInlineImageBytes+1, header)
	item, err = d.classifyDownloadFile(context.Background(), over)
	if err != nil {
		t.Fatalf("classify over cap: %v", err)
	}
	if item.kind != wa.MediaKindDocument {
		t.Fatalf("image over the inline cap classified as %v, want document", item.kind)
	}
}

// TestInlineCapIsInclusiveForVideo proves a video exactly at the inline cap is
// prepared and sent inline, and one byte over goes straight to a document.
func TestInlineCapIsInclusiveForVideo(t *testing.T) {
	dir := t.TempDir()
	withFakePrepareVideo(t, func(_ context.Context, in, _ string) (bool, string, error) {
		return true, in, nil // passthrough: no 100 MB copy in a test
	})
	d := &Deps{Media: &routingMedia{fakeMedia: &fakeMedia{}}, TempDir: t.TempDir()}

	at := filepath.Join(dir, "at.mp4")
	writeFakeMP4(t, at, maxInlineVideoBytes)
	item, err := d.classifyDownloadVideo(context.Background(), at, "at.mp4", "video/mp4", maxInlineVideoBytes)
	if err != nil {
		t.Fatalf("classify at cap: %v", err)
	}
	if item.kind != wa.MediaKindVideo {
		t.Fatalf("video at the inline cap classified as %v, want video", item.kind)
	}

	over := filepath.Join(dir, "over.mp4")
	writeFakeMP4(t, over, 4096)
	item, err = d.classifyDownloadVideo(context.Background(), over, "over.mp4", "video/mp4", maxInlineVideoBytes+1)
	if err != nil {
		t.Fatalf("classify over cap: %v", err)
	}
	if item.kind != wa.MediaKindDocument {
		t.Fatalf("video over the inline cap classified as %v, want document", item.kind)
	}
}

// TestInlineCapIsInclusiveForAudio proves audio exactly at the inline cap still
// ships as an audio message, not a document.
func TestInlineCapIsInclusiveForAudio(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "at.m4a")
	writeFakeM4A(t, path, maxInlineAudioBytes)
	media := &routingMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	if err := d.sendYtResult(context.Background(), "chat", "q", path, planAudioM4A, download.PlatformSoundCloud, downloadRefSource{}); err != nil {
		t.Fatalf("sendYtResult: %v", err)
	}
	if len(media.audios) != 1 || len(media.docs) != 0 {
		t.Fatalf("audio at the inline cap: audios=%d docs=%d, want one audio", len(media.audios), len(media.docs))
	}
}

// TestDocumentAboveRAMCapStreamsFromFile proves a document above the 200 MB RAM
// cap is streamed from its file through the optional surface instead of being
// buffered whole.
func TestDocumentAboveRAMCapStreamsFromFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "big.zip")
	writeSparseFile(t, path, maxDownloadBytes+1, []byte("PK\x03\x04"))
	media := &streamingDocMedia{routingMedia: &routingMedia{fakeMedia: &fakeMedia{}}}
	d := &Deps{Media: media, TempDir: t.TempDir()}

	item, err := d.classifyDownloadFile(context.Background(), path)
	if err != nil {
		t.Fatalf("classifyDownloadFile: %v", err)
	}
	if item.kind != wa.MediaKindDocument {
		t.Fatalf("kind = %v, want document", item.kind)
	}
	if err := d.sendDownloadItem(context.Background(), "chat", "q", item, "caption", nil); err != nil {
		t.Fatalf("sendDownloadItem: %v", err)
	}
	if len(media.docs) != 0 {
		t.Fatalf("over-cap document was buffered into RAM: %d sends", len(media.docs))
	}
	if len(media.streams) != 1 {
		t.Fatalf("streaming sends = %d, want 1", len(media.streams))
	}
	got := media.streams[0]
	if got.size != maxDownloadBytes+1 || got.fileName != "big.zip" || got.mime != "application/zip" {
		t.Fatalf("stream = %+v, want big.zip application/zip at %d bytes", got, maxDownloadBytes+1)
	}
	if got.caption != "caption" {
		t.Fatalf("stream caption = %q, want the metadata card on the same stanza", got.caption)
	}
	if !bytes.HasPrefix(got.head, []byte("PK")) {
		t.Fatalf("stream head = %q, want the file's own bytes", got.head)
	}
}

// TestDocumentAboveRAMCapWithoutReaderFailsClosed proves the missing streaming
// surface is a typed size failure with the real numbers, never a silent ReadAll.
func TestDocumentAboveRAMCapWithoutReaderFailsClosed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "big.zip")
	writeSparseFile(t, path, maxDownloadBytes+1, []byte("PK\x03\x04"))
	sink := &routingMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: sink, TempDir: t.TempDir()}

	item, err := d.classifyDownloadFile(context.Background(), path)
	if err != nil {
		t.Fatalf("classifyDownloadFile: %v", err)
	}
	err = d.sendDownloadItem(context.Background(), "chat", "q", item, "caption", nil)
	if !errors.Is(err, download.ErrFileTooLarge) {
		t.Fatalf("err = %v, want ErrFileTooLarge", err)
	}
	var size *media.SizeError
	if !errors.As(err, &size) {
		t.Fatalf("err = %v, want a media.SizeError", err)
	}
	if size.Size != 200000001 || size.Cap != maxDownloadBytes || !strings.Contains(size.Hint(), "kompres") || strings.Contains(size.Hint(), "200 MB") {
		t.Errorf("size evidence or recovery: %+v", size)
	}
	if len(sink.docs) != 0 {
		t.Fatalf("over-cap document reached the buffered send: %d", len(sink.docs))
	}
}

// TestDocumentCeilingRejectsBeforeSniff proves a file above the document ceiling
// is refused with the real size and limit.
func TestDocumentCeilingRejectsBeforeSniff(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "huge.bin")
	writeSparseFile(t, path, maxDocumentBytes+1, []byte("PK\x03\x04"))
	d := &Deps{TempDir: t.TempDir()}

	_, err := d.classifyDownloadFile(context.Background(), path)
	if !errors.Is(err, download.ErrFileTooLarge) {
		t.Fatalf("err = %v, want ErrFileTooLarge", err)
	}
	var size *media.SizeError
	if !errors.As(err, &size) || size.Cap != maxDocumentBytes || size.Size != uint64(maxDocumentBytes+1) || strings.Contains(size.Hint(), "2 GB") {
		t.Fatalf("err = %v, want internal ceiling only", err)
	}
}

// TestResolverSizeFailureNamesTheLimit proves a yt-dlp/gallery-dl oversize
// failure that carries no byte count says the actual size is not reported and
// names the numeric limit (no invented size or limit+1), while a failure that
// already carries a typed size (exact or minimum) is returned untouched.
func TestResolverSizeFailureNamesTheLimit(t *testing.T) {
	base := fmt.Errorf("%w: yt-dlp: file is larger than max-filesize", download.ErrFileTooLarge)
	err := withDownloadSizeHint(base, maxDownloadBytes)
	if !errors.Is(err, download.ErrFileTooLarge) || !errors.Is(err, base) {
		t.Fatalf("err = %v, want ErrFileTooLarge and the original cause kept", err)
	}
	var note *dispatch.FailureNote
	if !errors.As(err, &note) {
		t.Fatalf("err = %v, want a dispatch.FailureNote", err)
	}
	for _, want := range []string{"coba"} {
		if !strings.Contains(note.Note, want) {
			t.Fatalf("note %q missing %q", note.Note, want)
		}
	}
	for _, banned := range []string{"setidaknya", "minimal", "200000001", "CLI", "tidak dilaporkan"} {
		if strings.Contains(note.Note, banned) {
			t.Fatalf("note %q must not claim an unreported size or internal tool (%q)", note.Note, banned)
		}
	}

	exact := sizeReject(media.TooLarge(300_000_000, maxDocumentBytes))
	if got := withDownloadSizeHint(exact, maxDownloadBytes); got != exact {
		t.Fatalf("an existing size note was replaced: %v", got)
	}
	var size *media.SizeError
	if !errors.As(withDownloadSizeHint(exact, maxDownloadBytes), &size) ||
		size.Size != 300_000_000 || size.Cap != maxDocumentBytes || size.Minimum {
		t.Fatalf("exact size error = %+v, want 300000000 against %d, not minimum", size, maxDocumentBytes)
	}

	atLeast := sizeReject(media.AtLeast(maxDownloadBytes+1, maxDownloadBytes))
	if got := withDownloadSizeHint(atLeast, maxDownloadBytes); got != atLeast {
		t.Fatalf("a minimum size error was replaced: %v", got)
	}
	if !errors.As(withDownloadSizeHint(atLeast, maxDownloadBytes), &size) ||
		size.Size != maxDownloadBytes+1 || size.Cap != maxDownloadBytes || !size.Minimum {
		t.Fatalf("minimum size error = %+v, want at-least %d against %d", size, maxDownloadBytes+1, maxDownloadBytes)
	}
}

// TestSizeHintsCarryRealNumbers pins the lower-bound honesty: a capped read that
// never saw the total reports a minimum, not an exact size.
func TestSizeHintsCarryRealNumbers(t *testing.T) {
	err := sizeReject(media.AtLeast(maxDownloadBytes+1, maxDownloadBytes))
	if !errors.Is(err, download.ErrFileTooLarge) {
		t.Fatalf("err = %v, want ErrFileTooLarge kept as the cause", err)
	}
	var size *media.SizeError
	if !errors.As(err, &size) || !size.Minimum || size.Cap != maxDownloadBytes || size.Size != maxDownloadBytes+1 {
		t.Fatalf("err = %v, want a minimum size error at the 200 MB cap", err)
	}
	if !strings.Contains(size.Hint(), "kompres") || strings.Contains(size.Hint(), "200 MB") {
		t.Fatalf("hint = %q, want actionable recovery", size.Hint())
	}
}

// TestReadMediaFileOversizeCarriesNote proves the shared bounded read reports the
// real file size and the caller's limit.
func TestReadMediaFileOversizeCarriesNote(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.bin")
	if err := os.WriteFile(path, make([]byte, 2048), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := readMediaFile(path, 1024)
	if !errors.Is(err, download.ErrFileTooLarge) {
		t.Fatalf("err = %v, want ErrFileTooLarge", err)
	}
	var size *media.SizeError
	if !errors.As(err, &size) || size.Size != 2048 || size.Cap != 1024 || size.Minimum {
		t.Fatalf("err = %v, want exactly 2048 bytes over the 1024-byte limit", err)
	}
	if strings.Contains(size.Hint(), "KiB") || !strings.Contains(size.Hint(), "kompres") {
		t.Fatalf("hint = %q, want compression guidance", size.Hint())
	}
}

// TestProductionPlansStageToOneDocument pins the values runLocal hands the runner:
// a single-file job may stage one document-sized file, the bulk gallery lane
// stays at the buffered cap.
func TestProductionPlansStageToOneDocument(t *testing.T) {
	for name, plan := range map[string]downloadPlan{
		"video": planVideo, "m4a": planAudioM4A, "mp3": planAudioMP3Doc, "voice": planAudioVoice,
	} {
		if plan.maxBytes != media.MaxDocumentBytes {
			t.Errorf("%s plan maxBytes = %d, want the %d document ceiling", name, plan.maxBytes, media.MaxDocumentBytes)
		}
	}
	if planImage.maxBytes != media.MaxDownloadBytes {
		t.Errorf("gallery plan maxBytes = %d, want the %d buffered cap", planImage.maxBytes, media.MaxDownloadBytes)
	}
}

// TestDownloadRunnerReceivesDocumentCeiling proves the production CLI invocation itself
// carries the plan's cap, not just the struct field.
func TestDownloadRunnerReceivesDocumentCeiling(t *testing.T) {
	fake := withFakeExec(t)
	d := newDownloadDeps(t, &fakeMedia{})
	if err := d.downloadAndSend(context.Background(), "chat", "", "https://www.youtube.com/watch?v=abc", planForCommand("ytmp4")); err != nil {
		t.Fatalf("downloadAndSend: %v", err)
	}
	if got, want := argValue(fake.lastArgs(), "--max-filesize"), strconv.FormatInt(media.MaxDocumentBytes, 10); got != want {
		t.Fatalf("--max-filesize = %q, want %q", got, want)
	}
}

// TestProductionPlanStreamsAboveInlineDocument proves downloadAndSend (the real
// command plan) streams a >inline document through the adapter surface instead
// of buffering it in RAM.
func TestProductionPlanStreamsAboveInlineDocument(t *testing.T) {
	fake := withFakeExec(t)
	fake.size = int(media.MaxInlineBytes + 1)
	sink := &streamingDocMedia{routingMedia: &routingMedia{fakeMedia: &fakeMedia{}}}
	d := newDownloadDeps(t, sink)

	if err := d.downloadAndSend(context.Background(), "chat", "", "https://www.youtube.com/watch?v=abc", planForCommand("ytmp4")); err != nil {
		t.Fatalf("downloadAndSend: %v", err)
	}
	if len(sink.streams) != 1 || sink.streams[0].size != int64(fake.size) {
		t.Fatalf("streams = %+v, want one %d-byte document", sink.streams, fake.size)
	}
	if len(sink.docs) != 0 || len(sink.videos) != 0 {
		t.Fatalf("buffered/inline sends = %d docs / %d videos, want none", len(sink.docs), len(sink.videos))
	}
}
