// util_group_test.go — pure-logic + thin-seam tests for the ported group and
// utility commands: duration parser, mention/JID formatting, and the util
// handlers driven through a fake fetcher (no network).
package commands

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/jobs"
	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// ── duration parser (v1 parseTimeString) ───────────────────────────────────

func TestParseDuration(t *testing.T) {
	cases := []struct {
		in   string
		want int64
		ok   bool
	}{
		{"10m", 600000, true},
		{"1h", 3600000, true},
		{"1d", 86400000, true},
		{"1 hari 2 jam 30 menit", 86400000 + 2*3600000 + 30*60000, true},
		{"2 minggu", 2 * 604800000, true},
		{"1 jam", 3600000, true},
		{"30detik", 30000, true},
		{"", 0, false},
		{"abc", 0, false},
		{"1x", 0, false},
		{"5", 0, false},
	}
	for _, c := range cases {
		got, ok := parseDuration(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("parseDuration(%q) = (%d, %v), want (%d, %v)", c.in, got, ok, c.want, c.ok)
		}
	}
}

// ── formatting helpers ─────────────────────────────────────────────────────

func TestJIDUserStripsServer(t *testing.T) {
	if got := jidUser("628111@s.whatsapp.net"); got != "628111" {
		t.Fatalf("jidUser = %q", got)
	}
	if got := jidUser("no-at"); got != "no-at" {
		t.Fatalf("jidUser bare = %q", got)
	}
	if got := jidUserOr("", "Tak diketahui"); got != "Tak diketahui" {
		t.Fatalf("jidUserOr empty = %q", got)
	}
}

// ── tagall / hidetag via the GroupLister seam ──────────────────────────────

type fakeLister struct {
	members      []string
	sentText     string
	sentMentions []string
	sentChat     string
	leaveCalled  string
	groups       []GroupSummary
	detail       GroupDetail
	listErr      error
}

func (f *fakeLister) ListGroups(context.Context) ([]GroupSummary, error) { return f.groups, f.listErr }
func (f *fakeLister) GroupInfo(context.Context, string, string) (GroupDetail, error) {
	return f.detail, nil
}
func (f *fakeLister) GroupMembers(context.Context, string) ([]string, error) { return f.members, nil }
func (f *fakeLister) LeaveGroup(_ context.Context, g string) error           { f.leaveCalled = g; return nil }
func (f *fakeLister) SendMentions(_ context.Context, chat, _, _, text string, mentions []string) error {
	f.sentChat, f.sentText, f.sentMentions = chat, text, mentions
	return nil
}

func newGroupTestDeps(t *testing.T) (*Deps, *fakeLister, *captureMessenger) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "g.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	cfgPath := filepath.Join(dir, "config.json")
	if err := config.SaveFileAtomic(cfgPath, &config.FileConfig{BotName: "G"}); err != nil {
		t.Fatalf("cfg: %v", err)
	}
	loaded, _, err := config.LoadFileWithRecovery(cfgPath)
	if err != nil {
		t.Fatalf("load cfg: %v", err)
	}
	lister := &fakeLister{members: []string{"628111@s.whatsapp.net", "628222@s.whatsapp.net"}}
	msgr := &captureMessenger{}
	deps := &Deps{
		Credits:     credits.NewService(db),
		DB:          db,
		Config:      config.NewManager(cfgPath, loaded),
		GroupLister: lister,
	}
	return deps, lister, msgr
}

func runHandler(t *testing.T, deps *Deps, msgr *captureMessenger, cmd, rawArgs string, isGroup bool) error {
	t.Helper()
	env := ingest.Envelope{
		MessageID: "t-" + cmd, ChatJID: "1203@g.us", SenderJID: "628999@s.whatsapp.net",
		Timestamp: time.Now(), Kind: ingest.KindMessage, IsGroup: isGroup,
		Prefix: ".", Command: cmd, RawArgs: rawArgs, Args: strings.Fields(rawArgs),
	}
	cc := &dispatch.CommandContext{Envelope: env, Reply: msgr}
	switch cmd {
	case "tagall", "tag", "hidetag", "h":
		return deps.tagAllCmd()(context.Background(), cc)
	case "listgc", "listgroup":
		return deps.listGroupsCmd()(context.Background(), cc)
	case "infogc":
		return deps.infoGroupCmd()(context.Background(), cc)
	case "leave":
		return deps.leaveCmd()(context.Background(), cc)
	case "closetime", "opentime":
		return deps.scheduledOpenCloseCmd()(context.Background(), cc)
	}
	t.Fatalf("unknown test cmd %q", cmd)
	return nil
}

func TestTagAllBuildsNumberedMentions(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	if err := runHandler(t, deps, msgr, "tagall", "Halo semua", true); err != nil {
		t.Fatalf("tagall: %v", err)
	}
	if lister.sentText != "`Halo semua`\n\n1. @628111\n2. @628222" {
		t.Fatalf("tagall text = %q", lister.sentText)
	}
	if len(lister.sentMentions) != 2 {
		t.Fatalf("mentions = %v", lister.sentMentions)
	}
}

func TestTagAllDefaultLabel(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	if err := runHandler(t, deps, msgr, "tag", "", true); err != nil {
		t.Fatalf("tag: %v", err)
	}
	if !strings.HasPrefix(lister.sentText, "`TAG ALL`") {
		t.Fatalf("tag default label = %q", lister.sentText)
	}
}

func TestTagAllBlockedByAntitagall(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	if err := deps.DB.SetGroupFeature(context.Background(), "1203@g.us", func(f *store.GroupFeatures) { f.Antitagall = true }); err != nil {
		t.Fatal(err)
	}
	if err := runHandler(t, deps, msgr, "tagall", "", true); err != nil {
		t.Fatal(err)
	}
	if lister.sentText != "" || len(lister.sentMentions) != 0 {
		t.Fatalf("blocked tagall sent text=%q mentions=%v", lister.sentText, lister.sentMentions)
	}
	if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[len(msgr.replies)-1], "ga boleh") {
		t.Fatalf("blocked tagall reply=%v", msgr.replies)
	}
}

func TestHidetagSendsRawTextOnly(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	if err := runHandler(t, deps, msgr, "hidetag", "oi", true); err != nil {
		t.Fatalf("hidetag: %v", err)
	}
	if lister.sentText != "oi" {
		t.Fatalf("hidetag text = %q (should not list names)", lister.sentText)
	}
	if len(lister.sentMentions) != 2 {
		t.Fatalf("hidetag mentions = %v", lister.sentMentions)
	}
}

