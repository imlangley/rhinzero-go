// media_reader_test.go - offline tests for the streamed document prepare path:
// exact declared size, no big allocation, and the same typed leaf the buffered
// document path builds. The upload seam stands in for client.UploadReader.
package wa

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/media"
	"go.mau.fi/whatsmeow"
)

// fakeReaderUpload consumes the stream like EncryptStream does and reports the
// real length unless the test pins a different response.
type fakeReaderUpload struct {
	calls   int
	appInfo whatsmeow.MediaType
	data    []byte
	err     error
	resp    whatsmeow.UploadResponse
}

func (f *fakeReaderUpload) fn(_ context.Context, plaintext io.Reader, _ io.ReadWriteSeeker, appInfo whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	f.calls++
	f.appInfo = appInfo
	data, err := io.ReadAll(plaintext)
	f.data = data
	if err != nil {
		return whatsmeow.UploadResponse{}, err
	}
	if f.err != nil {
		return whatsmeow.UploadResponse{}, f.err
	}
	resp := f.resp
	if resp.FileLength == 0 {
		resp.FileLength = uint64(len(data))
	}
	return resp, nil
}

func TestPrepareDocumentReaderStreams(t *testing.T) {
	data := []byte("%PDF-1.7\nstreamed document fixture")
	quote := ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "Q1", Participant: "628111@s.whatsapp.net"}
	up := &fakeReaderUpload{resp: whatsmeow.UploadResponse{URL: "https://media.example/d", DirectPath: "/d"}}
	s := &Sender{uploadReader: up.fn}

	msg, err := s.PrepareDocumentReader(context.Background(), MediaSpec{
		Kind: MediaKindDocument, MimeType: "application/pdf", FileName: "big.pdf",
		Caption: "cap", Quote: &quote,
	}, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("PrepareDocumentReader: %v", err)
	}
	if up.calls != 1 || up.appInfo != whatsmeow.MediaDocument || !bytes.Equal(up.data, data) {
		t.Fatalf("upload calls=%d appInfo=%v dataEqual=%v, want one MediaDocument stream", up.calls, up.appInfo, bytes.Equal(up.data, data))
	}
	dm := msg.GetDocumentMessage()
	if dm == nil || dm.GetFileName() != "big.pdf" || dm.GetTitle() != "big.pdf" ||
		dm.GetMimetype() != "application/pdf" || dm.GetCaption() != "cap" ||
		dm.GetFileLength() != uint64(len(data)) || dm.GetContextInfo().GetStanzaID() != "Q1" {
		t.Fatalf("document = %+v", dm)
	}
}

func TestPrepareDocumentReaderRejectsSizeMismatch(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 32)
	cases := []struct {
		name string
		size int64
		want string
	}{
		{"short source", int64(len(data)) + 1, "shorter"},
		{"long source", int64(len(data)) - 1, "exceeds"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := &fakeReaderUpload{}
			s := &Sender{uploadReader: up.fn}
			msg, err := s.PrepareDocumentReader(context.Background(), MediaSpec{
				Kind: MediaKindDocument, FileName: "doc.bin",
			}, bytes.NewReader(data), tc.size)
			if err == nil || !errors.Is(err, errDocumentSizeMismatch) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if !strings.Contains(err.Error(), "32") || !strings.Contains(err.Error(), strconv.FormatInt(tc.size, 10)) {
				t.Fatalf("missing measured or declared size: %v", err)
			}
			if msg != nil || up.calls != 1 {
				t.Fatalf("msg = %v, uploads = %d; want no message after one failed stream", msg, up.calls)
			}
		})
	}
}

func TestPrepareDocumentReaderBounds(t *testing.T) {
	cases := []struct {
		name  string
		spec  MediaSpec
		src   io.Reader
		size  int64
		typed bool
	}{
		{"non-document kind", MediaSpec{Kind: MediaKindImage, FileName: "x"}, bytes.NewReader([]byte("x")), 1, false},
		{"empty size", MediaSpec{Kind: MediaKindDocument, FileName: "x"}, bytes.NewReader([]byte("x")), 0, false},
		{"over ceiling", MediaSpec{Kind: MediaKindDocument, FileName: "x"}, bytes.NewReader([]byte("x")), maxStreamDocumentBytes + 1, true},
		{"missing file name", MediaSpec{Kind: MediaKindDocument}, bytes.NewReader([]byte("x")), 1, false},
		{"nil source", MediaSpec{Kind: MediaKindDocument, FileName: "x"}, nil, 1, false},
		{"bad thumbnail", MediaSpec{Kind: MediaKindDocument, FileName: "x", JPEGThumbnail: []byte("not a jpeg")}, bytes.NewReader([]byte("x")), 1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := &fakeReaderUpload{}
			s := &Sender{uploadReader: up.fn}
			_, err := s.PrepareDocumentReader(context.Background(), tc.spec, tc.src, tc.size)
			if err == nil {
				t.Fatal("want a pre-upload error")
			}
			var size *media.SizeError
			if got := errors.As(err, &size); got != tc.typed {
				t.Fatalf("err = %v, typed TooLarge = %v, want %v", err, got, tc.typed)
			}
			if up.calls != 0 {
				t.Fatalf("upload ran %d times before rejecting", up.calls)
			}
		})
	}

	if _, err := (&Sender{}).PrepareDocumentReader(context.Background(),
		MediaSpec{Kind: MediaKindDocument, FileName: "x"}, bytes.NewReader([]byte("x")), 1); !errors.Is(err, whatsmeow.ErrNotConnected) {
		t.Fatalf("no client err = %v, want ErrNotConnected", err)
	}
}

// A stream that reports a different encrypted length than the declared size
// must not produce a leaf advertising bytes nobody sent.
func TestPrepareDocumentReaderRejectsUploadLengthMismatch(t *testing.T) {
	up := &fakeReaderUpload{resp: whatsmeow.UploadResponse{FileLength: 99}}
	s := &Sender{uploadReader: up.fn}
	if _, err := s.PrepareDocumentReader(context.Background(),
		MediaSpec{Kind: MediaKindDocument, FileName: "x"}, bytes.NewReader([]byte("x")), 1); err == nil {
		t.Fatal("mismatched upload length must fail")
	}
}
