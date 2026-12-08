package app

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestRuntimeCustomResponseSameChatAndDedupe(t *testing.T) {
	for _, group := range []bool{false, true} {
		t.Run(map[bool]string{false: "dm", true: "group"}[group], func(t *testing.T) {
			a, reply := moderationTestApp(t)
			a.Dispatcher.Reply = reply
			ctx := context.Background()
			chat := "6282223334444@s.whatsapp.net"
			if group {
				chat = "6282223334444@g.us"
			}
			payload, err := proto.Marshal(&waE2E.Message{Conversation: proto.String("stored reply")})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.Store.PutCustomResponse(ctx, chat, "halosemua", "text", payload); err != nil {
				t.Fatal(err)
			}
			evt := dmEvent("custom-1", chat, "6281111111111@s.whatsapp.net", "halo semua")
			if group {
				evt = groupEvent("custom-1", chat, "6281111111111@s.whatsapp.net", "halo semua")
			}
			if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultOK {
				t.Fatalf("custom response result: %v", got)
			}
			if len(reply.sent) != 1 || reply.sent[0].GetConversation() != "stored reply" {
				t.Fatalf("sent: %v", reply.sent)
			}
			if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultDuplicate || len(reply.sent) != 1 {
				t.Fatalf("redelivery result=%v sends=%d", got, len(reply.sent))
			}
			other := dmEvent("custom-other", "6284443332222@s.whatsapp.net", "6281111111111@s.whatsapp.net", "halo semua")
			a.HandleInboundMessage(ctx, other)
			if len(reply.sent) != 1 {
				t.Fatal("stored response leaked to another chat")
			}
		})
	}
}

func TestRuntimeCustomDMRespectsPrivateMode(t *testing.T) {
	a, reply := moderationTestApp(t)
	a.Dispatcher.Reply = reply
	a.Dispatcher.Config = func() bool { return false }
	ctx := context.Background()
	chat := "6282223334444@s.whatsapp.net"
	payload, err := proto.Marshal(&waE2E.Message{Conversation: proto.String("private reply")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.PutCustomResponse(ctx, chat, "halo", "text", payload); err != nil {
		t.Fatal(err)
	}
	a.HandleInboundMessage(ctx, dmEvent("private-custom", chat, "6281111111111@s.whatsapp.net", "halo"))
	if len(reply.sent) != 0 {
		t.Fatal("custom reply bypassed private-mode admission")
	}
}

func TestRuntimeCustomGroupDoesNotBypassMute(t *testing.T) {
	a, reply := moderationTestApp(t)
	a.Dispatcher.Reply = reply
	ctx := context.Background()
	chat := "6282223334444@g.us"
	payload, err := proto.Marshal(&waE2E.Message{Conversation: proto.String("muted reply")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.PutCustomResponse(ctx, chat, "halo", "text", payload); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.SetGroupFeature(ctx, chat, func(f *store.GroupFeatures) { f.Mute = true }); err != nil {
		t.Fatal(err)
	}
	a.HandleInboundMessage(ctx, groupEvent("muted-custom", chat, "6281111111111@s.whatsapp.net", "halo"))
	if len(reply.sent) != 0 {
		t.Fatal("custom reply bypassed group moderation")
	}
}

func TestRuntimeCustomMappingDoesNotBorrowOwnerPermissions(t *testing.T) {
	a, reply := moderationTestApp(t)
	a.Dispatcher.Reply = reply
	ctx := context.Background()
	chat := "6282223334444@g.us"
	digest := make([]byte, 32)
	digest[0] = 17
	if _, err := a.Store.PutCustomMediaCommand(ctx, chat, base64.StdEncoding.EncodeToString(digest), "setrespon", "halo"); err != nil {
		t.Fatal(err)
	}
	evt := groupEvent("custom-owner-route", chat, "6281111111111@s.whatsapp.net", "")
	evt.Message = &waE2E.Message{ImageMessage: &waE2E.ImageMessage{FileSHA256: digest}}
	if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultGuardRejected {
		t.Fatalf("mapped owner-only route result: %v", got)
	}
	if !strings.Contains(strings.Join(reply.replies, "\n"), "khusus owner") {
		t.Fatalf("missing owner-guard reply: %v", reply.replies)
	}
}

func TestCustomResponseWithoutReplySurfaceFails(t *testing.T) {
	a, _ := moderationTestApp(t)
	ctx := context.Background()
	chat := "6282223334444@s.whatsapp.net"
	payload, err := proto.Marshal(&waE2E.Message{Conversation: proto.String("hello")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.PutCustomResponse(ctx, chat, "halo", "text", payload); err != nil {
		t.Fatal(err)
	}
	_, handled, result := a.applyCustomAdmitted(ctx, &dispatch.Dispatcher{}, ingest.Envelope{ChatJID: chat, RawText: "halo"}, false, true)
	if !handled || result != dispatch.ResultFailed {
		t.Fatalf("missing transport reported success: handled=%v result=%v", handled, result)
	}
}