// tagAllEnvelope builds the same envelope runHandler builds, so quote tests do
// not have to go through the dispatcher.
func tagAllEnvelope(cmd, rawArgs string) ingest.Envelope {
	return ingest.Envelope{
		MessageID: "t-" + cmd, ChatJID: "1203@g.us", SenderJID: "628999@s.whatsapp.net",
		Timestamp: time.Now(), Kind: ingest.KindMessage, IsGroup: true,
		Prefix: ".", Command: cmd, RawArgs: rawArgs, Args: strings.Fields(rawArgs),
	}
}

func runTagAllEnvelope(t *testing.T, deps *Deps, msgr *captureMessenger, env ingest.Envelope) error {
	t.Helper()
	return deps.tagAllCmd()(context.Background(), &dispatch.CommandContext{Envelope: env, Reply: msgr})
}

// A bare .h relays the quoted text (v1 cht.q) and still mentions every
// canonical member, including the long alias.
func TestHidetagUsesQuotedText(t *testing.T) {
	for _, cmd := range []string{"h", "hidetag"} {
		t.Run(cmd, func(t *testing.T) {
			deps, lister, msgr := newGroupTestDeps(t)
			lister.members = []string{"628111:3@s.whatsapp.net", "628222@s.whatsapp.net", "123@g.us"}
			env := tagAllEnvelope(cmd, "")
			env.Quoted = &ingest.QuotedMessage{
				StanzaID: "q1", Participant: "628777@s.whatsapp.net",
				Text:      "halo dari kutipan",
				RawQuoted: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("halo dari kutipan")}},
			}
			if err := runTagAllEnvelope(t, deps, msgr, env); err != nil {
				t.Fatalf("%s: %v", cmd, err)
			}
			if lister.sentText != "halo dari kutipan" {
				t.Fatalf("%s text = %q", cmd, lister.sentText)
			}
			if len(lister.sentMentions) != 2 || lister.sentMentions[0] != "628111@s.whatsapp.net" || lister.sentMentions[1] != "628222@s.whatsapp.net" {
				t.Fatalf("%s mentions = %v", cmd, lister.sentMentions)
			}
		})
	}
}

func TestHidetagUsesQuotedCaption(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	env := tagAllEnvelope("h", "")
	env.Quoted = &ingest.QuotedMessage{
		Media: ingest.MediaInfo{Kind: ingest.MediaImage}, Text: "caption gambar",
		RawQuoted: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("caption gambar")}},
	}
	if err := runTagAllEnvelope(t, deps, msgr, env); err != nil {
		t.Fatalf("h: %v", err)
	}
	if lister.sentText != "caption gambar" || len(lister.sentMentions) != 2 {
		t.Fatalf("caption text=%q mentions=%v", lister.sentText, lister.sentMentions)
	}
}

func TestHidetagOwnArgsBeatQuote(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	env := tagAllEnvelope("h", "oi")
	env.Quoted = &ingest.QuotedMessage{
		RawQuoted: &waE2E.Message{Conversation: proto.String("dari kutipan")},
	}
	if err := runTagAllEnvelope(t, deps, msgr, env); err != nil {
		t.Fatalf("h: %v", err)
	}
	if lister.sentText != "oi" {
		t.Fatalf("own args lost: %q", lister.sentText)
	}
}

// No own args and nothing readable in the quote is a no-work usage outcome:
// never an empty mention send.
func TestHidetagEmptyQuoteIsUsageNoWork(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	hint := requireUsage(t, runTagAllEnvelope(t, deps, msgr, tagAllEnvelope("h", "")))
	if !strings.Contains(hint.Message, "Tulis teks") {
		t.Fatalf("hint = %q", hint.Message)
	}
	if lister.sentText != "" || lister.sentMentions != nil || len(msgr.replies) != 0 {
		t.Fatalf("sent text=%q mentions=%v replies=%v", lister.sentText, lister.sentMentions, msgr.replies)
	}
}

func TestHidetagQuotedMediaWithoutCaptionHint(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	env := tagAllEnvelope("h", "")
	env.Quoted = &ingest.QuotedMessage{
		Media:     ingest.MediaInfo{Kind: ingest.MediaImage},
		RawQuoted: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}},
	}
	hint := requireUsage(t, runTagAllEnvelope(t, deps, msgr, env))
	if !strings.Contains(hint.Message, "caption") {
		t.Fatalf("media hint = %q", hint.Message)
	}
	if lister.sentText != "" || lister.sentMentions != nil {
		t.Fatalf("media-only quote sent text=%q mentions=%v", lister.sentText, lister.sentMentions)
	}
}

// A quoted button/list tap id is command input, not text to broadcast.
func TestHidetagIgnoresQuotedButtonID(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	env := tagAllEnvelope("h", "")
	env.Quoted = &ingest.QuotedMessage{
		Text:      "menu:secret",
		RawQuoted: &waE2E.Message{ButtonsResponseMessage: &waE2E.ButtonsResponseMessage{SelectedButtonID: proto.String("menu:secret")}},
	}
	hint := requireUsage(t, runTagAllEnvelope(t, deps, msgr, env))
	if strings.Contains(hint.Message, "menu:secret") || lister.sentText != "" || lister.sentMentions != nil {
		t.Fatalf("button id leaked: hint=%q text=%q mentions=%v", hint.Message, lister.sentText, lister.sentMentions)
	}
}

// View-once/ephemeral quote content is private and must not be relayed.
func TestHidetagRefusesPrivateQuote(t *testing.T) {
	cases := map[string]*waE2E.Message{
		"viewonce": {ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: &waE2E.Message{
			ImageMessage: &waE2E.ImageMessage{Caption: proto.String("rahasia")},
		}}},
		"ephemeral": {EphemeralMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
			Conversation: proto.String("rahasia"),
		}}},
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			deps, lister, msgr := newGroupTestDeps(t)
			env := tagAllEnvelope("h", "")
			env.Quoted = &ingest.QuotedMessage{Media: ingest.MediaInfo{Kind: ingest.MediaImage}, RawQuoted: raw}
			hint := requireUsage(t, runTagAllEnvelope(t, deps, msgr, env))
			if strings.Contains(hint.Message, "rahasia") || lister.sentText != "" || lister.sentMentions != nil {
				t.Fatalf("private quote leaked: hint=%q text=%q mentions=%v", hint.Message, lister.sentText, lister.sentMentions)
			}
		})
	}
}

