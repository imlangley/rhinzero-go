// audio_data_cmds_test.go — owner `.setdata audio` append contract through a
// real Dispatcher + frozen Router + real SQLite store. URL validation, MP3
// conversion and the CDN upload are offline seams; no network or WA socket.
package commands

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

type audioDataHarness struct {
	t       *testing.T
	db      *store.DB
	router  *dispatch.Router
	deps    *Deps
	msgr    *captureMessenger
	disp    *dispatch.Dispatcher
	seq     int
	audio   *audioDataRegistry
	convert [][]byte
	uploads [][]byte
}

func newAudioDataHarness(t *testing.T) *audioDataHarness {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(t.TempDir(), "audio.sqlite")})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	h := &audioDataHarness{t: t, db: db, msgr: &captureMessenger{}}
	h.deps = &Deps{DB: db, Credits: credits.NewService(db)}
	reg := dispatch.NewRegistry()
	ad := &audioDataRegistry{
		deps: h.deps,
		validateURL: func(ctx context.Context, raw string) error {
			if strings.Contains(raw, "127.0.0.1") || strings.Contains(raw, "localhost") {
				return errors.New("blocked private target")
			}
			return nil
		},
		convertMP3: func(ctx context.Context, data []byte) ([]byte, error) {
			h.convert = append(h.convert, append([]byte(nil), data...))
			return []byte("ID3\x04\x00\x00\x00\x00\x00\x00"), nil
		},
		upload: func(ctx context.Context, data []byte) (uploadResult, error) {
			h.uploads = append(h.uploads, append([]byte(nil), data...))
			return uploadResult{URL: "https://cdn.example/uploaded.mp3", Provider: "catbox"}, nil
		},
	}
	if err := registerAudioData(reg, ad); err != nil {
		t.Fatalf("register audio: %v", err)
	}
	h.audio = ad
	h.router = reg.Freeze()
	h.deps.Router = h.router
	h.disp = &dispatch.Dispatcher{
		Router:        h.router,
		Credits:       h.deps.Credits,
		DB:            db,
		Deduper:       ingest.NewDeduper(0, 0, 0),
		Reply:         h.msgr,
		Owner:         func(jid, _ string) bool { return jid == ownerJID },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	return h
}

func (h *audioDataHarness) dispatch(env ingest.Envelope) dispatch.Result {
	h.t.Helper()
	h.msgr.replies = nil
	env.Prefix, env.Kind, env.Timestamp = ".", ingest.KindMessage, time.Now()
	h.seq++
	if env.MessageID == "" {
		env.MessageID = fmt.Sprintf("audio-%d", h.seq)
	}
	if env.SenderJID == "" {
		env.SenderJID = ownerJID
	}
	return h.disp.Dispatch(context.Background(), env, time.Now())
}

func audioEnv(args string, quoted *ingest.QuotedMessage) ingest.Envelope {
	text := ".setdata " + args
	env := ingest.Envelope{
		ChatJID: "chatA@g.us", SenderJID: ownerJID,
		Command: "setdata", RawArgs: args, Args: strings.Fields(args),
		RawText: text, Raw: &waE2E.Message{Conversation: proto.String(text)},
	}
	if quoted != nil {
		env.Quoted = quoted
	}
	return env
}

func audioCmdEnv(cmd, args string, quoted *ingest.QuotedMessage) ingest.Envelope {
	env := audioEnv(args, quoted)
	env.Command = cmd
	env.RawArgs = args
	env.Args = strings.Fields(args)
	env.RawText = "." + cmd + " " + args
	env.Raw = &waE2E.Message{Conversation: proto.String(env.RawText)}
	return env
}

func quotedAudio(kind ingest.MediaKind, mime string, raw *waE2E.Message) *ingest.QuotedMessage {
	return &ingest.QuotedMessage{
		StanzaID: "q1", RawQuoted: raw,
		Media: ingest.MediaInfo{Kind: kind, MimeType: mime},
	}
}

