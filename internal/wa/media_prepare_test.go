// media_prepare_test.go - focused, offline tests for the PrepareMedia extraction
// in send.go: the pure prepareMedia helper (upload seam injected) must build the
// same typed leaf buildMediaMessage does, preserve the cause on upload failure,
// and refuse an unknown kind BEFORE calling the upload. No client, no socket.
package wa

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"testing"

	"go.mau.fi/whatsmeow"
)

func pngFixture(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// fakeUpload records the appInfo it received and returns a fixed response or a
// sentinel error.
type fakeUpload struct {
	calls   int
	appInfo whatsmeow.MediaType
	data    []byte
	err     error
	resp    whatsmeow.UploadResponse
}

func (f *fakeUpload) fn(_ context.Context, plaintext []byte, appInfo whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	f.calls++
	f.appInfo = appInfo
	f.data = plaintext
	if f.err != nil {
		return whatsmeow.UploadResponse{}, f.err
	}
	return f.resp, nil
}

func TestPrepareMediaBuildsLeafAndUploads(t *testing.T) {
	up := &fakeUpload{resp: whatsmeow.UploadResponse{URL: "https://mm", DirectPath: "/p", FileLength: 7}}
	msg, err := prepareMedia(context.Background(), MediaSpec{
		Kind: MediaKindImage, Data: pngFixture(t), MimeType: "image/png", Caption: "cap",
	}, up.fn)
	if err != nil {
		t.Fatalf("prepareMedia: %v", err)
	}
	if up.calls != 1 || up.appInfo != whatsmeow.MediaImage {
		t.Fatalf("upload calls=%d appInfo=%v, want 1/MediaImage", up.calls, up.appInfo)
	}
	img := msg.GetImageMessage()
	if img == nil {
		t.Fatal("no ImageMessage built")
	}
	if img.GetURL() != "https://mm" || img.GetCaption() != "cap" || img.GetMimetype() != "image/png" {
		t.Fatalf("leaf fields wrong: %+v", img)
	}
}

func TestPrepareMediaUnknownKindSkipsUpload(t *testing.T) {
	up := &fakeUpload{}
	_, err := prepareMedia(context.Background(), MediaSpec{Kind: "bogus", Data: []byte("x")}, up.fn)
	if err == nil {
		t.Fatal("unknown kind must error")
	}
	if up.calls != 0 {
		t.Fatalf("upload called %d times for an unknown kind, want 0", up.calls)
	}
}

func TestPrepareMediaUploadFailurePreservesCause(t *testing.T) {
	sentinel := errors.New("network down")
	up := &fakeUpload{err: sentinel}
	// The ftyp-only fixture has no decodable frame, so supply the preview the
	// unrelated upload-failure assertion is not meant to exercise.
	thumb := jpegThumbnailFixture(t)
	_, err := prepareMedia(context.Background(), MediaSpec{
		Kind: MediaKindVideo, Data: []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"), JPEGThumbnail: thumb,
	}, up.fn)
	if !errors.Is(err, sentinel) {
		t.Fatalf("upload cause lost: %v", err)
	}
}

// PrepareMedia with no bound client returns the provably pre-send
// ErrNotConnected (the retry signal source).
func TestPrepareMediaNoClientIsNotConnected(t *testing.T) {
	s := &Sender{}
	if _, err := s.PrepareMedia(context.Background(), MediaSpec{Kind: MediaKindImage, Data: []byte("x")}); !errors.Is(err, whatsmeow.ErrNotConnected) {
		t.Fatalf("want ErrNotConnected with no client, got %v", err)
	}
}
