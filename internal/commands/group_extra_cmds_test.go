// group_extra_cmds_test.go - focused, offline tests for the native group
// utilities. No socket, no network: the WhatsApp surface is a fake that
// implements commands.GroupLister + commands.GroupNativeTransport, and the
// client is never reached because every guard is proven to run first.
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

// fakeNative implements GroupLister (stubs) and the GroupNativeTransport seam,
// recording calls so a test can prove the guard ran before any client call.
type fakeNative struct {
	photoJID   string
	photoData  []byte
	photoMime  string
	photoOK    bool
	photoErr   error
	photoCalls int

	inviteCode  string
	inviteDet   GroupInviteDetail
	inviteErr   error
	inviteCalls int
}

func (f *fakeNative) ProfilePhoto(_ context.Context, jid string) ([]byte, string, bool, error) {
	f.photoCalls++
	f.photoJID = jid
	return f.photoData, f.photoMime, f.photoOK, f.photoErr
}

func (f *fakeNative) InviteInfo(_ context.Context, code string) (GroupInviteDetail, error) {
	f.inviteCalls++
	f.inviteCode = code
	return f.inviteDet, f.inviteErr
}

// GroupLister stubs (unused by these commands).
func (f *fakeNative) ListGroups(context.Context) ([]GroupSummary, error) { return nil, nil }
func (f *fakeNative) GroupInfo(context.Context, string, string) (GroupDetail, error) {
	return GroupDetail{}, nil
}
func (f *fakeNative) GroupMembers(context.Context, string) ([]string, error) { return nil, nil }
func (f *fakeNative) LeaveGroup(context.Context, string) error               { return nil }
func (f *fakeNative) SendMentions(context.Context, string, string, string, string, []string) error {
	return nil
}

// nativeMedia records the outbound image and the chat it went to.
type nativeMedia struct {
	sent int
	chat string
	data []byte
}

func (f *nativeMedia) SendSticker(context.Context, string, string, []byte) error { return nil }
func (f *nativeMedia) SendImage(_ context.Context, chatJID, _, _ string, img []byte) error {
	f.sent++
	f.chat = chatJID
	f.data = img
	return nil
}
func (f *nativeMedia) SendVideo(context.Context, string, string, string, []byte) error { return nil }
func (f *nativeMedia) SendAudio(context.Context, string, string, []byte, bool) error   { return nil }

func grpCC(env ingest.Envelope, reply dispatch.ReplyMessenger) *dispatch.CommandContext {
	return &dispatch.CommandContext{Envelope: env, Reply: reply}
}

var errBoom = errors.New("boom")

const (
	grpGroupJID = "120363021212121212@g.us"
	grpPN       = "628111111111@s.whatsapp.net"
	grpOtherPN  = "628222222222@s.whatsapp.net"
	grpLID      = "30168034869324@lid"
)

// ---------- registration ----------

func TestRegisterGroupExtraCommandsRegistersNoCollision(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := RegisterGroupExtraCommands(reg, &Deps{}); err != nil {
		t.Fatalf("register: %v", err)
	}
	// A second registration collides loudly (boot-time guard).
	if err := RegisterGroupExtraCommands(reg, &Deps{}); err == nil {
		t.Fatal("expected duplicate registration to fail")
	}
	rt := reg.Freeze()
	for _, name := range []string{"getpp", "getppgc", "inviteinfo"} {
		if _, ok := rt.Lookup(name); !ok {
			t.Fatalf("%q not registered", name)
		}
	}
	// .upswgc is intentionally absent until the broadcast lane owns a verified
	// group-status send seam on this whatsmeow pin.
	for _, name := range []string{"upswgc", "swgc", "swgroup"} {
		if _, ok := rt.Lookup(name); ok {
			t.Fatalf("%q must not be registered (no verified group-status send)", name)
		}
	}
	// getppgc must declare the group-only route guard; getpp/inviteinfo must not.
	if spec, _ := rt.Lookup("getppgc"); !spec.Spec.GroupOnly {
		t.Fatal("getppgc missing GroupOnly route guard")
	}
	if spec, _ := rt.Lookup("getpp"); spec.Spec.GroupOnly {
		t.Fatal("getpp must stay usable outside groups")
	}
}

