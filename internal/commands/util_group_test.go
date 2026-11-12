// util_group_test.go — pure-logic + thin-seam tests for the ported group and
// utility commands: duration parser, mention/JID formatting, and the util
// handlers driven through a fake fetcher (no network).
package commands

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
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
}

func (f *fakeLister) ListGroups(context.Context) ([]GroupSummary, error) { return f.groups, nil }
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

func TestListGroupsNumbered(t *testing.T) {
	deps, lister, msgr := newGroupTestDeps(t)
	lister.groups = []GroupSummary{{JID: "1203@g.us", Subject: "Grup Satu"}, {JID: "1204@g.us"}}
	if err := runHandler(t, deps, msgr, "listgc", "", false); err != nil {
		t.Fatalf("listgc: %v", err)
	}
	out := msgr.replies[len(msgr.replies)-1]
	if !strings.Contains(out, "1. Grup Satu") || !strings.Contains(out, "2. 1204@g.us") {
		t.Fatalf("listgc output = %q", out)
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
	for _, want := range []string{"Grup X", "Jumlah Member:* 5", "628000", "👑"} {
		if !strings.Contains(out, want) {
			t.Fatalf("infogc missing %q:\n%s", want, out)
		}
	}
}

func TestCloseTimeSchedulesAndConfirms(t *testing.T) {
	deps, _, msgr := newGroupTestDeps(t)
	fg := &fakeGroups{}
	deps.GroupsTransport = fg
	if err := runHandler(t, deps, msgr, "closetime", "1s", true); err != nil {
		t.Fatalf("closetime: %v", err)
	}
	if out := msgr.replies[len(msgr.replies)-1]; !strings.Contains(out, "Grup akan ditutup dalam 1s") {
		t.Fatalf("closetime confirm = %q", out)
	}
	// The scheduled goroutine fires after 1s; poll briefly for the "close".
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, c := range fg.calls {
			if c == "close" {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("scheduled close never fired: %v", fg.calls)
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

func TestOpenCloseBadDurationUsage(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "oc.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	msgr := &captureMessenger{}
	deps := &Deps{DB: db, GroupsTransport: &fakeGroups{}}
	if err := runHandler(t, deps, msgr, "closetime", "garbage", true); err != nil {
		t.Fatalf("closetime: %v", err)
	}
	out := msgr.replies[len(msgr.replies)-1]
	if !strings.Contains(out, "Format durasi salah") {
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
	return &utilRegistry{deps: deps, ud: newUtilDeps()}, media, &captureMessenger{}
}

func TestSSWebRejectsMissingURL(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "ssweb"}, Reply: msgr}
	if err := u.ssCmd()(context.Background(), cc); err != nil {
		t.Fatalf("ssweb: %v", err)
	}
	if !strings.Contains(msgr.replies[len(msgr.replies)-1], "cara pake") {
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

func TestUploadTmpFilesRewritesDLURL(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.ud.fetchPostForm = func(_ context.Context, url string, _ *formBody) ([]byte, error) {
		if !strings.Contains(url, "tmpfiles.org/api/v1/upload") {
			t.Fatalf("wrong upload url %q", url)
		}
		return []byte(`{"data":{"url":"https://tmpfiles.org/12345/x.png"}}`), nil
	}
	cc := &dispatch.CommandContext{
		Envelope: ingest.Envelope{ChatJID: "c", Command: "tmpfile", Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}},
		Reply:    msgr,
	}
	if err := u.uploadCmd("tmpfiles")(context.Background(), cc); err != nil {
		t.Fatalf("tmpfile: %v", err)
	}
	got := msgr.replies[len(msgr.replies)-1]
	if got != "https://tmpfiles.org/dl/12345/x.png" {
		t.Fatalf("tmpfile url = %q", got)
	}
}

func TestUploadCatboxReturnsPlainURL(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.ud.fetchPostForm = func(_ context.Context, _ string, _ *formBody) ([]byte, error) {
		return []byte("https://catbox.moe/abc.png\n"), nil
	}
	cc := &dispatch.CommandContext{
		Envelope: ingest.Envelope{ChatJID: "c", Command: "catbox", Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}},
		Reply:    msgr,
	}
	if err := u.uploadCmd("catbox")(context.Background(), cc); err != nil {
		t.Fatalf("catbox: %v", err)
	}
	if got := msgr.replies[len(msgr.replies)-1]; got != "https://catbox.moe/abc.png" {
		t.Fatalf("catbox url = %q", got)
	}
}

func TestUploadFailureMarksMediaFailed(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.ud.fetchPostForm = func(context.Context, string, *formBody) ([]byte, error) {
		return nil, errors.New("boom")
	}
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
	if err := u.emojiMixCmd()(context.Background(), cc); err != nil {
		t.Fatalf("emojimix: %v", err)
	}
	if !strings.Contains(msgr.replies[len(msgr.replies)-1], "cara pake") {
		t.Fatalf("emojimix usage missing: %v", msgr.replies)
	}
}

func TestEmojiMixNotConfigured(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "emojimix", RawArgs: "😀+😎"}, Reply: msgr}
	if err := u.emojiMixCmd()(context.Background(), cc); err != nil {
		t.Fatalf("emojimix: %v", err)
	}
	if !strings.Contains(msgr.replies[len(msgr.replies)-1], "belum dikonfigurasi") {
		t.Fatalf("emojimix should be unconfigured: %v", msgr.replies)
	}
}

func TestTTSBuildsGoogleURLAndSendsPTT(t *testing.T) {
	u, media, msgr := newTestUtilDeps(t)
	var seen string
	u.ud.fetchGet = func(_ context.Context, url string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		seen = url
		return []byte("OGGDATA"), nil
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "tts", RawArgs: "id|halo dunia"}, Reply: msgr}
	if err := u.ttsCmd()(context.Background(), cc); err != nil {
		t.Fatalf("tts: %v", err)
	}
	if !strings.Contains(seen, "translate.google.com/translate_tts") || !strings.Contains(seen, "tl=id") {
		t.Fatalf("tts url = %q", seen)
	}
	if media.ptts != 1 || len(media.audios) != 1 {
		t.Fatalf("tts did not send a ptt: ptts=%d audios=%d", media.ptts, len(media.audios))
	}
}

