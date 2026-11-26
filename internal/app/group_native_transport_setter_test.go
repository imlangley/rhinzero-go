// group_native_transport_setter_test.go — focused offline tests for the two
// profile-photo setters. The pinned whatsmeow method is replaced by a seam, so
// no client/socket is involved; the exact target JID, bytes and error cause
// are what these tests prove.
package app

import (
	"context"
	"errors"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

type photoWriteFake struct {
	calls  int
	jid    types.JID
	avatar []byte
	id     string
	err    error
}

func (f *photoWriteFake) SetGroupPhoto(_ context.Context, jid types.JID, avatar []byte) (string, error) {
	f.calls++
	f.jid = jid
	f.avatar = append([]byte(nil), avatar...)
	return f.id, f.err
}

func withPhotoWriter(t *testing.T, fn func(profilePictureWriter, context.Context, types.JID, []byte) (string, error)) {
	t.Helper()
	prev := setGroupPhoto
	setGroupPhoto = fn
	t.Cleanup(func() { setGroupPhoto = prev })
}

func TestSetGroupProfilePhotoTargetsGroupJID(t *testing.T) {
	fake := &photoWriteFake{id: "picture-1"}
	// Use the fake through the seam with the real arguments captured below.
	withPhotoWriter(t, func(_ profilePictureWriter, ctx context.Context, jid types.JID, avatar []byte) (string, error) {
		return fake.SetGroupPhoto(ctx, jid, avatar)
	})
	w := &waAdapter{client: &whatsmeow.Client{}}
	id, err := w.SetGroupProfilePhoto(context.Background(), "120363021212121212@g.us", []byte("jpeg"))
	if err != nil || id != "picture-1" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	if fake.calls != 1 || fake.jid.String() != "120363021212121212@g.us" {
		t.Fatalf("calls=%d jid=%q", fake.calls, fake.jid.String())
	}
	if string(fake.avatar) != "jpeg" {
		t.Fatalf("avatar = %q", fake.avatar)
	}
}

func TestSetGroupProfilePhotoRefusesNonGroupAndNilClient(t *testing.T) {
	fake := &photoWriteFake{}
	withPhotoWriter(t, func(_ profilePictureWriter, ctx context.Context, jid types.JID, avatar []byte) (string, error) {
		return fake.SetGroupPhoto(ctx, jid, avatar)
	})
	w := &waAdapter{client: &whatsmeow.Client{}}
	if _, err := w.SetGroupProfilePhoto(context.Background(), "628999000111@s.whatsapp.net", []byte("x")); err == nil {
		t.Fatal("non-group JID accepted")
	}
	if _, err := (&waAdapter{}).SetGroupProfilePhoto(context.Background(), "120363@g.us", []byte("x")); err == nil {
		t.Fatal("nil client accepted")
	}
	if fake.calls != 0 {
		t.Fatalf("setter called %d times for invalid request", fake.calls)
	}
}

func TestSetOwnProfilePhotoTargetsBotPN(t *testing.T) {
	fake := &photoWriteFake{id: "own-1"}
	withPhotoWriter(t, func(_ profilePictureWriter, ctx context.Context, jid types.JID, avatar []byte) (string, error) {
		return fake.SetGroupPhoto(ctx, jid, avatar)
	})
	w := &waAdapter{client: &whatsmeow.Client{}, botJID: "628999000111:11@s.whatsapp.net"}
	id, err := w.SetOwnProfilePhoto(context.Background(), []byte("jpeg"))
	if err != nil || id != "own-1" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	if fake.calls != 1 || fake.jid.String() != "628999000111@s.whatsapp.net" {
		t.Fatalf("calls=%d jid=%q, want bare PN", fake.calls, fake.jid.String())
	}
}

func TestSetOwnProfilePhotoRefusesLIDAndMissingIdentity(t *testing.T) {
	fake := &photoWriteFake{}
	withPhotoWriter(t, func(_ profilePictureWriter, ctx context.Context, jid types.JID, avatar []byte) (string, error) {
		return fake.SetGroupPhoto(ctx, jid, avatar)
	})
	for _, botJID := range []string{"", "555000111@lid", "120363@g.us"} {
		w := &waAdapter{client: &whatsmeow.Client{}, botJID: botJID}
		if _, err := w.SetOwnProfilePhoto(context.Background(), []byte("x")); err == nil {
			t.Fatalf("accepted bot JID %q", botJID)
		}
	}
	if fake.calls != 0 {
		t.Fatalf("setter called %d times for invalid identity", fake.calls)
	}
}

func TestProfilePhotoSettersPreserveHostAndContextErrors(t *testing.T) {
	sentinel := errors.New("host refused")
	fake := &photoWriteFake{err: sentinel}
	withPhotoWriter(t, func(_ profilePictureWriter, ctx context.Context, jid types.JID, avatar []byte) (string, error) {
		return fake.SetGroupPhoto(ctx, jid, avatar)
	})
	w := &waAdapter{client: &whatsmeow.Client{}, botJID: "628999000111@s.whatsapp.net"}
	if _, err := w.SetGroupProfilePhoto(context.Background(), "120363@g.us", []byte("x")); !errors.Is(err, sentinel) {
		t.Fatalf("group cause lost: %v", err)
	}
	if _, err := w.SetOwnProfilePhoto(context.Background(), []byte("x")); !errors.Is(err, sentinel) {
		t.Fatalf("own cause lost: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	before := fake.calls
	if _, err := w.SetGroupProfilePhoto(ctx, "120363@g.us", []byte("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("group ctx cause lost: %v", err)
	}
	if _, err := w.SetOwnProfilePhoto(ctx, []byte("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("own ctx cause lost: %v", err)
	}
	if fake.calls != before {
		t.Fatal("setter called after context cancellation")
	}
}

var (
	_ commands.GroupProfilePhotoSetter = (*waAdapter)(nil)
	_ commands.OwnProfilePhotoSetter   = (*waAdapter)(nil)
)