// ---------- personal target validation ----------

func TestPersonalTargetNamespaces(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantPN  bool
		wantOK  bool
		comment string
	}{
		{grpPN, grpPN, true, true, "phone JID"},
		{"628222222222:14@s.whatsapp.net", "628222222222@s.whatsapp.net", true, true, "device suffix stripped"},
		{"+62 822-2222-2222@s.whatsapp.net", "6282222222222@s.whatsapp.net", true, true, "formatted phone"},
		{grpLID, grpLID, false, true, "opaque LID stays opaque"},
		{"30168034869324:3@lid", "30168034869324@lid", false, true, "LID device stripped, digits not a phone"},
		{grpGroupJID, "", false, false, "group JID rejected"},
		{"123@broadcast", "", false, false, "broadcast rejected"},
		{"123@newsletter", "", false, false, "newsletter rejected"},
		{"628222222222", "", false, false, "no explicit server rejected"},
		{"@s.whatsapp.net", "", false, false, "empty user rejected"},
		{"abc@s.whatsapp.net", "", false, false, "non-digit phone rejected"},
		{"abc123@s.whatsapp.net", "", false, false, "mixed phone rejected, not reduced to digits"},
		{"a@b@lid", "", false, false, "malformed opaque namespace rejected"},
		{"opaque:bad@lid", "", false, false, "malformed device suffix rejected"},
		{"", "", false, false, "empty rejected"},
	}
	for _, c := range cases {
		got, isPN, ok := personalTarget(c.in)
		if got != c.want || isPN != c.wantPN || ok != c.wantOK {
			t.Fatalf("%s: personalTarget(%q) = (%q,%v,%v), want (%q,%v,%v)",
				c.comment, c.in, got, isPN, ok, c.want, c.wantPN, c.wantOK)
		}
	}
}

// ---------- .getpp ----------

func TestGetppMentionUsesExactNamespaceTarget(t *testing.T) {
	native := &fakeNative{photoData: []byte("img"), photoMime: "image/jpeg", photoOK: true}
	media := &nativeMedia{}
	d := &Deps{GroupLister: native, Media: media}
	env := ingest.Envelope{
		MessageID: "m1", ChatJID: grpGroupJID, SenderJID: grpPN,
		IsGroup: true, MentionedJIDs: []string{"628222222222:7@s.whatsapp.net"},
	}
	if err := d.getProfilePhotoCmd()(context.Background(), grpCC(env, &captureMessenger{})); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if native.photoJID != grpOtherPN {
		t.Fatalf("target = %q, want device-stripped phone JID", native.photoJID)
	}
	if media.sent != 1 || media.chat != grpGroupJID {
		t.Fatalf("image not sent to the invoking group: sent=%d chat=%q", media.sent, media.chat)
	}
}

func TestGetppQuotePrefersValidatedPhoneAlt(t *testing.T) {
	native := &fakeNative{photoData: []byte("img"), photoOK: true}
	d := &Deps{GroupLister: native, Media: &nativeMedia{}}
	env := ingest.Envelope{
		MessageID: "m2", ChatJID: grpGroupJID, SenderJID: grpPN, IsGroup: true,
		Quoted:               &ingest.QuotedMessage{Participant: grpLID},
		QuotedParticipantAlt: grpOtherPN,
	}
	if err := d.getProfilePhotoCmd()(context.Background(), grpCC(env, &captureMessenger{})); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if native.photoJID != grpOtherPN {
		t.Fatalf("target = %q, want the stanza-paired phone form", native.photoJID)
	}
}

func TestGetppQuoteKeepsOpaqueLIDWhenAltIsNotPersonal(t *testing.T) {
	native := &fakeNative{photoData: []byte("img"), photoOK: true}
	d := &Deps{GroupLister: native, Media: &nativeMedia{}}
	env := ingest.Envelope{
		MessageID: "m3", ChatJID: grpGroupJID, SenderJID: grpPN, IsGroup: true,
		Quoted: &ingest.QuotedMessage{Participant: grpLID},
		// A junk alt must not win; provenance falls back to the original LID.
		QuotedParticipantAlt: "123@broadcast",
	}
	if err := d.getProfilePhotoCmd()(context.Background(), grpCC(env, &captureMessenger{})); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if native.photoJID != grpLID {
		t.Fatalf("target = %q, want the unchanged opaque LID", native.photoJID)
	}
}

