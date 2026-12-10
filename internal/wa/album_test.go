package wa

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"testing"

	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func albumTestPNG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			img.Set(x, y, c)
		}
	}
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// A minimal ftyp box is enough for the mediaMime sniff; no decoder accepts it,
// and SendAlbum only builds a video leaf from already-verified bytes.
var albumTestMP4 = []byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'm', 'p', '4', '2', 0, 0, 0, 0, 'm', 'p', '4', '2', 'i', 's', 'o', 'm'}

func albumTestSender(t *testing.T, failChild int, events *[]string) (*Sender, error) {
	t.Helper()
	uploadN := 0
	s := &Sender{
		upload: func(_ context.Context, _ []byte, appInfo whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
			uploadN++
			*events = append(*events, fmt.Sprintf("upload:%d:%s", uploadN, appInfo))
			return whatsmeow.UploadResponse{
				URL:           fmt.Sprintf("https://mm/%d", uploadN),
				MediaKey:      []byte{byte(uploadN)},
				FileEncSHA256: []byte{byte(uploadN + 16)},
				FileSHA256:    []byte{byte(uploadN + 32)},
				FileLength:    42,
			}, nil
		},
	}
	sentinel := errors.New("child send failed")
	s.send = func(ctx context.Context, _ types.JID, msg *waE2E.Message, _ *whatsmeow.SendRequestExtra) (SendResult, error) {
		switch {
		case msg.GetAlbumMessage() != nil:
			*events = append(*events, "parent")
			return SendResult{ID: "PARENT-1"}, nil
		case msg.GetImageMessage() != nil || msg.GetVideoMessage() != nil:
			assoc := msg.GetMessageContextInfo().GetMessageAssociation()
			if assoc == nil {
				return SendResult{}, errors.New("child missing association")
			}
			idx := int(assoc.GetMessageIndex())
			*events = append(*events, fmt.Sprintf("child:%d", idx))
			if idx == failChild {
				return SendResult{}, sentinel
			}
			return SendResult{ID: types.MessageID(fmt.Sprintf("CHILD-%d", idx))}, nil
		default:
			return SendResult{}, errors.New("unexpected album stanza")
		}
	}
	return s, sentinel
}

func TestSendAlbumParentCountsAssociationAndOrder(t *testing.T) {
	to := types.NewJID("120363021212121212", types.GroupServer)
	img1 := albumTestPNG(t, color.RGBA{R: 255, A: 255})
	img2 := albumTestPNG(t, color.RGBA{G: 255, A: 255})
	mp4 := append([]byte(nil), albumTestMP4...)
	sources := []AlbumSource{
		func(context.Context) (MediaSpec, error) {
			return MediaSpec{Kind: MediaKindImage, MimeType: "image/png", Data: img1}, nil
		},
		func(context.Context) (MediaSpec, error) {
			return MediaSpec{Kind: MediaKindImage, MimeType: "image/png", Data: img2}, nil
		},
		func(context.Context) (MediaSpec, error) {
			return MediaSpec{Kind: MediaKindVideo, MimeType: "video/mp4", Data: mp4, JPEGThumbnail: jpegThumbnailFixture(t)}, nil
		},
	}
	var events []string
	s, _ := albumTestSender(t, -1, &events)
	var sent []*waE2E.Message
	inner := s.send
	s.send = func(ctx context.Context, to types.JID, msg *waE2E.Message, extra *whatsmeow.SendRequestExtra) (SendResult, error) {
		sent = append(sent, proto.Clone(msg).(*waE2E.Message))
		return inner(ctx, to, msg, extra)
	}

	result, err := s.SendAlbum(context.Background(), to, sources)
	if err != nil {
		t.Fatalf("SendAlbum: %v", err)
	}
	if !result.SendAttempted || result.ParentID != "PARENT-1" || result.Sent != 3 || len(result.IDs) != 3 {
		t.Fatalf("result = %+v, want attempted parent + 3 children", result)
	}
	wantEvents := []string{
		"upload:1:WhatsApp Image Keys", "upload:2:WhatsApp Image Keys", "upload:3:WhatsApp Video Keys",
		"parent", "child:0", "child:1", "child:2",
	}
	if fmt.Sprint(events) != fmt.Sprint(wantEvents) {
		t.Fatalf("events = %v, want %v", events, wantEvents)
	}

	parent := sent[0].GetAlbumMessage()
	if parent.GetExpectedImageCount() != 2 || parent.GetExpectedVideoCount() != 1 {
		t.Fatalf("parent counts = %d images/%d videos, want 2/1", parent.GetExpectedImageCount(), parent.GetExpectedVideoCount())
	}
	secrets := make(map[string]bool)
	for i, msg := range sent[1:] {
		info := msg.GetMessageContextInfo()
		if info == nil || len(info.GetMessageSecret()) != albumMessageSecretBytes {
			t.Fatalf("child %d secret = %x, want 32 bytes", i, info.GetMessageSecret())
		}
		secret := string(info.GetMessageSecret())
		if secrets[secret] {
			t.Fatalf("child %d reused message secret", i)
		}
		secrets[secret] = true
		assoc := info.GetMessageAssociation()
		if assoc == nil || assoc.GetAssociationType() != waE2E.MessageAssociation_MEDIA_ALBUM {
			t.Fatalf("child %d association = %+v, want MEDIA_ALBUM", i, assoc)
		}
		if assoc.GetMessageIndex() != int32(i) {
			t.Errorf("child %d messageIndex = %d", i, assoc.GetMessageIndex())
		}
		key := assoc.GetParentMessageKey()
		if key == nil || !key.GetFromMe() || key.GetID() != "PARENT-1" || key.GetRemoteJID() != to.String() {
			t.Fatalf("child %d parent key = %+v", i, key)
		}
		var mediaKey []byte
		var url string
		if im := msg.GetImageMessage(); im != nil {
			mediaKey, url = im.GetMediaKey(), im.GetURL()
		} else if vm := msg.GetVideoMessage(); vm != nil {
			mediaKey, url = vm.GetMediaKey(), vm.GetURL()
		} else {
			t.Fatalf("child %d has no image/video leaf", i)
		}
		if want := []byte{byte(i + 1)}; !bytes.Equal(mediaKey, want) {
			t.Errorf("child %d media key = %x, want %x", i, mediaKey, want)
		}
		if want := fmt.Sprintf("https://mm/%d", i+1); url != want {
			t.Errorf("child %d url = %q, want %q", i, url, want)
		}
	}
}

