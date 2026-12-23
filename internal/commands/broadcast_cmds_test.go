// broadcast_cmds_test.go — offline regression suite for the owner-only
// broadcast family (v1 services/broadcast/*). Everything runs against fakes:
// a GroupLister, a ReplyMessenger and the DownloadMedia seam. No WhatsApp
// socket, no network, no clock waiting (the private clock/wait/jitter seams are
// substituted per test).
package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// ── fakes ──────────────────────────────────────────────────────────────────

type broadcastLister struct {
	mu        sync.Mutex
	groups    []GroupSummary
	err       error
	calls     int
	infoCalls int
}

func (l *broadcastLister) ListGroups(context.Context) ([]GroupSummary, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	if l.err != nil {
		return nil, l.err
	}
	return append([]GroupSummary(nil), l.groups...), nil
}

func (l *broadcastLister) GroupInfo(context.Context, string, string) (GroupDetail, error) {
	l.mu.Lock()
	l.infoCalls++
	l.mu.Unlock()
	return GroupDetail{}, errors.New("not used")
}

func (l *broadcastLister) GroupMembers(context.Context, string) ([]string, error) {
	return nil, errors.New("not used")
}

func (l *broadcastLister) LeaveGroup(context.Context, string) error {
	return errors.New("not used")
}

func (l *broadcastLister) SendMentions(context.Context, string, string, string, string, []string) error {
	return errors.New("not used")
}

func (l *broadcastLister) callCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

func (l *broadcastLister) infoCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.infoCalls
}

// broadcastSend is one recorded outbound broadcast.
type broadcastSend struct {
	chat string
	msg  *waE2E.Message
}

// broadcastSoundSend is one recorded sound-sticker re-send.
type broadcastSoundSend struct {
	chat     string
	webp     []byte
	opus     []byte
	duration uint32
	waveform []byte
}

type broadcastMessenger struct {
	broadcastMediaStub
	mu         sync.Mutex
	replies    []string
	sends      []broadcastSend
	soundSends []broadcastSoundSend
	sendErr    map[string]error
	sendSeq    map[string]int
	hook       func(chat string, n int) error
}

func newBroadcastMessenger() *broadcastMessenger {
	return &broadcastMessenger{sendErr: map[string]error{}, sendSeq: map[string]int{}}
}

func (m *broadcastMessenger) ReplyText(_ context.Context, _, _, _, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.replies = append(m.replies, text)
	return nil
}

func (m *broadcastMessenger) React(context.Context, string, string, string) error { return nil }

func (m *broadcastMessenger) RevokeMessage(context.Context, string, string, string) error { return nil }

func (m *broadcastMessenger) Send(_ context.Context, chatJID string, msg *waE2E.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sendSeq[chatJID]++
	n := m.sendSeq[chatJID]
	if m.hook != nil {
		if err := m.hook(chatJID, n); err != nil {
			return err
		}
	}
	if err := m.sendErr[chatJID]; err != nil {
		return err
	}
	m.sends = append(m.sends, broadcastSend{chat: chatJID, msg: msg})
	return nil
}

func (m *broadcastMessenger) sent() []broadcastSend {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]broadcastSend(nil), m.sends...)
}

func (m *broadcastMessenger) SendSoundSticker(_ context.Context, chatJID, _ string, webp, opus []byte, durationMS uint32, waveform []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.soundSends = append(m.soundSends, broadcastSoundSend{
		chat: chatJID, webp: append([]byte(nil), webp...), opus: append([]byte(nil), opus...),
		duration: durationMS, waveform: append([]byte(nil), waveform...),
	})
	return nil
}

func (m *broadcastMessenger) soundSent() []broadcastSoundSend {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]broadcastSoundSend(nil), m.soundSends...)
}

func (m *broadcastMessenger) attempts(chat string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sendSeq[chat]
}

func (m *broadcastMessenger) lastReply(t *testing.T) string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.replies) == 0 {
		t.Fatal("no reply produced")
	}
	return m.replies[len(m.replies)-1]
}

func (m *broadcastMessenger) replyCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.replies)
}

// broadcastMediaStub satisfies MediaMessenger so a fake can also carry the
// optional GroupStatusSender capability (Deps.Media is one interface).
type broadcastMediaStub struct{}

func (broadcastMediaStub) SendSticker(context.Context, string, string, []byte) error { return nil }

func (broadcastMediaStub) SendImage(context.Context, string, string, string, []byte) error {
	return nil
}

func (broadcastMediaStub) SendVideo(context.Context, string, string, string, []byte) error {
	return nil
}

func (broadcastMediaStub) SendAudio(context.Context, string, string, []byte, bool) error {
	return nil
}

// SendSoundSticker keeps the stub a SoundStickerMessenger so a test can prove
// the sound branch; the recording override lives on broadcastMessenger.
func (broadcastMediaStub) SendSoundSticker(context.Context, string, string, []byte, []byte, uint32, []byte) error {
	return nil
}

// broadcastHarness wires the state, deps and a recording messenger.
type broadcastHarness struct {
	t       *testing.T
	state   *broadcastState
	deps    *Deps
	lister  *broadcastLister
	msgr    *broadcastMessenger
	handler dispatch.HandlerFunc
	now     time.Time
}

func newBroadcastHarness(t *testing.T) *broadcastHarness {
	t.Helper()
	h := &broadcastHarness{
		t:      t,
		state:  newBroadcastState(),
		lister: &broadcastLister{},
		msgr:   newBroadcastMessenger(),
		now:    time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC),
	}
	h.state.now = func() time.Time { return h.now }
	h.state.sleep = func(context.Context, time.Duration) error { return nil }
	h.state.jitter = func(int64) int64 { return 0 }
	h.deps = &Deps{GroupLister: h.lister, Media: h.msgr}
	h.handler = h.state.handler(h.deps)
	return h
}

// seedGroups gives the lister n joined groups.
func (h *broadcastHarness) seedGroups(n int) {
	groups := make([]GroupSummary, 0, n)
	for i := 0; i < n; i++ {
		groups = append(groups, GroupSummary{
			JID:     broadcastTestGroupJID(i),
			Subject: "Grup " + string(rune('A'+i%26)),
		})
	}
	h.lister.groups = groups
}

func broadcastTestGroupJID(i int) string {
	digits := "12036300000000000"
	return digits[:len(digits)-len(itoaBroadcast(i))] + itoaBroadcast(i) + "@g.us"
}

func itoaBroadcast(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func broadcastTestOwner() string { return "628999999999@s.whatsapp.net" }

// broadcastTestKey is the canonical session key the harness's DM envelope maps
// to: canonical sender + the ACTUAL chat JID (they are the same in this DM).
func broadcastTestKey() string { return broadcastTestOwner() + "|" + broadcastTestOwner() }

// env builds an inbound envelope for the owner.
func (h *broadcastHarness) env(raw string) ingest.Envelope {
	return ingest.Envelope{
		MessageID: "bc-msg", ChatJID: broadcastTestOwner(), SenderJID: broadcastTestOwner(),
		PushName: "Owner", Timestamp: h.now, Kind: ingest.KindMessage,
		Prefix: ".", Command: "broadcast", RawArgs: raw, Args: strings.Fields(raw),
	}
}

// run executes the handler once with the given raw args and returns its error.
func (h *broadcastHarness) run(env ingest.Envelope) error {
	cc := &dispatch.CommandContext{Envelope: env, IsOwner: true, Reply: h.msgr}
	return h.handler(context.Background(), cc)
}

// runArgs is run with a plain text envelope.
func (h *broadcastHarness) runArgs(raw string) error { return h.run(h.env(raw)) }

// reachConfirm walks draft → mode chat → target semua and stops at the preview.
func (h *broadcastHarness) reachConfirm(raw string) {
	h.t.Helper()
	if err := h.runArgs(raw); err != nil {
		h.t.Fatalf("draft: %v", err)
	}
	if err := h.runArgs("mode chat"); err != nil {
		h.t.Fatalf("mode: %v", err)
	}
	if err := h.runArgs("target semua"); err != nil {
		h.t.Fatalf("target: %v", err)
	}
}

// ── registration + owner guard ─────────────────────────────────────────────

func TestBroadcastRegisteredOwnerOnlyWithV1Alias(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := RegisterBroadcastCommands(reg, &Deps{}); err != nil {
		t.Fatalf("register: %v", err)
	}
	router := reg.Freeze()
	route, ok := router.Lookup("broadcast")
	if !ok {
		t.Fatal("broadcast route missing")
	}
	if !route.Spec.OwnerOnly {
		t.Fatal("broadcast must be owner-only (v1 ev.on isOwner:true)")
	}
	alias, ok := router.Lookup("bc")
	if !ok || alias.Name() != "broadcast" {
		t.Fatalf("v1 alias bc must resolve to broadcast, got %v", alias)
	}
}

func TestBroadcastRegistrationRejectsNilDeps(t *testing.T) {
	if err := RegisterBroadcastCommands(dispatch.NewRegistry(), nil); err == nil {
		t.Fatal("nil deps must be rejected, not silently registered")
	}
	if err := RegisterBroadcastCommands(nil, &Deps{}); err == nil {
		t.Fatal("nil registry must be rejected")
	}
}

// TestBroadcastRegistrationCollisionFailsClosed proves a duplicate registration
// returns the registry error after the half-built state is dropped (st.close),
// never a second writer behind the same route.
func TestBroadcastRegistrationCollisionFailsClosed(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := RegisterBroadcastCommands(reg, &Deps{}); err != nil {
		t.Fatalf("first register: %v", err)
	}
	if err := RegisterBroadcastCommands(reg, &Deps{}); err == nil {
		t.Fatal("duplicate broadcast registration must fail, not silently register")
	}
	if got := len(reg.Freeze().Routes()); got != 1 {
		t.Fatalf("registered routes = %d, want exactly 1 (no half-registration left)", got)
	}
}

// TestBroadcastRegistersExactlyOneRoute proves the single terminal entry point
// adds exactly one route with the v1 `bc` alias.
func TestBroadcastRegistersExactlyOneRoute(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := RegisterBroadcastCommands(reg, &Deps{}); err != nil {
		t.Fatalf("RegisterBroadcastCommands: %v", err)
	}
	router := reg.Freeze()
	if got := len(router.Routes()); got != 1 {
		t.Fatalf("registered routes = %d, want exactly 1", got)
	}
	if alias, ok := router.Lookup("bc"); !ok || alias.Name() != "broadcast" {
		t.Fatalf("bc must resolve to broadcast, got %v", alias)
	}
}

// TestBroadcastRegistrationComposesWithRegisterAll proves RegisterAll itself
// wires broadcast once, with no alias collision, and `bc` resolves to it. The
// old shape required a second parent call, so production never had this route.
func TestBroadcastRegistrationComposesWithRegisterAll(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := RegisterAll(reg, &Deps{}); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	router := reg.Freeze()
	route, ok := router.Lookup("broadcast")
	if !ok {
		t.Fatal("broadcast missing after combined registration")
	}
	if !route.Spec.OwnerOnly || route.Spec.Category != "owner" {
		t.Fatalf("route spec = %+v", route.Spec)
	}
	alias, ok := router.Lookup("bc")
	if !ok || alias.Name() != "broadcast" {
		t.Fatalf("bc must resolve to broadcast, got %v", alias)
	}
}

// TestBroadcastOwnerGuardRunsBeforeAnyWork proves a non-owner frame can never
// list groups, download media or send — even when the dispatcher gate is
// bypassed by a direct handler call.
func TestBroadcastOwnerGuardRunsBeforeAnyWork(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(3)
	var downloads int
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		downloads++
		return []byte("bytes"), "image/png", nil
	}
	env := h.env("halo semua")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaImage}
	env.Raw = &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}
	cc := &dispatch.CommandContext{Envelope: env, IsOwner: false, Reply: h.msgr}

	hint := requireUsage(t, h.handler(context.Background(), cc))
	if !strings.Contains(hint.Message, "khusus owner") {
		t.Fatalf("owner guard hint = %q", hint.Message)
	}
	if h.lister.callCount() != 0 {
		t.Fatalf("ListGroups ran for a non-owner: %d calls", h.lister.callCount())
	}
	if downloads != 0 {
		t.Fatalf("DownloadMedia ran for a non-owner: %d calls", downloads)
	}
	if len(h.msgr.sent()) != 0 || h.msgr.replyCount() != 0 {
		t.Fatal("non-owner produced outbound work")
	}
}

