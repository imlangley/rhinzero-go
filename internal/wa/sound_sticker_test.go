package wa

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func soundSpec(t *testing.T) MediaSpec {
	t.Helper()
	webp, err := os.ReadFile(filepath.Join("..", "media", "sticker", "testdata", "fixtures-animated.webp"))
	if err != nil {
		t.Fatal(err)
	}
	// Real FFmpeg libopus output: 200 ms mono silence, including Ogg CRCs/EOS.
	opus, err := base64.StdEncoding.DecodeString("T2dnUwACAAAAAAAAAAAIAMO1AAAAAH2I3G4BE09wdXNIZWFkAQE4AYC7AAAAAABPZ2dTAAAAAAAAAAAAAAgAw7UBAAAAjA56LQE9T3B1c1RhZ3MMAAAATGF2ZjYzLjcuMTAwAQAAAB0AAABlbmNvZGVyPUxhdmM2My4xNS4xMDAgbGlib3B1c09nZ1MABLgmAAAAAAAACADDtQIAAACQDYSTCwMDAwMDAwMDAwMD+P/++P/++P/++P/++P/++P/++P/++P/++P/++P/++P/++P/+")
	if err != nil {
		t.Fatal(err)
	}
	return MediaSpec{Kind: MediaKindSticker, Data: webp, MimeType: "image/webp", Sound: &SoundStickerAudio{Data: opus, DurationMS: 200, Waveform: make([]byte, 64)}, Quote: &ReplyKey{RemoteJID: "123@s.whatsapp.net", ID: "quote"}}
}

func TestSoundStickerUploadsAndProtoRoundtrip(t *testing.T) {
	spec := soundSpec(t)
	spec.Sound.Waveform[3] = 77
	responses := []whatsmeow.UploadResponse{
		{URL: "https://sticker", DirectPath: "/sticker", MediaKey: []byte("sticker-key"), FileSHA256: []byte("sticker-sha"), FileEncSHA256: []byte("sticker-enc"), FileLength: uint64(len(spec.Data))},
		{URL: "https://audio", DirectPath: "/audio", MediaKey: []byte("audio-key"), FileSHA256: []byte("audio-sha"), FileEncSHA256: []byte("audio-enc"), FileLength: uint64(len(spec.Sound.Data))},
	}
	calls := 0
	msg, err := prepareMedia(context.Background(), spec, func(_ context.Context, data []byte, kind whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
		wantKind, wantData := whatsmeow.MediaImage, spec.Data
		if calls == 1 {
			wantKind, wantData = whatsmeow.MediaAudio, spec.Sound.Data
		}
		if calls > 1 || kind != wantKind || !bytes.Equal(data, wantData) {
			t.Fatalf("wrong upload %d: %s", calls, kind)
		}
		resp := responses[calls]
		calls++
		return resp, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("uploads = %d", calls)
	}
	wire, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var decoded waE2E.Message
	if err := proto.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	sm := decoded.GetStickerMessage()
	am := sm.GetAudioMessage()
	if _, ok := sm.Audio.(*waE2E.StickerMessage_AudioMessage); !ok || am == nil {
		t.Fatal("typed audio oneof missing")
	}
	field := sm.ProtoReflect().Descriptor().Fields().ByName("audioMessage")
	if field == nil || field.Number() != 26 || len(sm.ProtoReflect().GetUnknown()) != 0 {
		t.Fatal("audio is not native field 26")
	}
	if !sm.GetIsAnimated() || sm.GetWidth() == 0 || sm.GetHeight() == 0 || sm.GetContextInfo().GetStanzaID() != "quote" {
		t.Fatal("animation/canvas/quote missing")
	}
	if !am.GetPTT() || am.GetMimetype() != "audio/ogg; codecs=opus" || am.GetSeconds() != 1 || !bytes.Equal(am.GetWaveform(), spec.Sound.Waveform) {
		t.Fatalf("audio fields: %+v", am)
	}
	if decoded.GetAudioMessage() != nil || decoded.GetAudioStickerMessage() != nil {
		t.Fatal("audio must be nested only")
	}
	for i, leaf := range []interface {
		GetURL() string
		GetDirectPath() string
		GetMediaKey() []byte
		GetFileSHA256() []byte
		GetFileEncSHA256() []byte
		GetFileLength() uint64
	}{sm, am} {
		r := responses[i]
		if leaf.GetURL() != r.URL || leaf.GetDirectPath() != r.DirectPath || leaf.GetFileLength() != r.FileLength || !bytes.Equal(leaf.GetMediaKey(), r.MediaKey) || !bytes.Equal(leaf.GetFileSHA256(), r.FileSHA256) || !bytes.Equal(leaf.GetFileEncSHA256(), r.FileEncSHA256) {
			t.Fatalf("upload keys mixed for leaf %d", i)
		}
	}
}

func TestSoundStickerSendUsesSenderHookAndPropagatesError(t *testing.T) {
	calls, hooks := 0, 0
	s := &Sender{upload: func(context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
		calls++
		return whatsmeow.UploadResponse{}, nil
	}}
	s.AddHook(func(_ types.JID, msg *waE2E.Message) *waE2E.Message {
		hooks++
		if msg.GetStickerMessage().GetAudioMessage() == nil {
			t.Fatal("hook missed combined proto")
		}
		return msg
	})
	_, err := s.SendMedia(context.Background(), types.NewJID("123", types.DefaultUserServer), soundSpec(t))
	if !errors.Is(err, whatsmeow.ErrNotConnected) || calls != 2 || hooks != 1 {
		t.Fatalf("send err=%v uploads=%d hooks=%d", err, calls, hooks)
	}
}

func TestSoundStickerInvalidBytesSkipBothUploads(t *testing.T) {
	for _, name := range []string{"empty-webp", "png", "truncated", "mp3", "empty-opus", "duration", "waveform", "wrong-kind"} {
		t.Run(name, func(t *testing.T) {
			spec := soundSpec(t)
			switch name {
			case "empty-webp":
				spec.Data = nil
			case "png":
				spec.Data = pngFixture(t)
			case "truncated":
				spec.Data = spec.Data[:len(spec.Data)-1]
			case "mp3":
				spec.Sound.Data = []byte("ID3not-opus")
			case "empty-opus":
				spec.Sound.Data = nil
			case "duration":
				spec.Sound.DurationMS = 10001
			case "waveform":
				spec.Sound.Waveform = nil
			case "wrong-kind":
				spec.Kind = MediaKindDocument
			}
			calls := 0
			_, err := prepareMedia(context.Background(), spec, func(context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
				calls++
				return whatsmeow.UploadResponse{}, nil
			})
			if err == nil || calls != 0 {
				t.Fatalf("invalid bytes uploaded: err=%v calls=%d", err, calls)
			}
		})
	}
}

func TestSoundStickerUploadFailuresPreserveCause(t *testing.T) {
	for _, failAt := range []int{1, 2} {
		calls := 0
		cause := errors.New("upload failed")
		_, err := prepareMedia(context.Background(), soundSpec(t), func(context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
			calls++
			if calls == failAt {
				return whatsmeow.UploadResponse{}, cause
			}
			return whatsmeow.UploadResponse{}, nil
		})
		if !errors.Is(err, cause) || calls != failAt {
			t.Fatalf("cause=%v calls=%d want=%d", err, calls, failAt)
		}
	}
}
