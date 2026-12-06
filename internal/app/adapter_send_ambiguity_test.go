package app

// adapter_send_ambiguity_test.go - the adapter's send boundary. A confirmed
// send records a dispatcher effect; a possibly-delivered but unacked send marks
// no-retry so the deduper cannot replay it; a proven server rejection stays
// retryable. No live socket: the sender seams are injected.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

const sendBoundaryChat = "120363021212121212@g.us"

// runSendBoundary drives one admitted command whose handler calls send. It
// returns the dispatch result and whether the handler marked no-retry.
func runSendBoundary(t *testing.T, w *waAdapter, send func(context.Context) error) (dispatch.Result, bool) {
	t.Helper()
	w.db = openTestAppDB(t)
	reg := dispatch.NewRegistry()
	var noRetry bool
	if err := reg.Register(dispatch.RouteSpec{
		Name: "menu",
		Handler: func(hctx context.Context, _ *dispatch.CommandContext) error {
			err := send(hctx)
			noRetry = dispatch.NoRetryRequested(hctx)
			return err
		},
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	d := &dispatch.Dispatcher{
		Router:  reg.Freeze(),
		Credits: credits.NewService(w.db),
		DB:      w.db,
		Deduper: ingest.NewDeduper(0, 0, 0),
		Reply:   noopReply{},
		Config:  func() bool { return true },
		Logger:  slog.New(slog.DiscardHandler),
	}
	env := ingest.Envelope{MessageID: "SEND-1", ChatJID: sendBoundaryChat, SenderJID: "628111111111@s.whatsapp.net", Command: "menu"}
	return d.Dispatch(context.Background(), env, time.Now()), noRetry
}

func TestSendProtoEffectMarksBoundary(t *testing.T) {
	to := types.NewJID("120363021212121212", types.GroupServer)
	cases := []struct {
		name        string
		err         error
		wantNoRetry bool
		wantResult  dispatch.Result
	}{
		{"ack", nil, false, dispatch.ResultOK},
		{"ambiguous", &wapkg.SendAmbiguousError{Err: errors.New("ack timeout")}, true, dispatch.ResultFailed},
		{"server rejected", fmt.Errorf("%w 500", whatsmeow.ErrServerReturnedError), false, dispatch.ResultFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := &waAdapter{sendProto: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
				if tc.err != nil {
					return wapkg.SendResult{}, tc.err
				}
				return wapkg.SendResult{ID: "WAMID"}, nil
			}}
			got, noRetry := runSendBoundary(t, w, func(hctx context.Context) error {
				_, err := w.sendProtoEffect(hctx, to, &waE2E.Message{Conversation: proto.String("hi")}, nil)
				return err
			})
			if noRetry != tc.wantNoRetry || got != tc.wantResult {
				t.Fatalf("noRetry=%v result=%v, want %v/%v", noRetry, got, tc.wantNoRetry, tc.wantResult)
			}
		})
	}
}

func TestSendMediaEffectMarksBoundary(t *testing.T) {
	to := types.NewJID("120363021212121212", types.GroupServer)
	cases := []struct {
		name        string
		err         error
		wantNoRetry bool
		wantResult  dispatch.Result
	}{
		{"ack", nil, false, dispatch.ResultOK},
		{"ambiguous", &wapkg.SendAmbiguousError{Err: errors.New("disconnect after send")}, true, dispatch.ResultFailed},
		{"server rejected", fmt.Errorf("%w 500", whatsmeow.ErrServerReturnedError), false, dispatch.ResultFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := &waAdapter{sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
				if tc.err != nil {
					return wapkg.SendResult{}, tc.err
				}
				return wapkg.SendResult{ID: "WAMID"}, nil
			}}
			got, noRetry := runSendBoundary(t, w, func(hctx context.Context) error {
				_, err := w.sendMediaEffect(hctx, to, wapkg.MediaSpec{Kind: wapkg.MediaKindImage, Caption: "x"})
				return err
			})
			if noRetry != tc.wantNoRetry || got != tc.wantResult {
				t.Fatalf("noRetry=%v result=%v, want %v/%v", noRetry, got, tc.wantNoRetry, tc.wantResult)
			}
		})
	}
}