// ── target namespace ───────────────────────────────────────────────────────

// TestBroadcastTargetsOnlyJoinedGroupNamespace proves every target is a numeric
// @g.us id: phone JIDs, @lid, status@broadcast and malformed ids are dropped,
// so no cross-namespace digit aliasing is possible.
func TestBroadcastTargetsOnlyJoinedGroupNamespace(t *testing.T) {
	h := newBroadcastHarness(t)
	h.lister.groups = []GroupSummary{
		{JID: "120363000000000001@g.us", Subject: "Real"},
		{JID: "628111111111@s.whatsapp.net", Subject: "Phone"},
		{JID: "123456789012345@lid", Subject: "LID"},
		{JID: "status@broadcast", Subject: "Status"},
		{JID: "abc@g.us", Subject: "NonNumeric"},
		{JID: "120363000000000002@g.us", Subject: "Real Two"},
		{JID: "120363000000000002@g.us", Subject: "Real Two dup"},
	}
	if err := h.runArgs("halo"); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if err := h.runArgs("mode chat"); err != nil {
		t.Fatalf("mode: %v", err)
	}
	sess, ok := h.state.get(broadcastTestKey(), h.now)
	if !ok {
		t.Fatal("no pending draft")
	}
	if len(sess.groups) != 2 {
		t.Fatalf("targets = %+v, want exactly the 2 numeric @g.us groups", sess.groups)
	}
	for _, target := range sess.groups {
		if !isBroadcastGroupJID(target.JID) {
			t.Fatalf("target %q is not a numeric @g.us id", target.JID)
		}
	}
}

func TestBroadcastNoValidGroupsIsUsage(t *testing.T) {
	h := newBroadcastHarness(t)
	h.lister.groups = []GroupSummary{{JID: "628111111111@s.whatsapp.net"}}
	if err := h.runArgs("halo"); err != nil {
		t.Fatalf("draft: %v", err)
	}
	hint := requireUsage(t, h.runArgs("mode chat"))
	if !strings.Contains(hint.Message, "ga ada grup yang bisa dipilih") {
		t.Fatalf("no-groups hint = %q", hint.Message)
	}
}

// TestBroadcastGroupListUsesBatchWithoutGroupInfo proves the mode step reads the
// one joined-group batch (subjects included) and never issues a per-group info
// query, which is the call WhatsApp rate-limits.
func TestBroadcastGroupListUsesBatchWithoutGroupInfo(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(3)
	if err := h.runArgs("halo"); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if err := h.runArgs("mode chat"); err != nil {
		t.Fatalf("mode: %v", err)
	}
	if got := h.lister.callCount(); got != 1 {
		t.Fatalf("ListGroups calls = %d, want 1", got)
	}
	if got := h.lister.infoCount(); got != 0 {
		t.Fatalf("GroupInfo calls = %d, want 0 (batch carries subjects)", got)
	}
}

// TestBroadcastGroupListRateLimitIsUsageHint proves a 429 from the joined-group
// query becomes an operator hint, not the raw adapter error, and is not
// retried.
func TestBroadcastGroupListRateLimitIsUsageHint(t *testing.T) {
	h := newBroadcastHarness(t)
	h.lister.err = fmt.Errorf("%w: info query returned status 429: rate-overlimit", ErrGroupListRateLimited)
	if err := h.runArgs("halo"); err != nil {
		t.Fatalf("draft: %v", err)
	}
	hint := requireUsage(t, h.runArgs("mode chat"))
	if !strings.Contains(hint.Message, "ngebatesin daftar grup") {
		t.Fatalf("rate-limit hint = %q", hint.Message)
	}
	if got := h.lister.callCount(); got != 1 {
		t.Fatalf("ListGroups calls = %d, want 1 (no tight retry)", got)
	}
	if len(h.msgr.sent()) != 0 {
		t.Fatal("rate-limited listing produced outbound sends")
	}
}

// ── pending draft ownership + TTL ──────────────────────────────────────────

// TestBroadcastDraftIsScopedToItsOwner proves one owner's pending draft can
// never be resumed by another owner: the second owner starts their own draft
// and the first owner's draft is untouched.
func TestBroadcastDraftIsScopedToItsOwner(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(2)
	if err := h.runArgs("draft owner satu"); err != nil {
		t.Fatalf("draft: %v", err)
	}

	other := ingest.Envelope{
		MessageID: "bc-other", ChatJID: "628777777777@s.whatsapp.net",
		SenderJID: "628777777777@s.whatsapp.net", PushName: "Other",
		Timestamp: h.now, Kind: ingest.KindMessage, Prefix: ".", Command: "broadcast",
		RawArgs: "mode chat", Args: []string{"mode", "chat"},
	}
	// The other owner has no draft at step "mode", so v1 falls through to
	// startSession("mode chat") — a NEW draft of their own.
	if err := h.run(other); err != nil {
		t.Fatalf("other owner: %v", err)
	}
	first, ok := h.state.get(broadcastTestKey(), h.now)
	if !ok || first.step != broadcastStepMode {
		t.Fatalf("first owner draft disturbed: %+v", first)
	}
	if first.draft.text != "draft owner satu" {
		t.Fatalf("first owner draft text = %q", first.draft.text)
	}
	second, ok := h.state.get("628777777777@s.whatsapp.net|628777777777@s.whatsapp.net", h.now)
	if !ok || second.step != broadcastStepMode || second.draft.text != "mode chat" {
		t.Fatalf("second owner draft = %+v", second)
	}
}

func TestBroadcastExpiredDraftDoesNotSend(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(2)
	h.reachConfirm("halo")
	h.now = h.now.Add(broadcastSessionTTL + time.Second)

	// The pending draft expired, so `confirm y` starts a fresh draft instead of
	// sending to stale targets.
	if err := h.runArgs("confirm y"); err != nil {
		t.Fatalf("confirm after expiry: %v", err)
	}
	if got := len(h.msgr.sent()); got != 0 {
		t.Fatalf("expired draft sent %d messages", got)
	}
	sess, ok := h.state.get(broadcastTestKey(), h.now)
	if !ok || sess.step != broadcastStepMode {
		t.Fatalf("expected a fresh draft, got %+v", sess)
	}
	if sess.draft.text != "confirm y" {
		t.Fatalf("fresh draft text = %q", sess.draft.text)
	}
}

func TestBroadcastCancelDropsDraft(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(2)
	h.reachConfirm("halo")

	if err := h.runArgs("batal"); err != nil {
		t.Fatalf("batal: %v", err)
	}
	if !strings.Contains(h.msgr.lastReply(t), "batalin") {
		t.Fatalf("cancel reply = %q", h.msgr.lastReply(t))
	}
	if _, ok := h.state.get(broadcastTestKey(), h.now); ok {
		t.Fatal("cancel must drop the pending draft")
	}
	if err := h.runArgs("confirm y"); err != nil {
		t.Fatalf("confirm after cancel: %v", err)
	}
	if got := len(h.msgr.sent()); got != 0 {
		t.Fatalf("cancelled draft sent %d messages", got)
	}
}

// ── dry-run / preview ──────────────────────────────────────────────────────

