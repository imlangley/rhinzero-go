// group_status_transport_test.go - focused, offline tests for the group-status
// V2 envelope assembly. Every test injects the groupStatusSeams, so no socket,
// no upload and no send ever happen: the exact proto shape, the pre-upload
// validation, the secret length and the retry classification are all proven on
// bytes.
//
// These tests prove SOURCE/PROTO assembly only. The pinned whatsmeow classifies
// the stanza generically (no is_group_status), so no device render is claimed
// and no test here asserts one.
package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/media"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

const statusGroupJID = "120363021212121212@g.us"

// fakeSeams builds the injected operations with capture, so a test can assert on
// what was prepared/sent and short-circuit upload/send without a client.
type statusCapture struct {
	prepared   []commands.GroupStatusSpec
	sent       []*waE2E.Message
	sentTo     types.JID
	prepareErr error
	sendErr    error
	sendID     string
	preview    func(context.Context, string) *groupStatusPreview
	lookupIP   func(context.Context, string) ([]net.IP, error)
}

func (c *statusCapture) seams(prepareLeaf *waE2E.Message) groupStatusSeams {
	return groupStatusSeams{
		groupToNonAD: func(groupJID string) (types.JID, error) {
			jid, err := types.ParseJID(groupJID)
			if err != nil {
				return types.EmptyJID, err
			}
			jid = jid.ToNonAD()
			if jid.IsEmpty() || jid.Server != types.GroupServer {
				return types.EmptyJID, errors.New("not a group jid")
			}
			return jid, nil
		},
		prepare: func(_ context.Context, spec commands.GroupStatusSpec) (*waE2E.Message, error) {
			c.prepared = append(c.prepared, spec)
			if c.prepareErr != nil {
				return nil, c.prepareErr
			}
			return prepareLeaf, nil
		},
		preview: c.preview,
		lookupIP: func(ctx context.Context, host string) ([]net.IP, error) {
			if c.lookupIP != nil {
				return c.lookupIP(ctx, host)
			}
			switch strings.ToLower(host) {
			case "public.example":
				return []net.IP{net.ParseIP("93.184.216.34")}, nil
			case "private.example":
				return []net.IP{net.ParseIP("10.0.0.5")}, nil
			default:
				return nil, errors.New("no such host")
			}
		},
		send: func(_ context.Context, to types.JID, msg *waE2E.Message) (string, error) {
			c.sentTo = to
			c.sent = append(c.sent, msg)
			return c.sendID, c.sendErr
		},
	}
}

// realStatusPNG returns a genuinely encoded small PNG accepted by the decode
// guard.
func realStatusPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.NRGBA{R: 1, G: 2, B: 3, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode: %v", err)
	}
	return buf.Bytes()
}

func realStatusJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.NRGBA{R: 10, G: 20, B: 30, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("jpeg encode: %v", err)
	}
	return buf.Bytes()
}

func statusLeafImage(t *testing.T) *waE2E.Message {
	t.Helper()
	// A minimal image leaf standing in for the prepared media; the transport
	// only splices it into the envelope.
	return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("c")}}
}

// TestSendGroupStatusBuildsV2EnvelopeAndSecret pins the exact proto shape: the
// V2 wrapper holds the prepared leaf, the inner MessageContextInfo carries a
// 32-byte secret, and the target is the non-AD group JID.
func TestSendGroupStatusBuildsV2EnvelopeAndSecret(t *testing.T) {
	cap := &statusCapture{}
	seams := cap.seams(statusLeafImage(t))
	w := &waAdapter{}
	media := realStatusPNG(t)
	err := w.sendGroupStatus(context.Background(), statusGroupJID, commands.GroupStatusSpec{
		MediaKind: "image", Media: media, MimeType: "image/png", Caption: "hai",
	}, seams)
	if err != nil {
		t.Fatalf("sendGroupStatus: %v", err)
	}
	if len(cap.prepared) != 1 || cap.prepared[0].Caption != "hai" {
		t.Fatalf("prepare spec = %+v", cap.prepared)
	}
	if len(cap.sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(cap.sent))
	}
	if cap.sentTo.String() != statusGroupJID {
		t.Fatalf("sent to %q, want %q", cap.sentTo, statusGroupJID)
	}
	env := cap.sent[0]
	v2 := env.GetGroupStatusMessageV2()
	if v2 == nil || v2.GetMessage() == nil {
		t.Fatalf("no GroupStatusMessageV2 wrapper: %+v", env)
	}
	inner := v2.GetMessage()
	if inner.GetImageMessage() == nil {
		t.Fatalf("inner leaf lost: %+v", inner)
	}
	secret := inner.GetMessageContextInfo().GetMessageSecret()
	if len(secret) != groupStatusSecretLen {
		t.Fatalf("secret len = %d, want %d", len(secret), groupStatusSecretLen)
	}
}

func TestSendGroupStatusBuildsTextV2Envelope(t *testing.T) {
	cap := &statusCapture{}
	w := &waAdapter{}
	seams := cap.seams(&waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("quoted text")}})
	if err := w.sendGroupStatus(context.Background(), statusGroupJID,
		commands.GroupStatusSpec{Caption: "quoted text"}, seams); err != nil {
		t.Fatalf("send text status: %v", err)
	}
	if len(cap.prepared) != 1 || cap.prepared[0].Caption != "quoted text" {
		t.Fatalf("prepared text = %+v", cap.prepared)
	}
	if len(cap.sent) != 1 {
		t.Fatalf("sent=%d, want one", len(cap.sent))
	}
	inner := cap.sent[0].GetGroupStatusMessageV2().GetMessage()
	if inner.GetExtendedTextMessage().GetText() != "quoted text" {
		t.Fatalf("text leaf = %+v", inner.GetExtendedTextMessage())
	}
	if len(inner.GetMessageContextInfo().GetMessageSecret()) != groupStatusSecretLen {
		t.Fatal("text status missing message secret")
	}
}

