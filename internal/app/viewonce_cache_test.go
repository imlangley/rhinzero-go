package app

import (
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestViewOnceCacheRetainsAndClones(t *testing.T) {
	c := newViewOnceCache()
	leaf := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{DirectPath: proto.String("/v1/media/vo")}}
	c.remember("chat@g.us", "VO1", leaf, time.Now())
	leaf.ImageMessage.DirectPath = proto.String("mutated")
	got := c.get("chat@g.us", "VO1")
	if got == nil || got.GetImageMessage().GetDirectPath() != "/v1/media/vo" {
		t.Fatalf("retained payload = %v, want an owned clone", got)
	}
	if !c.has("chat@g.us", "VO1") {
		t.Fatal("get consumed the retained payload")
	}
}

func TestViewOnceCacheExpires(t *testing.T) {
	c := newViewOnceCache()
	c.remember("chat@g.us", "VO1", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}, time.Now())
	c.mu.Lock()
	c.chats["chat@g.us"]["VO1"].stamped = time.Now().Add(-viewOnceTTL - time.Second)
	c.mu.Unlock()
	if got := c.get("chat@g.us", "VO1"); got != nil {
		t.Fatal("expired payload returned")
	}
	if c.has("chat@g.us", "VO1") {
		t.Fatal("expired payload retained")
	}
}

func TestWithViewOnceQuotedFillsMissingPayload(t *testing.T) {
	c := newViewOnceCache()
	leaf := &waE2E.Message{VideoMessage: &waE2E.VideoMessage{DirectPath: proto.String("/v1/media/vo-video")}}
	c.remember("chat@g.us", "VO1", leaf, time.Now())
	env := withViewOnceQuoted(ingest.Envelope{
		ChatJID: "chat@g.us",
		Quoted:  &ingest.QuotedMessage{StanzaID: "VO1"},
	}, c.get)
	if env.Quoted == nil || env.Quoted.RawQuoted == nil {
		t.Fatal("quoted payload not filled")
	}
	if env.Quoted.Media.Kind != ingest.MediaVideo {
		t.Fatalf("quoted media kind = %v, want video", env.Quoted.Media.Kind)
	}
}
