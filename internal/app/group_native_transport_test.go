// group_native_transport_test.go - focused, offline tests for the native group
// transport. No whatsmeow socket: the profile-photo fetch seam and the pure
// projection/validation helpers are exercised directly, and the nil-client
// guard proves no panic / no guessed identity when the transport is absent.
//
// The image fixtures are REAL encoded PNGs generated in-process, so the full
// decode guard is genuinely exercised: a valid PNG must pass, and a TRUNCATED
// one (which still carries the 8-byte signature a magic sniff accepts) must be
// rejected.
package app

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/url"
	"strings"
	"testing"
	"time"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/ai/vision"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"go.mau.fi/whatsmeow/types"
)

// withPhotoFetch swaps the SSRF-safe fetch seam for one test.
func withPhotoFetch(t *testing.T, fn func(context.Context, string, int) ([]byte, error)) {
	t.Helper()
	prev := profilePhotoFetch
	profilePhotoFetch = fn
	t.Cleanup(func() { profilePhotoFetch = prev })
}

// realPNG returns a genuinely encoded, small PNG.
func realPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{R: 12, G: 200, B: 40, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestProfilePhotoNilClientErrors(t *testing.T) {
	w := &waAdapter{} // no client
	if _, _, _, err := w.ProfilePhoto(context.Background(), "6281@s.whatsapp.net"); err == nil {
		t.Fatal("want error when client is nil")
	}
	if _, err := w.InviteInfo(context.Background(), "Code1"); err == nil {
		t.Fatal("want error when client is nil")
	}
}

// A real PNG passes the full-decode guard and yields a decoder-derived MIME.
func TestFetchBoundedProfilePhotoValidPNG(t *testing.T) {
	payload := realPNG(t, 8, 8)
	withPhotoFetch(t, func(_ context.Context, _ string, max int) ([]byte, error) {
		if max != vision.MaxImageBytes {
			t.Fatalf("cap = %d, want MaxImageBytes", max)
		}
		return payload, nil
	})
	data, mime, err := fetchBoundedProfilePhoto(context.Background(), "https://cdn.example/x")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(data, payload) {
		t.Fatal("payload not returned verbatim")
	}
	if mime != "image/png" {
		t.Fatalf("mime = %q, want image/png from the decoder", mime)
	}
}

// The regression this file exists for: a truncated PNG keeps the 8-byte
// signature (so http.DetectContentType still says image/png) but must FAIL.
func TestFetchBoundedProfilePhotoRejectsTruncatedPNG(t *testing.T) {
	full := realPNG(t, 8, 8)
	truncated := full[:12] // signature + IHDR start only
	if sniff := sniffMime(truncated); !strings.HasPrefix(sniff, "image/") {
		t.Fatalf("fixture is not signature-sniffable: %q", sniff)
	}
	withPhotoFetch(t, func(_ context.Context, _ string, _ int) ([]byte, error) {
		return truncated, nil
	})
	if _, _, err := fetchBoundedProfilePhoto(context.Background(), "https://cdn.example/t"); err == nil {
		t.Fatal("truncated PNG accepted by the full-decode guard")
	}
}

// sniffMime mirrors the old magic-byte check to prove the fixture would have
// slipped through a sniff-only guard.
func sniffMime(data []byte) string {
	if len(data) < 8 || !bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}) {
		return ""
	}
	return "image/png"
}

func TestFetchBoundedProfilePhotoRejectsOversize(t *testing.T) {
	withPhotoFetch(t, func(_ context.Context, _ string, _ int) ([]byte, error) {
		return make([]byte, vision.MaxImageBytes+1), nil
	})
	if _, _, err := fetchBoundedProfilePhoto(context.Background(), "https://cdn.example/huge"); err == nil {
		t.Fatal("over-cap payload accepted")
	}
}

func TestFetchBoundedProfilePhotoRejectsNonImage(t *testing.T) {
	withPhotoFetch(t, func(_ context.Context, _ string, _ int) ([]byte, error) {
		return []byte("<html>nope</html>"), nil
	})
	if _, _, err := fetchBoundedProfilePhoto(context.Background(), "https://cdn.example/err"); err == nil {
		t.Fatal("non-image payload accepted")
	}
}

