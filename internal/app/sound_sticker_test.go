package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

var _ commands.SoundStickerMessenger = (*waAdapter)(nil)

func TestAdapterSoundStickerCapturedOnlyAfterAcceptedSend(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint("fail=", fail), func(t *testing.T) {
			st := newPackStore(t)
			cause := errors.New("send failed")
			w := &waAdapter{logger: slog.New(slog.DiscardHandler), packCache: st.Store,
				sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
					if fail {
						return wapkg.SendResult{}, cause
					}
					return wapkg.SendResult{ID: "accepted"}, nil
				}}
			webp, audio := mustWebP(t, 91), []byte("opus-track")
			err := w.SendSoundSticker(context.Background(), packChat, "quoted", webp, audio, 1400, make([]byte, 64))
			if fail && !errors.Is(err, cause) {
				t.Fatalf("send err=%v", err)
			}
			stats, err := st.Stats(context.Background(), packChat)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := stats.Total, 1; fail {
				want = 0
				if got != want {
					t.Fatalf("captured=%d want=%d", got, want)
				}
			} else if got != want {
				t.Fatalf("captured=%d want=%d", got, want)
			}
			if !fail {
				gotWebP, sound, err := st.SoundSticker(context.Background(), packChat, pack.SoundKey(webp, audio))
				if err != nil || !bytes.Equal(gotWebP, webp) || !bytes.Equal(sound.Audio, audio) {
					t.Fatalf("stored webp=%v audio=%v err=%v", bytes.Equal(gotWebP, webp), bytes.Equal(sound.Audio, audio), err)
				}
			}
		})
	}
}

func TestAdapterSoundStickerCarriesBothPayloadsQuoteAndError(t *testing.T) {
	webp, opus, waveform := []byte("webp handed to validating Sender"), []byte("opus handed to validating Sender"), make([]byte, 64)
	cause := errors.New("send failed")
	calls := 0
	adapter := &waAdapter{sendMedia: func(_ context.Context, to types.JID, spec wapkg.MediaSpec) (wapkg.SendResult, error) {
		calls++
		if to.String() != "123@s.whatsapp.net" || spec.Kind != wapkg.MediaKindSticker || spec.MimeType != "image/webp" || !bytes.Equal(spec.Data, webp) || spec.Sound == nil || !bytes.Equal(spec.Sound.Data, opus) || spec.Sound.DurationMS != 1250 || !bytes.Equal(spec.Sound.Waveform, waveform) {
			t.Fatalf("spec=%+v", spec)
		}
		if spec.Quote == nil || spec.Quote.ID != "cmd" || spec.Quote.Participant != "" {
			t.Fatalf("quote=%+v", spec.Quote)
		}
		return wapkg.SendResult{}, cause
	}}
	ctx := context.Background()
	if err := adapter.SendSoundSticker(ctx, "123@s.whatsapp.net", "cmd", webp, opus, 1250, waveform); !errors.Is(err, cause) || calls != 1 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}