func TestTTSUsageOnMissingPipe(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "tts", RawArgs: "justtext"}, Reply: msgr}
	if err := u.ttsCmd()(context.Background(), cc); err != nil {
		t.Fatalf("tts: %v", err)
	}
	if !strings.Contains(msgr.replies[len(msgr.replies)-1], "cara pake") {
		t.Fatalf("tts usage missing: %v", msgr.replies)
	}
}

func TestLyricsRendersTrack(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	deps := u.deps
	deps.Env = &config.Env{XTermAPIKey: "k"}
	u.ud.fetchGet = func(_ context.Context, url string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		if !strings.Contains(url, "/api/search/lyrics?query=") {
			t.Fatalf("lyrics url = %q", url)
		}
		return []byte(`{"status":true,"track_name":"Lagu","artist_name":"Artis","track_length":125,"lyrics":"la la"}`), nil
	}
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
	u.deps.Env = &config.Env{XTermAPIKey: "k"}
	u.ud.fetchGet = func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
		return nil, errors.New("404")
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "lyrics", RawArgs: "x"}, Reply: msgr}
	if err := u.lyricsCmd()(context.Background(), cc); err != nil {
		t.Fatalf("lyrics: %v", err)
	}
	if !strings.Contains(msgr.replies[len(msgr.replies)-1], "ga nemu liriknya") {
		t.Fatalf("lyrics not-found reply = %v", msgr.replies)
	}
}

func TestViewOnceWithoutQuotedMedia(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "rvo"}, Reply: msgr}
	if err := u.viewOnceCmd()(context.Background(), cc); err != nil {
		t.Fatalf("rvo: %v", err)
	}
	if !strings.Contains(msgr.replies[len(msgr.replies)-1], "ga bisa ngintip") {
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
	if err := u.viewOnceCmd()(context.Background(), cc); err != nil {
		t.Fatalf("rvo: %v", err)
	}
	if !strings.Contains(msgr.replies[len(msgr.replies)-1], "ga bisa ngintip") {
		t.Fatalf("rvo non-viewonce reply = %v", msgr.replies)
	}
}

func TestViewOnceUnwrapsAndSends(t *testing.T) {
	u, media, msgr := newTestUtilDeps(t)
	inner := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: strPtr("image/png")}}
	quoted := &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: inner}}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{
		ChatJID: "c", MessageID: "m", Command: "rvo",
		Quoted: &ingest.QuotedMessage{Media: ingest.MediaInfo{Kind: ingest.MediaImage}, RawQuoted: quoted},
	}, Reply: msgr}
	if err := u.viewOnceCmd()(context.Background(), cc); err != nil {
		t.Fatalf("rvo: %v", err)
	}
	if len(media.images) != 1 {
		t.Fatalf("rvo did not resend image: %v", media.images)
	}
}

func strPtr(s string) *string { return &s }