// A pre-upload validation failure must not reach prepare.
func TestSendGroupStatusValidationBeforeUpload(t *testing.T) {
	cases := []struct {
		name string
		spec commands.GroupStatusSpec
	}{
		{"empty-media", commands.GroupStatusSpec{MediaKind: "image"}},
		{"bad-kind", commands.GroupStatusSpec{MediaKind: "document", Media: []byte("x")}},
		{"text-has-media", commands.GroupStatusSpec{Caption: "text", Media: []byte("x")}},
		{"empty-text", commands.GroupStatusSpec{}},
		{"oversize-text", commands.GroupStatusSpec{Caption: strings.Repeat("x", groupStatusTextCap+1)}},
		{"truncated-image", commands.GroupStatusSpec{MediaKind: "image", Media: realStatusPNG(t)[:12]}},
		// A static sticker over the published 100 KiB and an image over the inline
		// ceiling are refused before upload. make() keeps the 100 MB fixture cheap
		// (zeroed pages, nothing written); the byte ceilings are the shared ones.
		{"oversize-sticker", commands.GroupStatusSpec{MediaKind: "sticker", Media: make([]byte, media.MaxStickerStaticBytes+1)}},
		{"oversize-image", commands.GroupStatusSpec{MediaKind: "image", Media: make([]byte, groupStatusImageCap+1)}},
		// The transport carries the 90 s gate too: a video whose length cannot
		// be proven, and one declared over the limit, never reach prepare.
		{"unprovable-video", commands.GroupStatusSpec{MediaKind: "video", Media: []byte("v"), MimeType: "video/mp4"}},
		{"long-video", commands.GroupStatusSpec{MediaKind: "video", Media: []byte("v"), MimeType: "video/mp4", DurationSeconds: 91}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cap := &statusCapture{}
			w := &waAdapter{}
			err := w.sendGroupStatus(context.Background(), statusGroupJID, tc.spec, cap.seams(statusLeafImage(t)))
			if err == nil {
				t.Fatal("want an error")
			}
			if len(cap.prepared) != 0 {
				t.Fatalf("prepare ran before validation: %d", len(cap.prepared))
			}
			if len(cap.sent) != 0 {
				t.Fatalf("send ran before validation: %d", len(cap.sent))
			}
		})
	}
}

// A video AT the 90 s limit passes the transport gate (inclusive) and reaches
// prepare; only the over-limit/unprovable cases above are refused.
func TestSendGroupStatusAcceptsVideoAtLimit(t *testing.T) {
	cap := &statusCapture{}
	w := &waAdapter{}
	leaf := &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Mimetype: proto.String("video/mp4")}}
	err := w.sendGroupStatus(context.Background(), statusGroupJID, commands.GroupStatusSpec{
		MediaKind: "video", Media: []byte("v"), MimeType: "video/mp4", DurationSeconds: 90,
	}, cap.seams(leaf))
	if err != nil {
		t.Fatalf("90 s video refused by the transport: %v", err)
	}
	if len(cap.prepared) != 1 || len(cap.sent) != 1 {
		t.Fatalf("prepared=%d sent=%d, want one each", len(cap.prepared), len(cap.sent))
	}
}

// TestSendGroupStatusAcceptsAnimatedSticker proves the transport no longer pushes
// a structurally valid animated sticker through the still-only decoder: the real
// fixture (100x100 canvas, 10 frames, 1000 ms total) reaches prepare and send.
func TestSendGroupStatusAcceptsAnimatedSticker(t *testing.T) {
	data, err := os.ReadFile("../media/sticker/testdata/fixtures-animated.webp")
	if err != nil {
		t.Fatalf("animated fixture: %v", err)
	}
	cap := &statusCapture{}
	w := &waAdapter{}
	leaf := &waE2E.Message{StickerMessage: &waE2E.StickerMessage{Mimetype: proto.String("image/webp")}}
	if err := w.sendGroupStatus(context.Background(), statusGroupJID, commands.GroupStatusSpec{
		MediaKind: "sticker", Media: data, MimeType: "image/webp", Caption: "stiker",
	}, cap.seams(leaf)); err != nil {
		t.Fatalf("valid animated sticker refused: %v", err)
	}
	if len(cap.prepared) != 1 || len(cap.sent) != 1 {
		t.Fatalf("prepared=%d sent=%d, want one each", len(cap.prepared), len(cap.sent))
	}
}

// TestSendGroupStatusRejectsNonGroupTarget pins the target guard.
func TestSendGroupStatusRejectsNonGroupTarget(t *testing.T) {
	cap := &statusCapture{}
	w := &waAdapter{}
	err := w.sendGroupStatus(context.Background(), "628111111111@s.whatsapp.net",
		commands.GroupStatusSpec{MediaKind: "image", Media: realStatusPNG(t)}, cap.seams(statusLeafImage(t)))
	if err == nil {
		t.Fatal("want error for a non-group target")
	}
	if len(cap.prepared) != 0 || len(cap.sent) != 0 {
		t.Fatal("work happened for a non-group target")
	}
}