// TestBroadcastDryRunSendsNothing proves `--dry-run` reaches the preview and a
// confirm sends zero messages while still producing the dry-run body.
func TestBroadcastDryRunSendsNothing(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(3)
	h.reachConfirm("--dry-run pengumuman penting")

	preview := h.msgr.lastReply(t)
	if !strings.Contains(preview, "*Simulasi*: Ya") {
		t.Fatalf("preview missing dry-run marker:\n%s", preview)
	}
	if !strings.Contains(preview, "pengumuman penting") {
		t.Fatalf("preview missing draft text:\n%s", preview)
	}
	if strings.Contains(preview, "--dry-run") {
		t.Fatalf("preview leaked the dry-run flag into the draft:\n%s", preview)
	}

	hint := requireUsage(t, h.runArgs("confirm y"))
	if !strings.Contains(hint.Message, "ga ada pesan yang dikirim") {
		t.Fatalf("dry-run body = %q", hint.Message)
	}
	if got := len(h.msgr.sent()); got != 0 {
		t.Fatalf("dry-run sent %d messages", got)
	}
	if used, _ := h.state.usage(h.now); used != 0 {
		t.Fatalf("dry-run consumed %d rate slots", used)
	}
	if _, ok := h.state.get(broadcastTestKey(), h.now); ok {
		t.Fatal("dry-run must end the draft")
	}
}

// ── text / media shapes ────────────────────────────────────────────────────

// TestBroadcastTextPreservesMultilineAndStripsOnlyFlags pins the draft text
// contract: line breaks survive verbatim, only the dry-run flag tokens are
// removed.
func TestBroadcastTextPreservesMultilineAndStripsOnlyFlags(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		want    string
		dryRun  bool
		command string
	}{
		{
			name: "multiline",
			raw:  "baris satu\nbaris dua\n\nbaris empat",
			want: "baris satu\nbaris dua\n\nbaris empat",
		},
		{
			name: "multiline with flag in the middle",
			raw:  "pengumuman\n--dry-run\nlanjut",
			want: "pengumuman\nlanjut",
		},
		{
			name: "flag first",
			raw:  "--dry-run\nhalo",
			want: "halo",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, dryRun := parseBroadcastDraftText(tc.raw)
			if got != tc.want {
				t.Fatalf("text = %q, want %q", got, tc.want)
			}
			if dryRun != strings.Contains(tc.raw, "dry-run") {
				t.Fatalf("dryRun = %v for %q", dryRun, tc.raw)
			}
		})
	}
}

// TestBroadcastTextMessageShape proves the chat-mode text payload carries the
// multiline body plus the owner footer and mention.
func TestBroadcastTextMessageShape(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	h.reachConfirm("baris satu\nbaris dua")
	if err := h.runArgs("confirm y"); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	sent := h.msgr.sent()
	if len(sent) != 1 {
		t.Fatalf("sends = %d, want 1", len(sent))
	}
	msg := sent[0].msg.GetExtendedTextMessage()
	if msg == nil {
		t.Fatalf("text broadcast must be an extended text message: %v", sent[0].msg)
	}
	text := msg.GetText()
	if !strings.HasPrefix(text, "baris satu\nbaris dua") {
		t.Fatalf("multiline body lost:\n%s", text)
	}
	if !strings.Contains(text, "*Pengumuman dari* @628999999999") {
		t.Fatalf("footer missing:\n%s", text)
	}
	mentions := msg.GetContextInfo().GetMentionedJID()
	if len(mentions) != 1 || mentions[0] != broadcastTestOwner() {
		t.Fatalf("mentions = %v", mentions)
	}
}

// TestBroadcastForwardedMediaRedactsForeignContext proves the forwarded leaf is
// a deep copy that drops the source's quoted context and foreign mentions, sets
// the forward markers and keeps the owner-typed multiline caption.
func TestBroadcastForwardedMediaRedactsForeignContext(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)

	original := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Caption:    proto.String("caption sumber"),
		FileLength: proto.Uint64(2048),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:      proto.String("foreign-stanza"),
			Participant:   proto.String("628111111111@s.whatsapp.net"),
			QuotedMessage: &waE2E.Message{Conversation: proto.String("rahasia")},
			MentionedJID:  []string{"628111111111@s.whatsapp.net"},
		},
	}}
	env := h.env("caption owner\nbaris dua")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg", Size: 2048}
	env.Raw = original

	if err := h.run(env); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if err := h.runArgs("mode chat"); err != nil {
		t.Fatalf("mode: %v", err)
	}
	if err := h.runArgs("target semua"); err != nil {
		t.Fatalf("target: %v", err)
	}
	if err := h.runArgs("confirm y"); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	sent := h.msgr.sent()
	if len(sent) != 1 {
		t.Fatalf("sends = %d, want 1", len(sent))
	}
	leaf := sent[0].msg.GetImageMessage()
	if leaf == nil {
		t.Fatalf("media broadcast must stay an image message: %v", sent[0].msg)
	}
	caption := leaf.GetCaption()
	if !strings.HasPrefix(caption, "caption owner\nbaris dua") {
		t.Fatalf("owner caption not preserved:\n%q", caption)
	}
	if strings.Contains(caption, "caption sumber") {
		t.Fatalf("source caption leaked:\n%q", caption)
	}
	ci := leaf.GetContextInfo()
	if ci.GetStanzaID() != "" || ci.GetParticipant() != "" || ci.GetQuotedMessage() != nil {
		t.Fatalf("foreign quoted context leaked: %+v", ci)
	}
	mentions := ci.GetMentionedJID()
	if len(mentions) != 1 || mentions[0] != broadcastTestOwner() {
		t.Fatalf("mentions = %v, want only the owner", mentions)
	}
	if ci.GetForwardingScore() != 5 || !ci.GetIsForwarded() {
		t.Fatalf("forward markers missing: score=%d forwarded=%v", ci.GetForwardingScore(), ci.GetIsForwarded())
	}
	// The source proto must never be mutated by a broadcast.
	if original.ImageMessage.GetContextInfo().GetStanzaID() != "foreign-stanza" {
		t.Fatal("source leaf was mutated")
	}
	if original.ImageMessage.GetCaption() != "caption sumber" {
		t.Fatal("source caption was mutated")
	}
}

// TestBroadcastRejectsViewOnceAndEphemeral proves replay of consumable content
// never reaches the draft stage.
func TestBroadcastRejectsViewOnceAndEphemeral(t *testing.T) {
	viewOnce := &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{
		Message: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}},
	}}
	ephemeral := &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{
		Message: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}},
	}}
	for name, leaf := range map[string]*waE2E.Message{"view-once": viewOnce, "ephemeral": ephemeral} {
		t.Run(name, func(t *testing.T) {
			h := newBroadcastHarness(t)
			h.seedGroups(1)
			env := h.env("caption")
			env.Media = ingest.MediaInfo{Kind: ingest.MediaImage}
			env.Raw = leaf
			hint := requireUsage(t, h.run(env))
			if !strings.Contains(hint.Message, "sekali lihat atau sementara") {
				t.Fatalf("replay hint = %q", hint.Message)
			}
			if h.lister.callCount() != 0 || len(h.msgr.sent()) != 0 {
				t.Fatal("rejected replay still produced work")
			}
		})
	}
}

// ── rate cap + cancellation ────────────────────────────────────────────────

// TestBroadcastHourlyCapRefusesWholeBatch proves the 80/hour window is checked
// before the first send and that a refused batch sends nothing.
func TestBroadcastHourlyCapRefusesWholeBatch(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(3)
	for i := 0; i < broadcastRateCap; i++ {
		if _, ok := h.state.take(h.now); !ok {
			t.Fatalf("could not fill rate window at %d", i)
		}
	}
	h.reachConfirm("halo")

	hint := requireUsage(t, h.runArgs("confirm y"))
	if !strings.Contains(hint.Message, "batas kirim per jam") {
		t.Fatalf("rate-limit body = %q", hint.Message)
	}
	if got := len(h.msgr.sent()); got != 0 {
		t.Fatalf("rate-limited batch sent %d messages", got)
	}
}

// TestBroadcastRateWindowExpires proves a slot frees up after the window.
func TestBroadcastRateWindowExpires(t *testing.T) {
	h := newBroadcastHarness(t)
	for i := 0; i < broadcastRateCap; i++ {
		h.state.take(h.now)
	}
	if used, _ := h.state.usage(h.now); used != broadcastRateCap {
		t.Fatalf("used = %d, want %d", used, broadcastRateCap)
	}
	later := h.now.Add(broadcastRateWindow + time.Second)
	if used, remaining := h.state.usage(later); used != 0 || remaining != broadcastRateCap {
		t.Fatalf("after window: used=%d remaining=%d", used, remaining)
	}
}

