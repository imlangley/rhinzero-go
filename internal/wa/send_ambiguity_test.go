package wa

// send_ambiguity_test.go - the send boundary: an attempt whose delivery is
// unknown must be distinguishable from a provably pre-send failure or a proven
// server rejection. No socket or whatsmeow client is used; the send/upload
// seams are injected.

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func sendProtoError(t *testing.T, err error) error {
	t.Helper()
	s := &Sender{send: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (SendResult, error) {
		return SendResult{}, err
	}}
	_, got := s.SendProto(context.Background(), types.NewJID("123", types.DefaultUserServer),
		&waE2E.Message{Conversation: proto.String("hi")}, nil)
	return got
}

// TestSendProtoAmbiguousAttemptIsNoRetry proves an attempt that reached the
// socket boundary but got no acknowledgement is flagged ambiguous (so the
// dispatcher can mark no-retry) while the original cause stays in the chain.
func TestSendProtoAmbiguousAttemptIsNoRetry(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"ack timeout", whatsmeow.ErrMessageTimedOut},
		{"disconnect", &whatsmeow.DisconnectedError{Action: "message send"}},
		{"context canceled", context.Canceled},
		{"client disconnect after attempt", whatsmeow.ErrNotConnected},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sendProtoError(t, tc.err)
			if !IsSendAmbiguous(got) {
				t.Fatalf("err = %v, want ambiguous", got)
			}
			if !errors.Is(got, tc.err) {
				t.Fatalf("err = %v, want cause %v preserved", got, tc.err)
			}
		})
	}
}

// TestSendProtoServerRejectionStaysRetryable proves a proven server rejection
// is not ambiguous: nothing was delivered, so a replay/fallback is safe.
func TestSendProtoServerRejectionStaysRetryable(t *testing.T) {
	got := sendProtoError(t, fmt.Errorf("%w 400", whatsmeow.ErrServerReturnedError))
	if IsSendAmbiguous(got) {
		t.Fatalf("server rejection marked ambiguous: %v", got)
	}
	if !errors.Is(got, whatsmeow.ErrServerReturnedError) {
		t.Fatalf("err = %v, want ErrServerReturnedError preserved", got)
	}
}

// TestSendProtoPreSendFailureStaysRetryable proves pre-send sentinels remain
// replayable even when they surface from the send call.
func TestSendProtoPreSendFailureStaysRetryable(t *testing.T) {
	for _, sentinel := range []error{
		whatsmeow.ErrNoSession,
		whatsmeow.ErrNoPermissionInGroup,
		whatsmeow.ErrRecipientNotOnWhatsApp,
	} {
		got := sendProtoError(t, sentinel)
		if IsSendAmbiguous(got) {
			t.Fatalf("%v marked ambiguous", sentinel)
		}
		if !errors.Is(got, sentinel) {
			t.Fatalf("err = %v, want %v", got, sentinel)
		}
	}
}

// TestSendProtoNoClientIsPreSend proves the client-nil check fails before any
// attempt and therefore stays retryable.
func TestSendProtoNoClientIsPreSend(t *testing.T) {
	s := &Sender{}
	_, err := s.SendProto(context.Background(), types.NewJID("123", types.DefaultUserServer),
		&waE2E.Message{Conversation: proto.String("hi")}, nil)
	if !errors.Is(err, whatsmeow.ErrNotConnected) || IsSendAmbiguous(err) {
		t.Fatalf("err = %v, want pre-send ErrNotConnected", err)
	}
}

// TestSendMediaUploadFailureIsPreSend proves a failed upload is preparation,
// not an attempted send, so it must not be marked no-retry.
func TestSendMediaUploadFailureIsPreSend(t *testing.T) {
	boom := errors.New("upload failed")
	s := &Sender{upload: func(context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
		return whatsmeow.UploadResponse{}, boom
	}}
	_, err := s.SendMedia(context.Background(), types.NewJID("123", types.DefaultUserServer),
		MediaSpec{Kind: MediaKindImage, Data: pngFixture(t)})
	if IsSendAmbiguous(err) {
		t.Fatalf("upload failure marked ambiguous: %v", err)
	}
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want upload cause", err)
	}
}