// Cancellation before any work is honoured and performs zero upload/send.
func TestSendGroupStatusCancelledContextNoWork(t *testing.T) {
	cap := &statusCapture{}
	w := &waAdapter{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := w.sendGroupStatus(ctx, statusGroupJID,
		commands.GroupStatusSpec{MediaKind: "image", Media: realStatusPNG(t)}, cap.seams(statusLeafImage(t)))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if len(cap.prepared) != 0 || len(cap.sent) != 0 {
		t.Fatal("work happened on a cancelled context")
	}
}

// A cancellation that lands AFTER the upload (prepare) but before the send must
// abort with context.Canceled, perform zero sends, and never claim retryable.
func TestSendGroupStatusCancelAfterUploadNoSend(t *testing.T) {
	cap := &statusCapture{}
	ctx, cancel := context.WithCancel(context.Background())
	seams := cap.seams(statusLeafImage(t))
	seams.prepare = func(context.Context, commands.GroupStatusSpec) (*waE2E.Message, error) {
		cancel() // upload succeeded, then the caller cancelled before send
		return statusLeafImage(t), nil
	}
	w := &waAdapter{}
	err := w.sendGroupStatus(ctx, statusGroupJID,
		commands.GroupStatusSpec{MediaKind: "image", Media: realStatusPNG(t)}, seams)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if len(cap.sent) != 0 {
		t.Fatalf("send ran after an after-upload cancel: %d", len(cap.sent))
	}
	if errors.Is(err, commands.ErrBroadcastRetryable) {
		t.Fatalf("after-upload cancel must not be retryable: %v", err)
	}
}

// A provably pre-send failure (ErrNotConnected) is the ONLY retry signal.
func TestSendGroupStatusNotConnectedIsRetryable(t *testing.T) {
	cap := &statusCapture{sendErr: whatsmeow.ErrNotConnected}
	w := &waAdapter{}
	err := w.sendGroupStatus(context.Background(), statusGroupJID,
		commands.GroupStatusSpec{MediaKind: "image", Media: realStatusPNG(t)}, cap.seams(statusLeafImage(t)))
	if !errors.Is(err, commands.ErrBroadcastRetryable) {
		t.Fatalf("want ErrBroadcastRetryable, got %v", err)
	}
	if !errors.Is(err, whatsmeow.ErrNotConnected) {
		t.Fatalf("cause lost: %v", err)
	}
}

// An ambiguous send failure (timeout/unknown) must NOT be marked retryable.
func TestSendGroupStatusAmbiguousFailureNotRetryable(t *testing.T) {
	sentinel := errors.New("timeout after write")
	cap := &statusCapture{sendErr: sentinel}
	w := &waAdapter{}
	err := w.sendGroupStatus(context.Background(), statusGroupJID,
		commands.GroupStatusSpec{MediaKind: "image", Media: realStatusPNG(t)}, cap.seams(statusLeafImage(t)))
	if errors.Is(err, commands.ErrBroadcastRetryable) {
		t.Fatalf("ambiguous failure wrongly marked retryable: %v", err)
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("cause lost: %v", err)
	}
}

// A prepare (upload) failure keeps its cause but is NOT auto-retryable: only a
// provably pre-stanza ErrNotConnected earns the retry signal.
func TestSendGroupStatusPrepareFailureKeepsCauseNotRetryable(t *testing.T) {
	sentinel := errors.New("upload 500")
	cap := &statusCapture{prepareErr: sentinel}
	w := &waAdapter{}
	err := w.sendGroupStatus(context.Background(), statusGroupJID,
		commands.GroupStatusSpec{MediaKind: "image", Media: realStatusPNG(t)}, cap.seams(statusLeafImage(t)))
	if errors.Is(err, commands.ErrBroadcastRetryable) {
		t.Fatalf("upload failure must not be marked retryable: %v", err)
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("cause lost: %v", err)
	}
}

// mediaSpecFromStatus must not invent a quote and must carry the caption.
func TestMediaSpecFromStatusNoQuoteKeepsCaption(t *testing.T) {
	spec := mediaSpecFromStatus(commands.GroupStatusSpec{
		MediaKind: "video", Media: []byte("v"), MimeType: "video/mp4", Caption: "cap",
	})
	if spec.Kind != wapkg.MediaKindVideo || spec.Quote != nil || spec.Caption != "cap" || spec.PTT {
		t.Fatalf("bad media spec: %+v", spec)
	}
}

// ── bounded text link-preview (v1 connection/linkPreview.js) ────────────────

type statusPreviewRoundTripper func(*http.Request) (*http.Response, error)

func (f statusPreviewRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func statusPreviewResponse(req *http.Request, status int, contentType string, body []byte, headers map[string]string) *http.Response {
	header := make(http.Header, len(headers)+1)
	for key, value := range headers {
		header.Set(key, value)
	}
	if contentType != "" {
		header.Set("Content-Type", contentType)
	}
	return &http.Response{
		StatusCode:    status,
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:        header,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

func statusPreviewLookup(hosts map[string][]net.IP) func(context.Context, string) ([]net.IP, error) {
	return func(_ context.Context, host string) ([]net.IP, error) {
		if ips, ok := hosts[strings.ToLower(host)]; ok {
			return ips, nil
		}
		return nil, errors.New("no such host")
	}
}

func statusPreviewTestFetcher(rt statusPreviewRoundTripper, hosts map[string][]net.IP, timeout time.Duration) statusPreviewFetcher {
	if timeout <= 0 {
		timeout = 500 * time.Millisecond
	}
	return statusPreviewFetcher{
		client:  func() *http.Client { return &http.Client{Transport: rt} },
		lookup:  statusPreviewLookup(hosts),
		timeout: timeout,
	}
}

func statusPreviewPublicHosts() map[string][]net.IP {
	return map[string][]net.IP{"public.example": {net.ParseIP("93.184.216.34")}}
}

func TestResolveGroupStatusPreviewPublicSuccess(t *testing.T) {
	const link = "https://public.example/story?ref=1"
	page := []byte(`<html><head><meta property="og:title" content="Judul   Preview"><meta property="og:description" content="  Deskripsi   singkat "><meta property="og:image" content="/img/thumb.png"></head><body><p>SECRET_BODY_TOKEN</p></body></html>`)
	thumb := realStatusPNG(t)
	var calls []string
	rt := func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.String())
		switch r.URL.Path {
		case "/story":
			return statusPreviewResponse(r, http.StatusOK, "text/html; charset=utf-8", page, nil), nil
		case "/img/thumb.png":
			return statusPreviewResponse(r, http.StatusOK, "image/png", thumb, nil), nil
		default:
			t.Fatalf("unexpected fetch %s", r.URL.String())
			return nil, nil
		}
	}
	fetcher := statusPreviewTestFetcher(rt, statusPreviewPublicHosts(), 500*time.Millisecond)
	preview := resolveGroupStatusPreview(context.Background(), "lihat "+link+".", fetcher)
	if preview == nil {
		t.Fatal("want a preview")
	}
	if preview.MatchedText != link || preview.Title != "Judul Preview" || preview.Description != "Deskripsi singkat" {
		t.Fatalf("preview metadata = %+v", preview)
	}
	if preview.PreviewType != waE2E.ExtendedTextMessage_NONE {
		t.Fatalf("previewType = %v, want NONE", preview.PreviewType)
	}
	if len(preview.JPEGThumbnail) == 0 || len(preview.JPEGThumbnail) > statusPreviewThumbBytes ||
		preview.ThumbnailWidth == 0 || preview.ThumbnailWidth > statusPreviewThumbEdge ||
		preview.ThumbnailHeight == 0 || preview.ThumbnailHeight > statusPreviewThumbEdge {
		t.Fatalf("bad bounded thumbnail: %d bytes, %dx%d", len(preview.JPEGThumbnail), preview.ThumbnailWidth, preview.ThumbnailHeight)
	}
	if len(calls) != 2 || calls[0] != link || calls[1] != "https://public.example/img/thumb.png" {
		t.Fatalf("fetches = %v", calls)
	}
	dump := strings.Join([]string{preview.MatchedText, preview.Title, preview.Description, string(preview.JPEGThumbnail)}, "|")
	if strings.Contains(dump, "SECRET_BODY_TOKEN") {
		t.Fatal("raw response body leaked into preview metadata")
	}
}

func TestResolveGroupStatusPreviewBlocksUnsafeURLs(t *testing.T) {
	hosts := statusPreviewPublicHosts()
	hosts["private.example"] = []net.IP{net.ParseIP("10.0.0.5")}
	cases := []struct{ name, text string }{
		{"file-scheme", "file:///etc/passwd"},
		{"ftp-scheme", "ftp://public.example/x"},
		{"data-scheme", `data:text/html,<meta property="og:title" content="x">`},
		{"localhost", "http://localhost/x"},
		{"localhost-suffix", "http://api.localhost/x"},
		{"credentials", "http://user:pass@public.example/x"},
		{"loopback-ipv4", "http://127.0.0.1/x"},
		{"private-ipv4", "http://10.1.2.3/x"},
		{"private-ipv4-16", "http://172.16.5.4/x"},
		{"link-local-ipv4", "http://169.254.169.254/latest/meta-data/"},
		{"loopback-ipv6", "http://[::1]/x"},
		{"private-ipv6", "http://[fd00::1]/x"},
		{"link-local-ipv6", "http://[fe80::1]/x"},
		{"dns-to-private", "http://private.example/x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			rt := func(*http.Request) (*http.Response, error) {
				calls++
				return nil, errors.New("unexpected fetch")
			}
			fetcher := statusPreviewTestFetcher(rt, hosts, 100*time.Millisecond)
			if preview := resolveGroupStatusPreview(context.Background(), tc.text, fetcher); preview != nil {
				t.Fatalf("preview = %+v, want nil", preview)
			}
			if calls != 0 {
				t.Fatalf("%d fetches for a blocked URL", calls)
			}
		})
	}
}