// TestBroadcastRateReservationIsConcurrencySafe proves the hourly window cannot
// be over-reserved by concurrent batches: parallel take() calls grant at most
// the cap, and a release() returns exactly one slot.
func TestBroadcastRateReservationIsConcurrencySafe(t *testing.T) {
	h := newBroadcastHarness(t)
	const workers = 32
	var wg sync.WaitGroup
	var mu sync.Mutex
	granted := make([]uint64, 0, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if id, ok := h.state.take(h.now); ok {
				mu.Lock()
				granted = append(granted, id)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(granted) != workers {
		t.Fatalf("granted = %d, want %d (well under the %d cap)", len(granted), workers, broadcastRateCap)
	}
	if used, _ := h.state.usage(h.now); used != workers {
		t.Fatalf("used = %d, want %d", used, workers)
	}
	// Releasing a slot frees exactly one and keeps the rest reserved.
	h.state.release(granted[0])
	if used, _ := h.state.usage(h.now); used != workers-1 {
		t.Fatalf("used after release = %d, want %d", used, workers-1)
	}
	h.state.release(granted[0]) // double release is a no-op, never negative
	if used, _ := h.state.usage(h.now); used != workers-1 {
		t.Fatalf("double release changed the window: used = %d", used)
	}
}

// TestBroadcastCancellationStopsRemainingTargets proves a canceled context ends
// the batch truthfully: the sends that ACKed are counted, the rest are reported
// as not sent, and no further send is attempted. The outcome is one UsageError
// carrying the truthful report with the cancellation cause still reachable.
func TestBroadcastCancellationStopsRemainingTargets(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(4)
	h.reachConfirm("halo")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Cancel during the first inter-send wait: exactly one send happens.
	h.state.sleep = func(context.Context, time.Duration) error {
		cancel()
		return context.Canceled
	}
	cc := &dispatch.CommandContext{Envelope: h.env("confirm y"), IsOwner: true, Reply: h.msgr}
	err := h.handler(ctx, cc)
	if got := len(h.msgr.sent()); got != 1 {
		t.Fatalf("sends after cancel = %d, want 1", got)
	}
	usage := requireUsage(t, err)
	if !strings.Contains(usage.Message, "*Terkirim*: 1") {
		t.Fatalf("report must count only the ACKed send:\n%s", usage.Message)
	}
	if !strings.Contains(usage.Message, "*Dilewati*: 3") {
		t.Fatalf("report must state the unsent remainder:\n%s", usage.Message)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation cause lost: %v", err)
	}
}

// ── truthful failure accounting ────────────────────────────────────────────

// TestBroadcastFailuresCountOnlyAckSuccess proves a transport failure is not
// reported as success and the report is partial, not a fake full success.
func TestBroadcastFailuresCountOnlyAckSuccess(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(3)
	h.reachConfirm("halo")
	failing := broadcastTestGroupJID(1)
	h.msgr.sendErr[failing] = errors.New("socket closed by peer")

	usage := requireUsage(t, h.runArgs("confirm y"))
	if got := len(h.msgr.sent()); got != 2 {
		t.Fatalf("ACKed sends = %d, want 2", got)
	}
	if !strings.Contains(usage.Message, "*Terkirim*: 2") || !strings.Contains(usage.Message, "*Gagal*: 1") {
		t.Fatalf("report must be truthful and partial:\n%s", usage.Message)
	}
	// A partial batch is consumed once: the frame is a UsageError (served), so
	// the dispatcher never counts it as a fake success nor replays the sends.
	// An opaque error is NOT retried: it may already have been delivered.
	if n := h.msgr.attempts(failing); n != 1 {
		t.Fatalf("opaque failure attempts = %d, want 1 (no ambiguous retry)", n)
	}
	// The failed target's rate slot is released; the two ACKed ones stay used.
	if used, _ := h.state.usage(h.now); used != 2 {
		t.Fatalf("rate slots used = %d, want 2", used)
	}
}

// TestBroadcastRetriesOnlyProvablyPreSendFailures proves the retry policy:
// ErrBroadcastRetryable is retried (up to 2 extra attempts), a timeout is not.
func TestBroadcastRetriesOnlyProvablyPreSendFailure(t *testing.T) {
	t.Run("retryable then success", func(t *testing.T) {
		h := newBroadcastHarness(t)
		h.seedGroups(1)
		h.reachConfirm("halo")
		target := broadcastTestGroupJID(0)
		h.msgr.hook = func(chat string, n int) error {
			if chat == target && n == 1 {
				return errors.Join(ErrBroadcastRetryable, errors.New("not connected"))
			}
			return nil
		}
		if err := h.runArgs("confirm y"); err != nil {
			t.Fatalf("confirm: %v", err)
		}
		if n := h.msgr.attempts(target); n != 2 {
			t.Fatalf("attempts = %d, want 2 (one retry)", n)
		}
		if got := len(h.msgr.sent()); got != 1 {
			t.Fatalf("ACKed sends = %d, want 1", got)
		}
		if report := h.msgr.lastReply(t); !strings.Contains(report, "*Terkirim*: 1") || !strings.Contains(report, "*Gagal*: 0") {
			t.Fatalf("report = %s", report)
		}
	})

	t.Run("timeout is never retried", func(t *testing.T) {
		h := newBroadcastHarness(t)
		h.seedGroups(1)
		h.reachConfirm("halo")
		target := broadcastTestGroupJID(0)
		h.msgr.sendErr[target] = context.DeadlineExceeded
		err := h.runArgs("confirm y")
		usage := requireUsage(t, err)
		if n := h.msgr.attempts(target); n != 1 {
			t.Fatalf("timeout attempts = %d, want 1 (ambiguous, never retried)", n)
		}
		if !strings.Contains(usage.Message, "kelamaan") {
			t.Fatalf("report should name the timeout:\n%s", usage.Message)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timeout cause must ride along: %v", err)
		}
	})
}

// ── large-target confirmation ──────────────────────────────────────────────

// TestBroadcastLargeTargetNeedsSecondConfirm proves >50 targets require a
// second `y` and that the first confirm sends nothing.
func TestBroadcastLargeTargetNeedsSecondConfirm(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(broadcastLargeConfirm + 1)
	h.reachConfirm("pengumuman")

	if err := h.runArgs("confirm y"); err != nil {
		t.Fatalf("first confirm: %v", err)
	}
	if got := len(h.msgr.sent()); got != 0 {
		t.Fatalf("first confirm sent %d messages, want 0", got)
	}
	if extra := h.msgr.lastReply(t); !strings.Contains(extra, "51 grup") {
		t.Fatalf("large-confirm body = %q", extra)
	}
	sess, ok := h.state.get(broadcastTestKey(), h.now)
	if !ok || !sess.largeOK {
		t.Fatalf("large-confirm flag not recorded: %+v", sess)
	}

	if err := h.runArgs("confirm y"); err != nil {
		t.Fatalf("second confirm: %v", err)
	}
	if got := len(h.msgr.sent()); got != broadcastLargeConfirm+1 {
		t.Fatalf("sends = %d, want %d", got, broadcastLargeConfirm+1)
	}
	if report := h.msgr.lastReply(t); !strings.Contains(report, "*Terkirim*: 51") {
		t.Fatalf("report = %s", report)
	}
}

// TestBroadcastAtLargeLimitStillSingleConfirm proves exactly 50 targets do not
// trigger the extra confirmation (v1 uses a strict `>`).
func TestBroadcastAtLargeLimitStillSingleConfirm(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(broadcastLargeConfirm)
	h.reachConfirm("pengumuman")
	if err := h.runArgs("confirm y"); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if got := len(h.msgr.sent()); got != broadcastLargeConfirm {
		t.Fatalf("sends = %d, want %d without an extra confirm", got, broadcastLargeConfirm)
	}
}

// ── target selection parsing ───────────────────────────────────────────────

func TestParseBroadcastSelection(t *testing.T) {
	cases := []struct {
		in    string
		total int
		kind  string
		want  []int
	}{
		{"semua", 3, "all", []int{0, 1, 2}},
		{"*", 2, "all", []int{0, 1}},
		{"batal", 3, "cancel", nil},
		{"1", 3, "indexes", []int{0}},
		{"1,3-4", 5, "indexes", []int{0, 2, 3}},
		{"2 2 3", 5, "indexes", []int{1, 2}},
		{"0", 3, "invalid", nil},
		{"4", 3, "invalid", nil},
		{"3-2", 5, "invalid", nil},
		{"1-9", 5, "invalid", nil},
		{"abc", 3, "invalid", nil},
		{"", 3, "invalid", nil},
		{"1", 0, "invalid", nil},
	}
	for _, tc := range cases {
		kind, got := parseBroadcastSelection(tc.in, tc.total)
		if kind != tc.kind {
			t.Fatalf("parseBroadcastSelection(%q,%d) kind = %q, want %q", tc.in, tc.total, kind, tc.kind)
		}
		if tc.want == nil {
			continue
		}
		if len(got) != len(tc.want) {
			t.Fatalf("parseBroadcastSelection(%q,%d) = %v, want %v", tc.in, tc.total, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("parseBroadcastSelection(%q,%d) = %v, want %v", tc.in, tc.total, got, tc.want)
			}
		}
	}
}

func TestBroadcastIndexHelpers(t *testing.T) {
	if got := mergeBroadcastIndexes([]int{2, 0}, []int{1, 2}); len(got) != 3 || got[0] != 0 || got[1] != 1 || got[2] != 2 {
		t.Fatalf("merge = %v", got)
	}
	if got := removeBroadcastIndexes([]int{0, 1, 2}, []int{1}); len(got) != 2 || got[0] != 0 || got[1] != 2 {
		t.Fatalf("remove = %v", got)
	}
}

// TestBroadcastTargetPickingAccumulates proves the incremental picker merges
// selections and `selesai` moves to the preview with exactly those targets.
func TestBroadcastTargetPickingAccumulates(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(3)
	if err := h.runArgs("halo"); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if err := h.runArgs("mode chat"); err != nil {
		t.Fatalf("mode: %v", err)
	}
	if err := h.runArgs("target 1"); err != nil {
		t.Fatalf("target 1: %v", err)
	}
	if err := h.runArgs("target 3"); err != nil {
		t.Fatalf("target 3: %v", err)
	}
	sess, ok := h.state.get(broadcastTestKey(), h.now)
	if !ok || len(sess.selected) != 2 {
		t.Fatalf("selection = %+v", sess.selected)
	}
	if err := h.runArgs("target selesai"); err != nil {
		t.Fatalf("selesai: %v", err)
	}
	sess, ok = h.state.get(broadcastTestKey(), h.now)
	if !ok || sess.step != broadcastStepConfirm || len(sess.targets) != 2 {
		t.Fatalf("confirm state = %+v", sess)
	}
	if !strings.Contains(h.msgr.lastReply(t), "Tujuan (2 grup)") {
		t.Fatalf("preview = %s", h.msgr.lastReply(t))
	}
}

// ── mode handling ──────────────────────────────────────────────────────────

// TestBroadcastSWGCModeIsNotFaked proves that without a group-status transport
// the swgc mode answers a usage hint instead of pretending to send.
func TestBroadcastSWGCModeIsNotFaked(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(2)
	h.deps.Media = &countingMedia{} // no GroupStatusSender
	if err := h.runArgs("halo"); err != nil {
		t.Fatalf("draft: %v", err)
	}
	hint := requireUsage(t, h.runArgs("mode swgc"))
	if !strings.Contains(hint.Message, "belum bisa dipake") {
		t.Fatalf("swgc hint = %q", hint.Message)
	}
	if h.lister.callCount() != 0 || len(h.msgr.sent()) != 0 {
		t.Fatal("unsupported swgc mode still listed groups or sent")
	}
}

// TestBroadcastSWGCModeAcceptsText proves a text draft reaches every target as
// text + owner footer, with no media download and no duplicate send.
func TestBroadcastSWGCModeAcceptsText(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(2)
	statusSender := &fakeGroupStatusSender{msgr: h.msgr}
	h.deps.Media = statusSender
	downloads := 0
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		downloads++
		return []byte("img"), "image/png", nil
	}
	if err := h.runArgs("teks doang"); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if err := h.runArgs("mode swgc"); err != nil {
		t.Fatalf("text status mode: %v", err)
	}
	if err := h.runArgs("target semua"); err != nil {
		t.Fatalf("target: %v", err)
	}
	if err := h.runArgs("confirm y"); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if len(statusSender.sent) != 2 {
		t.Fatalf("text status sends = %+v", statusSender.sent)
	}
	if statusSender.to[0] == statusSender.to[1] {
		t.Fatalf("duplicate target: %v", statusSender.to)
	}
	for _, spec := range statusSender.sent {
		if spec.MediaKind != "" || len(spec.Media) != 0 || spec.MimeType != "" {
			t.Fatalf("text status carried media: %+v", spec)
		}
		if !strings.HasPrefix(spec.Caption, "teks doang\n\n") ||
			!strings.Contains(spec.Caption, "*Pengumuman dari* Owner") {
			t.Fatalf("text status caption = %q", spec.Caption)
		}
	}
	if downloads != 0 {
		t.Fatalf("text status downloaded media %d times", downloads)
	}
}

// TestGroupStatusContractIsSharedAndSingle proves the group-status capability is
// ONE exported contract (`GroupStatusSender` + `GroupStatusSpec`) reachable from
// BOTH existing optional seams, so the group-native lane (.upswgc) can host it
// without a second type. A transport registered on Deps.GroupLister must be
// found exactly like one on Deps.Media.
func TestGroupStatusContractIsSharedAndSingle(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	// Host the capability on the GroupLister seam instead of Media.
	listerSender := &statusLister{GroupLister: h.lister, sender: &fakeGroupStatusSender{msgr: h.msgr}}
	h.deps.GroupLister = listerSender
	h.deps.Media = &countingMedia{} // Media does NOT implement it

	if _, ok := groupStatusSender(h.deps); !ok {
		t.Fatal("GroupStatusSender must be detected on the GroupLister seam")
	}
	if err := h.runArgs("halo"); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if err := h.runArgs("mode swgc"); err != nil {
		t.Fatalf("mode: %v", err)
	}
	if err := h.runArgs("target semua"); err != nil {
		t.Fatalf("target: %v", err)
	}
	if err := h.runArgs("confirm y"); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	statusSender := listerSender.sender.(*fakeGroupStatusSender)
	if len(statusSender.sent) != 1 {
		t.Fatalf("GroupLister status sender = %+v", statusSender.sent)
	}
	got := statusSender.sent[0].Caption
	if !strings.HasPrefix(got, "halo\n\n") || !strings.Contains(got, "*Pengumuman dari* Owner") {
		t.Fatalf("GroupLister status caption = %q", got)
	}
}

// statusLister hosts the shared status capability on the GroupLister seam.
type statusLister struct {
	GroupLister
	sender GroupStatusSender
}

func (s *statusLister) SendGroupStatus(ctx context.Context, groupJID string, spec GroupStatusSpec) error {
	return s.sender.SendGroupStatus(ctx, groupJID, spec)
}

// fakeGroupStatusSender records group-status publishes.
type fakeGroupStatusSender struct {
	broadcastMediaStub
	onSend func(context.Context)
	msgr   *broadcastMessenger
	sent   []GroupStatusSpec
	to     []string
	err    error
}

func (f *fakeGroupStatusSender) SendGroupStatus(ctx context.Context, groupJID string, spec GroupStatusSpec) error {
	if f.onSend != nil {
		f.onSend(ctx)
	}
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, spec)
	f.to = append(f.to, groupJID)
	f.msgr.mu.Lock()
	f.msgr.sends = append(f.msgr.sends, broadcastSend{chat: groupJID})
	f.msgr.mu.Unlock()
	return nil
}

