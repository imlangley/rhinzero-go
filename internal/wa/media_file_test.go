package wa

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow"
)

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
