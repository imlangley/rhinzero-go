package wa

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow"
)

// TestPrepareMediaFileStreams proves a FilePath video is streamed through the
// reader seam, keeps Data empty, and lands FileLength/sidecar on the proto.
func TestPrepareMediaFileStreams(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large.mp4")
	// Minimal ftyp + payload; the uploader only needs a real file.
	data := append([]byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"), make([]byte, 1024)...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var readBytes int64
	s := &Sender{uploadReader: func(_ context.Context, r io.Reader, _ io.ReadWriteSeeker, _ whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
		n, err := io.Copy(io.Discard, r)
		readBytes = n
		return whatsmeow.UploadResponse{
			URL: "https://media.example/v", FileLength: uint64(n),
			StreamingSidecar: []byte("sidecar"),
		}, err
	}}
	msg, err := s.PrepareMedia(context.Background(), MediaSpec{
		Kind: MediaKindVideo, FilePath: path, Caption: "cap",
	})
	if err != nil {
		t.Fatal(err)
	}
	vm := msg.GetVideoMessage()
	if vm == nil {
		t.Fatal("no VideoMessage")
	}
	if readBytes != int64(len(data)) || vm.GetFileLength() != uint64(len(data)) {
		t.Fatalf("read=%d FileLength=%d, want %d", readBytes, vm.GetFileLength(), len(data))
	}
	if string(vm.GetStreamingSidecar()) != "sidecar" || vm.GetCaption() != "cap" || vm.GetMimetype() != "video/mp4" {
		t.Fatalf("proto = %+v", vm)
	}
}

func TestPrepareMediaFileRejectsNonVideo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audio.m4a")
	if err := os.WriteFile(path, []byte("\x00\x00\x00\x18ftypM4A \x00\x00\x00\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Sender{uploadReader: func(context.Context, io.Reader, io.ReadWriteSeeker, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
		t.Fatal("upload called for a rejected spec")
		return whatsmeow.UploadResponse{}, nil
	}}
	if _, err := s.PrepareMedia(context.Background(), MediaSpec{Kind: MediaKindAudio, FilePath: path}); err == nil {
		t.Fatal("audio file streaming was accepted")
	}
}

// TestValidateMediaFileVideoBoundary pins the historic streamed-video cap with
// sparse files (header + truncate): the exact cap is accepted, one byte over is
// rejected, and the payload must still be MP4. No large buffer is allocated.
func TestValidateMediaFileVideoBoundary(t *testing.T) {
	dir := t.TempDir()
	mp4 := []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom")
	sized := func(name string, head []byte, size int64) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, head, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, size); err != nil {
			t.Fatal(err)
		}
		return path
	}
	atCap := sized("at.mp4", mp4, maxStreamMediaBytes)
	if spec, err := validateMedia(MediaSpec{Kind: MediaKindVideo, FilePath: atCap}); err != nil || spec.FileSize != maxStreamMediaBytes {
		t.Fatalf("video at cap: spec=%+v err=%v", spec, err)
	}
	over := sized("over.mp4", mp4, maxStreamMediaBytes+1)
	if _, err := validateMedia(MediaSpec{Kind: MediaKindVideo, FilePath: over}); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("video over cap err = %v, want exceeds", err)
	}
	notMP4 := sized("bad.mp4", []byte("not-an-mp4-container"), 64)
	if _, err := validateMedia(MediaSpec{Kind: MediaKindVideo, FilePath: notMP4}); err == nil || !strings.Contains(err.Error(), "MP4") {
		t.Fatalf("non-MP4 video err = %v, want MP4", err)
	}
}

// TestPrepareMediaDocumentRAMUpload pins the RAM document path: the full []byte
// goes through the in-memory upload seam as MediaDocument, and the same
// filename/MIME/caption/quote land on the DocumentMessage (no file streaming).
func TestPrepareMediaDocumentRAMUpload(t *testing.T) {
	data := []byte("%PDF-1.4\nsmall fixture")
	up := &fakeUpload{resp: whatsmeow.UploadResponse{URL: "https://media.example/d", DirectPath: "/d", FileLength: uint64(len(data))}}
	quote := ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "Q1", Participant: "628111@s.whatsapp.net"}
	msg, err := prepareMedia(context.Background(), MediaSpec{
		Kind: MediaKindDocument, Data: data, FileName: "doc.pdf",
		MimeType: "application/pdf", Caption: "cap", Quote: &quote,
	}, up.fn)
	if err != nil {
		t.Fatal(err)
	}
	if up.calls != 1 || up.appInfo != whatsmeow.MediaDocument || !bytes.Equal(up.data, data) {
		t.Fatalf("upload calls=%d appInfo=%v dataEqual=%v, want RAM MediaDocument", up.calls, up.appInfo, bytes.Equal(up.data, data))
	}
	dm := msg.GetDocumentMessage()
	if dm == nil || dm.GetFileName() != "doc.pdf" || dm.GetTitle() != "doc.pdf" ||
		dm.GetMimetype() != "application/pdf" || dm.GetCaption() != "cap" ||
		dm.GetFileLength() != uint64(len(data)) || dm.GetContextInfo().GetStanzaID() != "Q1" {
		t.Fatalf("document = %+v", dm)
	}
}

// TestPrepareMediaPNGPassthrough proves transport never re-encodes: PNG bytes
// reach the in-memory upload unchanged and the leaf keeps image/png.
func TestPrepareMediaPNGPassthrough(t *testing.T) {
	data := pngFixture(t)
	up := &fakeUpload{resp: whatsmeow.UploadResponse{URL: "https://media.example/i", FileLength: uint64(len(data))}}
	msg, err := prepareMedia(context.Background(), MediaSpec{Kind: MediaKindImage, Data: data, MimeType: "image/png"}, up.fn)
	if err != nil {
		t.Fatal(err)
	}
	if up.appInfo != whatsmeow.MediaImage || !bytes.Equal(up.data, data) {
		t.Fatalf("appInfo=%v bytesChanged=%v, want MediaImage with untouched PNG", up.appInfo, !bytes.Equal(up.data, data))
	}
	if got := msg.GetImageMessage().GetMimetype(); got != "image/png" {
		t.Fatalf("image mime = %q, want image/png", got)
	}
}

// TestValidateMediaRejectsOversizeInlineImageAudio proves the shared 16 MiB
// image/audio cap applies before any sniff/decode work.
func TestValidateMediaRejectsOversizeInlineImageAudio(t *testing.T) {
	oversize := make([]byte, maxInlineImageAudioBytes+1)
	for _, kind := range []MediaKind{MediaKindImage, MediaKindAudio} {
		if _, err := validateMedia(MediaSpec{Kind: kind, Data: oversize}); err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("%s oversize err = %v, want exceeds", kind, err)
		}
	}
}