// A synthesized envelope may carry the extracted quote text without a raw
// leaf; ingest never does, so that text is real content and may be relayed.
func TestHidetagSynthesizedQuoteTextWithoutRawLeaf(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	env := tagAllEnvelope("h", "")
	env.Quoted = &ingest.QuotedMessage{Text: "teks dari envelope sintetis"}
	if err := runTagAllEnvelope(t, deps, msgr, env); err != nil {
		t.Fatalf("h: %v", err)
	}
	if lister.sentText != "teks dari envelope sintetis" {
		t.Fatalf("synthesized quote text = %q", lister.sentText)
	}
	if len(lister.sentMentions) != 2 {
		t.Fatalf("mentions = %v", lister.sentMentions)
	}
}

// Legacy @digits inside a quoted body are normalized through the shared helper
// instead of inheriting the hidden target list as pings.
func TestHidetagNormalizesQuotedLegacyMentions(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	targets := mention.Targets(lister.members)
	env := tagAllEnvelope("h", "")
	env.Quoted = &ingest.QuotedMessage{
		Text: "pagi @628111 dan @abc semua",
		RawQuoted: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String("pagi @628111 dan @abc semua"),
			ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"abc@lid"}},
		}},
	}
	if err := runTagAllEnvelope(t, deps, msgr, env); err != nil {
		t.Fatalf("h: %v", err)
	}
	if want := "pagi anggota dan anggota semua"; lister.sentText != want {
		t.Fatalf("quoted body = %q, want %q", lister.sentText, want)
	}
	if strings.Join(lister.sentMentions, ",") != strings.Join(targets, ",") {
		t.Fatalf("mentions = %v, want hidden targets %v", lister.sentMentions, targets)
	}
}

// Tagall renders every member through the shared token helper, including a LID
// and a device-suffixed phone, and sends the same canonical targets.
func TestTagAllUsesSharedTokensForLIDAndDevice(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	lister.members = []string{"628111:4@s.whatsapp.net", "abc123@lid", "123@g.us", "456@newsletter"}
	if err := runHandler(t, deps, msgr, "tagall", "Halo", true); err != nil {
		t.Fatalf("tagall: %v", err)
	}
	targets := mention.Targets(lister.members)
	want := "`Halo`\n"
	for i, m := range targets {
		want += fmt.Sprintf("\n%d. %s", i+1, mention.Token(m))
	}
	if lister.sentText != want {
		t.Fatalf("tagall text = %q, want %q", lister.sentText, want)
	}
	if got := strings.Join(lister.sentMentions, ","); got != strings.Join(targets, ",") {
		t.Fatalf("tagall mentions = %q, want %q", got, strings.Join(targets, ","))
	}
	if !strings.Contains(lister.sentText, "@abc123") || strings.Contains(lister.sentText, "123@g.us") {
		t.Fatalf("LID/group handling = %q", lister.sentText)
	}
}

// Group info must never print a raw LID for an admin or the owner.
func TestInfoGCHidesRawLID(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	lister.detail = GroupDetail{
		JID: "1203@g.us", Subject: "Grup X", Owner: "owner123@lid",
		Admins: []string{"admin456@lid", "628000:2@s.whatsapp.net"},
	}
	if err := runHandler(t, deps, msgr, "infogc", "", true); err != nil {
		t.Fatalf("infogc: %v", err)
	}
	out := msgr.replies[len(msgr.replies)-1]
	for _, leaked := range []string{"owner123", "admin456"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("raw LID %q leaked: %q", leaked, out)
		}
	}
	if !strings.Contains(out, "anggota") || !strings.Contains(out, "628000") {
		t.Fatalf("identity labels = %q", out)
	}
}

// AFK set uses the shared token for both a LID wire address and a device suffix.
func TestAFKSetLIDAndDeviceTokens(t *testing.T) {
	for _, name := range []string{"abc", "123456", "6281****89", "@628111", "123@lid"} {
		if got := AFKDisplayName("abc@lid", name); got != "" {
			t.Errorf("AFK accepted identity as display name: %q", got)
		}
	}
	deps, lister, msgr := newGroupTestDeps(t)
	env := ingest.Envelope{
		MessageID: "afk-lid", ChatJID: "1203@g.us", IsGroup: true,
		SenderJID: "628999000111@s.whatsapp.net", SenderAddress: "abc123@lid",
		Command: "afk", RawArgs: "x",
	}
	cc := &dispatch.CommandContext{Envelope: env, Reply: msgr}
	if err := deps.afkCmd()(context.Background(), cc); err != nil {
		t.Fatalf("afk lid: %v", err)
	}
	if got := strings.Join(lister.sentMentions, ","); got != "abc123@lid" {
		t.Fatalf("lid mention = %q", got)
	}
	if !strings.Contains(lister.sentText, "@abc123") || strings.Contains(lister.sentText, "628999000111") {
		t.Fatalf("lid text leaked the paired PN: %q", lister.sentText)
	}

	lister.sentMentions, lister.sentText = nil, ""
	env.SenderAddress = "628999000111:7@s.whatsapp.net"
	cc = &dispatch.CommandContext{Envelope: env, Reply: msgr}
	if err := deps.afkCmd()(context.Background(), cc); err != nil {
		t.Fatalf("afk device: %v", err)
	}
	if got := strings.Join(lister.sentMentions, ","); got != "628999000111@s.whatsapp.net" {
		t.Fatalf("device mention = %q", got)
	}
	if !strings.Contains(lister.sentText, "@628999000111") || strings.Contains(lister.sentText, ":7") {
		t.Fatalf("device suffix leaked: %q", lister.sentText)
	}
}