// A signed photo URL must never reach an error string, while the cause is kept
// for errors.Is/As.
func TestSanitizePhotoFetchErrorStripsURLKeepsCause(t *testing.T) {
	sentinel := errors.New("ssrf-blocked")
	signed := "https://mmg.whatsapp.net/v/t62/x?oh=SECRETTOKEN&oe=1"
	wrapped := &url.Error{Op: "Get", URL: signed, Err: sentinel}

	sanitized := aitools.SanitizeURLError(wrapped)
	if strings.Contains(sanitized.Error(), "SECRETTOKEN") || strings.Contains(sanitized.Error(), "mmg.whatsapp.net") {
		t.Fatalf("signed URL leaked: %v", sanitized)
	}
	if !errors.Is(sanitized, sentinel) {
		t.Fatalf("cause lost after sanitizing: %v", sanitized)
	}

	// And through the fetch path, the surfaced error carries no URL either.
	withPhotoFetch(t, func(_ context.Context, _ string, _ int) ([]byte, error) { return nil, wrapped })
	_, _, err := fetchBoundedProfilePhoto(context.Background(), signed)
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "SECRETTOKEN") {
		t.Fatalf("token leaked through the fetch path: %v", err)
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("cause lost through the fetch path: %v", err)
	}
}

func TestFetchBoundedProfilePhotoPreservesContextCancel(t *testing.T) {
	withPhotoFetch(t, func(_ context.Context, _ string, _ int) ([]byte, error) {
		return nil, context.Canceled
	})
	_, _, err := fetchBoundedProfilePhoto(context.Background(), "https://cdn.example/c")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled preserved, got %v", err)
	}
}

func TestFetchBoundedProfilePhotoTimesOutWithoutBlocking(t *testing.T) {
	prev := nativeFetchTimeout
	nativeFetchTimeout = 25 * time.Millisecond
	t.Cleanup(func() { nativeFetchTimeout = prev })

	started := make(chan struct{}, 1)
	withPhotoFetch(t, func(ctx context.Context, _ string, _ int) ([]byte, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	start := time.Now()
	_, _, err := fetchBoundedProfilePhoto(context.Background(), "https://cdn.example/slow")
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("stalled profile fetch blocked for %s", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	select {
	case <-started:
	default:
		t.Fatal("profile fetch was not attempted")
	}
}

func TestInviteDetailFromInfoProjectsPublicFieldsOnly(t *testing.T) {
	gi := &types.GroupInfo{
		JID:              types.NewJID("1203630", types.GroupServer),
		OwnerJID:         types.NewJID("628999", types.DefaultUserServer),
		GroupName:        types.GroupName{Name: "Grup Uji"},
		GroupTopic:       types.GroupTopic{Topic: "deskripsi"},
		GroupAnnounce:    types.GroupAnnounce{IsAnnounce: true},
		GroupLocked:      types.GroupLocked{IsLocked: true},
		ParticipantCount: 5,
		Participants: []types.GroupParticipant{
			{JID: types.NewJID("628111", types.DefaultUserServer), PhoneNumber: types.NewJID("628111", types.DefaultUserServer)},
		},
	}
	det := inviteDetailFromInfo(gi)
	if det.JID != "1203630@g.us" || det.Subject != "Grup Uji" || det.Owner != "628999@s.whatsapp.net" {
		t.Fatalf("bad projection: %+v", det)
	}
	if !det.Announce || !det.Locked || det.Size != 5 {
		t.Fatalf("flags/size wrong: %+v", det)
	}
	// GroupInviteDetail has no participant field at all: no phone/name leak.
	if strings.Contains(det.Owner, ",") {
		t.Fatalf("owner field polluted: %q", det.Owner)
	}
}

func TestInviteDetailFromInfoEmptyOwner(t *testing.T) {
	gi := &types.GroupInfo{JID: types.NewJID("1203630", types.GroupServer), GroupName: types.GroupName{Name: "X"}}
	det := inviteDetailFromInfo(gi)
	if det.Owner != "" {
		t.Fatalf("empty owner should stay empty, got %q", det.Owner)
	}
}

// waAdapter must satisfy the commands seam the handlers type-assert (also
// asserted in production code; this keeps the intent visible next to the tests).
var _ commands.GroupNativeTransport = (*waAdapter)(nil)
