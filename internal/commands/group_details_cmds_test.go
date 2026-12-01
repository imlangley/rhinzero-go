package commands

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

const detailsSender = "628999000222@s.whatsapp.net"

// detailsFake keeps the full GroupActionTransport (via giGroups) and adds the
// optional name/description capability, exactly like waAdapter does.
type detailsFake struct {
	*giGroups
	nameCalls int
	descCalls int
	jid       string
	text      string
	err       error
}

func (f *detailsFake) GroupSetName(_ context.Context, jid, name string) error {
	f.nameCalls++
	f.jid, f.text = jid, name
	return f.err
}

func (f *detailsFake) GroupSetDescription(_ context.Context, jid, desc string) error {
	f.descCalls++
	f.jid, f.text = jid, desc
	return f.err
}

type detailsInspector struct {
	admin, botAdmin bool
}

func (i detailsInspector) IsGroupAdmin(context.Context, string, string) (bool, bool, error) {
	return i.admin, i.botAdmin, nil
}

func (i detailsInspector) IsCommandBanned(context.Context, string, string) (bool, error) {
	return false, nil
}

type failingDetailsReply struct{ *captureMessenger }

func (failingDetailsReply) ReplyText(context.Context, string, string, string, string) error {
	return errors.New("send down")
}

func detailsEnv(cmd, rawArgs string) ingest.Envelope {
	return ingest.Envelope{
		MessageID: "gd-" + cmd, ChatJID: groupJID, SenderJID: detailsSender,
		Timestamp: time.Now(), Kind: ingest.KindMessage, IsGroup: true,
		Prefix: ".", Command: cmd, RawArgs: rawArgs, Args: strings.Fields(rawArgs),
	}
}