func TestGetppQuoteAltMustBePhone(t *testing.T) {
	native := &fakeNative{photoData: []byte("img"), photoOK: true}
	d := &Deps{GroupLister: native, Media: &nativeMedia{}}
	env := ingest.Envelope{
		Quoted:               &ingest.QuotedMessage{Participant: grpPN},
		QuotedParticipantAlt: grpLID,
	}
	if err := d.getProfilePhotoCmd()(context.Background(), grpCC(env, &captureMessenger{})); err != nil {
		t.Fatal(err)
	}
	if native.photoJID != grpPN {
		t.Fatal("non-phone quote alt replaced the original participant")
	}
}

func TestGetppGuardsBeforeAnyClientCall(t *testing.T) {
	native := &fakeNative{}
	d := &Deps{GroupLister: native, Media: &nativeMedia{}}
	err := d.getProfilePhotoCmd()(context.Background(), grpCC(ingest.Envelope{MessageID: "m4"}, &captureMessenger{}))
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) {
		t.Fatalf("want UsageError, got %v", err)
	}
	if native.photoCalls != 0 {
		t.Fatalf("client called %d times before guard", native.photoCalls)
	}
}

// A non-personal target is refused BEFORE the client is touched.
func TestGetppRejectsNonPersonalTargetBeforeClient(t *testing.T) {
	for _, bad := range []string{grpGroupJID, "123@broadcast", "123@newsletter", "abc"} {
		native := &fakeNative{photoOK: true}
		d := &Deps{GroupLister: native, Media: &nativeMedia{}}
		err := d.getProfilePhotoCmd()(context.Background(), grpCC(ingest.Envelope{
			MessageID: "m5", ChatJID: grpGroupJID, IsGroup: true,
			MentionedJIDs: []string{bad},
		}, &captureMessenger{}))
		var ue *dispatch.UsageError
		if !errors.As(err, &ue) {
			t.Fatalf("target %q: want UsageError, got %v", bad, err)
		}
		if native.photoCalls != 0 {
			t.Fatalf("target %q: client called before validation", bad)
		}
	}
}

// Missing media must answer BEFORE the network fetch (was: fetch then hint).
func TestGetppMissingMediaAnsweredBeforeFetch(t *testing.T) {
	native := &fakeNative{photoOK: true, photoData: []byte("img")}
	d := &Deps{GroupLister: native} // Media deliberately nil
	err := d.getProfilePhotoCmd()(context.Background(), grpCC(ingest.Envelope{
		MessageID: "m6", ChatJID: grpGroupJID, IsGroup: true,
		MentionedJIDs: []string{grpOtherPN},
	}, &captureMessenger{}))
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) {
		t.Fatalf("want UsageError, got %v", err)
	}
	if native.photoCalls != 0 {
		t.Fatalf("fetch happened before the media check: %d calls", native.photoCalls)
	}
}

// An already-cancelled context must not reach the client.
func TestGetppCancelledContextNoFetch(t *testing.T) {
	native := &fakeNative{photoOK: true}
	d := &Deps{GroupLister: native, Media: &nativeMedia{}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := d.getProfilePhotoCmd()(ctx, grpCC(ingest.Envelope{
		MessageID: "m7", ChatJID: grpGroupJID, IsGroup: true,
		MentionedJIDs: []string{grpOtherPN},
	}, &captureMessenger{}))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if native.photoCalls != 0 {
		t.Fatalf("client called on a cancelled context: %d", native.photoCalls)
	}
}

func TestGetppMissingAdapterIsUsageError(t *testing.T) {
	d := &Deps{Media: &nativeMedia{}} // no GroupLister wired
	err := d.getProfilePhotoCmd()(context.Background(), grpCC(
		ingest.Envelope{MessageID: "m8", MentionedJIDs: []string{grpOtherPN}}, &captureMessenger{}))
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) {
		t.Fatalf("want UsageError, got %v", err)
	}
}

