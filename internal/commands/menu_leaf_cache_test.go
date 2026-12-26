package commands

import (
	"context"
	"testing"
	"time"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

type countingPreparer struct{ uploads int }

func (p *countingPreparer) PrepareMediaLeaf(context.Context, string, []byte) (*waE2E.Message, error) {
	p.uploads++
	return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{URL: proto.String("https://cdn/menu.jpg")}}, nil
}

func TestMenuPictureUploadsOnceUntilItChanges(t *testing.T) {
	var c menuLeafCache
	p := &countingPreparer{}
	get := func(data string) *waE2E.ImageMessage {
		t.Helper()
		leaf, err := c.prepare(context.Background(), p, "image", []byte(data))
		if err != nil {
			t.Fatal(err)
		}
		return leaf.GetImageMessage()
	}
	get("a").JPEGThumbnail = []byte("edited by one caller")
	if again := get("a"); p.uploads != 1 || len(again.JPEGThumbnail) != 0 || again.GetURL() == "" {
		t.Fatalf("second menu: %d uploads, leaf %v", p.uploads, again)
	}
	get("b")
	if p.uploads != 2 {
		t.Fatalf("a new picture made %d uploads, want 2", p.uploads)
	}
	c.at = time.Now().Add(-menuLeafTTL)
	get("b")
	if p.uploads != 3 {
		t.Fatalf("an expired picture made %d uploads, want 3", p.uploads)
	}
}