// TestTagAllCanonicalizesMembers proves device suffixes and non-user JIDs from
// an adapter/fake are stripped/dropped before the text and the mention list are
// built, and duplicates collapse to one target.
func TestTagAllCanonicalizesMembers(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	lister.members = []string{
		"628111:4@s.whatsapp.net",
		"628111@s.whatsapp.net",
		"123@g.us",
		"456@newsletter",
		"628222:0@s.whatsapp.net",
	}
	if err := runHandler(t, deps, msgr, "tagall", "Halo", true); err != nil {
		t.Fatalf("tagall: %v", err)
	}
	if lister.sentText != "`Halo`\n\n1. @628111\n2. @628222" {
		t.Fatalf("tagall text = %q", lister.sentText)
	}
	if len(lister.sentMentions) != 2 || lister.sentMentions[0] != "628111@s.whatsapp.net" || lister.sentMentions[1] != "628222@s.whatsapp.net" {
		t.Fatalf("mentions = %v", lister.sentMentions)
	}
}

func TestListGroupsNumbered(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	lister.groups = []GroupSummary{{JID: "1203@g.us", Subject: "Grup Satu"}, {JID: "1204@g.us"}}
	if err := runHandler(t, deps, msgr, "listgc", "", false); err != nil {
		t.Fatalf("listgc: %v", err)
	}
	out := msgr.replies[len(msgr.replies)-1]
	if !strings.Contains(out, "- Grup Satu") || !strings.Contains(out, "- Grup tanpa nama") || strings.Contains(out, "1204@g.us") {
		t.Fatalf("listgc output = %q", out)
	}
}

func TestListGroupsRateLimitIsNoWork(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	lister.listErr = fmt.Errorf("upstream: %w", ErrGroupListRateLimited)
	err := runHandler(t, deps, msgr, "listgroup", "", false)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || !strings.Contains(usage.Message, "WhatsApp") {
		t.Fatalf("rate limit = %v, want one WhatsApp no-work hint", err)
	}
	if !errors.Is(err, ErrGroupListRateLimited) {
		t.Fatalf("rate-limit cause lost: %v", err)
	}
	if len(msgr.replies) != 0 {
		t.Fatal("handler sent a hint before the dispatcher finalized no-work")
	}
}

func TestListGroupsFailureCausePreserved(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	cause := errors.New("synthetic transport failure")
	lister.listErr = cause
	err := runHandler(t, deps, msgr, "listgc", "", false)
	var usage *dispatch.UsageError
	if !errors.Is(err, cause) || errors.As(err, &usage) || len(msgr.replies) != 0 {
		t.Fatalf("real failure must remain a cause-preserving error: %v", err)
	}
}

func TestInfoGCRendersFields(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	lister.detail = GroupDetail{
		JID: "1203@g.us", Subject: "Grup X", Topic: "topik", Owner: "628000@s.whatsapp.net",
		Size: 5, Admins: []string{"628000@s.whatsapp.net"}, IsBotAdmin: true,
	}
	if err := runHandler(t, deps, msgr, "infogc", "", true); err != nil {
		t.Fatalf("infogc: %v", err)
	}
	out := msgr.replies[len(msgr.replies)-1]
	for _, want := range []string{"*Nama*: Grup X", "*Jumlah anggota*: 5", "628000", "*Bot admin*: Ya"} {
		if !strings.Contains(out, want) {
			t.Fatalf("infogc missing %q:\n%s", want, out)
		}
	}
}

// TestInfoGCCreatedRendersWIB proves the group-creation stamp is converted from
// the server's UTC instant to WIB with an explicit label.
func TestInfoGCCreatedRendersWIB(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	lister.detail = GroupDetail{
		JID: "1203@g.us", Subject: "Grup X",
		Created: time.Date(2026, 12, 12, 9, 19, 1, 0, time.UTC),
	}
	if err := runHandler(t, deps, msgr, "infogc", "", true); err != nil {
		t.Fatalf("infogc: %v", err)
	}
	out := msgr.replies[len(msgr.replies)-1]
	if !strings.Contains(out, "12 Desember 2026 · 16.19 WIB") {
		t.Fatalf("created not in WIB: %q", out)
	}
}

func TestCloseTimeSchedulesAndConfirms(t *testing.T) {
	deps, _, msgr := newGroupTestDeps(t)
	fg := &fakeGroups{}
	deps.GroupsTransport = fg
	if err := runHandler(t, deps, msgr, "closetime", "1s", true); err != nil {
		t.Fatalf("closetime: %v", err)
	}
	if out := msgr.replies[len(msgr.replies)-1]; !strings.Contains(out, "ditutup dalam 1 detik") {
		t.Fatalf("closetime confirm = %q", out)
	}
	// The persisted schedule is fired by the shared dispatcher, not a timer.
	report, err := jobs.DispatchDueGroupSchedules(context.Background(), deps.DB, func(ctx context.Context, s store.GroupSchedule) error {
		return fg.GroupSetOpen(ctx, s.GroupJID, s.Action == "close")
	}, time.Now().Add(2*time.Second))
	if err != nil || report.Fired != 1 || len(fg.calls) != 1 || fg.calls[0] != "close" {
		t.Fatalf("scheduled close: report=%+v calls=%v err=%v", report, fg.calls, err)
	}
}

func TestLeaveCallsTransport(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	if err := runHandler(t, deps, msgr, "leave", "", true); err != nil {
		t.Fatalf("leave: %v", err)
	}
	if lister.leaveCalled != "1203@g.us" {
		t.Fatalf("leave target = %q", lister.leaveCalled)
	}
}

func TestLeaveRejectsNonGroup(t *testing.T) {
	deps, _, msgr := newGroupTestDeps(t)
	if err := runHandler(t, deps, msgr, "leave", "", false); err != nil {
		t.Fatalf("leave: %v", err)
	}
	out := msgr.replies[len(msgr.replies)-1]
	if !strings.Contains(out, "cuma buat di dalam grup") {
		t.Fatalf("leave non-group reply = %q", out)
	}
}

// TestCloseTimeOneShotHHMMUsesJakarta proves the stored one-shot hh:mm is the
// Jakarta wall clock, not the server's UTC clock (the 7-hour schedule shift).
func TestCloseTimeOneShotHHMMUsesJakarta(t *testing.T) {
	deps, _, msgr := newGroupTestDeps(t)
	deps.GroupsTransport = &fakeGroups{}
	loc := groups.LocationForTimeZone(store.DefaultGroupTimeZone)
	before := time.Now()
	if err := runHandler(t, deps, msgr, "closetime", "1s", true); err != nil {
		t.Fatalf("closetime: %v", err)
	}
	after := time.Now()
	wantAt := func(t time.Time) string { return t.Add(time.Second).In(loc).Format("15:04") }
	rows, err := deps.DB.ListGroupSchedules(context.Background(), "1203@g.us")
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
	if got, beforeWant, afterWant := rows[0].TimeHHMM, wantAt(before), wantAt(after); got != beforeWant && got != afterWant {
		t.Fatalf("stored hh:mm = %q, want Jakarta target %q/%q (UTC target = %q)", got, beforeWant, afterWant, after.Add(time.Second).UTC().Format("15:04"))
	}
}

