package wa

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
)

// whatsmeow's media client has no deadline of its own, so every upload must
// carry one sized to its payload.
func TestUploadsCarryADeadline(t *testing.T) {
	var got time.Duration
	left := func(ctx context.Context) time.Duration {
		d, ok := ctx.Deadline()
		if !ok {
			t.Fatal("upload has no deadline")
		}
		return time.Until(d)
	}
	s := &Sender{
		upload: func(ctx context.Context, data []byte, _ whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
			got = left(ctx)
			return whatsmeow.UploadResponse{FileLength: uint64(len(data))}, nil
		},
		uploadReader: func(ctx context.Context, r io.Reader, _ io.ReadWriteSeeker, _ whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
			got = left(ctx)
			n, err := io.Copy(io.Discard, r)
			return whatsmeow.UploadResponse{FileLength: uint64(n)}, err
		},
	}
	doc := MediaSpec{Kind: MediaKindDocument, FileName: "a.txt", MimeType: "text/plain", Data: []byte("halo")}
	if _, err := s.PrepareMedia(context.Background(), doc); err != nil || got <= 0 || got > time.Minute {
		t.Fatalf("buffered upload: deadline %v err %v, want up to a minute", got, err)
	}
	got = 0
	if _, err := s.PrepareDocumentReader(context.Background(), doc, strings.NewReader("halo"), 4); err != nil || got <= 0 || got > time.Minute {
		t.Fatalf("streamed upload: deadline %v err %v, want up to a minute", got, err)
	}
	if small, big := uploadTimeout(1<<20), uploadTimeout(200_000_000); big <= small || big > 10*time.Minute {
		t.Fatalf("200 MB upload may take %v (1 MiB: %v)", big, small)
	}
}