func TestResolveGroupStatusPreviewRedirectToPrivateBlocked(t *testing.T) {
	calls := 0
	rt := func(r *http.Request) (*http.Response, error) {
		calls++
		return statusPreviewResponse(r, http.StatusFound, "", nil, map[string]string{"Location": "http://127.0.0.1/admin"}), nil
	}
	fetcher := statusPreviewTestFetcher(rt, statusPreviewPublicHosts(), 200*time.Millisecond)
	preview := resolveGroupStatusPreview(context.Background(), "http://public.example/go", fetcher)
	if preview != nil {
		t.Fatalf("preview = %+v, want nil", preview)
	}
	if calls != 1 {
		t.Fatalf("%d fetches; redirect target must not be fetched", calls)
	}
}

func TestResolveGroupStatusPreviewThumbnailFailuresKeepText(t *testing.T) {
	page := []byte(`<html><head><meta property="og:title" content="Judul"><meta property="og:description" content="Deskripsi"><meta property="og:image" content="/img/thumb.png"></head></html>`)
	imageCases := []struct {
		name string
		body func(*http.Request) (*http.Response, error)
	}{
		{"oversized", func(r *http.Request) (*http.Response, error) {
			return statusPreviewResponse(r, http.StatusOK, "image/png", bytes.Repeat([]byte{0}, statusPreviewImageBytes+1), nil), nil
		}},
		{"non-image", func(r *http.Request) (*http.Response, error) {
			return statusPreviewResponse(r, http.StatusOK, "text/html", []byte("not an image"), nil), nil
		}},
		{"slow", func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}},
	}
	for _, tc := range imageCases {
		t.Run(tc.name, func(t *testing.T) {
			rt := func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/story":
					return statusPreviewResponse(r, http.StatusOK, "text/html", page, nil), nil
				case "/img/thumb.png":
					return tc.body(r)
				default:
					t.Fatalf("unexpected fetch %s", r.URL.String())
					return nil, nil
				}
			}
			fetcher := statusPreviewTestFetcher(rt, statusPreviewPublicHosts(), 25*time.Millisecond)
			preview := resolveGroupStatusPreview(context.Background(), "https://public.example/story", fetcher)
			if preview == nil || preview.Title != "Judul" || preview.Description != "Deskripsi" {
				t.Fatalf("preview = %+v, want text fields only", preview)
			}
			if len(preview.JPEGThumbnail) != 0 || preview.ThumbnailWidth != 0 || preview.ThumbnailHeight != 0 {
				t.Fatalf("thumbnail survived failure: %+v", preview)
			}
		})
	}
}

