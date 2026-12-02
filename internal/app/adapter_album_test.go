package app

import (
	"context"
	"errors"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/commands"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow/types"
)

var _ commands.GalleryAlbumMessenger = (*waAdapter)(nil)

func TestWAAdapterSendAlbumDelegates(t *testing.T) {
	sentinel := errors.New("prepare failed")
	to := types.NewJID("120363021212121212", types.GroupServer)
	sources := []wapkg.AlbumSource{
		func(context.Context) (wapkg.MediaSpec, error) { return wapkg.MediaSpec{}, sentinel },
		func(context.Context) (wapkg.MediaSpec, error) { return wapkg.MediaSpec{}, sentinel },
	}
	w := &waAdapter{sender: &wapkg.Sender{}}

	result, err := w.SendAlbum(context.Background(), to, sources)
	if !errors.Is(err, sentinel) {
		t.Fatalf("SendAlbum error = %v, want delegated prepare error", err)
	}
	if result.SendAttempted || result.ParentID != "" || result.Sent != 0 || len(result.IDs) != 0 {
		t.Fatalf("SendAlbum result = %+v, want empty pre-send result", result)
	}
}

func TestWAAdapterSendAlbumNilSender(t *testing.T) {
	to := types.NewJID("120363021212121212", types.GroupServer)
	sources := []wapkg.AlbumSource{
		func(context.Context) (wapkg.MediaSpec, error) { return wapkg.MediaSpec{}, nil },
	}
	w := &waAdapter{}

	result, err := w.SendAlbum(context.Background(), to, sources)
	if err == nil {
		t.Fatal("SendAlbum with nil sender: want error, got nil")
	}
	if result.SendAttempted || result.ParentID != "" || result.Sent != 0 || len(result.IDs) != 0 {
		t.Fatalf("SendAlbum result = %+v, want empty pre-send result", result)
	}
}