func TestSendAlbumPrepareFailureIsPreSend(t *testing.T) {
	var events []string
	s, _ := albumTestSender(t, -1, &events)
	boom := errors.New("upload failed")
	sources := []AlbumSource{
		func(context.Context) (MediaSpec, error) {
			return MediaSpec{Kind: MediaKindImage, Data: albumTestPNG(t, color.RGBA{A: 255})}, nil
		},
		func(context.Context) (MediaSpec, error) { return MediaSpec{}, boom },
	}
	result, err := s.SendAlbum(context.Background(), types.NewJID("120363021212121212", types.GroupServer), sources)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want upload cause", err)
	}
	if result.SendAttempted || result.ParentID != "" || result.Sent != 0 {
		t.Fatalf("result = %+v, want no send attempt and no sent stanzas", result)
	}
	for _, event := range events {
		if event == "parent" || len(event) >= 6 && event[:6] == "child:" {
			t.Fatalf("pre-send failure emitted stanza %q", event)
		}
	}
}

func TestSendAlbumUploadFailureIsPreSend(t *testing.T) {
	var events []string
	boom := errors.New("upload failed")
	s := &Sender{
		upload: func(context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
			return whatsmeow.UploadResponse{}, boom
		},
		send: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (SendResult, error) {
			events = append(events, "stanza")
			return SendResult{}, errors.New("unexpected stanza")
		},
	}
	sources := []AlbumSource{
		func(context.Context) (MediaSpec, error) {
			return MediaSpec{Kind: MediaKindImage, Data: albumTestPNG(t, color.RGBA{A: 255})}, nil
		},
		func(context.Context) (MediaSpec, error) {
			return MediaSpec{Kind: MediaKindImage, Data: albumTestPNG(t, color.RGBA{B: 255})}, nil
		},
	}
	result, err := s.SendAlbum(context.Background(), types.NewJID("120363021212121212", types.GroupServer), sources)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want upload cause", err)
	}
	if result.SendAttempted || result.ParentID != "" || result.Sent != 0 {
		t.Fatalf("result = %+v, want pre-send failure", result)
	}
	if len(events) != 0 {
		t.Fatalf("events = %v, want no stanza", events)
	}
}