func TestOpenCloseBadDurationUsage(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "oc.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	msgr := &captureMessenger{}
	deps := &Deps{DB: db, GroupsTransport: &fakeGroups{}}
	out := requireUsage(t, runHandler(t, deps, msgr, "closetime", "garbage", true)).Message
	if !strings.Contains(out, "format durasinya belum bener") {
		t.Fatalf("closetime bad-duration reply = %q", out)
	}
}

// ── util handlers: thin fetcher seams ──────────────────────────────────────

func newTestUtilDeps(t *testing.T) (*utilRegistry, *fakeMedia, *captureMessenger) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "u.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	cfgPath := filepath.Join(dir, "config.json")
	_ = config.SaveFileAtomic(cfgPath, &config.FileConfig{})
	loaded, _, _ := config.LoadFileWithRecovery(cfgPath)
	media := &fakeMedia{}
	deps := &Deps{
		DB: db, Config: config.NewManager(cfgPath, loaded),
		Media: media, DownloadMedia: fakeDownloader,
	}
	return &utilRegistry{deps: deps, ud: newUtilDeps(deps)}, media, &captureMessenger{}
}

// gttsMPEGFrame is a minimal MP3 frame sync; gttsMP3Fixture wraps it in a
// valid 10-byte ID3v2.3 tag with syncsafe size 4.
func gttsMPEGFrame() []byte { return []byte{0xFF, 0xFB, 0x90, 0x00} }

func gttsMP3Fixture() []byte {
	tag := []byte("ID3\x03\x00\x00\x00\x00\x00\x00")
	return append(tag, gttsMPEGFrame()...)
}

func TestSSWebRejectsMissingURL(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "ssweb"}, Reply: msgr}
	if hint := requireUsage(t, u.ssCmd()(context.Background(), cc)); !strings.Contains(hint.Message, "*Cara Pakai*") || len(msgr.replies) != 0 {
		t.Fatalf("ssweb usage missing: %v", msgr.replies)
	}
}

func TestSSWebFetchesAndSendsImage(t *testing.T) {
	u, media, msgr := newTestUtilDeps(t)
	var seenURL string
	u.ud.fetchGet = func(_ context.Context, url string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		seenURL = url
		return []byte("PNGDATA"), nil
	}
	cc := &dispatch.CommandContext{
		Envelope: ingest.Envelope{ChatJID: "c", Command: "ss", Args: []string{"https://contoh.com"}, URLs: []string{"https://contoh.com"}},
		Reply:    msgr,
	}
	if err := u.ssCmd()(context.Background(), cc); err != nil {
		t.Fatalf("ssweb: %v", err)
	}
	if seenURL != "https://image.thum.io/get/width/1900/crop/1000/fullpage/https://contoh.com" {
		t.Fatalf("screenshot url = %q", seenURL)
	}
	if len(media.images) != 1 || string(media.images[0]) != "PNGDATA" {
		t.Fatalf("image not sent: %v", media.images)
	}
}

// TestUploadTmpFilesUsesRhinAPI: the tmpfile alias posts raw bytes through the
// shared RhinAPI tools.tourl and replies with the actual URL + provider.
func TestUploadTmpFilesUsesRhinAPI(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.ud.fetchPostForm = func(context.Context, string, *formBody) ([]byte, error) {
		t.Error("legacy multipart uploader must not be called")
		return nil, errors.New("legacy")
	}
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/tools/tourl" {
			t.Fatalf("upload request = %s %s, want POST /v1/tools/tourl", r.Method, r.URL.Path)
		}
		return rhinAPIJSONResponse(r, http.StatusOK,
			`{"data":{"url":"https://93.184.216.34/dl/12345/x.png","filename":"x.png","size":4},"meta":{"request_id":"req","provider":"tmpfiles"}}`), nil
	}))
	cc := &dispatch.CommandContext{
		Envelope: ingest.Envelope{ChatJID: "c", Command: "tmpfile", Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}},
		Reply:    msgr,
	}
	if err := u.uploadCmd("tmpfiles")(context.Background(), cc); err != nil {
		t.Fatalf("tmpfile: %v", err)
	}
	if len(msgr.sent) != 1 || len(msgr.replies) != 0 {
		t.Fatal("expected one native upload result")
	}
	assertResultCTA(t, msgr.sent[0], "Buka Media", "https://93.184.216.34/dl/12345/x.png")
	got := nativeBody(t, msgr.sent[0])
	if strings.Contains(strings.ToLower(got), "tmpfiles") || strings.Contains(strings.ToLower(got), "provider") {
		t.Fatalf("tmpfile reply = %q, want URL without provider attribution", got)
	}
}

func TestUploadCatboxUsesRhinAPI(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.ud.fetchPostForm = func(context.Context, string, *formBody) ([]byte, error) {
		t.Error("legacy multipart uploader must not be called")
		return nil, errors.New("legacy")
	}
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/tools/tourl" {
			t.Fatalf("upload request = %s %s, want POST /v1/tools/tourl", r.Method, r.URL.Path)
		}
		return rhinAPIJSONResponse(r, http.StatusOK,
			`{"data":{"url":"https://93.184.216.34/abc.png","filename":"abc.png","size":4},"meta":{"request_id":"req","provider":"catbox"}}`), nil
	}))
	cc := &dispatch.CommandContext{
		Envelope: ingest.Envelope{ChatJID: "c", Command: "catbox", Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}},
		Reply:    msgr,
	}
	if err := u.uploadCmd("catbox")(context.Background(), cc); err != nil {
		t.Fatalf("catbox: %v", err)
	}
	if len(msgr.sent) != 1 || len(msgr.replies) != 0 {
		t.Fatal("expected one native upload result")
	}
	assertResultCTA(t, msgr.sent[0], "Buka Media", "https://93.184.216.34/abc.png")
	got := nativeBody(t, msgr.sent[0])
	if strings.Contains(strings.ToLower(got), "catbox") || strings.Contains(strings.ToLower(got), "provider") {
		t.Fatalf("catbox reply = %q, want URL without provider attribution", got)
	}
}