// TestBroadcastSWGCUsesTransportSeam proves the seam is used when wired, and
// that the media is downloaded once before the first target.
func TestBroadcastSWGCUsesTransportSeam(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(2)
	statusSender := &fakeGroupStatusSender{msgr: h.msgr}
	h.deps.Media = statusSender
	var downloads int
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		downloads++
		return []byte("img"), "image/png", nil
	}
	env := h.env("caption status")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}
	env.Raw = &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}

	if err := h.run(env); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if err := h.runArgs("mode swgc"); err != nil {
		t.Fatalf("mode: %v", err)
	}
	if err := h.runArgs("target semua"); err != nil {
		t.Fatalf("target: %v", err)
	}
	if err := h.runArgs("confirm y"); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if downloads != 1 {
		t.Fatalf("downloads = %d, want 1 (fetched once before the batch)", downloads)
	}
	if len(statusSender.sent) != 2 {
		t.Fatalf("status sends = %d, want 2", len(statusSender.sent))
	}
	if statusSender.sent[0].MediaKind != "image" ||
		!strings.HasPrefix(statusSender.sent[0].Caption, "caption status") ||
		!strings.Contains(statusSender.sent[0].Caption, "*Pengumuman dari* Owner") {
		t.Fatalf("status spec = %+v", statusSender.sent[0])
	}
	if statusSender.sent[0].MimeType != "image/png" {
		t.Fatalf("status mime = %q", statusSender.sent[0].MimeType)
	}
}

// TestBroadcastSWGCDownloadFailureAborts proves a media failure aborts before
// any send and keeps its cause.
func TestBroadcastSWGCDownloadFailureAborts(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(2)
	statusSender := &fakeGroupStatusSender{msgr: h.msgr}
	h.deps.Media = statusSender
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return nil, "", errors.New("media fetch failed")
	}
	env := h.env("caption")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaImage}
	env.Raw = &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}
	if err := h.run(env); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if err := h.runArgs("mode swgc"); err != nil {
		t.Fatalf("mode: %v", err)
	}
	if err := h.runArgs("target semua"); err != nil {
		t.Fatalf("target: %v", err)
	}
	err := h.runArgs("confirm y")
	if err == nil {
		t.Fatal("expected an operational error")
	}
	requireNotUsage(t, err)
	if !errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "media fetch failed") {
		t.Fatalf("cause not preserved: %v", err)
	}
	if len(statusSender.sent) != 0 || len(h.msgr.sent()) != 0 {
		t.Fatal("download failure still sent")
	}
}

// ── session bound ──────────────────────────────────────────────────────────

// TestBroadcastSessionTableIsBounded proves the pending-draft table cannot grow
// without bound: expired entries are pruned and the oldest is evicted.
func TestBroadcastSessionTableIsBounded(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	for i := 0; i < broadcastMaxSessions; i++ {
		owner := "62800000000" + itoaBroadcast(i) + "@s.whatsapp.net"
		env := ingest.Envelope{
			MessageID: "b" + itoaBroadcast(i), ChatJID: owner, SenderJID: owner,
			Timestamp: h.now, Kind: ingest.KindMessage, Prefix: ".", Command: "broadcast",
			RawArgs: "draft", Args: []string{"draft"},
		}
		if err := h.run(env); err != nil {
			t.Fatalf("draft %d: %v", i, err)
		}
		h.now = h.now.Add(time.Second)
	}
	h.state.mu.Lock()
	size := len(h.state.sessions)
	h.state.mu.Unlock()
	if size != broadcastMaxSessions {
		t.Fatalf("session table size = %d, want %d", size, broadcastMaxSessions)
	}

	// A brand-new owner still gets a slot (oldest evicted), never an unbounded
	// table and never a silent overwrite of the caller's own draft.
	env := ingest.Envelope{
		MessageID: "bnew", ChatJID: "628555555555@s.whatsapp.net",
		SenderJID: "628555555555@s.whatsapp.net", Timestamp: h.now,
		Kind: ingest.KindMessage, Prefix: ".", Command: "broadcast",
		RawArgs: "draft baru", Args: []string{"draft", "baru"},
	}
	if err := h.run(env); err != nil {
		t.Fatalf("new owner draft: %v", err)
	}
	h.state.mu.Lock()
	size = len(h.state.sessions)
	h.state.mu.Unlock()
	if size != broadcastMaxSessions {
		t.Fatalf("session table size = %d after eviction, want %d", size, broadcastMaxSessions)
	}
}

// TestBroadcastUsageOnEmptyDraft proves an empty draft is a usage outcome with
// no listing and no send.
func TestBroadcastUsageOnEmptyDraft(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	hint := requireUsage(t, h.runArgs(""))
	if !strings.Contains(hint.Message, ".broadcast") {
		t.Fatalf("empty-draft hint = %q", hint.Message)
	}
	if h.lister.callCount() != 0 || len(h.msgr.sent()) != 0 {
		t.Fatal("empty draft produced work")
	}
}

// TestBroadcastListFailureKeepsCause proves a real ListGroups failure is an
// operational error (not a usage hint) and preserves %w.
func TestBroadcastListFailureKeepsCause(t *testing.T) {
	h := newBroadcastHarness(t)
	cause := errors.New("wa adapter: list groups: socket down")
	h.lister.err = cause
	if err := h.runArgs("halo"); err != nil {
		t.Fatalf("draft: %v", err)
	}
	err := h.runArgs("mode chat")
	requireNotUsage(t, err)
	if !errors.Is(err, cause) {
		t.Fatalf("cause not preserved: %v", err)
	}
}

// ── owner chat boundary + namespace isolation ──────────────────────────────

