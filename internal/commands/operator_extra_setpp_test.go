// operator_extra_setpp_test.go — focused offline tests for owner `.setpp`.
// Same fake transport seam as `.setppgc`, no WhatsApp socket.
package commands

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func newSetppHarness(t *testing.T) (*extraHarness, *photoTransportFake) {
	t.Helper()
	h := newExtraHarness(t)
	setter := &photoTransportFake{id: "own-pic-id"}
	h.deps.Media = &nativeMedia{}
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return realJPEGFixture(t), "image/jpeg", nil
	}
	h.deps.GroupLister = &photoLister{GroupLister: &fakeLister{}, photoTransportFake: setter}
	return h, setter
}

func setppEnv() ingest.Envelope {
	return ingest.Envelope{
		Command: "setpp", ChatJID: "owner-chat", SenderJID: ownerJID,
		Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
	}
}

func TestSetppRouteOwnerGuard(t *testing.T) {
	h, setter := newSetppHarness(t)
	route, ok := h.router.Lookup("setpp")
	if !ok {
		t.Fatal("setpp not registered")
	}
	if route.Spec.Name != "setpp" || !route.Spec.OwnerOnly {
		t.Fatalf("setpp route = %+v", route.Spec)
	}
	// OwnerOnly is a dispatcher guard; a direct handler call bypasses it.
	d := &dispatch.Dispatcher{
		Router: h.router, Reply: h.msgr,
		Deduper:       ingest.NewDeduper(0, 0, 0),
		Owner:         func(string, string) bool { return false },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	h.msgr.replies = nil
	env := setppEnv()
	env.MessageID = "setpp-guard"
	env.SenderJID = userJID
	env.Timestamp = time.Now()
	env.Kind = ingest.KindMessage
	env.Prefix = "."
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultGuardRejected {
		t.Fatalf("non-owner dispatch = %v, want ResultGuardRejected", got)
	}
	if setter.ownCalls != 0 {
		t.Fatalf("guard let handler call setter %d times", setter.ownCalls)
	}
	if len(h.msgr.replies) == 0 {
		t.Fatal("OwnerOnly guard produced no rejection reply")
	}
}

func TestSetppRejectsMissingAndNonImageMedia(t *testing.T) {
	h, setter := newSetppHarness(t)
	env := setppEnv()
	env.Media.Kind = ingest.MediaNone
	if _, err := h.call(env); !asUsage(err) {
		t.Fatalf("missing media err = %v, want UsageError", err)
	}
	env.Media.Kind = ingest.MediaVideo
	if _, err := h.call(env); !asUsage(err) {
		t.Fatalf("video media err = %v, want UsageError", err)
	}
	if setter.ownCalls != 0 {
		t.Fatalf("setter called %d times for invalid media", setter.ownCalls)
	}
}

func TestSetppHostFailureKeepsCauseAndReportsNoSuccess(t *testing.T) {
	h, setter := newSetppHarness(t)
	sentinel := errors.New("own picture rejected")
	setter.err = sentinel
	_, err := h.call(setppEnv())
	if !errors.Is(err, sentinel) {
		t.Fatalf("host cause lost: %v", err)
	}
	if setter.ownCalls != 1 || setter.groupCalls != 0 {
		t.Fatalf("calls group=%d own=%d, want own only", setter.groupCalls, setter.ownCalls)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("host failure produced replies: %v", h.msgr.replies)
	}
}

func TestSetppSuccessRequestsOwnPhoto(t *testing.T) {
	h, setter := newSetppHarness(t)
	if _, err := h.call(setppEnv()); err != nil {
		t.Fatalf("setpp: %v", err)
	}
	if setter.ownCalls != 1 || setter.groupCalls != 0 {
		t.Fatalf("calls group=%d own=%d, want own only", setter.groupCalls, setter.ownCalls)
	}
	if len(setter.gotPhoto) == 0 {
		t.Fatal("setter got empty photo")
	}
	if len(h.msgr.replies) != 1 || !strings.Contains(h.msgr.replies[0], "foto profilnya udah diganti ya.") {
		t.Fatalf("success replies = %v", h.msgr.replies)
	}
}

func TestSetppWithoutTransportIsUsage(t *testing.T) {
	h, _ := newSetppHarness(t)
	h.deps.GroupLister = &fakeLister{}
	if _, err := h.call(setppEnv()); !asUsage(err) {
		t.Fatalf("no transport err = %v, want UsageError", err)
	}
}

var _ OwnProfilePhotoSetter = (*photoTransportFake)(nil)