func TestUploadFailureMarksMediaFailed(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("boom")
	}))
	env := ingest.Envelope{ChatJID: "c", Command: "catbox", Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}}
	cc := &dispatch.CommandContext{Envelope: env, Reply: msgr}
	err := u.uploadCmd("catbox")(context.Background(), cc)
	if err == nil || !cc.MediaFailed() {
		t.Fatalf("expected media failure, got err=%v failed=%v", err, cc.MediaFailed())
	}
}

func TestEmojiMixUsageOnBadArg(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "emojimix", RawArgs: "noplus"}, Reply: msgr}
	if hint := requireUsage(t, u.emojiMixCmd()(context.Background(), cc)); !strings.Contains(hint.Message, "*Cara Pakai*") || len(msgr.replies) != 0 {
		t.Fatalf("emojimix usage missing: %v", msgr.replies)
	}
}

func TestEmojiMixNotConfigured(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "emojimix", RawArgs: "😀+😎"}, Reply: msgr}
	if hint := requireUsage(t, u.emojiMixCmd()(context.Background(), cc)); !strings.Contains(hint.Message, "belum aktif") || len(msgr.replies) != 0 {
		t.Fatalf("emojimix should be unconfigured: %v", msgr.replies)
	}
}

func TestGttsBuildsGoogleURLAndSendsOrdinaryAudio(t *testing.T) {
	u, media, msgr := newTestUtilDeps(t)
	var seen string
	u.ud.fetchGetUA = func(_ context.Context, url, _ string, _ int64) ([]byte, error) {
		seen = url
		return gttsMP3Fixture(), nil
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "tts", RawArgs: "id|halo dunia"}, Reply: msgr}
	if err := u.ttsCmd()(context.Background(), cc); err != nil {
		t.Fatalf("tts: %v", err)
	}
	if !strings.Contains(seen, "translate.google.com/translate_tts") || !strings.Contains(seen, "tl=id") {
		t.Fatalf("tts url = %q", seen)
	}
	if media.ptts != 0 || len(media.audios) != 1 {
		t.Fatalf("gtts must send ordinary audio: ptts=%d audios=%d", media.ptts, len(media.audios))
	}
}

func TestGttsChunksLongTextAndIncludesV1Params(t *testing.T) {
	u, media, msgr := newTestUtilDeps(t)
	var urls []string
	u.ud.fetchGetUA = func(_ context.Context, raw, _ string, _ int64) ([]byte, error) {
		urls = append(urls, raw)
		return gttsMP3Fixture(), nil
	}
	text := strings.Repeat("kata ", 50) // 249 chars; v1 tokenizes into 2 chunks.
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "gtts", RawArgs: "id|" + text}, Reply: msgr}
	if err := u.ttsCmd()(context.Background(), cc); err != nil {
		t.Fatalf("gtts: %v", err)
	}
	if len(urls) != 2 {
		t.Fatalf("requests=%d, want 2; urls=%v", len(urls), urls)
	}
	for i, raw := range urls {
		q, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		v := q.Query()
		if v.Get("total") != "2" || v.Get("idx") != fmt.Sprint(i) || v.Get("client") != "tw-ob" || v.Get("textlen") == "" {
			t.Fatalf("chunk %d params=%v", i, v)
		}
		if !strings.Contains(raw, "client=tw-ob&textlen=") {
			t.Fatalf("chunk %d param order = %q", i, raw)
		}
	}
	if len(media.audios) != 1 || media.ptts != 0 {
		t.Fatalf("audios=%d ptts=%d", len(media.audios), media.ptts)
	}
}

func TestGttsRejectsUnknownLanguageBeforeRequest(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	hits := 0
	u.ud.fetchGetUA = func(context.Context, string, string, int64) ([]byte, error) {
		hits++
		return gttsMP3Fixture(), nil
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "gtts", RawArgs: "xx|hello"}, Reply: msgr}
	if _, ok := u.ttsCmd()(context.Background(), cc).(*dispatch.UsageError); !ok {
		t.Fatal("want usage error for unsupported language")
	}
	if hits != 0 {
		t.Fatalf("provider calls=%d, want 0", hits)
	}
}

func TestTTSUsageOnMissingPipe(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "tts", RawArgs: "justtext"}, Reply: msgr}
	if hint := requireUsage(t, u.ttsCmd()(context.Background(), cc)); !strings.Contains(hint.Message, "*Cara Pakai*") || len(msgr.replies) != 0 {
		t.Fatalf("tts usage missing: %v", msgr.replies)
	}
}

func TestLyricsRendersTrack(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	deps := u.deps
	deps.Env = &config.Env{XTermAPIKey: "xterm-must-not-be-used"}
	u.ud.fetchGet = func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
		t.Error("legacy xterm lyrics fetch must not be called")
		return nil, errors.New("xterm fallback")
	}
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v1/search/lyrics" || r.URL.Query().Get("q") != "Lagu Artis" {
			t.Errorf("lyrics request = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"title":"Lagu","artist":"Artis","text":"la la","fields":{"track_length":125}},"meta":{"request_id":"req-lyrics"}}`), nil
	}))
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "lyrics", RawArgs: "Lagu Artis"}, Reply: msgr}
	if err := u.lyricsCmd()(context.Background(), cc); err != nil {
		t.Fatalf("lyrics: %v", err)
	}
	out := msgr.replies[len(msgr.replies)-1]
	if !strings.Contains(out, "Lagu") || !strings.Contains(out, "2:05") || !strings.Contains(out, "la la") {
		t.Fatalf("lyrics output = %q", out)
	}
}

func TestLyricsNotFoundReply(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusNotFound, `{"error":{"code":"not_found","message":"SECRET_UPSTREAM","retryable":false},"meta":{"request_id":"req-404"}}`), nil
	}))
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "lyrics", RawArgs: "x"}, Reply: msgr}
	if hint := requireUsage(t, u.lyricsCmd()(context.Background(), cc)); !strings.Contains(hint.Message, "ga nemu liriknya") || len(msgr.replies) != 0 {
		t.Fatalf("lyrics not-found reply = %v", msgr.replies)
	}
}

