package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// TestStickerUnavailableMediaIsNoWork proves the no-work contract for a frame
// whose media cannot be fetched: the shared media handler returns a single
// *dispatch.UsageError (the dispatcher refunds once and sends one hint), never
// MarkMediaFailed, and sends nothing. It covers both an attached leaf and a
// `.s` reply quoting a dead stub.
func TestStickerUnavailableMediaIsNoWork(t *testing.T) {
	cases := []struct {
		name string
		env  ingest.Envelope
	}{
		{
			name: "attached unavailable",
			env: ingest.Envelope{
				MessageID: "m-attached", ChatJID: "6281@s.whatsapp.net",
				Media: ingest.MediaInfo{Kind: ingest.MediaImage},
			},
		},
		{
			name: "quoted stub unavailable",
			env: ingest.Envelope{
				MessageID: "m-quoted", ChatJID: "6281@s.whatsapp.net",
				Quoted: &ingest.QuotedMessage{Media: ingest.MediaInfo{Kind: ingest.MediaImage}},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			media := &fakeMedia{}
			d := &Deps{Media: media, DownloadMedia: func(context.Context, ingest.Envelope) ([]byte, string, error) {
				return nil, "", fmt.Errorf("wa adapter: download media: %w", ErrMediaUnavailable)
			}}
			cc := &dispatch.CommandContext{Envelope: tc.env}
			err := d.stickerCmd("")(context.Background(), cc)
			var ue *dispatch.UsageError
			if !errors.As(err, &ue) {
				t.Fatalf("err = %v, want a *dispatch.UsageError", err)
			}
			if ue.Message != unavailableMediaHint {
				t.Fatalf("hint = %q, want the shared unavailable hint", ue.Message)
			}
			if cc.MediaFailed() {
				t.Fatal("unavailable media must not MarkMediaFailed (it would become a logged failure)")
			}
			if len(media.stickers) != 0 {
				t.Fatalf("sent %d stickers, want none for unavailable media", len(media.stickers))
			}
		})
	}
}

// TestStickerGenuineDownloadFailureStillFails proves the classifier is narrow:
// a real transient download error is still a failure (MarkMediaFailed + a plain
// error), not the no-work hint.
func TestStickerGenuineDownloadFailureStillFails(t *testing.T) {
	media := &fakeMedia{}
	d := &Deps{Media: media, DownloadMedia: func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return nil, "", context.DeadlineExceeded
	}}
	env := ingest.Envelope{MessageID: "m1", ChatJID: "6281@s.whatsapp.net", Media: ingest.MediaInfo{Kind: ingest.MediaImage}}
	cc := &dispatch.CommandContext{Envelope: env}
	err := d.stickerCmd("")(context.Background(), cc)
	var ue *dispatch.UsageError
	if err == nil || errors.As(err, &ue) {
		t.Fatalf("err = %v, want a genuine non-usage error", err)
	}
	if !cc.MediaFailed() {
		t.Fatal("a genuine download failure must MarkMediaFailed")
	}
	if len(media.stickers) != 0 {
		t.Fatalf("sent %d stickers, want none on failure", len(media.stickers))
	}
}

