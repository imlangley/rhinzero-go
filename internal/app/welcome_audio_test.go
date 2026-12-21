// welcome_audio_test.go — the optional join/leave audio send stays ordered
// after the primary notice, never claims success on failure, and obeys cancel.
package app

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/store"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func audioTestWelcomer(t *testing.T, db *store.DB, sends *[]*waE2E.Message, fetchErr error) (*welcomer, *[]string) {
	t.Helper()
	fetches := make([]string, 0)
	w := &welcomer{
		db: db, logger: slog.New(slog.DiscardHandler),
		audioPickFn: func(urls []string) string { return urls[0] },
		audioFetchFn: func(ctx context.Context, raw string) ([]byte, error) {
			fetches = append(fetches, raw)
			if fetchErr != nil {
				return nil, fetchErr
			}
			return []byte("ID3\x04\x00\x00\x00\x00\x00\x00"), nil
		},
		prepareFn: func(ctx context.Context, data []byte, mime, caption string) (*waE2E.Message, error) {
			if mime != noticeAudioMIME || caption != "" {
				t.Fatalf("audio prepare mime/caption = %q/%q", mime, caption)
			}
			return &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
				Mimetype: proto.String(mime),
			}}, nil
		},
		sendFn: func(ctx context.Context, to types.JID, msg *waE2E.Message) error {
			*sends = append(*sends, msg)
			return nil
		},
	}
	return w, &fetches
}

func TestNoticeAudioSendsAfterPrimaryNotice(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, store.Options{AppDataPath: filepath.Join(t.TempDir(), "audio.sqlite")})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	const welcomeURL = "https://cdn.example/welcome.mp3"
	const leaveURL = "https://cdn.example/leave.mp3"
	if err := db.AppendAudioURL(ctx, store.WelcomeAudioList, welcomeURL); err != nil {
		t.Fatalf("append welcome: %v", err)
	}
	if err := db.AppendAudioURL(ctx, store.LeaveAudioList, leaveURL); err != nil {
		t.Fatalf("append leave: %v", err)
	}
	sends := make([]*waE2E.Message, 0)
	w, fetches := audioTestWelcomer(t, db, &sends, nil)

	notice := welcomeNotice{ChatJID: "120363000000000001@g.us", Type: noticeTypeText, Text: "halo", Mentions: []string{"6281111@s.whatsapp.net"}}
	w.send(ctx, notice)
	if len(sends) != 2 {
		t.Fatalf("welcome sends = %d, want primary + audio", len(sends))
	}
	if sends[0].GetExtendedTextMessage() == nil || sends[1].GetAudioMessage() == nil {
		t.Fatalf("send order = text:%v audio:%v", sends[0].GetExtendedTextMessage() != nil, sends[1].GetAudioMessage() != nil)
	}
	if got := sends[1].GetAudioMessage().GetMimetype(); got != "audio/mpeg" {
		t.Fatalf("audio MIME = %q", got)
	}
	if len(*fetches) != 1 || (*fetches)[0] != welcomeURL {
		t.Fatalf("fetches = %v, want welcome URL", *fetches)
	}

	sends, *fetches = nil, nil
	notice.IsLeave = true
	w.send(ctx, notice)
	if len(sends) != 2 || len(*fetches) != 1 || (*fetches)[0] != leaveURL {
		t.Fatalf("leave sends=%d fetches=%v", len(sends), *fetches)
	}
}