func TestGetppNoPhotoIsUsageError(t *testing.T) {
	native := &fakeNative{photoOK: false}
	d := &Deps{GroupLister: native, Media: &nativeMedia{}}
	reply := &captureMessenger{}
	err := d.getProfilePhotoCmd()(context.Background(), grpCC(
		ingest.Envelope{MessageID: "m9", MentionedJIDs: []string{grpOtherPN}}, reply))
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) || !strings.Contains(ue.Message, "foto profil") {
		t.Fatalf("want no-photo UsageError, got %v", err)
	}
	if len(reply.replies) != 0 {
		t.Fatalf("handler replied on the usage path: %v", reply.replies)
	}
}

func TestGetppOperationFailureWrapsCause(t *testing.T) {
	native := &fakeNative{photoErr: errBoom}
	d := &Deps{GroupLister: native, Media: &nativeMedia{}}
	err := d.getProfilePhotoCmd()(context.Background(), grpCC(
		ingest.Envelope{MessageID: "m10", MentionedJIDs: []string{grpOtherPN}}, &captureMessenger{}))
	if err == nil || !errors.Is(err, errBoom) {
		t.Fatalf("want wrapped cause, got %v", err)
	}
	var ue *dispatch.UsageError
	if errors.As(err, &ue) {
		t.Fatalf("operation failure must not be a UsageError: %v", err)
	}
}

// ---------- .getppgc ----------

func TestGetppgcGroupOnlyAndSends(t *testing.T) {
	native := &fakeNative{photoData: []byte("img"), photoOK: true}
	media := &nativeMedia{}
	d := &Deps{GroupLister: native, Media: media}

	err := d.getGroupProfilePhotoCmd()(context.Background(), grpCC(
		ingest.Envelope{MessageID: "g1", ChatJID: grpPN}, &captureMessenger{}))
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) {
		t.Fatalf("want group-only UsageError, got %v", err)
	}
	if native.photoCalls != 0 {
		t.Fatalf("client called in DM: %d", native.photoCalls)
	}

	env := ingest.Envelope{MessageID: "g2", ChatJID: grpGroupJID, IsGroup: true}
	if err := d.getGroupProfilePhotoCmd()(context.Background(), grpCC(env, &captureMessenger{})); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if native.photoJID != grpGroupJID || media.sent != 1 {
		t.Fatalf("group photo target/send wrong: jid=%q sent=%d", native.photoJID, media.sent)
	}
}

func TestGetppgcMissingMediaAnsweredBeforeFetch(t *testing.T) {
	native := &fakeNative{photoOK: true, photoData: []byte("img")}
	d := &Deps{GroupLister: native}
	err := d.getGroupProfilePhotoCmd()(context.Background(), grpCC(
		ingest.Envelope{MessageID: "g3", ChatJID: grpGroupJID, IsGroup: true}, &captureMessenger{}))
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) {
		t.Fatalf("want UsageError, got %v", err)
	}
	if native.photoCalls != 0 {
		t.Fatalf("fetch before media check: %d", native.photoCalls)
	}
}

func TestGetppgcNoPhotoIsUsageError(t *testing.T) {
	native := &fakeNative{photoOK: false}
	d := &Deps{GroupLister: native, Media: &nativeMedia{}}
	err := d.getGroupProfilePhotoCmd()(context.Background(), grpCC(
		ingest.Envelope{MessageID: "g4", ChatJID: grpGroupJID, IsGroup: true}, &captureMessenger{}))
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) || !strings.Contains(ue.Message, "grup ga punya foto profil") {
		t.Fatalf("want group no-photo UsageError, got %v", err)
	}
}

// ---------- .inviteinfo ----------