// TestBroadcastRefusesNonPersonalChat keeps the original guard test name but
// now proves the corrected boundary: the owner identity, not the chat kind,
// decides. Owner group, DM and LID chats are accepted; status@broadcast, an
// empty chat and a server-less address are still refused before any work.
func TestBroadcastRefusesNonPersonalChat(t *testing.T) {
	const groupChat = "120363000000000001@g.us"
	cases := []struct {
		name    string
		chat    string
		isGroup bool
		allowed bool
	}{
		{name: "owner-group", chat: groupChat, isGroup: true, allowed: true},
		{name: "owner-dm", chat: broadcastTestOwner(), allowed: true},
		{name: "owner-lid", chat: "30168034869324@lid", allowed: true},
		{name: "status-broadcast", chat: "status@broadcast"},
		{name: "empty-chat", chat: ""},
		{name: "no-server", chat: "120363000000000001"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newBroadcastHarness(t)
			h.seedGroups(2)
			var downloads int
			h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
				downloads++
				return []byte("x"), "image/png", nil
			}
			env := h.env("halo")
			env.ChatJID = tc.chat
			env.IsGroup = tc.isGroup

			if tc.allowed {
				if err := h.run(env); err != nil {
					t.Fatalf("%s rejected: %v", tc.name, err)
				}
				key := broadcastTestOwner() + "|" + tc.chat
				sess, ok := h.state.get(key, h.now)
				if !ok || sess.draft.text != "halo" {
					t.Fatalf("%s draft = %+v, ok=%v", tc.name, sess, ok)
				}
				if h.msgr.replyCount() != 1 {
					t.Fatalf("%s replies = %d, want the mode prompt", tc.name, h.msgr.replyCount())
				}
			} else {
				hint := requireUsage(t, h.run(env))
				if !strings.Contains(hint.Message, "chat pribadi atau grup") {
					t.Fatalf("%s hint = %q", tc.name, hint.Message)
				}
				h.state.mu.Lock()
				pending := len(h.state.sessions)
				h.state.mu.Unlock()
				if pending != 0 {
					t.Fatalf("%s opened %d drafts", tc.name, pending)
				}
				if h.msgr.replyCount() != 0 {
					t.Fatalf("%s produced %d replies", tc.name, h.msgr.replyCount())
				}
			}
			if h.lister.callCount() != 0 || downloads != 0 || len(h.msgr.sent()) != 0 {
				t.Fatalf("%s listed groups, downloaded or sent during the draft step", tc.name)
			}
		})
	}
}

// TestBroadcastOwnerGroupMediaDraft proves a video with a caption sent by the
// owner in a group drafts normally, with the same media shape as a DM.
func TestBroadcastOwnerGroupMediaDraft(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	const groupChat = "120363000000000001@g.us"
	env := h.env("caption video owner")
	env.ChatJID = groupChat
	env.IsGroup = true
	env.Media = ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4"}
	env.Raw = &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Caption: proto.String("caption video owner")}}
	if err := h.run(env); err != nil {
		t.Fatalf("owner group media draft: %v", err)
	}
	sess, ok := h.state.get(broadcastTestOwner()+"|"+groupChat, h.now)
	if !ok || sess.draft.kind != broadcastDraftMedia || sess.draft.mediaKind != "video" {
		t.Fatalf("owner group media draft = %+v, ok=%v", sess, ok)
	}
	if sess.draft.caption != "caption video owner" {
		t.Fatalf("owner group media caption = %q", sess.draft.caption)
	}
}

// TestBroadcastOwnerGroupEmptyDraftUsesDraftUsage proves an empty `.bc` in a
// group reaches the ordinary draft usage, not the old DM rejection.
func TestBroadcastOwnerGroupEmptyDraftUsesDraftUsage(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	env := h.env("")
	env.ChatJID = "120363000000000001@g.us"
	env.IsGroup = true
	hint := requireUsage(t, h.run(env))
	if !strings.Contains(hint.Message, ".broadcast") {
		t.Fatalf("empty group draft hint = %q", hint.Message)
	}
	h.state.mu.Lock()
	pending := len(h.state.sessions)
	h.state.mu.Unlock()
	if pending != 0 {
		t.Fatalf("empty group draft opened %d sessions", pending)
	}
}

// TestBroadcastDraftIsScopedToItsChat proves the session key includes the ACTUAL
// chat JID: the same owner in a different personal chat cannot list, resume or
// cancel the first chat's draft, and never merges the two.
func TestBroadcastDraftIsScopedToItsChat(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(2)
	if err := h.runArgs("draft chat satu"); err != nil {
		t.Fatalf("draft: %v", err)
	}

	// Same owner sender, a DIFFERENT personal chat (server still
	// s.whatsapp.net).
	other := h.env("draft chat dua")
	other.ChatJID = "628111111111@s.whatsapp.net"
	if err := h.run(other); err != nil {
		t.Fatalf("other chat: %v", err)
	}

	first, ok := h.state.get(broadcastTestKey(), h.now)
	if !ok || first.draft.text != "draft chat satu" {
		t.Fatalf("first chat draft disturbed: %+v", first)
	}
	otherKey := broadcastTestOwner() + "|628111111111@s.whatsapp.net"
	second, ok := h.state.get(otherKey, h.now)
	if !ok || second.draft.text != "draft chat dua" {
		t.Fatalf("second chat draft = %+v", second)
	}

	// A `batal` from the second chat drops only the second chat's draft.
	cancelOther := h.env("batal")
	cancelOther.ChatJID = "628111111111@s.whatsapp.net"
	if err := h.run(cancelOther); err != nil {
		t.Fatalf("cancel from second chat: %v", err)
	}
	if _, ok := h.state.get(broadcastTestKey(), h.now); !ok {
		t.Fatal("cancel from another chat dropped the first chat's draft")
	}
	if _, ok := h.state.get(otherKey, h.now); ok {
		t.Fatal("cancel did not drop the invoking chat's draft")
	}
}

// TestBroadcastDraftScopedAcrossGroupAndDM proves the ACTUAL chat is part of
// the key: the same owner's group draft and DM draft never merge, and `batal`
// in one chat leaves the other untouched.
func TestBroadcastDraftScopedAcrossGroupAndDM(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(2)
	const groupChat = "120363000000000001@g.us"

	if err := h.runArgs("draft dm"); err != nil {
		t.Fatalf("dm draft: %v", err)
	}
	group := h.env("draft grup")
	group.ChatJID = groupChat
	group.IsGroup = true
	if err := h.run(group); err != nil {
		t.Fatalf("group draft: %v", err)
	}
	groupKey := broadcastTestOwner() + "|" + groupChat
	dmSess, ok := h.state.get(broadcastTestKey(), h.now)
	if !ok || dmSess.draft.text != "draft dm" {
		t.Fatalf("dm draft = %+v, ok=%v", dmSess, ok)
	}
	groupSess, ok := h.state.get(groupKey, h.now)
	if !ok || groupSess.draft.text != "draft grup" {
		t.Fatalf("group draft = %+v, ok=%v", groupSess, ok)
	}

	cancelGroup := h.env("batal")
	cancelGroup.ChatJID = groupChat
	cancelGroup.IsGroup = true
	if err := h.run(cancelGroup); err != nil {
		t.Fatalf("group cancel: %v", err)
	}
	if _, ok := h.state.get(groupKey, h.now); ok {
		t.Fatal("batal in the group did not drop the group draft")
	}
	if _, ok := h.state.get(broadcastTestKey(), h.now); !ok {
		t.Fatal("batal in the group dropped the owner's DM draft")
	}
}

// ── canceled context: zero effect before any work ──────────────────────────

// TestBroadcastPreCanceledContextNoWork proves a canceled context has zero
// effect even when the handler is called directly: no draft, no list, no
// download, no send, and the cause is preserved (never detached silently).
func TestBroadcastPreCanceledContextNoWork(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(2)
	var downloads int
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		downloads++
		return []byte("x"), "image/png", nil
	}
	env := h.env("halo")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaImage}
	env.Raw = &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}
	cc := &dispatch.CommandContext{Envelope: env, IsOwner: true, Reply: h.msgr}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := h.handler(ctx, cc)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if h.lister.callCount() != 0 || downloads != 0 || len(h.msgr.sent()) != 0 || h.msgr.replyCount() != 0 {
		t.Fatal("pre-canceled context produced work or a reply")
	}
	h.state.mu.Lock()
	pending := len(h.state.sessions)
	h.state.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pre-canceled context opened a draft: %d sessions", pending)
	}
}

// ── strict single-leaf classifier + whole-chain replay ─────────────────────

// TestBroadcastRejectsNonSingleLeafMedia proves the strict classifier refuses a
// media leaf that also carries a protocol/unknown field, a source
// MessageContextInfo, or any other non-single-leaf shape: a broadcast must only
// ever re-send exactly one provable, provenance-free leaf.
func TestBroadcastRejectsNonSingleLeafMedia(t *testing.T) {
	cases := map[string]*waE2E.Message{
		"image-plus-protocol": {
			ImageMessage:    &waE2E.ImageMessage{},
			ProtocolMessage: &waE2E.ProtocolMessage{},
		},
		"source-message-context-info": {
			ImageMessage:       &waE2E.ImageMessage{},
			MessageContextInfo: &waE2E.MessageContextInfo{},
		},
		"text-plus-image": {
			Conversation: proto.String("hi"),
			ImageMessage: &waE2E.ImageMessage{},
		},
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			h := newBroadcastHarness(t)
			h.seedGroups(1)
			env := h.env("caption")
			env.Media = ingest.MediaInfo{Kind: ingest.MediaImage}
			env.Raw = raw
			hint := requireUsage(t, h.run(env))
			if hint.Message == "" {
				t.Fatal("non-single-leaf media was accepted")
			}
			if h.lister.callCount() != 0 || len(h.msgr.sent()) != 0 {
				t.Fatal("rejected media still produced work")
			}
		})
	}
}

// TestBroadcastRejectsNestedAndExpiringReplay proves the replay refusal walks the
// WHOLE wrapper chain: a view-once wrapper buried under a document wrapper and a
// leaf ContextInfo.Expiration are both refused, not just the innermost frame.
func TestBroadcastRejectsNestedAndExpiringReplay(t *testing.T) {
	nested := &waE2E.Message{DocumentWithCaptionMessage: &waE2E.FutureProofMessage{
		Message: &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}},
		}},
	}}
	expiring := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		ContextInfo: &waE2E.ContextInfo{Expiration: proto.Uint32(604800)},
	}}
	for name, raw := range map[string]*waE2E.Message{"nested-viewonce": nested, "context-expiration": expiring} {
		t.Run(name, func(t *testing.T) {
			h := newBroadcastHarness(t)
			h.seedGroups(1)
			env := h.env("caption")
			env.Media = ingest.MediaInfo{Kind: ingest.MediaImage}
			env.Raw = raw
			hint := requireUsage(t, h.run(env))
			if !strings.Contains(hint.Message, "sekali lihat atau sementara") {
				t.Fatalf("replay hint = %q", hint.Message)
			}
			if h.lister.callCount() != 0 || len(h.msgr.sent()) != 0 {
				t.Fatal("rejected replay still produced work")
			}
		})
	}
}