// TestStickerRealUnwrappedViewOnceProcessed is the available-payload half of the
// live shape: whatsmeow delivered evt.Message already unwrapped with the `.s`
// caption intact, RawMessage still holds the view-once wrapper and IsViewOnce is
// true. This is NOT the observed production failure — that frame arrived with no
// payload at all (empty DirectPath), which is unrecoverable; here the caption is
// already parsed because the payload is present. For a usable leaf the frame must
// convert through the normal download -> ffmpeg -> send path exactly once, for a
// current image, a current video, and a `.s` reply quoting a video.
func TestStickerRealUnwrappedViewOnceProcessed(t *testing.T) {
	if !ffmpeg.NewRunner().Available() {
		t.Skip("FFmpeg unavailable: real sticker conversion not exercised")
	}
	self := types.NewJID("628111111111", types.DefaultUserServer)
	info := func(id string) types.MessageInfo {
		return types.MessageInfo{MessageSource: types.MessageSource{Chat: self, Sender: self}, ID: id}
	}
	viewOnce := func(inner *waE2E.Message) *waE2E.Message {
		return &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: inner}}
	}
	imageLeaf := func() *waE2E.Message {
		return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
			Caption: proto.String(".s"), Mimetype: proto.String("image/jpeg"), DirectPath: proto.String("/v1/media/vo-image"),
		}}
	}
	videoLeaf := func() *waE2E.Message {
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
			Caption: proto.String(".s"), Mimetype: proto.String("video/mp4"), DirectPath: proto.String("/v1/media/vo-video"),
		}}
	}
	videoBytes := soundVideoFixture(t, 1, false)

	cases := []struct {
		name         string
		evt          *events.Message
		wantViewOnce bool
		wantQuoted   bool
		download     DownloadMediaFunc
	}{
		{
			name:         "current image",
			evt:          &events.Message{Info: info("VO-IMG"), Message: imageLeaf(), RawMessage: viewOnce(imageLeaf()), IsViewOnce: true},
			wantViewOnce: true,
			download:     fakeDownloader,
		},
		{
			name:         "current video",
			evt:          &events.Message{Info: info("VO-VID"), Message: videoLeaf(), RawMessage: viewOnce(videoLeaf()), IsViewOnce: true},
			wantViewOnce: true,
			download:     fixtureDownloader(videoBytes, "video/mp4"),
		},
		{
			name: "quoted video .s",
			evt: &events.Message{Info: info("VO-QUOTED"), Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text:        proto.String(".s"),
				ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("QUOTED1"), QuotedMessage: viewOnce(videoLeaf())},
			}}},
			wantViewOnce: false,
			wantQuoted:   true,
			download:     fixtureDownloader(videoBytes, "video/mp4"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env, decision, reason := ingest.Normalize(tc.evt, ingest.NormalizeOptions{Prefixes: []string{"."}})
			if decision != ingest.DecisionNext || env.Command != "s" {
				t.Fatalf("Normalize = %d (%s) command %q, want next .s", decision, reason, env.Command)
			}
			if env.IsViewOnce != tc.wantViewOnce {
				t.Fatalf("IsViewOnce = %v, want %v", env.IsViewOnce, tc.wantViewOnce)
			}
			if tc.wantQuoted {
				if env.Quoted == nil || env.Quoted.Media.Kind != ingest.MediaVideo {
					t.Fatalf("Quoted = %+v, want a quoted video", env.Quoted)
				}
			}
			downloads := 0
			media := &fakeMedia{}
			d := &Deps{Media: media, DownloadMedia: func(ctx context.Context, got ingest.Envelope) ([]byte, string, error) {
				downloads++
				return tc.download(ctx, got)
			}}
			if err := d.stickerCmd("")(context.Background(), &dispatch.CommandContext{Envelope: env}); err != nil {
				t.Fatalf("err = %v, want a converted sticker", err)
			}
			if downloads != 1 {
				t.Fatalf("downloads = %d, want 1", downloads)
			}
			if len(media.stickers) != 1 {
				t.Fatalf("stickers = %d, want 1", len(media.stickers))
			}
			if sticker := media.stickers[0]; !bytes.HasPrefix(sticker, []byte("RIFF")) || !bytes.Contains(sticker, []byte("WEBP")) {
				t.Fatalf("sent %d bytes, want a WebP sticker", len(sticker))
			}
		})
	}
}

// TestStickerUnavailableMediaDispatch proves the shared no-work contract on the
// REAL dispatcher + ledger for a PAID route (.swm with a pack name): a wrapped
// ErrMediaUnavailable yields exactly one hint, zero media sends, a full balance
// refund with one refunded ledger row and no command count, and a same-id
// redelivery is a duplicate that never re-runs the downloader or re-hints.
func TestStickerUnavailableMediaDispatch(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 100)
	before := h.balance(t)

	downloads := 0
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		downloads++
		return nil, "", fmt.Errorf("wa adapter: download media: %w", ErrMediaUnavailable)
	}

	got := h.dispatch(t, "unavail-swm", "swm", ingest.MediaImage, "MyPack")
	if got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK (usage is a served outcome)", got)
	}
	if n := h.msgr.replies.Load(); n != 1 || h.msgr.texts[0] != unavailableMediaHint {
		t.Fatalf("replies = %d (%q), want exactly the unavailable hint", n, h.msgr.texts)
	}
	if n := h.media.total(); n != 0 {
		t.Fatalf("media sends = %d, want 0 (no work on a usage outcome)", n)
	}
	if after := h.balance(t); after != before {
		t.Fatalf("balance = %d, want %d (full refund on a paid route)", after, before)
	}
	if n := h.ledgerRows(t); n != 1 {
		t.Fatalf("ledger rows = %d, want 1 (reserved + refunded)", n)
	}
	if status := h.ledgerStatus(t); status != "refunded" {
		t.Fatalf("ledger status = %q, want refunded", status)
	}
	if n := h.commandCount(t); n != 0 {
		t.Fatalf("command counter = %d, want 0 (usage must not count)", n)
	}

	// Same-id redelivery: the usage outcome is terminal, so no re-download/re-hint.
	if got := h.dispatch(t, "unavail-swm", "swm", ingest.MediaImage, "MyPack"); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate (terminal journal)", got)
	}
	if downloads != 1 {
		t.Fatalf("downloads = %d, want 1 (redelivery must not re-download)", downloads)
	}
	if n := h.msgr.replies.Load(); n != 1 {
		t.Fatalf("replies = %d after redelivery, want 1", n)
	}
}