func TestResolveGroupStatusPreviewMalformedResponseNoPreview(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		body        []byte
	}{
		{"truncated-meta", "text/html", []byte(`<html><head><meta property="og:title"`)},
		{"non-html", "application/json", []byte(`{"og:title":"x"}`)},
		{"empty", "text/html", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			rt := func(r *http.Request) (*http.Response, error) {
				calls++
				return statusPreviewResponse(r, http.StatusOK, tc.contentType, tc.body, nil), nil
			}
			fetcher := statusPreviewTestFetcher(rt, statusPreviewPublicHosts(), 100*time.Millisecond)
			if preview := resolveGroupStatusPreview(context.Background(), "https://public.example/story", fetcher); preview != nil {
				t.Fatalf("preview = %+v, want nil", preview)
			}
			if calls != 1 {
				t.Fatalf("fetches = %d, want 1", calls)
			}
		})
	}
}

func TestResolveGroupStatusPreviewCancelAndAbsentURL(t *testing.T) {
	calls := 0
	rt := func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("unexpected fetch")
	}
	fetcher := statusPreviewTestFetcher(rt, statusPreviewPublicHosts(), 100*time.Millisecond)
	if preview := resolveGroupStatusPreview(context.Background(), "tulisan tanpa tautan", fetcher); preview != nil {
		t.Fatalf("absent URL preview = %+v, want nil", preview)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if preview := resolveGroupStatusPreview(ctx, "https://public.example/story", fetcher); preview != nil {
		t.Fatalf("canceled preview = %+v, want nil", preview)
	}
	if calls != 0 {
		t.Fatalf("%d fetches without an active URL request", calls)
	}
}

func TestStatusPreviewFetchErrorDoesNotLeakQuery(t *testing.T) {
	rt := func(r *http.Request) (*http.Response, error) {
		return statusPreviewResponse(r, http.StatusInternalServerError, "text/html", []byte("SECRET_BODY_TOKEN"), nil), nil
	}
	fetcher := statusPreviewTestFetcher(rt, statusPreviewPublicHosts(), 100*time.Millisecond)
	_, _, err := fetcher.fetch(context.Background(), "https://public.example/x?token=SECRET_QUERY", 1024, true, false)
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "SECRET_QUERY") || strings.Contains(err.Error(), "SECRET_BODY_TOKEN") {
		t.Fatalf("error leaked query or body: %v", err)
	}
}