// TestBroadcastQuoteTextReplayRefused proves the quote-text fallback also refuses
// an ephemeral/view-once quoted source instead of replaying it as plain text.
func TestBroadcastQuoteTextReplayRefused(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	env := h.env("")
	env.Quoted = &ingest.QuotedMessage{
		Text: "rahasia sekali",
		RawQuoted: &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}},
		}},
	}
	hint := requireUsage(t, h.run(env))
	if !strings.Contains(hint.Message, "sekali lihat atau sementara") {
		t.Fatalf("quote-text replay hint = %q", hint.Message)
	}
	if h.lister.callCount() != 0 || len(h.msgr.sent()) != 0 {
		t.Fatal("replay quote still produced work")
	}
}

// ── SWGC source fidelity + pre-download cap ────────────────────────────────

// TestBroadcastSWGCPreservesSourceMediaInfo proves the draft keeps the REAL
// source FileLength/MIME, so the adapter's pre-download size cap is enforced
// (a synthetic zero-size envelope would skip it).
func TestBroadcastSWGCPreservesSourceMediaInfo(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	statusSender := &fakeGroupStatusSender{msgr: h.msgr}
	h.deps.Media = statusSender
	var gotMedia ingest.MediaInfo
	h.deps.DownloadMedia = func(_ context.Context, env ingest.Envelope) ([]byte, string, error) {
		gotMedia = env.Media
		return []byte("img"), "image/png", nil
	}
	env := h.env("caption status")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png", Size: 4096}
	env.Raw = &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		FileLength: proto.Uint64(4096), Mimetype: proto.String("image/png"),
	}}
	if err := h.run(env); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if err := h.runArgs("mode swgc"); err != nil {
		t.Fatalf("mode: %v", err)
	}
	if err := h.runArgs("target semua"); err != nil {
		t.Fatalf("target: %v", err)
	}
	if err := h.runArgs("confirm y"); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if gotMedia.Size != 4096 || gotMedia.MimeType != "image/png" {
		t.Fatalf("download envelope media = %+v, want the real source size/mime", gotMedia)
	}
}

// TestBroadcastSWGCPreCapRefusesBeforeDownload proves an oversize declared source
// is refused as a usage hint BEFORE the download runs.
func TestBroadcastSWGCPreCapRefusesBeforeDownload(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	statusSender := &fakeGroupStatusSender{msgr: h.msgr}
	h.deps.Media = statusSender
	var downloads int
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		downloads++
		return []byte("img"), "image/png", nil
	}
	env := h.env("caption")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png", Size: media.MaxInlineImageAudioBytes + 1}
	env.Raw = &waE2E.Message{ImageMessage: &waE2E.ImageMessage{FileLength: proto.Uint64(media.MaxInlineImageAudioBytes + 1)}}
	if err := h.run(env); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if err := h.runArgs("mode swgc"); err != nil {
		t.Fatalf("mode: %v", err)
	}
	if err := h.runArgs("target semua"); err != nil {
		t.Fatalf("target: %v", err)
	}
	hint := requireUsage(t, h.runArgs("confirm y"))
	if hint.Message == "" {
		t.Fatal("oversize source accepted")
	}
	if downloads != 0 {
		t.Fatalf("download ran despite the pre-cap: %d", downloads)
	}
	if len(statusSender.sent) != 0 {
		t.Fatal("oversize source still published a status")
	}
}

// quotedStatusPreview builds a source-confirmed quoted extendedTextMessage
// with a deliberately private contextInfo. Only whitelisted leaf fields may
// survive extraction into GroupStatusPreview.
func quotedStatusPreview(link string) *ingest.QuotedMessage {
	leaf := &waE2E.ExtendedTextMessage{
		Text:                proto.String(link),
		MatchedText:         proto.String(link),
		Title:               proto.String("Judul   Sumber"),
		Description:         proto.String("Deskripsi sumber."),
		PreviewType:         waE2E.ExtendedTextMessage_VIDEO.Enum(),
		JPEGThumbnail:       []byte{0xff, 0xd8, 0xff, 0xe0, 0x11, 0x22},
		ThumbnailWidth:      proto.Uint32(320),
		ThumbnailHeight:     proto.Uint32(180),
		ThumbnailDirectPath: proto.String("/v/t62.7118-24/synthetic"),
		ThumbnailSHA256:     bytes.Repeat([]byte{0x11}, 32),
		ThumbnailEncSHA256:  bytes.Repeat([]byte{0x22}, 32),
		MediaKey:            bytes.Repeat([]byte{0x33}, 32),
		MediaKeyTimestamp:   proto.Int64(1700000000),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:    proto.String("SYNTHPRIVATE0001"),
			Participant: proto.String("628000000001@s.whatsapp.net"),
			QuotedMessage: &waE2E.Message{
				Conversation: proto.String("PRIVATE_QUOTE_BODY"),
			},
			ExternalAdReply: &waE2E.ContextInfo_ExternalAdReplyInfo{
				Title:     proto.String("PRIVATE_AD_TITLE"),
				Body:      proto.String("PRIVATE_AD_BODY"),
				SourceURL: proto.String("https://private.example/signed?token=SECRET"),
			},
		},
	}
	return &ingest.QuotedMessage{Text: link, RawQuoted: &waE2E.Message{ExtendedTextMessage: leaf}}
}

func TestGroupStatusSourcePreviewWhitelistOnly(t *testing.T) {
	const link = "https://public.example/story"
	got := groupStatusSourcePreview(quotedStatusPreview(link), "lihat "+link+".")
	if got == nil {
		t.Fatal("want a source preview")
	}
	if got.MatchedText != link || got.Title != "Judul Sumber" || got.Description != "Deskripsi sumber." {
		t.Fatalf("preview = %+v", got)
	}
	if got.PreviewType != waE2E.ExtendedTextMessage_VIDEO || got.ThumbnailWidth != 320 || got.ThumbnailHeight != 180 {
		t.Fatalf("typed fields missing: %+v", got)
	}
	if len(got.JPEGThumbnail) != 6 || len(got.MediaKey) != 32 || len(got.ThumbnailSHA256) != 32 ||
		len(got.ThumbnailEncSHA256) != 32 || !got.HasMediaKeyTimestamp || got.MediaKeyTimestamp != 1700000000 {
		t.Fatalf("byte/HQ fields missing: %+v", got)
	}
	dump := fmt.Sprintf("%+v", got)
	for _, secret := range []string{"SYNTHPRIVATE0001", "628000000001@s.whatsapp.net", "PRIVATE_QUOTE_BODY", "PRIVATE_AD_TITLE", "PRIVATE_AD_BODY", "SECRET"} {
		if strings.Contains(dump, secret) {
			t.Fatalf("private quote content leaked into preview: %s", secret)
		}
	}
}

func TestGroupStatusSourcePreviewRefusesMismatchReplayAndMetadataOnly(t *testing.T) {
	const link = "https://public.example/story"
	if got := groupStatusSourcePreview(quotedStatusPreview(link), "https://public.example/lain"); got != nil {
		t.Fatalf("mismatched preview = %+v, want nil", got)
	}
	q := quotedStatusPreview(link)
	q.RawQuoted = &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: q.RawQuoted}}
	if got := groupStatusSourcePreview(q, link); got != nil {
		t.Fatalf("replay preview = %+v, want nil", got)
	}
	bare := &ingest.QuotedMessage{RawQuoted: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String(link), MatchedText: proto.String(link),
	}}}
	if got := groupStatusSourcePreview(bare, link); got != nil {
		t.Fatalf("metadata-only preview = %+v, want nil", got)
	}
}

func TestBroadcastSWGCReusesOneSourcePreviewForBatch(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(2)
	sender := &fakeGroupStatusSender{msgr: h.msgr}
	h.deps.Media = sender
	const link = "https://public.example/story"
	env := h.env(link)
	env.Quoted = quotedStatusPreview(link)
	if err := h.run(env); err != nil {
		t.Fatalf("draft: %v", err)
	}
	for _, args := range []string{"mode swgc", "target semua", "confirm y"} {
		if err := h.runArgs(args); err != nil {
			t.Fatalf("%s: %v", args, err)
		}
	}
	if len(sender.sent) != 2 {
		t.Fatalf("batch sends = %d, want 2", len(sender.sent))
	}
	first, second := sender.sent[0].Preview, sender.sent[1].Preview
	if first == nil || first != second {
		t.Fatalf("batch must reuse ONE preview value: %p vs %p", first, second)
	}
	if first.MatchedText != link || first.Title != "Judul Sumber" {
		t.Fatalf("batch preview = %+v", first)
	}
}

// ── status media guards (size / duration / document) ───────────────────────

// A status has no document kind, so a document draft is refused at the mode
// step - before any download - instead of failing late at the transport.
func TestBroadcastSWGCRefusesDocumentDraftBeforeDownload(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	statusSender := &fakeGroupStatusSender{msgr: h.msgr}
	h.deps.Media = statusSender
	var downloads int
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		downloads++
		return []byte("pdf"), "application/pdf", nil
	}
	env := h.env("caption")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaDocument, MimeType: "application/pdf", Size: 1024}
	env.Raw = &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
		FileLength: proto.Uint64(1024), Mimetype: proto.String("application/pdf"),
	}}
	if err := h.run(env); err != nil {
		t.Fatalf("draft: %v", err)
	}
	hint := requireUsage(t, h.runArgs("mode swgc"))
	if !strings.Contains(hint.Message, "dokumen") {
		t.Fatalf("document refusal = %q", hint.Message)
	}
	if downloads != 0 || len(statusSender.sent) != 0 {
		t.Fatalf("document draft did work: downloads=%d sends=%d", downloads, len(statusSender.sent))
	}
}