func TestSetDataAudioURLAppendAndOwnerGuard(t *testing.T) {
	h := newAudioDataHarness(t)
	ctx := context.Background()
	url := "https://cdn.example/welcome.mp3"
	if result := h.dispatch(audioEnv("audio welcome "+url, nil)); result != dispatch.ResultOK {
		t.Fatalf("owner append result = %v", result)
	}
	got, err := h.db.ListAudioURLs(ctx, store.WelcomeAudioList)
	if err != nil || len(got) != 1 || got[0] != url {
		t.Fatalf("stored = %v, err = %v, want [%s]", got, err, url)
	}
	if len(h.msgr.sent) != 1 || !strings.Contains(nativeBody(t, h.msgr.sent[0]), "Sambutan") {
		t.Fatal("missing audio receipt")
	}
	assertResultCTA(t, h.msgr.sent[0], "Buka Audio", url)
	leave, err := h.db.ListAudioURLs(ctx, store.LeaveAudioList)
	if err != nil || len(leave) != 0 {
		t.Fatalf("welcome URL leaked to leave list: %v, err = %v", leave, err)
	}

	env := audioEnv("audio welcome https://cdn.example/other.mp3", nil)
	env.SenderJID = "628111111111@s.whatsapp.net"
	if result := h.dispatch(env); result != dispatch.ResultGuardRejected {
		t.Fatalf("nonowner result = %v, want guard rejected", result)
	}
	got, err = h.db.ListAudioURLs(ctx, store.WelcomeAudioList)
	if err != nil || len(got) != 1 || got[0] != url {
		t.Fatalf("denied write changed list: %v, err = %v", got, err)
	}
}

func TestSetDataAudioRejectsPrivateURLAndBadList(t *testing.T) {
	h := newAudioDataHarness(t)
	ctx := context.Background()
	for _, args := range []string{
		"audio welcome http://127.0.0.1/secret.mp3",
		"audio menu https://cdn.example/x.mp3",
		"audio welcome https://cdn.example/x.mp3 extra",
	} {
		if result := h.dispatch(audioEnv(args, nil)); result != dispatch.ResultOK {
			t.Fatalf("%q result = %v", args, result)
		}
	}
	for _, list := range []string{store.WelcomeAudioList, store.LeaveAudioList} {
		got, err := h.db.ListAudioURLs(ctx, list)
		if err != nil || len(got) != 0 {
			t.Fatalf("%s = %v, err = %v, want empty", list, got, err)
		}
	}
	if _, err := aitools.ValidatePublicURL(ctx, "http://127.0.0.1/x.mp3", nil); !errors.Is(err, aitools.ErrPrivateAddress) {
		t.Fatalf("production URL guard err = %v, want ErrPrivateAddress", err)
	}
}

func TestSetDataAudioQuotedConvertsBoundsAndPersists(t *testing.T) {
	h := newAudioDataHarness(t)
	ctx := context.Background()
	source := []byte("OggS-opus-bytes")
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return source, "audio/ogg; codecs=opus", nil
	}
	raw := &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
		Mimetype: proto.String("audio/ogg; codecs=opus"),
	}}
	env := audioEnv("audio leave", quotedAudio(ingest.MediaVoiceNote, "audio/ogg; codecs=opus", raw))
	if result := h.dispatch(env); result != dispatch.ResultOK {
		t.Fatalf("quoted append result = %v", result)
	}
	if len(h.convert) != 1 || string(h.convert[0]) != string(source) {
		t.Fatalf("convert calls = %q", h.convert)
	}
	if len(h.uploads) != 1 || string(h.uploads[0]) != "ID3\x04\x00\x00\x00\x00\x00\x00" {
		t.Fatalf("upload calls = %q", h.uploads)
	}
	got, err := h.db.ListAudioURLs(ctx, store.LeaveAudioList)
	if err != nil || len(got) != 1 || got[0] != "https://cdn.example/uploaded.mp3" {
		t.Fatalf("leave = %v, err = %v", got, err)
	}

	// Non-audio quotes are refused before any download/conversion.
	h.convert, h.uploads = nil, nil
	if result := h.dispatch(audioEnv("audio welcome", quotedAudio(ingest.MediaImage, "image/png",
		&waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/png")}}))); result != dispatch.ResultOK {
		t.Fatalf("image quote result = %v", result)
	}
	if len(h.convert) != 0 || len(h.uploads) != 0 {
		t.Fatal("image quote reached conversion/upload")
	}

	// Over-cap downloads never reach conversion or the CDN.
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return make([]byte, audioDataMaxBytes+1), "audio/mpeg", nil
	}
	if result := h.dispatch(audioEnv("audio welcome", quotedAudio(ingest.MediaAudio, "audio/mpeg", raw))); result != dispatch.ResultFailed {
		t.Fatalf("oversize quote result = %v, want media failure", result)
	}
	if len(h.convert) != 0 || len(h.uploads) != 0 {
		t.Fatal("oversize quote reached conversion/upload")
	}
	welcome, err := h.db.ListAudioURLs(ctx, store.WelcomeAudioList)
	if err != nil || len(welcome) != 0 {
		t.Fatalf("rejected quote wrote welcome list: %v, err = %v", welcome, err)
	}
}