func TestViewOnceWithoutQuotedMedia(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "rvo"}, Reply: msgr}
	if hint := requireUsage(t, u.viewOnceCmd()(context.Background(), cc)); !strings.Contains(hint.Message, "ga bisa ngintip") || len(msgr.replies) != 0 {
		t.Fatalf("rvo reply = %v", msgr.replies)
	}
}

func TestViewOnceNonViewOnceQuoteRejected(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	plain := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{
		ChatJID: "c", Command: "rvo",
		Quoted: &ingest.QuotedMessage{Media: ingest.MediaInfo{Kind: ingest.MediaImage}, RawQuoted: plain},
	}, Reply: msgr}
	if hint := requireUsage(t, u.viewOnceCmd()(context.Background(), cc)); !strings.Contains(hint.Message, "ga bisa ngintip") || len(msgr.replies) != 0 {
		t.Fatalf("rvo non-viewonce reply = %v", msgr.replies)
	}
}

func TestViewOnceUnwrapsAndSends(t *testing.T) {
	u, media, msgr := newTestUtilDeps(t)
	inner := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/png")}}
	quoted := &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: inner}}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{
		ChatJID: "c", MessageID: "m", Command: "rvo",
		Quoted: &ingest.QuotedMessage{Participant: "9999@s.whatsapp.net", Media: ingest.MediaInfo{Kind: ingest.MediaImage}, RawQuoted: quoted},
	}, Reply: msgr}
	if err := u.viewOnceCmd()(context.Background(), cc); err != nil {
		t.Fatalf("rvo: %v", err)
	}
	if len(media.images) != 1 {
		t.Fatalf("rvo did not resend image: %v", media.images)
	}
}

func TestViewOnceDirectLeafSendsWithoutStore(t *testing.T) {
	u, media, msgr := newTestUtilDeps(t)
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{
		ChatJID: "c", MessageID: "m", Command: "rvo",
		Quoted: &ingest.QuotedMessage{
			Participant: "9999@s.whatsapp.net",
			RawQuoted: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
				Mimetype: proto.String("image/png"), ViewOnce: proto.Bool(true),
			}},
		},
	}, Reply: msgr}
	if err := u.viewOnceCmd()(context.Background(), cc); err != nil {
		t.Fatalf("rvo direct leaf: %v", err)
	}
	if len(media.images) != 1 {
		t.Fatalf("images=%d, want 1", len(media.images))
	}
}

func TestViewOnceLookupErrorPropagates(t *testing.T) {
	u, _, _ := newTestUtilDeps(t)
	boom := errors.New("lookup failed")
	u.deps.ViewOnceLookup = func(context.Context, string, string) (*waE2E.Message, error) {
		return nil, boom
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{
		ChatJID: "c", MessageID: "m", Command: "rvo",
		Quoted: &ingest.QuotedMessage{StanzaID: "VO1", Participant: "9999@s.whatsapp.net"},
	}}
	err := u.viewOnceCmd()(context.Background(), cc)
	if !errors.Is(err, boom) {
		t.Fatalf("lookup error = %v, want propagated cause", err)
	}
}

func TestViewOnceUsesRetainedPayload(t *testing.T) {
	u, media, msgr := newTestUtilDeps(t)
	stored := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/png")}}
	u.deps.ViewOnceLookup = func(_ context.Context, chat, stanza string) (*waE2E.Message, error) {
		if chat != "c" || stanza != "VO1" {
			t.Fatalf("lookup = %q/%q, want c/VO1", chat, stanza)
		}
		return stored, nil
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{
		ChatJID: "c", MessageID: "m", Command: "rvo",
		Quoted: &ingest.QuotedMessage{StanzaID: "VO1", Participant: "9999@s.whatsapp.net"},
	}, Reply: msgr}
	if err := u.viewOnceCmd()(context.Background(), cc); err != nil {
		t.Fatalf("rvo stored payload: %v", err)
	}
	if len(media.images) != 1 {
		t.Fatalf("rvo stored payload sent %d images, want 1", len(media.images))
	}
}

func viewOnceEnvelope(kind ingest.MediaKind) ingest.Envelope {
	inner := &waE2E.Message{}
	switch kind {
	case ingest.MediaImage:
		inner.ImageMessage = &waE2E.ImageMessage{Mimetype: proto.String("image/png")}
	case ingest.MediaVideo:
		inner.VideoMessage = &waE2E.VideoMessage{Mimetype: proto.String("video/mp4")}
	case ingest.MediaGif:
		inner.VideoMessage = &waE2E.VideoMessage{GifPlayback: proto.Bool(true)}
	case ingest.MediaAudio:
		inner.AudioMessage = &waE2E.AudioMessage{}
	case ingest.MediaVoiceNote:
		inner.AudioMessage = &waE2E.AudioMessage{PTT: proto.Bool(true)}
	case ingest.MediaDocument:
		inner.DocumentMessage = &waE2E.DocumentMessage{}
	case ingest.MediaSticker:
		inner.StickerMessage = &waE2E.StickerMessage{}
	}
	return ingest.Envelope{
		ChatJID:   "c",
		MessageID: "m",
		Command:   "rvo",
		Quoted: &ingest.QuotedMessage{
			StanzaID:    "q",
			Participant: "9999@s.whatsapp.net",
			Media:       ingest.MediaInfo{Kind: kind},
			RawQuoted:   &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: inner}},
		},
	}
}

func TestViewOnceKindRouting(t *testing.T) {
	cases := []struct {
		kind       ingest.MediaKind
		wantPTT    int
		wantImages int
		wantVideos int
		wantAudios int
	}{
		{ingest.MediaImage, 0, 1, 0, 0},
		{ingest.MediaVideo, 0, 0, 1, 0},
		{ingest.MediaGif, 0, 0, 1, 0},
		{ingest.MediaAudio, 0, 0, 0, 1},
		{ingest.MediaVoiceNote, 1, 0, 0, 1},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.kind), func(t *testing.T) {
			u, media, msgr := newTestUtilDeps(t)
			cc := &dispatch.CommandContext{Envelope: viewOnceEnvelope(tc.kind), Reply: msgr}
			if err := u.viewOnceCmd()(context.Background(), cc); err != nil {
				t.Fatalf("rvo: %v", err)
			}
			if len(media.images) != tc.wantImages || len(media.videos) != tc.wantVideos || len(media.audios) != tc.wantAudios || media.ptts != tc.wantPTT {
				t.Fatalf("sends img=%d vid=%d aud=%d ptt=%d", len(media.images), len(media.videos), len(media.audios), media.ptts)
			}
		})
	}
}

