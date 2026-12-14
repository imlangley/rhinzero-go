// media_reader_test.go — the bounded inbound fetch (capped temp file, exact
// read, lying metadata) and the streamed document send seam. No live socket and
// no large allocation: the cap is passed directly to the fetch.
package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/media"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// withMediaTempDir points the temp-file factory at a per-test directory and
// returns it, so cleanup is provable by an empty directory.
func withMediaTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	prev := mediaTempDir
	mediaTempDir = dir
	t.Cleanup(func() { mediaTempDir = prev })
	return dir
}

// copyResponse feeds one WA response body through the pinned copy shape:
// io.Copy(file, io.TeeReader(body, ...)). TeeReader has no WriteTo, so io.Copy
// takes the destination's ReadFrom exactly like download-to-file.go:209.
func copyResponse(f whatsmeow.File, body []byte) error {
	_, err := io.Copy(f, io.TeeReader(bytes.NewReader(body), io.Discard))
	return err
}

// TestDownloadMediaFileExactRead proves a streamed body is written through the
// capped file and read back byte-exact, and that the temp file is removed.
func TestDownloadMediaFileExactRead(t *testing.T) {
	dir := withMediaTempDir(t)
	w := &waAdapter{downloadToFile: func(_ context.Context, _ whatsmeow.DownloadableMessage, f whatsmeow.File) error {
		return copyResponse(f, []byte("abcdefgh"))
	}}
	data, err := w.fetchMedia(context.Background(), &waE2E.ImageMessage{}, 8)
	if err != nil {
		t.Fatalf("fetchMedia: %v", err)
	}
	if string(data) != "abcdefgh" {
		t.Fatalf("data = %q, want abcdefgh", data)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

// TestDownloadMediaFileLyingMetadata proves a body that streams past the cap is
// refused with the typed "at least" cause and never fully read into RAM.
func TestDownloadMediaFileLyingMetadata(t *testing.T) {
	withMediaTempDir(t)
	w := &waAdapter{downloadToFile: func(_ context.Context, _ whatsmeow.DownloadableMessage, f whatsmeow.File) error {
		return copyResponse(f, []byte("123456789")) // 9 bytes into an 8 byte cap
	}}
	_, err := w.fetchMedia(context.Background(), &waE2E.ImageMessage{}, 8)
	var tooLarge *media.SizeError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("err = %v, want a SizeError", err)
	}
	if tooLarge.Size != 9 || tooLarge.Cap != 8 || !tooLarge.Minimum {
		t.Fatalf("typed cause = %+v, want at least 9 bytes over the 8 byte cap", tooLarge)
	}
}

// TestDownloadMediaFileWireOverhead proves the wire cap allows the measured
// encryption overhead for an encrypted body, that the pinned io.Copy body path
// cannot bypass the cap through the promoted *os.File ReadFrom, and that the
// final file still obeys the plaintext limit.
func TestDownloadMediaFileWireOverhead(t *testing.T) {
	withMediaTempDir(t)
	encryptedLeaf := &waE2E.ImageMessage{
		MediaKey:      []byte("key"),
		FileSHA256:    []byte("plain-hash"),
		FileEncSHA256: []byte("enc-hash"),
	}
	const limit = 8

	// Exactly limit plaintext + overhead on the wire, then decrypted in place
	// down to the plaintext: accepted at the boundary.
	w := &waAdapter{downloadToFile: func(_ context.Context, _ whatsmeow.DownloadableMessage, f whatsmeow.File) error {
		wire := append(bytes.Repeat([]byte{'x'}, limit), bytes.Repeat([]byte{0}, encryptedWireOverhead)...)
		if err := copyResponse(f, wire); err != nil {
			return err
		}
		return f.Truncate(limit)
	}}
	data, err := w.fetchMedia(context.Background(), encryptedLeaf, limit)
	if err != nil {
		t.Fatalf("boundary fetch: %v", err)
	}
	if len(data) != limit {
		t.Fatalf("data = %d bytes, want the %d byte plaintext", len(data), limit)
	}

	// One wire byte past the allowance: the body copy must hit the capped Write.
	w.downloadToFile = func(_ context.Context, _ whatsmeow.DownloadableMessage, f whatsmeow.File) error {
		return copyResponse(f, bytes.Repeat([]byte{'x'}, limit+encryptedWireOverhead+1))
	}
	_, err = w.fetchMedia(context.Background(), encryptedLeaf, limit)
	var tooLarge *media.SizeError
	if !errors.As(err, &tooLarge) || tooLarge.Cap != limit || !tooLarge.Minimum {
		t.Fatalf("err = %v, want the wire cap rejection", err)
	}
}

// TestDownloadMediaFilePlaintextBoundary proves a body that stays inside the
// wire allowance but ends up larger than the plaintext limit is refused on the
// final file size.
func TestDownloadMediaFilePlaintextBoundary(t *testing.T) {
	withMediaTempDir(t)
	encryptedLeaf := &waE2E.ImageMessage{
		MediaKey:      []byte("key"),
		FileSHA256:    []byte("plain-hash"),
		FileEncSHA256: []byte("enc-hash"),
	}
	w := &waAdapter{downloadToFile: func(_ context.Context, _ whatsmeow.DownloadableMessage, f whatsmeow.File) error {
		return copyResponse(f, bytes.Repeat([]byte{'x'}, 9))
	}}
	_, err := w.fetchMedia(context.Background(), encryptedLeaf, 8)
	var tooLarge *media.SizeError
	if !errors.As(err, &tooLarge) || tooLarge.Size != 9 || tooLarge.Cap != 8 || tooLarge.Minimum {
		t.Fatalf("err = %v, want the exact 9 bytes over the 8 byte plaintext cap", err)
	}
}

// TestDownloadMediaFileHostSwitchShorterUnencrypted proves an unencrypted body
// that is refetched (a host switch, which does not rewind first) cannot keep the
// failed response's tail.
func TestDownloadMediaFileHostSwitchShorterUnencrypted(t *testing.T) {
	withMediaTempDir(t)
	responses := [][]byte{[]byte("abcd"), []byte("xy")}
	w := &waAdapter{downloadToFile: func(_ context.Context, _ whatsmeow.DownloadableMessage, f whatsmeow.File) error {
		for _, body := range responses {
			if err := copyResponse(f, body); err != nil {
				return err
			}
		}
		return nil
	}}
	data, err := w.fetchMedia(context.Background(), &waE2E.ImageMessage{}, 16)
	if err != nil {
		t.Fatalf("fetchMedia: %v", err)
	}
	if string(data) != "xy" {
		t.Fatalf("data = %q, want the last response without a stale tail", data)
	}
}

// TestDownloadMediaFileHashSeekKeepsData proves the hash-phase Seek(0) after the
// body copy does not truncate the downloaded data.
func TestDownloadMediaFileHashSeekKeepsData(t *testing.T) {
	withMediaTempDir(t)
	leaf := &waE2E.ImageMessage{
		FileSHA256: []byte("plain-hash"), // unencrypted: hashed from the file
	}
	w := &waAdapter{downloadToFile: func(_ context.Context, _ whatsmeow.DownloadableMessage, f whatsmeow.File) error {
		if err := copyResponse(f, []byte("abcd")); err != nil {
			return err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil { // pinned :142
			return err
		}
		got := make([]byte, 4)
		if _, err := io.ReadFull(f, got); err != nil {
			return err
		}
		if string(got) != "abcd" {
			return errors.New("hash read saw truncated data")
		}
		return nil
	}}
	data, err := w.fetchMedia(context.Background(), leaf, 16)
	if err != nil {
		t.Fatalf("fetchMedia: %v", err)
	}
	if string(data) != "abcd" {
		t.Fatalf("data = %q, want the hashed body intact", data)
	}
}

// TestDownloadMediaFileRetryTail covers the seam that rewinds and writes again
// (a retry through Write instead of a new response): the lazy reset drops the
// failed attempt's tail.
func TestDownloadMediaFileRetryTail(t *testing.T) {
	withMediaTempDir(t)
	leaf := &waE2E.ImageMessage{
		MediaKey:      []byte("key"),
		FileSHA256:    []byte("plain-hash"),
		FileEncSHA256: []byte("enc-hash"),
	}
	w := &waAdapter{downloadToFile: func(_ context.Context, _ whatsmeow.DownloadableMessage, f whatsmeow.File) error {
		if _, err := f.Write([]byte("abcd")); err != nil {
			return err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		_, err := f.Write([]byte("xy"))
		return err
	}}
	data, err := w.fetchMedia(context.Background(), leaf, 16)
	if err != nil {
		t.Fatalf("fetchMedia: %v", err)
	}
	if string(data) != "xy" {
		t.Fatalf("data = %q, want the retried 2 bytes without the stale tail", data)
	}
}

// TestDownloadMediaFileCancelled proves a canceled turn never hands bytes back.
func TestDownloadMediaFileCancelled(t *testing.T) {
	withMediaTempDir(t)
	w := &waAdapter{downloadToFile: func(ctx context.Context, _ whatsmeow.DownloadableMessage, _ whatsmeow.File) error {
		return ctx.Err()
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := w.fetchMedia(ctx, &waE2E.ImageMessage{}, 8); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// TestDocumentReaderValidatesBeforeUpload proves the reader path refuses bad
// sizes and an internal stage before the prepare/upload seam runs.
func TestDocumentReaderValidatesBeforeUpload(t *testing.T) {
	ctx := context.Background()
	chat := "120363021212121212@g.us"
	called := false
	w := &waAdapter{prepareDocumentReader: func(context.Context, wapkg.MediaSpec, io.Reader, int64) (*waE2E.Message, error) {
		called = true
		return nil, nil
	}}

	if err := w.SendDocumentReader(ctx, chat, "", "a.pdf", "application/pdf", "", nil, 10); err == nil {
		t.Fatal("nil reader accepted")
	}
	if err := w.SendDocumentReader(ctx, chat, "", "a.pdf", "application/pdf", "", strings.NewReader("x"), 0); err == nil {
		t.Fatal("zero size accepted")
	}
	oversize := int64(media.MaxDocumentBytes) + 1
	err := w.SendDocumentReader(ctx, chat, "", "a.pdf", "application/pdf", "", strings.NewReader("x"), oversize)
	var tooLarge *media.SizeError
	if !errors.As(err, &tooLarge) || tooLarge.Cap != int64(media.MaxDocumentBytes) {
		t.Fatalf("err = %v, want the document cap rejection", err)
	}
	if err := w.SendDocumentReader(ai.WithInternalStage(ctx), chat, "", "a.pdf", "application/pdf", "", strings.NewReader("x"), 10); err == nil {
		t.Fatal("internal stage accepted a streamed document")
	}
	if called {
		t.Fatal("invalid input reached the prepare/upload seam")
	}
}

// TestDocumentReaderStreamsAndSends proves a valid stream reaches the prepare
// seam with the document spec and is sent once with the caller's caption/quote.
func TestDocumentReaderStreamsAndSends(t *testing.T) {
	chat := "120363021212121212@g.us"
	var gotSpec wapkg.MediaSpec
	var gotSize int64
	var gotBytes []byte
	sent := 0
	w := &waAdapter{
		prepareDocumentReader: func(_ context.Context, spec wapkg.MediaSpec, src io.Reader, size int64) (*waE2E.Message, error) {
			gotSpec, gotSize = spec, size
			gotBytes, _ = io.ReadAll(src)
			return &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{Mimetype: proto.String(spec.MimeType)}}, nil
		},
		sendProto: func(_ context.Context, _ types.JID, _ *waE2E.Message, _ *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
			sent++
			return wapkg.SendResult{ID: "ACK1"}, nil
		},
	}
	if err := w.SendDocumentReader(context.Background(), chat, "", "song.mp3", "audio/mpeg", "cap", bytes.NewReader([]byte("ID3data")), 7); err != nil {
		t.Fatalf("SendDocumentReader: %v", err)
	}
	if gotSpec.Kind != wapkg.MediaKindDocument || gotSpec.FileName != "song.mp3" || gotSpec.MimeType != "audio/mpeg" || gotSpec.Caption != "cap" {
		t.Fatalf("spec = %+v, want a document song.mp3 audio/mpeg with caption", gotSpec)
	}
	if gotSize != 7 || string(gotBytes) != "ID3data" {
		t.Fatalf("size = %d bytes = %q, want the declared 7 and the streamed bytes", gotSize, gotBytes)
	}
	if sent != 1 {
		t.Fatalf("send calls = %d, want exactly 1", sent)
	}
}

// TestDocumentReaderNoFallbackAfterAmbiguous proves an ambiguous send is
// reported as-is and never retried as another kind.
func TestDocumentReaderNoFallbackAfterAmbiguous(t *testing.T) {
	sent := 0
	w := &waAdapter{
		prepareDocumentReader: func(context.Context, wapkg.MediaSpec, io.Reader, int64) (*waE2E.Message, error) {
			return &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{}}, nil
		},
		sendProto: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
			sent++
			return wapkg.SendResult{}, &wapkg.SendAmbiguousError{Err: errors.New("timeout")}
		},
	}
	err := w.SendDocumentReader(context.Background(), "120363021212121212@g.us", "", "a.pdf", "application/pdf", "", strings.NewReader("x"), 1)
	if !wapkg.IsSendAmbiguous(err) {
		t.Fatalf("err = %v, want the ambiguous send cause preserved", err)
	}
	if sent != 1 {
		t.Fatalf("send calls = %d, want exactly 1 (no replay)", sent)
	}
}