func detailsHarness(t *testing.T) (*giHarness, *detailsFake) {
	t.Helper()
	h := newGIHarness(t)
	fake := &detailsFake{giGroups: h.groups}
	h.deps.GroupsTransport = fake
	if _, err := h.db.GetOrCreateProfile(context.Background(), detailsSender, "admin"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := h.db.AddCredits(context.Background(), detailsSender, 20); err != nil {
		t.Fatalf("credits: %v", err)
	}
	return h, fake
}

func detailsDispatcher(h *giHarness, reply dispatch.ReplyMessenger, admin, botAdmin bool) *dispatch.Dispatcher {
	return &dispatch.Dispatcher{
		Router:  h.router,
		Credits: h.deps.Credits,
		DB:      h.db,
		Deduper: ingest.NewDeduper(0, 0, 0),
		Reply:   reply,
		Groups:  detailsInspector{admin: admin, botAdmin: botAdmin},
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func TestAIParityGroupDetailsRoutesAndGuards(t *testing.T) {
	h, fake := detailsHarness(t)
	for _, name := range []string{"setname", "setdesc"} {
		route, ok := h.router.Lookup(name)
		if !ok {
			t.Fatalf("%s not registered", name)
		}
		if !route.Spec.GroupOnly || !route.Spec.AdminOnly || !route.Spec.BotAdminRequired {
			t.Fatalf("%s guards = %+v", name, route.Spec)
		}
	}
	if r, _ := h.router.Lookup("setsubject"); r.Spec.Name != "setname" {
		t.Fatal("setsubject alias missing")
	}
	if r, _ := h.router.Lookup("setdescription"); r.Spec.Name != "setdesc" {
		t.Fatal("setdescription alias missing")
	}

	dm := detailsEnv("setname", "Tim Baru")
	dm.IsGroup, dm.ChatJID = false, detailsSender
	if got := detailsDispatcher(h, h.msgr, true, true).Dispatch(context.Background(), dm, time.Now()); got != dispatch.ResultGuardRejected {
		t.Fatalf("DM = %v, want guard rejection", got)
	}
	if fake.nameCalls != 0 {
		t.Fatal("DM reached the transport")
	}

	env := detailsEnv("setname", "Tim Baru")
	if got := detailsDispatcher(h, h.msgr, false, true).Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultGuardRejected {
		t.Fatalf("non-admin = %v, want guard rejection", got)
	}
	env = detailsEnv("setname", "Tim Baru")
	if got := detailsDispatcher(h, h.msgr, true, false).Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultGuardRejected {
		t.Fatalf("non-bot-admin = %v, want guard rejection", got)
	}
	if fake.nameCalls != 0 {
		t.Fatalf("denied frames reached the transport %d times", fake.nameCalls)
	}

	env = detailsEnv("setname", "Tim Baru")
	h.msgr.replies = nil
	if got := detailsDispatcher(h, h.msgr, true, true).Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("valid = %v", got)
	}
	if fake.nameCalls != 1 || fake.jid != groupJID || fake.text != "Tim Baru" {
		t.Fatalf("transport = calls %d jid %q text %q", fake.nameCalls, fake.jid, fake.text)
	}
	if len(h.msgr.replies) != 1 || !strings.Contains(h.msgr.replies[0], "nama grup berhasil diubah") {
		t.Fatalf("success reply = %v", h.msgr.replies)
	}
}

func TestSetGroupDetailsTextBoundsAndExactPreservation(t *testing.T) {
	h, fake := detailsHarness(t)
	if _, err := h.callEnv(detailsEnv("setname", "Tim  Alpha 🚀")); err != nil {
		t.Fatalf("setname: %v", err)
	}
	if fake.nameCalls != 1 || fake.text != "Tim  Alpha 🚀" || fake.jid != groupJID {
		t.Fatalf("name transport = %d %q %q", fake.nameCalls, fake.jid, fake.text)
	}
	if _, err := h.callEnv(detailsEnv("setdesc", "Baris satu.  Baris dua.")); err != nil {
		t.Fatalf("setdesc: %v", err)
	}
	if fake.descCalls != 1 || fake.text != "Baris satu.  Baris dua." {
		t.Fatalf("desc transport = %d %q", fake.descCalls, fake.text)
	}
	if fake.jid != groupJID {
		t.Fatalf("target = %q, want current chat", fake.jid)
	}

	bad := []struct {
		cmd  string
		text string
	}{
		{"setname", ""},
		{"setname", "   "},
		{"setname", "bad\x00name"},
		{"setname", "bad\tname"},
		{"setname", "line\nbreak"},
		{"setname", strings.Repeat("a", maxGroupNameRunes+1)},
		{"setdesc", ""},
		{"setdesc", "bad\x00desc"},
		{"setdesc", strings.Repeat("a", maxGroupDescriptionRunes+1)},
	}
	for _, tc := range bad {
		before := fake.nameCalls + fake.descCalls
		if _, err := h.callEnv(detailsEnv(tc.cmd, tc.text)); !asUsage(err) {
			t.Errorf("%s %q err = %v, want UsageError", tc.cmd, tc.text, err)
		}
		if fake.nameCalls+fake.descCalls != before {
			t.Errorf("%s %q reached the transport", tc.cmd, tc.text)
		}
	}

	// Text that merely looks like another group JID stays text; the target is
	// always the trusted current chat.
	if _, err := h.callEnv(detailsEnv("setname", "other@g.us")); err != nil {
		t.Fatalf("literal jid text: %v", err)
	}
	if fake.jid != groupJID {
		t.Fatalf("argument changed the target: %q", fake.jid)
	}
}

func TestSetGroupDetailsTransportFailures(t *testing.T) {
	h, fake := detailsHarness(t)
	sentinel := errors.New("host refused mutation")
	fake.err = sentinel
	if _, err := h.callEnv(detailsEnv("setname", "Tim Baru")); !errors.Is(err, sentinel) {
		t.Fatalf("cause lost: %v", err)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("host failure produced a success reply: %v", h.msgr.replies)
	}

	// No optional capability on the existing transport: shared usage.
	h.deps.GroupsTransport = h.groups
	if _, err := h.callEnv(detailsEnv("setname", "Tim Baru")); !asUsage(err) {
		t.Fatalf("unavailable adapter err = %v, want UsageError", err)
	}
}

func TestSetGroupDetailsCallerCancel(t *testing.T) {
	h, fake := detailsHarness(t)
	route, ok := h.router.Lookup("setdesc")
	if !ok {
		t.Fatal("setdesc missing")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cc := &dispatch.CommandContext{Envelope: detailsEnv("setdesc", "baru"), Reply: h.msgr}
	if err := route.Spec.Handler(ctx, cc); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel err = %v", err)
	}
	if fake.descCalls != 0 || len(h.msgr.replies) != 0 {
		t.Fatalf("canceled call reached transport=%d replies=%v", fake.descCalls, h.msgr.replies)
	}
}

func TestSetGroupDetailsEffectBeforeReplyFailureNoReplay(t *testing.T) {
	h, fake := detailsHarness(t)
	d := detailsDispatcher(h, failingDetailsReply{captureMessenger: h.msgr}, true, true)
	env := detailsEnv("setname", "Tim Baru")
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultFailed {
		t.Fatalf("reply failure = %v, want failed", got)
	}
	if fake.nameCalls != 1 {
		t.Fatalf("transport calls = %d, want 1", fake.nameCalls)
	}
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate (effect recorded before reply failure)", got)
	}
	if fake.nameCalls != 1 {
		t.Fatalf("mutation replayed: %d calls", fake.nameCalls)
	}
}