func TestViewOnceUnsupportedKindsFailClosed(t *testing.T) {
	for _, kind := range []ingest.MediaKind{ingest.MediaDocument, ingest.MediaSticker} {
		t.Run(fmt.Sprint(kind), func(t *testing.T) {
			u, media, msgr := newTestUtilDeps(t)
			downloads := 0
			u.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
				downloads++
				return fakeDownloader(context.Background(), ingest.Envelope{})
			}
			cc := &dispatch.CommandContext{Envelope: viewOnceEnvelope(kind), Reply: msgr}
			if hint := requireUsage(t, u.viewOnceCmd()(context.Background(), cc)); hint.Message == "" {
				t.Fatal("want a usage hint for unsupported view-once media")
			}
			if downloads != 0 || len(media.images)+len(media.videos)+len(media.audios) != 0 {
				t.Fatalf("downloads=%d sends=%d, want none", downloads, len(media.images)+len(media.videos)+len(media.audios))
			}
		})
	}
}

func TestViewOnceUnavailableIsUsageNoWork(t *testing.T) {
	u, media, msgr := newTestUtilDeps(t)
	u.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return nil, "", fmt.Errorf("wa adapter: download media: %w", ErrMediaUnavailable)
	}
	cc := &dispatch.CommandContext{Envelope: viewOnceEnvelope(ingest.MediaImage), Reply: msgr}
	hint := requireUsage(t, u.viewOnceCmd()(context.Background(), cc))
	if hint.Message != unavailableMediaHint {
		t.Fatalf("hint = %q, want the shared unavailable hint", hint.Message)
	}
	if cc.MediaFailed() {
		t.Fatal("unavailable media must not MarkMediaFailed")
	}
	if len(media.images)+len(media.videos)+len(media.audios) != 0 {
		t.Fatal("unavailable media must not send anything")
	}
}

type relayMedia struct {
	fakeMedia
	lastChat  string
	lastQuote string
}

func (r *relayMedia) SendImage(_ context.Context, chat, quote, _ string, img []byte) error {
	r.lastChat, r.lastQuote = chat, quote
	r.images = append(r.images, img)
	return nil
}

func (r *relayMedia) SendVideo(_ context.Context, chat, quote, _ string, video []byte) error {
	r.lastChat, r.lastQuote = chat, quote
	r.videos = append(r.videos, video)
	return nil
}

func (r *relayMedia) SendAudio(_ context.Context, chat, quote string, audio []byte, ptt bool) error {
	r.lastChat, r.lastQuote = chat, quote
	r.audios = append(r.audios, audio)
	if ptt {
		r.ptts++
	}
	return nil
}

func TestViewOnceRelayTargets(t *testing.T) {
	const (
		group  = "1111@g.us"
		sender = "2222@lid"
	)
	cases := []struct {
		command   string
		wantChat  string
		wantQuote string
	}{
		{"rvo", group, "m"},
		{"getviewonce", group, "m"},
		{"rvome", sender, ""},
	}
	for _, tc := range cases {
		t.Run(tc.command, func(t *testing.T) {
			u, _, msgr := newTestUtilDeps(t)
			rec := &relayMedia{}
			u.deps.Media = rec
			env := viewOnceEnvelope(ingest.MediaImage)
			env.ChatJID, env.SenderJID, env.MessageID, env.Command = group, sender, "m", tc.command
			cc := &dispatch.CommandContext{Envelope: env, Reply: msgr}
			if err := u.viewOnceCmd()(context.Background(), cc); err != nil {
				t.Fatalf("%s: %v", tc.command, err)
			}
			if rec.lastChat != tc.wantChat || rec.lastQuote != tc.wantQuote {
				t.Fatalf("%s sent chat=%q quote=%q, want chat=%q quote=%q", tc.command, rec.lastChat, rec.lastQuote, tc.wantChat, tc.wantQuote)
			}
			if len(rec.images) != 1 {
				t.Fatalf("%s images = %d, want 1", tc.command, len(rec.images))
			}
		})
	}
}

func TestViewOnceMentionRequiredBeforeDownload(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	downloads := 0
	u.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		downloads++
		return fakeDownloader(context.Background(), ingest.Envelope{})
	}
	env := viewOnceEnvelope(ingest.MediaImage)
	env.Quoted.Participant = ""
	cc := &dispatch.CommandContext{Envelope: env, Reply: msgr}
	if hint := requireUsage(t, u.viewOnceCmd()(context.Background(), cc)); hint.Message != "tag atau bales pesannya, atau masukin nomornya langsung" {
		t.Fatalf("hint = %q", hint.Message)
	}
	if downloads != 0 {
		t.Fatalf("downloads = %d, want 0 before the mention guard", downloads)
	}
}

func TestViewOnceUnavailableDispatchRefund(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 100)
	before := h.balance(t)
	h.d.Groups = &fakeGroupInspector{userAdmin: true}
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return nil, "", fmt.Errorf("wa adapter: download media: %w", ErrMediaUnavailable)
	}
	env := viewOnceEnvelope(ingest.MediaImage)
	env.ChatJID, env.SenderJID, env.IsGroup = "123@g.us", userJID, true
	env.Prefix, env.Kind, env.Timestamp = ".", ingest.KindMessage, time.Now()
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK (usage is a served outcome)", got)
	}
	if n := h.msgr.replies.Load(); n != 1 || h.msgr.texts[0] != unavailableMediaHint {
		t.Fatalf("replies = %d (%q), want exactly the unavailable hint", n, h.msgr.texts)
	}
	if n := h.media.total(); n != 0 {
		t.Fatalf("media sends = %d, want 0", n)
	}
	if after := h.balance(t); after != before {
		t.Fatalf("balance = %d, want %d (full refund)", after, before)
	}
	if n := h.ledgerRows(t); n != 1 {
		t.Fatalf("ledger rows = %d, want 1 (reserved + refunded)", n)
	}
	if status := h.ledgerStatus(t); status != "refunded" {
		t.Fatalf("ledger status = %q, want refunded", status)
	}
	if n := h.commandCount(t); n != 0 {
		t.Fatalf("command counter = %d, want 0", n)
	}
}