func TestInviteInfoRejectsNonWhatsAppLinkBeforeClient(t *testing.T) {
	native := &fakeNative{}
	d := &Deps{GroupLister: native, Media: &nativeMedia{}}
	bad := []string{
		"bukan link",
		"https://evil.com/chat.whatsapp.com/AbCdEf",
		"https://chat.whatsapp.com/",
		"https://wa.me/AbCdEf",
		"https://chat.whatsapp.com/" + strings.Repeat("a", maxInviteCodeLen+1),
	}
	for _, in := range bad {
		err := d.inviteInfoCmd()(context.Background(), grpCC(
			ingest.Envelope{MessageID: "i1", RawArgs: in}, &captureMessenger{}))
		var ue *dispatch.UsageError
		if !errors.As(err, &ue) {
			t.Fatalf("input %q: want UsageError, got %v", in, err)
		}
	}
	if native.inviteCalls != 0 {
		t.Fatalf("client called %d times for invalid links", native.inviteCalls)
	}
}

func TestInviteInfoUnconfiguredReplyBeforeClient(t *testing.T) {
	native := &fakeNative{}
	d := &Deps{GroupLister: native, Media: &nativeMedia{}}
	err := d.inviteInfoCmd()(context.Background(), grpCC(
		ingest.Envelope{MessageID: "i2", RawArgs: "https://chat.whatsapp.com/AbCdEf"}, nil))
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) {
		t.Fatalf("want UsageError for nil reply, got %v", err)
	}
	if native.inviteCalls != 0 {
		t.Fatalf("client called with no reply surface: %d", native.inviteCalls)
	}
}

