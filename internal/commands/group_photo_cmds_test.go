// group_photo_cmds_test.go — focused offline tests for `.setppgc`. The
// transport is fake, the image is real, and no WhatsApp socket is opened.
package commands

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// photoTransportFake records the exact setter request. It rides the existing
// GroupLister seam via photoLister, as waAdapter does in production.
type photoTransportFake struct {
	groupCalls int
	ownCalls   int
	groupJID   string
	gotPhoto   []byte
	id         string
	err        error
}

func (f *photoTransportFake) SetGroupProfilePhoto(_ context.Context, jid string, photo []byte) (string, error) {
	f.groupCalls++
	f.groupJID = jid
	f.gotPhoto = append([]byte(nil), photo...)
	return f.id, f.err
}

func (f *photoTransportFake) SetOwnProfilePhoto(_ context.Context, photo []byte) (string, error) {
	f.ownCalls++
	f.gotPhoto = append([]byte(nil), photo...)
	return f.id, f.err
}

type photoLister struct {
	GroupLister
	*photoTransportFake
}

// realJPEGFixture is a genuinely encoded JPEG, so profilePhotoJPEG's bounded
// decode is exercised instead of a magic-byte stub.
func realJPEGFixture(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 16, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.NRGBA{R: 200, G: 40, B: 20, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func newPhotoHarness(t *testing.T) (*giHarness, *photoTransportFake) {
	t.Helper()
	h := newGIHarness(t)
	setter := &photoTransportFake{id: "pic-id"}
	h.deps.GroupLister = &photoLister{GroupLister: &fakeLister{}, photoTransportFake: setter}
	h.deps.Media = &nativeMedia{}
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return realJPEGFixture(t), "image/jpeg", nil
	}
	return h, setter
}

func photoEnv(cmd, args string) ingest.Envelope {
	return ingest.Envelope{
		Command: cmd, RawArgs: args, Args: strings.Fields(args),
		ChatJID: groupJID, SenderJID: "628999000111@s.whatsapp.net",
		Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
	}
}

func TestSetppgcRouteAndGuards(t *testing.T) {
	h := newGIHarness(t)
	route, ok := h.router.Lookup("setppgc")
	if !ok {
		t.Fatal("setppgc not registered as its own canonical route")
	}
	if route.Spec.Name != "setppgc" || !route.Spec.GroupOnly || !route.Spec.AdminOnly || !route.Spec.BotAdminRequired {
		t.Fatalf("setppgc route = %+v", route.Spec)
	}
	groupRoute, ok := h.router.Lookup("group")
	if !ok {
		t.Fatal("group route missing")
	}
	for _, alias := range groupRoute.Spec.Aliases {
		if alias == "setppgc" {
			t.Fatal("setppgc still a dead alias of .group")
		}
	}
}

func TestSetppgcRejectsMissingAndNonImageMedia(t *testing.T) {
	h, setter := newPhotoHarness(t)
	env := photoEnv("setppgc", "")
	env.Media.Kind = ingest.MediaNone
	if _, err := h.callEnv(env); !asUsage(err) {
		t.Fatalf("missing media err = %v, want UsageError", err)
	}
	env.Media.Kind = ingest.MediaVideo
	if _, err := h.callEnv(env); !asUsage(err) {
		t.Fatalf("video media err = %v, want UsageError", err)
	}
	if setter.groupCalls != 0 {
		t.Fatalf("setter called %d times for invalid media", setter.groupCalls)
	}
}

func TestSetppgcRejectsUndecodableMedia(t *testing.T) {
	h, setter := newPhotoHarness(t)
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return []byte("not-an-image"), "image/jpeg", nil
	}
	if _, err := h.callEnv(photoEnv("setppgc", "")); err == nil {
		t.Fatal("undecodable image accepted")
	}
	if setter.groupCalls != 0 {
		t.Fatal("setter called for undecodable image")
	}
}

func TestSetppgcHostFailureKeepsCauseAndReportsNoSuccess(t *testing.T) {
	h, setter := newPhotoHarness(t)
	sentinel := errors.New("host refused picture")
	setter.err = sentinel
	_, err := h.callEnv(photoEnv("setppgc", ""))
	if !errors.Is(err, sentinel) {
		t.Fatalf("host cause lost: %v", err)
	}
	if setter.groupCalls != 1 {
		t.Fatalf("setter calls = %d, want 1", setter.groupCalls)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("host failure produced replies: %v", h.msgr.replies)
	}
}

func TestSetppgcSuccessSendsNormalizedJPEG(t *testing.T) {
	h, setter := newPhotoHarness(t)
	_, err := h.callEnv(photoEnv("setppgc", ""))
	if err != nil {
		t.Fatalf("setppgc: %v", err)
	}
	if setter.groupCalls != 1 || setter.groupJID != groupJID {
		t.Fatalf("setter calls=%d jid=%q", setter.groupCalls, setter.groupJID)
	}
	img, format, err := image.Decode(bytes.NewReader(setter.gotPhoto))
	if err != nil || format != "jpeg" {
		t.Fatalf("setter payload format=%q err=%v", format, err)
	}
	if w, ht := img.Bounds().Dx(), img.Bounds().Dy(); w > profilePhotoSide || ht > profilePhotoSide {
		t.Fatalf("payload %dx%d exceeds %d box", w, ht, profilePhotoSide)
	}
	if len(h.msgr.replies) != 1 || !strings.Contains(h.msgr.replies[0], "foto profil grup berhasil diubah") {
		t.Fatalf("success replies = %v", h.msgr.replies)
	}
}

func TestGroupSubcommandSetppReachesSameSetter(t *testing.T) {
	h, setter := newPhotoHarness(t)
	if _, err := h.callEnv(photoEnv("group", "setpp")); err != nil {
		t.Fatalf(".group setpp: %v", err)
	}
	if setter.groupCalls != 1 {
		t.Fatalf("setter calls = %d, want 1", setter.groupCalls)
	}
}

func TestSetppgcWithoutTransportIsUsage(t *testing.T) {
	h, _ := newPhotoHarness(t)
	h.deps.GroupLister = &fakeLister{}
	if _, err := h.callEnv(photoEnv("setppgc", "")); !asUsage(err) {
		t.Fatalf("no transport err = %v, want UsageError", err)
	}
}

// Compile-time proof the fake rides the commands seam.
var _ GroupProfilePhotoSetter = (*photoTransportFake)(nil)