func TestNoticeAudioFetchRejectsPrivateURLAndEmptyListIsNoSend(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, store.Options{AppDataPath: filepath.Join(t.TempDir(), "audio.sqlite")})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	// Production runtime fetch keeps the SSRF guard even if a row was written
	// by an older build. Literal private addresses are refused before dial.
	if _, err := noticeAudioFetch(ctx, "http://127.0.0.1/x.mp3", mediaAudioVideoCap); !errors.Is(err, aitools.ErrPrivateAddress) {
		t.Fatalf("private fetch err = %v, want ErrPrivateAddress", err)
	}

	sends := make([]*waE2E.Message, 0)
	w, fetches := audioTestWelcomer(t, db, &sends, nil)
	notice := welcomeNotice{ChatJID: "120363000000000001@g.us", Type: noticeTypeText, Text: "halo"}
	w.send(ctx, notice)
	if len(sends) != 1 || len(*fetches) != 0 {
		t.Fatalf("empty list sends=%d fetches=%v", len(sends), *fetches)
	}
}

func TestNoticeAudioFailureAndCancelDoNotClaimSuccess(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, store.Options{AppDataPath: filepath.Join(t.TempDir(), "audio.sqlite")})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if err := db.AppendAudioURL(ctx, store.WelcomeAudioList, "https://cdn.example/welcome.mp3"); err != nil {
		t.Fatalf("append: %v", err)
	}
	notice := welcomeNotice{ChatJID: "120363000000000001@g.us", Type: noticeTypeText, Text: "halo"}

	t.Run("primary failure skips audio", func(t *testing.T) {
		sends := make([]*waE2E.Message, 0)
		w, fetches := audioTestWelcomer(t, db, &sends, nil)
		w.sendFn = func(ctx context.Context, to types.JID, msg *waE2E.Message) error {
			sends = append(sends, msg)
			return errors.New("send failed")
		}
		w.send(ctx, notice)
		if len(sends) != 1 || len(*fetches) != 0 {
			t.Fatalf("sends=%d fetches=%v", len(sends), *fetches)
		}
	})

	t.Run("cancel after primary skips audio", func(t *testing.T) {
		sends := make([]*waE2E.Message, 0)
		w, fetches := audioTestWelcomer(t, db, &sends, nil)
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		w.sendFn = func(ctx context.Context, to types.JID, msg *waE2E.Message) error {
			sends = append(sends, msg)
			cancel()
			return nil
		}
		w.send(cctx, notice)
		if len(sends) != 1 || len(*fetches) != 0 {
			t.Fatalf("sends=%d fetches=%v", len(sends), *fetches)
		}
	})

	t.Run("audio fetch failure keeps primary", func(t *testing.T) {
		sends := make([]*waE2E.Message, 0)
		w, fetches := audioTestWelcomer(t, db, &sends, errors.New("fetch failed"))
		w.send(ctx, notice)
		if len(sends) != 1 || len(*fetches) != 1 {
			t.Fatalf("sends=%d fetches=%v", len(sends), *fetches)
		}
	})
}

func TestNoticeAudioFetchTimeoutDoesNotBlockNotice(t *testing.T) {
	prev := nativeFetchTimeout
	nativeFetchTimeout = 25 * time.Millisecond
	t.Cleanup(func() { nativeFetchTimeout = prev })

	ctx := context.Background()
	db, err := store.Open(ctx, store.Options{AppDataPath: filepath.Join(t.TempDir(), "audio-timeout.sqlite")})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if err := db.AppendAudioURL(ctx, store.WelcomeAudioList, "https://cdn.example/slow.mp3"); err != nil {
		t.Fatalf("append: %v", err)
	}
	sends := make([]*waE2E.Message, 0)
	w, _ := audioTestWelcomer(t, db, &sends, nil)
	started := make(chan struct{}, 1)
	w.audioFetchFn = func(ctx context.Context, _ string) ([]byte, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	start := time.Now()
	w.send(ctx, welcomeNotice{ChatJID: "120363000000000001@g.us", Type: noticeTypeText, Text: "halo"})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("stalled audio fetch blocked notice for %s", elapsed)
	}
	select {
	case <-started:
	default:
		t.Fatal("audio fetch was not attempted")
	}
	if len(sends) != 1 {
		t.Fatalf("sends = %d, want primary notice only", len(sends))
	}
}