func TestInviteInfoCancelledContextNoFetch(t *testing.T) {
	native := &fakeNative{}
	d := &Deps{GroupLister: native, Media: &nativeMedia{}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := d.inviteInfoCmd()(ctx, grpCC(
		ingest.Envelope{MessageID: "i3", RawArgs: "https://chat.whatsapp.com/AbCdEf"}, &captureMessenger{}))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if native.inviteCalls != 0 {
		t.Fatalf("client called on cancelled context: %d", native.inviteCalls)
	}
}

func TestInviteInfoExtractsCodeAndRenders(t *testing.T) {
	native := &fakeNative{inviteDet: GroupInviteDetail{
		JID: grpGroupJID, Subject: "Grup Uji", Topic: "deskripsi",
		Owner: grpPN, Size: 7, Announce: true,
	}}
	d := &Deps{GroupLister: native, Media: &nativeMedia{}}
	reply := &captureMessenger{}
	err := d.inviteInfoCmd()(context.Background(), grpCC(
		ingest.Envelope{MessageID: "i4", ChatJID: grpPN,
			RawArgs: "https://chat.whatsapp.com/AbC-123_xyz?mode=gi_t&sig=SECRET"}, reply))
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	if native.inviteCode != "AbC-123_xyz" {
		t.Fatalf("code = %q, want the bare code", native.inviteCode)
	}
	if len(reply.replies) != 0 || len(reply.sent) != 1 {
		t.Fatal("expected one invitation")
	}
	assertResultCTA(t, reply.sent[0], "Buka Undangan", "https://chat.whatsapp.com/AbC-123_xyz")
	out := nativeBody(t, reply.sent[0])
	if strings.Contains(out, grpGroupJID) {
		t.Fatal("raw JID in invite")
	}
	for _, want := range []string{"*Nama*: Grup Uji", "*Anggota*: 7", "*Pembuat*: 6281****11"} {
		if !strings.Contains(out, want) {
			t.Fatalf("invite output missing %q:\n%s", want, out)
		}
	}
	// The signed query is discarded, never echoed back.
	if strings.Contains(out, "SECRET") || strings.Contains(out, "sig=") {
		t.Fatalf("query string leaked into output:\n%s", out)
	}
}

func TestInviteInfoOperationFailureWrapsCause(t *testing.T) {
	native := &fakeNative{inviteErr: errBoom}
	d := &Deps{GroupLister: native, Media: &nativeMedia{}}
	err := d.inviteInfoCmd()(context.Background(), grpCC(
		ingest.Envelope{MessageID: "i5", RawArgs: "https://chat.whatsapp.com/AbCdEf"}, &captureMessenger{}))
	if err == nil || !errors.Is(err, errBoom) {
		t.Fatalf("want wrapped cause, got %v", err)
	}
}

// ---------- rendering ----------

// TestInviteOwnerLabelNamespaceAware proves the creator label is a non-mention
// label: the card sets no ContextInfo, so a raw @handle would just print digits.
// A phone shows masked digits; an opaque LID is never presented as a number.
func TestInviteOwnerLabelNamespaceAware(t *testing.T) {
	cases := []struct{ in, want string }{
		{grpPN, "6281****11"},
		{"628111111111:9@s.whatsapp.net", "6281****11"},
		{grpLID, "anggota (LID)"},
		{"abc123@lid", "anggota (LID)"},
		{"", "-"},
		{grpGroupJID, "-"},
	}
	for _, c := range cases {
		if got := inviteOwnerLabel(c.in); got != c.want {
			t.Fatalf("inviteOwnerLabel(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRenderInviteInfoFallbacks(t *testing.T) {
	out := renderInviteInfo(GroupInviteDetail{JID: grpGroupJID}, "Code1")
	if !strings.Contains(out, "*Nama*: tanpa subjek") || !strings.Contains(out, "*Deskripsi*: ga ada deskripsi") {
		t.Fatalf("missing fallbacks:\n%s", out)
	}
	if !strings.Contains(out, "*Pembuat*: -") {
		t.Fatalf("unknown owner not rendered as '-':\n%s", out)
	}
}

func TestRenderInviteInfoBoundsHugeFields(t *testing.T) {
	huge := strings.Repeat("é", 200000)
	out := renderInviteInfo(GroupInviteDetail{
		JID: grpGroupJID, Subject: huge, Topic: huge, Owner: grpPN,
	}, "Code1")
	if n := len([]rune(out)); n > waTextCapRunes {
		t.Fatalf("rendered card %d runes exceeds the %d rune text cap", n, waTextCapRunes)
	}
	if strings.Contains(out, "chat.whatsapp.com/Code1") {
		t.Fatalf("link leaked into body:\n%.200s", out)
	}
	if !strings.Contains(out, "...") {
		t.Fatal("expected a truncation marker")
	}
}

func TestBoundRunesIncludesTruncationMarkerInCap(t *testing.T) {
	for _, cap := range []int{0, 1, 4} {
		if got := boundRunes("ééééé", cap); len([]rune(got)) > cap {
			t.Fatalf("cap %d exceeded by %q", cap, got)
		}
	}
}

// ---------- real dispatcher route guard ----------

// TestGetppgcDispatcherRouteGuard proves the GroupOnly guard is enforced by the
// real Dispatcher pipeline, not just by the handler's own check.
func TestGetppgcDispatcherRouteGuard(t *testing.T) {
	native := &fakeNative{photoOK: true, photoData: []byte("img")}
	media := &nativeMedia{}
	deps := &Deps{GroupLister: native, Media: media}
	reg := dispatch.NewRegistry()
	if err := RegisterGroupExtraCommands(reg, deps); err != nil {
		t.Fatalf("register: %v", err)
	}
	router := reg.Freeze()
	msgr := &captureMessenger{}
	d := &dispatch.Dispatcher{
		Router: router, Reply: msgr,
		Deduper:       ingest.NewDeduper(0, 0, 0),
		Owner:         func(string, string) bool { return false },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	// DM frame for a group-only route: rejected by the guard, no client call.
	res := d.Dispatch(context.Background(), ingest.Envelope{
		MessageID: "dg1", ChatJID: grpPN, SenderJID: grpPN,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: ".", Command: "getppgc",
	}, time.Now())
	if res != dispatch.ResultGuardRejected {
		t.Fatalf("DM result = %v, want ResultGuardRejected", res)
	}
	if native.photoCalls != 0 || media.sent != 0 {
		t.Fatalf("guard let the handler run in a DM: photo=%d sent=%d", native.photoCalls, media.sent)
	}
	if len(msgr.replies) == 0 {
		t.Fatal("guard produced no rejection reply")
	}
}

// Compile-time proof that the fakes satisfy the interfaces the handlers assert.
var (
	_ GroupLister             = (*fakeNative)(nil)
	_ GroupNativeTransport    = (*fakeNative)(nil)
	_ MediaMessenger          = (*nativeMedia)(nil)
	_ dispatch.ReplyMessenger = (*captureMessenger)(nil)
)
