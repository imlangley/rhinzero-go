package app

import (
	"bytes"
	"context"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"os/exec"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

type converterActionMedia struct {
	bridgeMedia
	kind, mime, chat, quote string
	data                    []byte
	sends                   int
}

func (m *converterActionMedia) record(ctx context.Context, chat, quote, kind, mime string, data []byte) error {
	dispatch.RecordEffect(ctx)
	m.chat, m.quote, m.kind, m.mime, m.data = chat, quote, kind, mime, data
	m.sends++
	return nil
}

func (m *converterActionMedia) SendImage(ctx context.Context, chat, quote, _ string, data []byte) error {
	return m.record(ctx, chat, quote, "image", "", data)
}

func (m *converterActionMedia) SendVideo(ctx context.Context, chat, quote, _ string, data []byte) error {
	return m.record(ctx, chat, quote, "video", "", data)
}

func (m *converterActionMedia) SendVideoGif(ctx context.Context, chat, quote string, data []byte) error {
	return m.record(ctx, chat, quote, "gif-play", "", data)
}

func (m *converterActionMedia) SendAudioMime(ctx context.Context, chat, quote, mime string, data []byte) error {
	return m.record(ctx, chat, quote, "audio", mime, data)
}

func (m *converterActionMedia) SendAudio(ctx context.Context, chat, quote string, data []byte, ptt bool) error {
	kind := "audio"
	if ptt {
		kind = "voice"
	}
	return m.record(ctx, chat, quote, kind, "", data)
}

func TestAIParityConverterActionMatrix(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable: native converter action matrix not proven")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe unavailable: native converter action matrix not proven")
	}
	sticker, err := os.ReadFile("../media/sticker/testdata/fixtures-vp8l.webp")
	if err != nil {
		t.Fatal(err)
	}
	video := bridgeTinyVideo(t)
	for _, tc := range []struct {
		target, command, kind, format string
		cost                          int64
	}{
		{"mp4", "tomp4", "video", "mp4", 3},
		{"video", "tomp4", "video", "mp4", 3},
		{"gif", "togif", "gif-play", "mp4", 3},
		{"image", "toimage", "image", "jpeg", 0},
		{"img", "toimage", "image", "jpeg", 0},
		{"jpg", "webp2jpg", "image", "jpeg", 1},
		{"jpeg", "webp2jpg", "image", "jpeg", 1},
		{"png", "webp2png", "image", "png", 1},
		{"audio", "toaudio", "audio", "mp3", 2},
		{"mp3", "tomp3", "audio", "mp3", 2},
		{"vn", "tovn", "voice", "opus", 2},
	} {
		t.Run(tc.target, func(t *testing.T) {
			a, replies := e2eApp(t)
			media := &converterActionMedia{}
			a.pending.cmdDeps.Media = media
			source, mime := video, "video/mp4"
			var event *events.Message
			id := "convert-action-" + tc.target
			if tc.kind == "image" {
				source, mime = sticker, "image/webp"
				event = dmEvent(id, passiveUser, passiveUser, "")
				event.Message = passiveQuoted(".rhin convert gambar", &waE2E.Message{StickerMessage: &waE2E.StickerMessage{Mimetype: proto.String(mime)}})
			} else {
				event = bridgeVideoEvent(id, passiveUser, passiveUser, ".rhin convert video")
			}
			downloads := 0
			a.pending.cmdDeps.DownloadMedia = func(_ context.Context, env ingest.Envelope) ([]byte, string, error) {
				downloads++
				if env.ChatJID != passiveUser || env.MessageID != id {
					t.Fatal("nested conversion lost real source identity")
				}
				return source, mime, nil
			}
			p := bridgeWireAction(t, a, bridgeActionCall(t, "action_convert_media", `{"to":"`+tc.target+`"}`))
			bridgeDispatch(t, a, event)
			if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_convert_media") || media.kind != tc.kind || media.chat != passiveUser || media.quote != id || len(replies.texts) != 0 {
				t.Fatalf("provider=%d output=%s chat=%s quote=%s replies=%v", len(p.reqs), media.kind, media.chat, media.quote, replies.texts)
			}
			switch tc.format {
			case "jpeg", "png":
				_, format, err := image.Decode(bytes.NewReader(media.data))
				if err != nil || format != tc.format {
					t.Fatalf("format=%s want=%s err=%v", format, tc.format, err)
				}
			case "mp4":
				if len(media.data) < 12 || string(media.data[4:8]) != "ftyp" {
					t.Fatal("video/GIF-play is not MP4")
				}
			case "mp3":
				if media.mime != "audio/mpeg" || len(media.data) == 0 {
					t.Fatal("MP3 output lost MIME/data")
				}
			case "opus":
				if !bytes.HasPrefix(media.data, []byte("OggS")) || !bytes.Contains(media.data, []byte("OpusHead")) {
					t.Fatal("voice output is not OGG/Opus")
				}
			}
			ledger := passiveLedger(t, a)
			want := 1
			if tc.cost > 0 {
				want++
			}
			if len(ledger) != want || ledger[0].Cost != 1 || ledger[0].Status != "committed" {
				t.Fatalf("AI/converter leases=%+v", ledger)
			}
			if tc.cost > 0 && (ledger[1].Command != tc.command || ledger[1].Cost != tc.cost || ledger[1].Status != "committed") {
				t.Fatalf("typed converter lease=%+v", ledger[1])
			}
			before := downloads
			if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate || len(passiveLedger(t, a)) != want || len(p.reqs) != 1 || downloads != before || media.sends != 1 {
				t.Fatal("redelivery replayed conversion")
			}
			if downloads == 0 {
				t.Fatal("conversion never read its source bytes")
			}
		})
	}
}