func TestSendAlbumParentTimeoutIsAttemptedNotPreSend(t *testing.T) {
	var events []string
	timeout := errors.New("parent ack timeout")
	s := &Sender{
		upload: func(context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
			return whatsmeow.UploadResponse{URL: "https://mm", MediaKey: []byte{1}, FileLength: 1}, nil
		},
	}
	s.send = func(_ context.Context, _ types.JID, msg *waE2E.Message, _ *whatsmeow.SendRequestExtra) (SendResult, error) {
		if msg.GetAlbumMessage() != nil {
			events = append(events, "parent")
			return SendResult{}, timeout
		}
		events = append(events, "child")
		return SendResult{ID: "CHILD"}, nil
	}
	sources := []AlbumSource{
		func(context.Context) (MediaSpec, error) {
			return MediaSpec{Kind: MediaKindImage, Data: albumTestPNG(t, color.RGBA{A: 255})}, nil
		},
		func(context.Context) (MediaSpec, error) {
			return MediaSpec{Kind: MediaKindImage, Data: albumTestPNG(t, color.RGBA{B: 255})}, nil
		},
	}
	result, err := s.SendAlbum(context.Background(), types.NewJID("120363021212121212", types.GroupServer), sources)
	if !errors.Is(err, timeout) {
		t.Fatalf("err = %v, want parent cause", err)
	}
	if !result.SendAttempted || result.ParentID != "" || result.Sent != 0 || len(result.IDs) != 0 {
		t.Fatalf("result = %+v, want attempted parent with no ack", result)
	}
	if fmt.Sprint(events) != fmt.Sprint([]string{"parent"}) {
		t.Fatalf("events = %v, want parent only", events)
	}
}

func TestSendAlbumFailureAfterParentKeepsPartialResult(t *testing.T) {
	var events []string
	s, sentinel := albumTestSender(t, 1, &events)
	sources := []AlbumSource{
		func(context.Context) (MediaSpec, error) {
			return MediaSpec{Kind: MediaKindImage, Data: albumTestPNG(t, color.RGBA{A: 255})}, nil
		},
		func(context.Context) (MediaSpec, error) {
			return MediaSpec{Kind: MediaKindImage, Data: albumTestPNG(t, color.RGBA{A: 255})}, nil
		},
	}
	result, err := s.SendAlbum(context.Background(), types.NewJID("120363021212121212", types.GroupServer), sources)
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want child cause", err)
	}
	if !result.SendAttempted || result.ParentID != "PARENT-1" || result.Sent != 1 {
		t.Fatalf("result = %+v, want attempted parent + one child", result)
	}
	if fmt.Sprint(events) != fmt.Sprint([]string{"upload:1:WhatsApp Image Keys", "upload:2:WhatsApp Image Keys", "parent", "child:0", "child:1"}) {
		t.Fatalf("events = %v, want no replay after failed child", events)
	}
}

func TestSendAlbumCancellationAfterParentKeepsPartialResult(t *testing.T) {
	var events []string
	// cancelAfterParent needs the caller's cancel function, set up explicitly.
	uploadN := 0
	s := &Sender{
		upload: func(context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
			uploadN++
			return whatsmeow.UploadResponse{URL: "https://mm", MediaKey: []byte{1}, FileLength: 1}, nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.send = func(ctx context.Context, _ types.JID, msg *waE2E.Message, _ *whatsmeow.SendRequestExtra) (SendResult, error) {
		if msg.GetAlbumMessage() != nil {
			events = append(events, "parent")
			cancel()
			return SendResult{ID: "PARENT-1"}, nil
		}
		events = append(events, "child")
		return SendResult{ID: "CHILD"}, nil
	}
	sources := []AlbumSource{
		func(context.Context) (MediaSpec, error) {
			return MediaSpec{Kind: MediaKindImage, Data: albumTestPNG(t, color.RGBA{A: 255})}, nil
		},
		func(context.Context) (MediaSpec, error) {
			return MediaSpec{Kind: MediaKindImage, Data: albumTestPNG(t, color.RGBA{A: 255})}, nil
		},
	}
	result, err := s.SendAlbum(ctx, types.NewJID("120363021212121212", types.GroupServer), sources)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if !result.SendAttempted || result.ParentID != "PARENT-1" || result.Sent != 0 {
		t.Fatalf("result = %+v, want attempted parent only", result)
	}
	if fmt.Sprint(events) != fmt.Sprint([]string{"parent"}) {
		t.Fatalf("events = %v, want no child send after cancel", events)
	}
}

func TestSendAlbumRejectsSingletonBeforeAnySend(t *testing.T) {
	var events []string
	s, _ := albumTestSender(t, -1, &events)
	result, err := s.SendAlbum(context.Background(), types.NewJID("120363021212121212", types.GroupServer), []AlbumSource{
		func(context.Context) (MediaSpec, error) {
			return MediaSpec{Kind: MediaKindImage, Data: albumTestPNG(t, color.RGBA{A: 255})}, nil
		},
	})
	if err == nil || result.SendAttempted || result.ParentID != "" || result.Sent != 0 {
		t.Fatalf("singleton album = %+v, %v; want rejection with no send", result, err)
	}
	if len(events) != 0 {
		t.Fatalf("events = %v, want none", events)
	}
}