func TestSendGroupStatusAttachesOnlyWhitelistedPreview(t *testing.T) {
	const text = "lihat https://public.example/story"
	var previewText string
	cap := &statusCapture{}
	cap.preview = func(_ context.Context, got string) *groupStatusPreview {
		previewText = got
		return &groupStatusPreview{
			MatchedText:     "https://public.example/story",
			Title:           "Judul",
			Description:     "Deskripsi",
			PreviewType:     waE2E.ExtendedTextMessage_VIDEO,
			JPEGThumbnail:   realStatusPNG(t),
			ThumbnailWidth:  8,
			ThumbnailHeight: 8,
		}
	}
	leaf := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(text)}}
	w := &waAdapter{}
	if err := w.sendGroupStatus(context.Background(), statusGroupJID,
		commands.GroupStatusSpec{Caption: text}, cap.seams(leaf)); err != nil {
		t.Fatalf("send text status: %v", err)
	}
	if previewText != text {
		t.Fatalf("preview text = %q, want %q", previewText, text)
	}
	got := cap.sent[0].GetGroupStatusMessageV2().GetMessage().GetExtendedTextMessage()
	if got.GetMatchedText() != "https://public.example/story" || got.GetTitle() != "Judul" || got.GetDescription() != "Deskripsi" {
		t.Fatalf("preview fields missing: %+v", got)
	}
	if got.GetPreviewType() != waE2E.ExtendedTextMessage_VIDEO {
		t.Fatalf("previewType = %v, want VIDEO", got.GetPreviewType())
	}
	if len(got.GetJPEGThumbnail()) == 0 || got.GetThumbnailWidth() != 8 || got.GetThumbnailHeight() != 8 {
		t.Fatalf("thumbnail fields missing: %+v", got)
	}
	if got.GetContextInfo() != nil || got.GetViewOnce() || got.GetPaymentLinkMetadata() != nil || got.GetFont() != 0 {
		t.Fatalf("preview copied a forbidden field: %+v", got)
	}
	if len(cap.sent[0].GetGroupStatusMessageV2().GetMessage().GetMessageContextInfo().GetMessageSecret()) != groupStatusSecretLen {
		t.Fatal("text status missing message secret")
	}
}

func TestSendGroupStatusMediaSkipsPreview(t *testing.T) {
	called := false
	cap := &statusCapture{}
	cap.preview = func(context.Context, string) *groupStatusPreview {
		called = true
		return &groupStatusPreview{MatchedText: "https://public.example/story"}
	}
	w := &waAdapter{}
	if err := w.sendGroupStatus(context.Background(), statusGroupJID,
		commands.GroupStatusSpec{MediaKind: "image", Media: realStatusPNG(t), MimeType: "image/png", Caption: "https://public.example/story"},
		cap.seams(statusLeafImage(t))); err != nil {
		t.Fatalf("send image status: %v", err)
	}
	if called {
		t.Fatal("preview resolver ran for a media status")
	}
	inner := cap.sent[0].GetGroupStatusMessageV2().GetMessage()
	if inner.GetExtendedTextMessage() != nil || inner.GetImageMessage() == nil {
		t.Fatalf("media leaf changed: %+v", inner)
	}
}

func TestGroupStatusPreviewApplyRejectsMismatchAndOversize(t *testing.T) {
	const text = "https://public.example/story"
	leaf := &waE2E.ExtendedTextMessage{Text: proto.String(text)}
	mismatched := &groupStatusPreview{MatchedText: "https://other.example/story", Title: "Judul"}
	applyStatusPreviewTo(leaf, text, mismatched)
	if leaf.MatchedText != nil || leaf.Title != nil || leaf.PreviewType != nil {
		t.Fatalf("mismatched preview was applied: %+v", leaf)
	}
	oversized := &groupStatusPreview{
		MatchedText:     text,
		Title:           "Judul",
		JPEGThumbnail:   bytes.Repeat([]byte{1}, statusPreviewThumbBytes+1),
		ThumbnailWidth:  statusPreviewThumbEdge + 1,
		ThumbnailHeight: 8,
	}
	applyStatusPreviewTo(leaf, text, oversized)
	if leaf.GetMatchedText() != text || leaf.GetTitle() != "Judul" {
		t.Fatalf("matched preview missing: %+v", leaf)
	}
	if len(leaf.GetJPEGThumbnail()) != 0 || leaf.ThumbnailWidth != nil || leaf.ThumbnailHeight != nil {
		t.Fatalf("oversized thumbnail was applied: %+v", leaf)
	}
}

var _ commands.GroupStatusSender = (*waAdapter)(nil)

// ── quoted-source preview reuse (v1 linkPreview.js:123-175,335-349) ─────────

func sourceStatusPreview(t *testing.T, link string) *commands.GroupStatusPreview {
	t.Helper()
	return &commands.GroupStatusPreview{
		MatchedText:     link,
		Title:           "Judul Sumber",
		Description:     "Deskripsi sumber.",
		PreviewType:     waE2E.ExtendedTextMessage_VIDEO,
		JPEGThumbnail:   realStatusJPEG(t),
		ThumbnailWidth:  8,
		ThumbnailHeight: 8,
	}
}