func TestSetDataAudioRefusesBadConversionOutput(t *testing.T) {
	h := newAudioDataHarness(t)
	h.audio.convertMP3 = func(context.Context, []byte) ([]byte, error) { return []byte("not mp3"), nil }
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return []byte("OggS-opus"), "audio/ogg", nil
	}
	raw := &waE2E.Message{AudioMessage: &waE2E.AudioMessage{Mimetype: proto.String("audio/ogg")}}
	env := audioEnv("audio welcome", quotedAudio(ingest.MediaAudio, "audio/ogg", raw))
	if result := h.dispatch(env); result != dispatch.ResultFailed {
		t.Fatalf("result = %v, want media failure", result)
	}
	if len(h.uploads) != 0 {
		t.Fatal("non-MP3 conversion was uploaded")
	}
	got, err := h.db.ListAudioURLs(context.Background(), store.WelcomeAudioList)
	if err != nil || len(got) != 0 {
		t.Fatalf("bad conversion wrote list: %v, err = %v", got, err)
	}
}

func TestAudioListRoutesOwnerOnlyAndGetDataOrder(t *testing.T) {
	h := newAudioDataHarness(t)
	for _, name := range []string{"setdata", "getdata", "deldata"} {
		route, ok := h.router.Lookup(name)
		if !ok || !route.Spec.OwnerOnly {
			t.Fatalf("%s route ownerOnly = %v, found=%v", name, ok && route.Spec.OwnerOnly, ok)
		}
	}
	ctx := context.Background()
	const first = "https://cdn.example/first.mp3"
	const second = "https://cdn.example/second.mp3"
	if err := h.db.AppendAudioURL(ctx, store.WelcomeAudioList, first); err != nil {
		t.Fatalf("append first: %v", err)
	}
	if err := h.db.AppendAudioURL(ctx, store.WelcomeAudioList, second); err != nil {
		t.Fatalf("append second: %v", err)
	}

	if result := h.dispatch(audioCmdEnv("getdata", "audio welcome", nil)); result != dispatch.ResultOK {
		t.Fatalf("getdata result = %v", result)
	}
	if len(h.msgr.replies) != 0 || len(h.msgr.sent) != 1 {
		t.Fatal("want one native audio selection")
	}
	msg := h.msgr.sent[0]
	assertResultCTA(t, msg, "Buka Audio 1", first)
	assertResultCTA(t, msg, "Buka Audio 2", second)
	reply := nativeBody(t, msg)
	if links := catalogCTALinks(msg); len(links) != 2 || !strings.Contains(links[0], first) || !strings.Contains(links[1], second) {
		t.Fatal("audio list out of order")
	}
	if !strings.Contains(reply, ".deldata audio welcome") {
		t.Fatalf("delete hint missing: %q", reply)
	}

	env := audioCmdEnv("getdata", "audio welcome", nil)
	env.SenderJID = "628111111111@s.whatsapp.net"
	if result := h.dispatch(env); result != dispatch.ResultGuardRejected {
		t.Fatalf("nonowner getdata result = %v", result)
	}
	if len(h.msgr.replies) != 1 || !strings.Contains(h.msgr.replies[0], "khusus owner") {
		t.Fatalf("nonowner replies = %v", h.msgr.replies)
	}
	for _, args := range []string{"audio menu", "fquoted x", "audio"} {
		if result := h.dispatch(audioCmdEnv("getdata", args, nil)); result != dispatch.ResultOK {
			t.Fatalf("getdata %q result = %v", args, result)
		}
	}
	got, err := h.db.ListAudioURLs(ctx, store.WelcomeAudioList)
	if err != nil || len(got) != 2 {
		t.Fatalf("bad getdata changed list: %v, err = %v", got, err)
	}
}