// A status video longer than 90 s is a usage rejection BEFORE the first target:
// the batch is aborted (one message, full refund), never a partial report.
func TestBroadcastSWGCRejectsLongVideoBeforeAnySend(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(2)
	statusSender := &fakeGroupStatusSender{msgr: h.msgr}
	h.deps.Media = statusSender
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return statusTestMP4(0, 120, false), "video/mp4", nil
	}
	env := h.env("caption")
	// The leaf declares nothing; the container itself is 120 s.
	env.Media = ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4", Size: 4096}
	env.Raw = &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
		FileLength: proto.Uint64(4096), Mimetype: proto.String("video/mp4"),
	}}
	if err := h.run(env); err != nil {
		t.Fatalf("draft: %v", err)
	}
	for _, args := range []string{"mode swgc", "target semua"} {
		if err := h.runArgs(args); err != nil {
			t.Fatalf("%s: %v", args, err)
		}
	}
	hint := requireUsage(t, h.runArgs("confirm y"))
	if !strings.Contains(hint.Message, "120 detik") || !strings.Contains(hint.Message, "90 detik") {
		t.Fatalf("long-video hint = %q, want actual + limit", hint.Message)
	}
	if len(statusSender.sent) != 0 {
		t.Fatalf("%d statuses published for a rejected video", len(statusSender.sent))
	}
	if got := len(h.msgr.sent()); got != 0 {
		t.Fatalf("batch started (%d sends) despite the guard", got)
	}
}

// Chat mode forwards the encrypted leaf, so a >100 MB inline payload can be
// neither re-encoded nor turned into a document without re-uploading it to every
// target. It is refused on the declared size before any send, with the real
// numbers and the one workable alternative.
func TestBroadcastChatRefusesOversizeInlineForward(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	oversize := uint64(media.MaxInlineBytes) + 1
	env := h.env("caption")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4", Size: oversize, Seconds: 30}
	env.Raw = &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
		FileLength: proto.Uint64(oversize), Mimetype: proto.String("video/mp4"), Seconds: proto.Uint32(30),
	}}
	if err := h.run(env); err != nil {
		t.Fatalf("draft: %v", err)
	}
	hint := requireUsage(t, h.runArgs("mode chat"))
	if strings.Contains(hint.Message, "10000000") || strings.Contains(hint.Message, "byte") {
		t.Fatal("technical limit leaked")
	}
	for _, want := range []string{"kegedean", "kompres"} {
		if !strings.Contains(hint.Message, want) {
			t.Fatalf("oversize chat hint %q missing %q", hint.Message, want)
		}
	}
	if got := len(h.msgr.sent()); got != 0 {
		t.Fatalf("%d oversized inline payloads forwarded", got)
	}
}

// A chat-mode media draft whose leaf carries no FileLength cannot be proven to
// fit an inline bubble, so it is refused with the ceiling before any send. A
// document draft is not inline and is not blocked by a missing size.
func TestBroadcastChatRefusesUnprovableInlineSize(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	env := h.env("caption")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4"}
	env.Raw = &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Mimetype: proto.String("video/mp4")}}
	if err := h.run(env); err != nil {
		t.Fatalf("draft: %v", err)
	}
	hint := requireUsage(t, h.runArgs("mode chat"))
	for _, want := range []string{"belum bisa gua cek", "lampirkan ulang"} {
		if !strings.Contains(hint.Message, want) {
			t.Fatalf("unprovable-size hint %q missing %q", hint.Message, want)
		}
	}
	if got := len(h.msgr.sent()); got != 0 {
		t.Fatalf("%d unproven inline payloads forwarded", got)
	}

	doc := newBroadcastHarness(t)
	doc.seedGroups(1)
	docEnv := doc.env("caption")
	docEnv.Media = ingest.MediaInfo{Kind: ingest.MediaDocument, MimeType: "application/pdf"}
	docEnv.Raw = &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{Mimetype: proto.String("application/pdf")}}
	if err := doc.run(docEnv); err != nil {
		t.Fatalf("document draft: %v", err)
	}
	if err := doc.runArgs("mode chat"); err != nil {
		t.Fatalf("a document draft with no declared size was blocked: %v", err)
	}

	stick := newBroadcastHarness(t)
	stick.seedGroups(1)
	stickEnv := stick.env("caption")
	stickEnv.Media = ingest.MediaInfo{Kind: ingest.MediaSticker}
	stickEnv.Raw = &waE2E.Message{StickerMessage: &waE2E.StickerMessage{}}
	if err := stick.run(stickEnv); err != nil {
		t.Fatalf("sticker draft: %v", err)
	}
	if hint := requireUsage(t, stick.runArgs("mode chat")); strings.Contains(hint.Message, "KiB") || strings.Contains(hint.Message, "byte") || !strings.Contains(hint.Message, "belum bisa gua cek") || !strings.Contains(hint.Message, "kompres") {
		t.Fatalf("missing sticker size recovery: %q", hint.Message)
	}
}

// TestBroadcastForwardCheckLimits pins each kind's forward ceiling and the
// "absent size" rule, without allocating a 100 MB or 2 GB fixture.
func TestBroadcastForwardCheckLimits(t *testing.T) {
	draft := func(kind string, size uint64) broadcastDraft {
		return broadcastDraft{kind: broadcastDraftMedia, mediaKind: kind, media: ingest.MediaInfo{Size: size}}
	}
	animated := draft("sticker", media.MaxStickerAnimatedBytes)
	animated.media.Kind = ingest.MediaAnimatedSticker
	over := animated
	over.media.Size++
	for _, tc := range []struct {
		name    string
		draft   broadcastDraft
		wantErr bool
	}{
		{"video-unproven", draft("video", 0), true},
		{"video-over-inline", draft("video", media.MaxInlineBytes+1), true},
		{"video-at-cap", draft("video", media.MaxInlineBytes), false},
		{"sticker-unproven", draft("sticker", 0), true},
		{"sticker-static-at-cap", draft("sticker", media.MaxStickerStaticBytes), false},
		{"sticker-over-static", draft("sticker", media.MaxStickerStaticBytes+1), true},
		{"sticker-animated-at-cap", animated, false},
		{"sticker-over-animated", over, true},
		{"document-unproven", draft("document", 0), false},
		{"document-over-ceiling", draft("document", media.MaxDocumentBytes+1), true},
		{"audio-at-cap", draft("audio", media.MaxInlineBytes), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := broadcastForwardCheck(tc.draft)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error=%v", err, tc.wantErr)
			}
			if err != nil {
				statusUsageMessage(t, err)
			}
		})
	}
}

// TestBroadcastSWGCHoldsPayloadSlotThroughBatch proves the payload admission is
// taken before the SWGC download, is still held while the batch runs, and is
// released when the batch returns on a failure (the same defer covers success).
func TestBroadcastSWGCHoldsPayloadSlotThroughBatch(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(2)
	statusSender := &fakeGroupStatusSender{msgr: h.msgr, err: errors.New("socket closed by peer")}
	h.deps.Media = statusSender
	var ownedDuringDownload, ownedDuringSend bool
	statusSender.onSend = func(ctx context.Context) {
		if got, release, err := media.AcquirePayload(ctx); err == nil {
			ownedDuringSend = got == ctx
			release()
		}
	}
	h.deps.DownloadMedia = func(ctx context.Context, _ ingest.Envelope) ([]byte, string, error) {
		// A reentrant acquisition returns the SAME context only when this ctx
		// already owns the shared slot.
		if got, release, err := media.AcquirePayload(ctx); err == nil {
			ownedDuringDownload = got == ctx
			release()
		}
		return statusTestMP4(0, 30, false), "video/mp4", nil
	}
	env := h.env("caption")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4", Size: 4096}
	env.Raw = &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
		FileLength: proto.Uint64(4096), Mimetype: proto.String("video/mp4"), Seconds: proto.Uint32(30),
	}}
	if err := h.run(env); err != nil {
		t.Fatalf("draft: %v", err)
	}
	for _, args := range []string{"mode swgc", "target semua"} {
		if err := h.runArgs(args); err != nil {
			t.Fatalf("%s: %v", args, err)
		}
	}
	if err := h.runArgs("confirm y"); err == nil {
		t.Fatal("a failing batch must report the failure")
	}
	if !ownedDuringDownload || !ownedDuringSend {
		t.Fatalf("payload slot held during download=%t, send=%t", ownedDuringDownload, ownedDuringSend)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	release, err := media.AcquireDownloadRAM(ctx)
	if err != nil {
		t.Fatalf("payload slot leaked after the batch: %v", err)
	}
	release()
}

// A payload AT the cap is not refused: the mode step still advances.
func TestBroadcastChatAcceptsInlineAtCap(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	atCap := uint64(media.MaxInlineBytes)
	env := h.env("caption")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4", Size: atCap, Seconds: 30}
	env.Raw = &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
		FileLength: proto.Uint64(atCap), Mimetype: proto.String("video/mp4"), Seconds: proto.Uint32(30),
	}}
	if err := h.run(env); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if err := h.runArgs("mode chat"); err != nil {
		t.Fatalf("mode chat at the cap: %v", err)
	}
}

// A status video whose length neither the container nor the leaf metadata can
// prove is refused before any send, naming the 90 s limit.
func TestBroadcastSWGCRefusesUnprovableVideoDuration(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	statusSender := &fakeGroupStatusSender{msgr: h.msgr}
	h.deps.Media = statusSender
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return []byte("opaque"), "video/mp4", nil
	}
	env := h.env("caption")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4", Size: 4096}
	env.Raw = &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
		FileLength: proto.Uint64(4096), Mimetype: proto.String("video/mp4"),
	}}
	if err := h.run(env); err != nil {
		t.Fatalf("draft: %v", err)
	}
	for _, args := range []string{"mode swgc", "target semua"} {
		if err := h.runArgs(args); err != nil {
			t.Fatalf("%s: %v", args, err)
		}
	}
	hint := requireUsage(t, h.runArgs("confirm y"))
	if !strings.Contains(hint.Message, "90") {
		t.Fatalf("unprovable-duration hint = %q, want the limit", hint.Message)
	}
	if len(statusSender.sent) != 0 {
		t.Fatalf("%d statuses published for an unprovable video", len(statusSender.sent))
	}
}