func TestSendGroupStatusSourcePreviewWinsOverFetch(t *testing.T) {
	const link = "https://public.example/story"
	thumb := realStatusJPEG(t)
	socialPost := waE2E.LinkPreviewMetadata_LONG_VIDEO
	src := &commands.GroupStatusPreview{
		MatchedText:             link,
		Title:                   "Judul   Sumber",
		Description:             "Deskripsi sumber.",
		PreviewType:             waE2E.ExtendedTextMessage_VIDEO,
		JPEGThumbnail:           thumb,
		ThumbnailWidth:          8,
		ThumbnailHeight:         8,
		ThumbnailDirectPath:     "/v/t62.7118-24/synthetic",
		MediaKey:                bytes.Repeat([]byte{0x31}, 32),
		ThumbnailSHA256:         bytes.Repeat([]byte{0x32}, 32),
		ThumbnailEncSHA256:      bytes.Repeat([]byte{0x33}, 32),
		HasMediaKeyTimestamp:    true,
		MediaKeyTimestamp:       1700000000,
		VideoWidth:              1280,
		VideoHeight:             720,
		VideoContentURL:         "https://public.example/video",
		HasSocialMediaPostType:  true,
		SocialMediaPostType:     int32(socialPost),
		HasLinkMediaDuration:    true,
		LinkMediaDuration:       7,
		LinkInlineVideoMuted:    true,
		VideoContentCaption:     "cap video",
		MetadataVideoContentURL: "https://public.example/video",
		Favicon: &commands.GroupStatusThumbnailMetadata{
			ThumbnailDirectPath:  "/v/t62.7118-24/favicon",
			MediaKey:             bytes.Repeat([]byte{0x44}, 32),
			ThumbnailSHA256:      bytes.Repeat([]byte{0x55}, 32),
			ThumbnailEncSHA256:   bytes.Repeat([]byte{0x66}, 32),
			HasMediaKeyTimestamp: true,
			MediaKeyTimestamp:    1700000001,
			ThumbnailWidth:       48,
			ThumbnailHeight:      48,
		},
	}
	fetchCalls := 0
	cap := &statusCapture{}
	cap.preview = func(context.Context, string) *groupStatusPreview {
		fetchCalls++
		return &groupStatusPreview{MatchedText: link, Title: "FETCHED_MUST_NOT_WIN"}
	}
	leaf := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("lihat " + link)}}
	w := &waAdapter{}
	if err := w.sendGroupStatus(context.Background(), statusGroupJID,
		commands.GroupStatusSpec{Caption: "lihat " + link, Preview: src}, cap.seams(leaf)); err != nil {
		t.Fatalf("send text status: %v", err)
	}
	if fetchCalls != 0 {
		t.Fatalf("fetch fallback ran %d times for a source preview", fetchCalls)
	}
	inner := cap.sent[0].GetGroupStatusMessageV2().GetMessage()
	got := inner.GetExtendedTextMessage()
	if got.GetMatchedText() != link || got.GetTitle() != "Judul Sumber" || got.GetDescription() != "Deskripsi sumber." {
		t.Fatalf("source metadata missing: %+v", got)
	}
	if got.GetPreviewType() != waE2E.ExtendedTextMessage_VIDEO {
		t.Fatalf("previewType = %v, want VIDEO", got.GetPreviewType())
	}
	if !bytes.Equal(got.GetJPEGThumbnail(), thumb) || got.GetThumbnailWidth() != 8 || got.GetThumbnailHeight() != 8 {
		t.Fatalf("thumbnail fields wrong: %d bytes, %dx%d", len(got.GetJPEGThumbnail()), got.GetThumbnailWidth(), got.GetThumbnailHeight())
	}
	if got.GetThumbnailDirectPath() != "/v/t62.7118-24/synthetic" || !bytes.Equal(got.GetMediaKey(), src.MediaKey) ||
		!bytes.Equal(got.GetThumbnailSHA256(), src.ThumbnailSHA256) || !bytes.Equal(got.GetThumbnailEncSHA256(), src.ThumbnailEncSHA256) ||
		got.GetMediaKeyTimestamp() != 1700000000 {
		t.Fatalf("HQ descriptor wrong: %+v", got)
	}
	if got.GetVideoWidth() != 1280 || got.GetVideoHeight() != 720 || got.GetVideoContentURL() != "https://public.example/video" {
		t.Fatalf("video fields wrong: %+v", got)
	}
	md := got.GetLinkPreviewMetadata()
	if md == nil || md.GetSocialMediaPostType() != socialPost || md.GetLinkMediaDuration() != 7 ||
		!md.GetLinkInlineVideoMuted() || md.GetVideoContentURL() != "https://public.example/video" || md.GetVideoContentCaption() != "cap video" {
		t.Fatalf("linkPreviewMetadata wrong: %+v", md)
	}
	favicon := got.GetFaviconMmsMetadata()
	if favicon == nil || favicon.GetThumbnailDirectPath() != "/v/t62.7118-24/favicon" ||
		!bytes.Equal(favicon.GetMediaKey(), src.Favicon.MediaKey) || favicon.GetThumbnailWidth() != 48 {
		t.Fatalf("favicon descriptor wrong: %+v", favicon)
	}
	if got.GetContextInfo() != nil || got.GetViewOnce() || got.GetPaymentLinkMetadata() != nil || got.GetFont() != 0 {
		t.Fatalf("forbidden quote field leaked: %+v", got)
	}
	if len(inner.GetMessageContextInfo().GetMessageSecret()) != groupStatusSecretLen {
		t.Fatal("text status missing message secret")
	}
}

func TestSendGroupStatusSourcePreviewDeepCopiesBytes(t *testing.T) {
	const link = "https://public.example/story"
	src := &commands.GroupStatusPreview{
		MatchedText:         link,
		Title:               "Judul",
		JPEGThumbnail:       realStatusJPEG(t),
		ThumbnailWidth:      8,
		ThumbnailHeight:     8,
		ThumbnailDirectPath: "/v/synthetic",
		MediaKey:            bytes.Repeat([]byte{0x31}, 32),
		ThumbnailSHA256:     bytes.Repeat([]byte{0x32}, 32),
		ThumbnailEncSHA256:  bytes.Repeat([]byte{0x33}, 32),
	}
	wantThumb := append([]byte(nil), src.JPEGThumbnail...)
	wantKey := append([]byte(nil), src.MediaKey...)
	cap := &statusCapture{}
	leaf := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(link)}}
	w := &waAdapter{}
	if err := w.sendGroupStatus(context.Background(), statusGroupJID,
		commands.GroupStatusSpec{Caption: link, Preview: src}, cap.seams(leaf)); err != nil {
		t.Fatalf("send: %v", err)
	}
	src.JPEGThumbnail[0] ^= 0xff
	src.MediaKey[0] ^= 0xff
	got := cap.sent[0].GetGroupStatusMessageV2().GetMessage().GetExtendedTextMessage()
	if !bytes.Equal(got.GetJPEGThumbnail(), wantThumb) || !bytes.Equal(got.GetMediaKey(), wantKey) {
		t.Fatal("sent preview aliased the source byte slices")
	}
}