func TestSetDataAudioAppendNotReplayedAfterFailedReply(t *testing.T) {
	h := newAudioDataHarness(t)
	msgr := &auditMessenger{}
	sender := &pickerTestSender{err: errPickerSendDown}
	h.deps.InteractiveSender = sender
	disp := &dispatch.Dispatcher{
		Router:        h.router,
		Credits:       h.deps.Credits,
		DB:            h.db,
		Deduper:       ingest.NewDeduper(0, 0, 0),
		Reply:         msgr,
		Owner:         func(jid, _ string) bool { return jid == ownerJID },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	env := audioEnv("audio welcome https://cdn.example/welcome.mp3", nil)
	env.MessageID = "audio-replay"
	const url = "https://cdn.example/welcome.mp3"

	if got := disp.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultFailed {
		t.Fatalf("first dispatch = %v, want ResultFailed", got)
	}
	if got := disp.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want ResultDuplicate", got)
	}
	got, err := h.db.ListAudioURLs(context.Background(), store.WelcomeAudioList)
	if len(sender.sent) != 1 {
		t.Fatal("ambiguous audio receipt replayed")
	}
	if err != nil || len(got) != 1 || got[0] != url {
		t.Fatalf("stored = %v, err = %v, want one %s", got, err, url)
	}
}

func TestDelDataAudioExactDuplicatesAllAndGuards(t *testing.T) {
	h := newAudioDataHarness(t)
	ctx := context.Background()
	const first = "https://cdn.example/a.mp3"
	const second = "https://cdn.example/b.mp3"
	const leaveURL = "https://cdn.example/leave.mp3"
	for _, url := range []string{first, second, first} {
		if err := h.db.AppendAudioURL(ctx, store.WelcomeAudioList, url); err != nil {
			t.Fatalf("append welcome: %v", err)
		}
	}
	if err := h.db.AppendAudioURL(ctx, store.LeaveAudioList, leaveURL); err != nil {
		t.Fatalf("append leave: %v", err)
	}

	if result := h.dispatch(audioCmdEnv("deldata", "audio welcome "+first, nil)); result != dispatch.ResultOK {
		t.Fatalf("delete exact result = %v", result)
	}
	got, err := h.db.ListAudioURLs(ctx, store.WelcomeAudioList)
	if err != nil || len(got) != 1 || got[0] != second {
		t.Fatalf("after exact delete = %v, err = %v", got, err)
	}
	leave, err := h.db.ListAudioURLs(ctx, store.LeaveAudioList)
	if err != nil || len(leave) != 1 || leave[0] != leaveURL {
		t.Fatalf("exact delete changed leave: %v, err = %v", leave, err)
	}

	if result := h.dispatch(audioCmdEnv("deldata", "audio welcome https://cdn.example/missing.mp3", nil)); result != dispatch.ResultOK {
		t.Fatalf("missing delete result = %v", result)
	}
	if len(h.msgr.replies) != 1 || !strings.Contains(h.msgr.replies[0], "ga ada nih") {
		t.Fatalf("missing delete reply = %v", h.msgr.replies)
	}
	for _, args := range []string{
		"audio welcome ftp://cdn.example/x.mp3",
		"audio menu all",
		"audio welcome",
	} {
		if result := h.dispatch(audioCmdEnv("deldata", args, nil)); result != dispatch.ResultOK {
			t.Fatalf("deldata %q result = %v", args, result)
		}
	}
	got, err = h.db.ListAudioURLs(ctx, store.WelcomeAudioList)
	if err != nil || len(got) != 1 || got[0] != second {
		t.Fatalf("bad deldata changed list: %v, err = %v", got, err)
	}

	env := audioCmdEnv("deldata", "audio welcome all", nil)
	env.SenderJID = "628111111111@s.whatsapp.net"
	if result := h.dispatch(env); result != dispatch.ResultGuardRejected {
		t.Fatalf("nonowner delete all result = %v", result)
	}
	got, err = h.db.ListAudioURLs(ctx, store.WelcomeAudioList)
	if err != nil || len(got) != 1 || got[0] != second {
		t.Fatalf("nonowner delete all changed list: %v, err = %v", got, err)
	}

	if result := h.dispatch(audioCmdEnv("deldata", "audio welcome all", nil)); result != dispatch.ResultOK {
		t.Fatalf("delete all result = %v", result)
	}
	got, err = h.db.ListAudioURLs(ctx, store.WelcomeAudioList)
	if err != nil || len(got) != 0 {
		t.Fatalf("after delete all = %v, err = %v", got, err)
	}
	leave, err = h.db.ListAudioURLs(ctx, store.LeaveAudioList)
	if err != nil || len(leave) != 1 || leave[0] != leaveURL {
		t.Fatalf("delete all changed leave: %v, err = %v", leave, err)
	}
}