// A later failure exposes effect evidence through the real deduper: successful
// transport must not replay; rejected transport and progress must retry once.
func TestAdapterSoundStickerEffectEvidence(t *testing.T) {
	for _, name := range []string{"sound", "sticker", "image", "video", "audio", "audio-mime", "gif", "document", "proto", "reply", "interactive", "html", "revoke", "reply-quoted", "send-mentions", "leave", "leave-error", "mutation", "announce", "send-error", "proto-error", "mutation-error", "mutation-empty", "announce-error", "reaction"} {
		t.Run(name, func(t *testing.T) {
			cause := errors.New("transport rejected")
			w := &waAdapter{
				client: fakeClientWithOwnIDs("123@s.whatsapp.net", "456@lid"),
				sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
					if name == "send-error" {
						return wapkg.SendResult{}, cause
					}
					return wapkg.SendResult{ID: "accepted"}, nil
				},
				sendProto: func(_ context.Context, _ types.JID, msg *waE2E.Message, _ *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
					if name == "proto-error" {
						return wapkg.SendResult{}, cause
					}
					if name == "reply-quoted" {
						text := msg.GetExtendedTextMessage()
						if text == nil || text.GetText() != "result" || text.GetContextInfo().GetStanzaID() != "effect" || text.GetContextInfo().GetParticipant() != "123@s.whatsapp.net" || text.GetContextInfo().GetQuotedMessage() == nil {
							t.Fatalf("quoted ReplyText proto = %v", msg)
						}
					}
					return wapkg.SendResult{ID: "accepted"}, nil
				},
				setAnnounce: func(context.Context, types.JID, bool) error {
					if name == "announce-error" {
						return cause
					}
					return nil
				},
				leaveGroup: func(context.Context, types.JID) error {
					if name == "leave-error" {
						return cause
					}
					return nil
				},
				updateParticipants: func(_ context.Context, _ types.JID, users []types.JID, _ whatsmeow.ParticipantChange) ([]types.GroupParticipant, error) {
					if name == "mutation-empty" {
						return nil, nil
					}
					row := types.GroupParticipant{JID: users[0]}
					if name == "mutation-error" {
						row.Error = 403
					}
					return []types.GroupParticipant{row}, nil
				},
			}
			attempts := 0
			reg := dispatch.NewRegistry()
			if err := reg.Register(dispatch.RouteSpec{Name: "sound-effect", Handler: func(ctx context.Context, cc *dispatch.CommandContext) error {
				attempts++
				chat, id := cc.Envelope.ChatJID, cc.Envelope.MessageID
				var err error
				switch name {
				case "sound", "send-error":
					err = w.SendSoundSticker(ctx, chat, id, []byte("webp"), []byte("opus"), 200, make([]byte, 64))
				case "sticker":
					err = w.SendSticker(ctx, chat, "", []byte("webp"))
				case "image":
					err = w.SendImage(ctx, chat, id, "", []byte("image"))
				case "video":
					err = w.SendVideo(ctx, chat, id, "", []byte("video"))
				case "audio":
					err = w.SendAudio(ctx, chat, id, []byte("audio"), true)
				case "audio-mime":
					err = w.SendAudioMime(ctx, chat, id, "audio/mpeg", []byte("audio"))
				case "gif":
					err = w.SendVideoGif(ctx, chat, id, []byte("\x00\x00\x00\x18ftypmp42"))
				case "document":
					err = w.SendDocument(ctx, chat, id, "file.txt", "text/plain", []byte("text"))
				case "proto", "proto-error":
					err = w.Send(ctx, chat, &waE2E.Message{})
				case "interactive":
					err = w.SendInteractive(ctx, chat, &waE2E.Message{})
				case "html":
					err = w.SendRichHTML(ctx, chat, &waE2E.Message{})
				case "revoke":
					err = w.RevokeMessage(ctx, chat, "", "target")
				case "send-mentions":
					err = w.SendMentions(ctx, chat, "", "", "hello", nil)
				case "leave", "leave-error":
					err = w.LeaveGroup(ctx, "123@g.us")
				case "reply", "reply-quoted":
					quotedID, quotedSender := "", ""
					if name == "reply-quoted" {
						quotedID, quotedSender = id, cc.Envelope.SenderJID
					}
					err = w.ReplyText(ctx, chat, quotedID, quotedSender, "result")
				case "mutation", "mutation-error", "mutation-empty":
					err = w.GroupKick(ctx, "123@g.us", chat)
				case "announce", "announce-error":
					err = w.GroupSetOpen(ctx, "123@g.us", true)
				case "reaction":
					err = w.React(ctx, chat, id, "⏳")
				}
				if err != nil {
					return err
				}
				return errors.New("later settlement failed")
			}}); err != nil {
				t.Fatal(err)
			}
			d := &dispatch.Dispatcher{Router: reg.Freeze(), Credits: credits.NewService(nil), Owner: func(string, string) bool { return true }, Deduper: ingest.NewDeduper(0, 0, 0), Reply: noopReply{}}
			env := ingest.Envelope{ChatJID: "123@s.whatsapp.net", SenderJID: "123@s.whatsapp.net", MessageID: "effect", Command: "sound-effect", Kind: ingest.KindMessage}
			if name == "reply-quoted" {
				env.Raw = &waE2E.Message{Conversation: proto.String("command leaf")}
			}
			now := time.Now()
			if result := d.Dispatch(context.Background(), env, now); result != dispatch.ResultFailed {
				t.Fatalf("first = %v", result)
			}
			want := dispatch.ResultDuplicate
			wantAttempts := 1
			if name == "send-error" || name == "proto-error" || name == "leave-error" || name == "mutation-error" || name == "mutation-empty" || name == "announce-error" || name == "reaction" {
				want, wantAttempts = dispatch.ResultFailed, 2
			}
			if result := d.Dispatch(context.Background(), env, now); result != want || attempts != wantAttempts {
				t.Fatalf("redelivery=%v attempts=%d want=%v/%d", result, attempts, want, wantAttempts)
			}
		})
	}
}