func TestSendGroupStatusSourcePreviewRejectedPlainTextStillSends(t *testing.T) {
	const link = "https://public.example/story"
	cases := []struct {
		name        string
		make        func() *commands.GroupStatusPreview
		title       string
		wantMatched bool
		wantThumb   bool
	}{
		{"mismatched-link", func() *commands.GroupStatusPreview {
			p := sourceStatusPreview(t, "https://public.example/lain")
			p.Title = "Rahasia"
			return p
		}, "", false, false},
		{"missing-metadata", func() *commands.GroupStatusPreview {
			return &commands.GroupStatusPreview{MatchedText: link}
		}, "", false, false},
		{"private-signed-url", func() *commands.GroupStatusPreview {
			p := sourceStatusPreview(t, "https://private.example/story?token=SECRET")
			p.Title = "Rahasia"
			return p
		}, "", false, false},
		{"malformed-thumb", func() *commands.GroupStatusPreview {
			p := sourceStatusPreview(t, link)
			p.JPEGThumbnail = []byte{1, 2, 3}
			return p
		}, "Judul Sumber", true, false},
		{"oversized-thumb", func() *commands.GroupStatusPreview {
			p := sourceStatusPreview(t, link)
			p.JPEGThumbnail = bytes.Repeat([]byte{0xff}, statusPreviewThumbBytes+1)
			return p
		}, "Judul Sumber", true, false},
		{"private-hq-url", func() *commands.GroupStatusPreview {
			p := sourceStatusPreview(t, link)
			p.ThumbnailDirectPath = "https://private.example/v?sig=SECRET"
			p.MediaKey = bytes.Repeat([]byte{1}, 32)
			p.ThumbnailSHA256 = bytes.Repeat([]byte{2}, 32)
			p.ThumbnailEncSHA256 = bytes.Repeat([]byte{3}, 32)
			return p
		}, "Judul Sumber", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fetchCalls := 0
			cap := &statusCapture{}
			cap.preview = func(context.Context, string) *groupStatusPreview {
				fetchCalls++
				return &groupStatusPreview{MatchedText: link, Title: "FETCHED_MUST_NOT_RUN"}
			}
			leaf := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("lihat " + link)}}
			w := &waAdapter{}
			if err := w.sendGroupStatus(context.Background(), statusGroupJID,
				commands.GroupStatusSpec{Caption: "lihat " + link, Preview: tc.make()}, cap.seams(leaf)); err != nil {
				t.Fatalf("send: %v", err)
			}
			if fetchCalls != 0 {
				t.Fatalf("fetch fallback ran %d times after a source preview was present", fetchCalls)
			}
			if len(cap.sent) != 1 {
				t.Fatalf("sends = %d, want plain text send", len(cap.sent))
			}
			got := cap.sent[0].GetGroupStatusMessageV2().GetMessage().GetExtendedTextMessage()
			if got.GetText() != "lihat "+link {
				t.Fatalf("text leaf changed: %q", got.GetText())
			}
			matched := got.GetMatchedText() == link
			if matched != tc.wantMatched || (len(got.GetThumbnailDirectPath()) != 0 && tc.name == "private-hq-url") {
				t.Fatalf("preview apply wrong: matched=%v thumbPath=%q", matched, got.GetThumbnailDirectPath())
			}
			if (len(got.GetJPEGThumbnail()) != 0) != tc.wantThumb {
				t.Fatalf("thumb apply wrong: %d bytes", len(got.GetJPEGThumbnail()))
			}
			if tc.title == "" {
				if got.GetTitle() != "" {
					t.Fatalf("title leaked: %q", got.GetTitle())
				}
			} else if got.GetTitle() != tc.title {
				t.Fatalf("title = %q, want %q", got.GetTitle(), tc.title)
			}
		})
	}
}

func TestSendGroupStatusFreshSecretPerTarget(t *testing.T) {
	const link = "https://public.example/story"
	src := sourceStatusPreview(t, link)
	var secrets [][]byte
	for i := 0; i < 2; i++ {
		cap := &statusCapture{}
		leaf := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(link)}}
		w := &waAdapter{}
		if err := w.sendGroupStatus(context.Background(), statusGroupJID,
			commands.GroupStatusSpec{Caption: link, Preview: src}, cap.seams(leaf)); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
		secrets = append(secrets, append([]byte(nil),
			cap.sent[0].GetGroupStatusMessageV2().GetMessage().GetMessageContextInfo().GetMessageSecret()...))
	}
	if len(secrets[0]) != groupStatusSecretLen || len(secrets[1]) != groupStatusSecretLen || bytes.Equal(secrets[0], secrets[1]) {
		t.Fatalf("messageSecret must be fresh 32-byte random per target: %x / %x", secrets[0], secrets[1])
	}
}
