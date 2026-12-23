package commands

import (
	"context"

	"go.mau.fi/whatsmeow/proto/waE2E"
)

// noopMessenger is embedded by fakes that only care about the replies.
type noopMessenger struct{}

func (noopMessenger) React(context.Context, string, string, string) error         { return nil }
func (noopMessenger) RevokeMessage(context.Context, string, string, string) error { return nil }
func (noopMessenger) Send(context.Context, string, *waE2E.Message) error          { return nil }
