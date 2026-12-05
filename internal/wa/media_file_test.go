package wa

import (
	"context"
	"io"
	"os"
	"path/filepath"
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
