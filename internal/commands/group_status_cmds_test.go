// group_status_cmds_test.go - focused, offline tests for `.upswgc`/`.swgroup`/
// `.swgc`. The shared capability (GroupStatusSender/Spec + the probe) is the
// broadcast lane's contract, declared in broadcast_cmds.go; these tests consume
// it. No socket: the transport is a fake and the download seam is injected.
package commands

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// fakeStatusSender records publishes (or fails) for the shared capability.
type fakeStatusSender struct {
	sent []GroupStatusSpec
	to   []string
	err  error
}

func (f *fakeStatusSender) SendGroupStatus(_ context.Context, groupJID string, spec GroupStatusSpec) error {
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, spec)
	f.to = append(f.to, groupJID)
	return nil
}

// fakeStatusMedia supplies a download seam and records the envelope it was
// handed, so a test can prove the bytes came from the source the handler chose.
type fakeStatusMedia struct {
	data      []byte
	mime      string
	err       error
	downloads int
	last      ingest.Envelope
}

func (f *fakeStatusMedia) fn(_ context.Context, env ingest.Envelope) ([]byte, string, error) {
	f.downloads++
	f.last = env
	if f.err != nil {
		return nil, "", f.err
	}
	return f.data, f.mime, nil
}

// gsStatusLister wraps a GroupLister so the fake capability rides the same
// GroupLister seam the commands-side probe checks.
type gsStatusLister struct {
	GroupLister
	sender GroupStatusSender
}

func (s *gsStatusLister) SendGroupStatus(ctx context.Context, groupJID string, spec GroupStatusSpec) error {
	return s.sender.SendGroupStatus(ctx, groupJID, spec)
}

// statusLeaf builds a REAL synthetic media proto for the given kind so fixtures
// carry actual bytes-shape protos instead of an impossible empty Raw scaffold.
func statusLeaf(kind ingest.MediaKind) *waE2E.Message {
	switch kind {
	case ingest.MediaImage:
		return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}
	case ingest.MediaVideo:
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{}}
	case ingest.MediaSticker:
		return &waE2E.Message{StickerMessage: &waE2E.StickerMessage{}}
	case ingest.MediaAudio:
		return &waE2E.Message{AudioMessage: &waE2E.AudioMessage{}}
	case ingest.MediaDocument:
		return &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{}}
	default:
		return nil
	}
}

func statusEnv(msgID string, media ingest.MediaKind, args string) ingest.Envelope {
	return ingest.Envelope{
		MessageID: msgID, ChatJID: grpGroupJID, SenderJID: grpPN, IsGroup: true,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: ".", Command: "upswgc",
		RawArgs: args, Args: fieldsOf(args), Media: ingest.MediaInfo{Kind: media},
		Raw: statusLeaf(media),
	}
}

// ---------- registration ----------

func TestRegisterGroupStatusCommandsGate(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := RegisterGroupStatusCommands(reg, &Deps{}); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := RegisterGroupStatusCommands(reg, &Deps{}); err == nil {
		t.Fatal("expected duplicate registration to fail")
	}
	rt := reg.Freeze()
	spec, ok := rt.Lookup("upswgc")
	if !ok {
		t.Fatal("upswgc not registered")
	}
	// v1 gate: GroupOnly + AdminOnly WITHOUT BotAdminRequired.
	if !spec.Spec.GroupOnly || !spec.Spec.AdminOnly || spec.Spec.BotAdminRequired {
		t.Fatalf("gate wrong: group=%v admin=%v botadmin=%v",
			spec.Spec.GroupOnly, spec.Spec.AdminOnly, spec.Spec.BotAdminRequired)
	}
	for _, alias := range []string{"swgroup", "swgc"} {
		if _, ok := rt.Lookup(alias); !ok {
			t.Fatalf("alias %q missing", alias)
		}
	}
}

// ---------- guards before work ----------

func TestGroupStatusNilSenderUsageNoWork(t *testing.T) {
	dl := &fakeStatusMedia{data: []byte("x")}
	d := &Deps{GroupLister: &fakeNative{}, DownloadMedia: dl.fn}
	cc := grpCC(statusEnv("s1", ingest.MediaImage, "cap"), &captureMessenger{})
	err := d.groupStatusCmd()(context.Background(), cc)
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) {
		t.Fatalf("want UsageError, got %v", err)
	}
	if dl.downloads != 0 {
		t.Fatalf("download ran with no sender: %d", dl.downloads)
	}
	if cc.MediaFailed() {
		t.Fatal("missing capability must not mark a media failure")
	}
}

func TestGroupStatusNoMediaUsesV1DefaultText(t *testing.T) {
	sender := &fakeStatusSender{}
	dl := &fakeStatusMedia{data: []byte("x")}
	d := &Deps{GroupLister: &gsStatusLister{GroupLister: &fakeNative{}, sender: sender}, DownloadMedia: dl.fn}
	cc := grpCC(statusEnv("s2", ingest.MediaNone, ""), &captureMessenger{})
	cc.Envelope.Raw = nil
	cc.Envelope.PushName = "Tester"
	err := d.groupStatusCmd()(context.Background(), cc)
	if err != nil {
		t.Fatalf("default text status: %v", err)
	}
	if dl.downloads != 0 || len(sender.sent) != 1 || sender.sent[0].Caption != "Haii semua!! yang buat sw ini adalah Tester" {
		t.Fatalf("downloads=%d sent=%+v", dl.downloads, sender.sent)
	}
	if cc.MediaFailed() {
		t.Fatal("no-work must not mark a media failure")
	}
}

func TestGroupStatusPublishesTextAndQuotedTextFallback(t *testing.T) {
	for _, tc := range []struct {
		name, args, quoted string
		want               string
	}{
		{name: "args", args: "status text", want: "status text"},
		{name: "quote", quoted: "quoted status", want: "quoted status"},
		{name: "default", want: "Haii semua!! yang buat sw ini adalah Tester"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sender := &fakeStatusSender{}
			dl := &fakeStatusMedia{}
			d := &Deps{GroupLister: &gsStatusLister{GroupLister: &fakeNative{}, sender: sender}, DownloadMedia: dl.fn}
			env := statusEnv("text-"+tc.name, ingest.MediaNone, tc.args)
			env.Raw = nil
			env.PushName = "Tester"
			if tc.quoted != "" {
				env.Quoted = &ingest.QuotedMessage{Text: tc.quoted}
			}
			if err := d.groupStatusCmd()(context.Background(), grpCC(env, &captureMessenger{})); err != nil {
				t.Fatalf("handler: %v", err)
			}
			if len(sender.sent) != 1 || sender.sent[0].MediaKind != "" || sender.sent[0].Caption != tc.want || len(sender.sent[0].Media) != 0 {
				t.Fatalf("text status spec = %+v, want caption %q", sender.sent, tc.want)
			}
			if dl.downloads != 0 {
				t.Fatalf("text status downloaded media %d times", dl.downloads)
			}
		})
	}
}

func TestGroupStatusDMUsageNoWork(t *testing.T) {
	sender := &fakeStatusSender{}
	dl := &fakeStatusMedia{data: []byte("x")}
	d := &Deps{GroupLister: &gsStatusLister{GroupLister: &fakeNative{}, sender: sender}, DownloadMedia: dl.fn}
	env := statusEnv("s3", ingest.MediaImage, "")
	env.IsGroup = false
	env.ChatJID = grpPN
	err := d.groupStatusCmd()(context.Background(), grpCC(env, &captureMessenger{}))
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) {
		t.Fatalf("want UsageError in DM, got %v", err)
	}
	if dl.downloads != 0 || len(sender.sent) != 0 {
		t.Fatal("work happened in a DM")
	}
}

func TestGroupStatusCancelledContextNoWork(t *testing.T) {
	sender := &fakeStatusSender{}
	dl := &fakeStatusMedia{data: []byte("x")}
	d := &Deps{GroupLister: &gsStatusLister{GroupLister: &fakeNative{}, sender: sender}, DownloadMedia: dl.fn}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := d.groupStatusCmd()(ctx, grpCC(statusEnv("s4", ingest.MediaImage, ""), &captureMessenger{}))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if dl.downloads != 0 || len(sender.sent) != 0 {
		t.Fatal("work happened on a cancelled context")
	}
}

// ---------- happy path ----------

func TestGroupStatusPublishesAndReplies(t *testing.T) {
	sender := &fakeStatusSender{}
	dl := &fakeStatusMedia{data: []byte("img"), mime: "image/png"}
	d := &Deps{GroupLister: &gsStatusLister{GroupLister: &fakeNative{}, sender: sender}, DownloadMedia: dl.fn}
	reply := &captureMessenger{}
	err := d.groupStatusCmd()(context.Background(), grpCC(
		statusEnv("s5", ingest.MediaImage, "caption status"), reply))
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	if len(sender.sent) != 1 || sender.to[0] != grpGroupJID {
		t.Fatalf("publish wrong: to=%v sent=%d", sender.to, len(sender.sent))
	}
	got := sender.sent[0]
	if got.MediaKind != "image" || got.Caption != "caption status" || string(got.Media) != "img" {
		t.Fatalf("spec wrong: %+v", got)
	}
	if len(reply.replies) != 1 || reply.replies[0] != groupStatusSentMsg {
		t.Fatalf("reply = %v, want the acknowledgement", reply.replies)
	}
}

// Quoted media is accepted when nothing is attached (v1 getMediaType), and the
// handler must hand the adapter a real synthetic quote proto.
func TestGroupStatusQuotedMediaAccepted(t *testing.T) {
	sender := &fakeStatusSender{}
	dl := &fakeStatusMedia{data: []byte("v"), mime: "video/mp4"}
	d := &Deps{GroupLister: &gsStatusLister{GroupLister: &fakeNative{}, sender: sender}, DownloadMedia: dl.fn}
	env := statusEnv("s6", ingest.MediaNone, "")
	env.Raw = nil
	env.Quoted = &ingest.QuotedMessage{
		Media:     ingest.MediaInfo{Kind: ingest.MediaVideo, Seconds: 30},
		RawQuoted: statusLeaf(ingest.MediaVideo),
	}
	if err := d.groupStatusCmd()(context.Background(), grpCC(env, &captureMessenger{})); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if len(sender.sent) != 1 || sender.sent[0].MediaKind != "video" {
		t.Fatalf("quoted media not mapped: %+v", sender.sent)
	}
}

// Quote-first selection, matching the live adapter EXACTLY: when the quote
// carries media it WINS over anything attached. image attached + quoted video
// must publish a VIDEO, not the attached image.
func TestGroupStatusQuoteFirstBeatsAttached(t *testing.T) {
	sender := &fakeStatusSender{}
	dl := &fakeStatusMedia{data: []byte("v"), mime: "video/mp4"}
	d := &Deps{GroupLister: &gsStatusLister{GroupLister: &fakeNative{}, sender: sender}, DownloadMedia: dl.fn}
	env := statusEnv("s6b", ingest.MediaImage, "cap")
	env.Quoted = &ingest.QuotedMessage{
		Media:     ingest.MediaInfo{Kind: ingest.MediaVideo, Seconds: 30},
		RawQuoted: statusLeaf(ingest.MediaVideo),
	}
	if err := d.groupStatusCmd()(context.Background(), grpCC(env, &captureMessenger{})); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if len(sender.sent) != 1 || sender.sent[0].MediaKind != "video" {
		t.Fatalf("quote-first not applied: %+v", sender.sent)
	}
	if dl.downloads != 1 || dl.last.Quoted == nil || dl.last.Quoted.Media.Kind != ingest.MediaVideo {
		t.Fatalf("download did not select the quote: %+v", dl.last)
	}
}

// Quote-first also decides the KIND: an attached supported image with a quoted
// document must be refused (document is not a status kind) with ZERO work, even
// though the attached image alone would have been accepted.
func TestGroupStatusQuoteFirstUnsupportedQuoteRefuses(t *testing.T) {
	sender := &fakeStatusSender{}
	dl := &fakeStatusMedia{data: []byte("img")}
	d := &Deps{GroupLister: &gsStatusLister{GroupLister: &fakeNative{}, sender: sender}, DownloadMedia: dl.fn}
	env := statusEnv("s6c", ingest.MediaImage, "")
	env.Quoted = &ingest.QuotedMessage{
		Media:     ingest.MediaInfo{Kind: ingest.MediaDocument},
		RawQuoted: statusLeaf(ingest.MediaDocument),
	}
	err := d.groupStatusCmd()(context.Background(), grpCC(env, &captureMessenger{}))
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) {
		t.Fatalf("want UsageError for a quoted document, got %v", err)
	}
	if dl.downloads != 0 || len(sender.sent) != 0 {
		t.Fatal("work happened for a quoted document")
	}
}

// ---------- replay refusal (selected source) ----------

// TestGroupStatusRejectsReplay proves the chosen source's replay provenance is
// refused BEFORE any work, reusing the shared broadcast helpers.
func TestGroupStatusRejectsReplay(t *testing.T) {
	viewOnce := func(inner *waE2E.Message) *waE2E.Message {
		return &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: inner}}
	}
	leafCtxExpiry := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		ContextInfo: &waE2E.ContextInfo{Expiration: proto.Uint32(86400)},
	}}
	cases := []struct {
		name string
		env  func() ingest.Envelope
	}{
		{"direct-leaf-viewonce", func() ingest.Envelope {
			e := statusEnv("r1", ingest.MediaImage, "")
			e.IsViewOnce = true
			return e
		}},
		{"nested-document-viewonce", func() ingest.Envelope {
			e := statusEnv("r2", ingest.MediaImage, "")
			e.Raw = &waE2E.Message{DocumentWithCaptionMessage: &waE2E.FutureProofMessage{
				Message: viewOnce(statusLeaf(ingest.MediaImage)),
			}}
			return e
		}},
		{"leaf-contextinfo-expiration", func() ingest.Envelope {
			e := statusEnv("r3", ingest.MediaImage, "")
			e.Raw = leafCtxExpiry
			return e
		}},
		{"ephemeral-flag", func() ingest.Envelope {
			e := statusEnv("r4", ingest.MediaImage, "")
			e.EphemeralExpiration = 604800
			return e
		}},
		{"nil-raw-fail-closed", func() ingest.Envelope {
			e := statusEnv("r5", ingest.MediaImage, "")
			e.Raw = nil
			return e
		}},
		{"quoted-viewonce", func() ingest.Envelope {
			e := statusEnv("r6", ingest.MediaNone, "")
			e.Raw = nil
			e.Quoted = &ingest.QuotedMessage{
				Media:     ingest.MediaInfo{Kind: ingest.MediaImage},
				RawQuoted: viewOnce(statusLeaf(ingest.MediaImage)),
			}
			return e
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sender := &fakeStatusSender{}
			dl := &fakeStatusMedia{data: []byte("img")}
			d := &Deps{GroupLister: &gsStatusLister{GroupLister: &fakeNative{}, sender: sender}, DownloadMedia: dl.fn}
			cc := grpCC(tc.env(), &captureMessenger{})
			err := d.groupStatusCmd()(context.Background(), cc)
			var ue *dispatch.UsageError
			if !errors.As(err, &ue) {
				t.Fatalf("want UsageError, got %v", err)
			}
			if dl.downloads != 0 || len(sender.sent) != 0 {
				t.Fatal("replayable content reached download/publish")
			}
			if cc.MediaFailed() {
				t.Fatal("a usage refusal must not mark a media failure")
			}
		})
	}
}

// ---------- failures preserve the cause, no fake success ----------

func TestGroupStatusUploadFailureNoSuccessReply(t *testing.T) {
	sentinel := errors.New("send blew up")
	sender := &fakeStatusSender{err: sentinel}
	dl := &fakeStatusMedia{data: []byte("img")}
	d := &Deps{GroupLister: &gsStatusLister{GroupLister: &fakeNative{}, sender: sender}, DownloadMedia: dl.fn}
	reply := &captureMessenger{}
	cc := grpCC(statusEnv("s7", ingest.MediaImage, ""), reply)
	err := d.groupStatusCmd()(context.Background(), cc)
	if !errors.Is(err, sentinel) {
		t.Fatalf("cause lost: %v", err)
	}
	if !cc.MediaFailed() {
		t.Fatal("real send failure must mark media failed")
	}
	if len(reply.replies) != 0 {
		t.Fatalf("success reply emitted on failure: %v", reply.replies)
	}
}

// A text status send failure keeps the cause, emits no success reply and has no
// media cost to refund.
func TestGroupStatusTextSendFailureNoSuccessReply(t *testing.T) {
	sentinel := errors.New("text send blew up")
	sender := &fakeStatusSender{err: sentinel}
	d := &Deps{GroupLister: &gsStatusLister{GroupLister: &fakeNative{}, sender: sender}}
	reply := &captureMessenger{}
	env := statusEnv("s10", ingest.MediaNone, "teks")
	env.Raw = nil
	cc := grpCC(env, reply)
	err := d.groupStatusCmd()(context.Background(), cc)
	if !errors.Is(err, sentinel) {
		t.Fatalf("cause lost: %v", err)
	}
	if len(reply.replies) != 0 {
		t.Fatalf("success reply emitted on failure: %v", reply.replies)
	}
	if cc.MediaFailed() {
		t.Fatal("text send failure must not mark a media cost")
	}
}

func TestGroupStatusDownloadFailureWrapsCause(t *testing.T) {
	sentinel := errors.New("download failed")
	sender := &fakeStatusSender{}
	dl := &fakeStatusMedia{err: sentinel}
	d := &Deps{GroupLister: &gsStatusLister{GroupLister: &fakeNative{}, sender: sender}, DownloadMedia: dl.fn}
	cc := grpCC(statusEnv("s8", ingest.MediaImage, ""), &captureMessenger{})
	err := d.groupStatusCmd()(context.Background(), cc)
	if !errors.Is(err, sentinel) {
		t.Fatalf("cause lost: %v", err)
	}
	if !cc.MediaFailed() {
		t.Fatal("real download failure must mark media failed")
	}
	if len(sender.sent) != 0 {
		t.Fatal("publish ran after a download failure")
	}
}

func TestGroupStatusMediaLimitsRefuseBeforePublish(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind ingest.MediaKind
		data func(t *testing.T) []byte
		want []string
	}{
		{"video-duration", ingest.MediaVideo, func(*testing.T) []byte { return statusTestMP4(0, 90.5, false) }, []string{"video aslinya", "potong jadi maksimal 90 detik"}},
		{"sticker-size", ingest.MediaSticker, func(t *testing.T) []byte {
			return webpTestAppendChunk(statusTestAnimatedWebP(t, 100), "XTRA", make([]byte, 500<<10))
		}, []string{"stiker aslinya", "kompres", "stiker lain"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sender := &fakeStatusSender{}
			dl := &fakeStatusMedia{data: tc.data(t)}
			d := &Deps{GroupLister: &gsStatusLister{GroupLister: &fakeNative{}, sender: sender}, DownloadMedia: dl.fn}
			reply := &captureMessenger{}
			cc := grpCC(statusEnv("limit-"+tc.name, tc.kind, ""), reply)
			msg := statusUsageMessage(t, d.groupStatusCmd()(context.Background(), cc))
			assertMediaSizeRecovery(t, msg, uint64(len(dl.data)), tc.want...)
			if dl.downloads != 1 || len(sender.sent) != 0 || len(reply.replies) != 0 || cc.MediaFailed() {
				t.Fatalf("usage limit: downloads=%d publishes=%d replies=%d failed=%v", dl.downloads, len(sender.sent), len(reply.replies), cc.MediaFailed())
			}
		})
	}
}

// ---------- real dispatcher admin denial ----------

// TestGroupStatusDispatcherAdminDenial proves the AdminOnly guard is enforced by
// the real Dispatcher: a non-admin group member is rejected before the handler
// runs (zero work).
func TestGroupStatusDispatcherAdminDenial(t *testing.T) {
	sender := &fakeStatusSender{}
	dl := &fakeStatusMedia{data: []byte("img")}
	deps := &Deps{
		GroupLister:   &gsStatusLister{GroupLister: &fakeNative{}, sender: sender},
		DownloadMedia: dl.fn,
	}
	reg := dispatch.NewRegistry()
	if err := RegisterGroupStatusCommands(reg, deps); err != nil {
		t.Fatalf("register: %v", err)
	}
	router := reg.Freeze()
	msgr := &captureMessenger{}
	d := &dispatch.Dispatcher{
		Router: router, Reply: msgr,
		Deduper: ingest.NewDeduper(0, 0, 0),
		Owner:   func(string, string) bool { return false },
		// Groups inspector: sender is NOT an admin, bot is not admin.
		Groups:        &fakeGroupInspector{userAdmin: false, botAdmin: false},
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	res := d.Dispatch(context.Background(), statusEnv("s9", ingest.MediaImage, ""), time.Now())
	if res != dispatch.ResultGuardRejected {
		t.Fatalf("result = %v, want ResultGuardRejected", res)
	}
	if dl.downloads != 0 || len(sender.sent) != 0 {
		t.Fatal("work happened for a non-admin")
	}
}

// A safe quoted extendedTextMessage preview is passed to the transport; the
// private quote context never becomes part of the shared spec.
func TestGroupStatusCarriesSafeQuotedPreview(t *testing.T) {
	const link = "https://public.example/story"
	sender := &fakeStatusSender{}
	d := &Deps{GroupLister: &gsStatusLister{GroupLister: &fakeNative{}, sender: sender}}
	env := statusEnv("text-preview", ingest.MediaNone, "")
	env.Raw = nil
	env.Quoted = quotedStatusPreview(link)
	if err := d.groupStatusCmd()(context.Background(), grpCC(env, &captureMessenger{})); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if len(sender.sent) != 1 || sender.sent[0].Preview == nil {
		t.Fatalf("no quoted preview in spec: %+v", sender.sent)
	}
	if sender.sent[0].Preview.MatchedText != link || sender.sent[0].Preview.Title != "Judul Sumber" {
		t.Fatalf("quoted preview = %+v", sender.sent[0].Preview)
	}
}

// A replay-flagged quote is refused before the publish, so neither its text
// nor its preview can be reused.
func TestGroupStatusRefusesReplayQuotePreview(t *testing.T) {
	const link = "https://public.example/story"
	sender := &fakeStatusSender{}
	d := &Deps{GroupLister: &gsStatusLister{GroupLister: &fakeNative{}, sender: sender}}
	env := statusEnv("text-replay", ingest.MediaNone, "")
	env.Raw = nil
	q := quotedStatusPreview(link)
	q.RawQuoted = &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: q.RawQuoted}}
	env.Quoted = q
	err := d.groupStatusCmd()(context.Background(), grpCC(env, &captureMessenger{}))
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) {
		t.Fatalf("want UsageError for a replay quote, got %v", err)
	}
	if len(sender.sent) != 0 {
		t.Fatal("replay quote still published a status")
	}
}

// ---------- shared mention standard ----------

// A copied @number is passive text: a group status has no mention surface, so
// the raw token must never reach the caption.
func TestGroupStatusTextNeutralizesCopiedMention(t *testing.T) {
	sender := &fakeStatusSender{}
	dl := &fakeStatusMedia{}
	d := &Deps{GroupLister: &gsStatusLister{GroupLister: &fakeNative{}, sender: sender}, DownloadMedia: dl.fn}
	env := statusEnv("mention-text", ingest.MediaNone, "promo @628123456789")
	env.Raw = nil
	if err := d.groupStatusCmd()(context.Background(), grpCC(env, &captureMessenger{})); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("publishes = %+v", sender.sent)
	}
	got := sender.sent[0].Caption
	if !strings.HasPrefix(got, "promo anggota") {
		t.Fatalf("caption not neutralized: %q", got)
	}
	if strings.Contains(got, "@628123456789") {
		t.Fatalf("raw mention in status caption: %q", got)
	}
}

// The quoted-text fallback follows the same rule, including a short opaque
// token whose JID is only known from the quote's own ContextInfo.
func TestGroupStatusQuotedTextNeutralizesCopiedMention(t *testing.T) {
	sender := &fakeStatusSender{}
	d := &Deps{GroupLister: &gsStatusLister{GroupLister: &fakeNative{}, sender: sender}}
	const quoted = "halo @628123456789 @abc"
	env := statusEnv("mention-quote", ingest.MediaNone, "")
	env.Raw = nil
	env.Quoted = &ingest.QuotedMessage{
		Text: quoted,
		RawQuoted: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(quoted),
			ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"abc@lid"}},
		}},
	}
	if err := d.groupStatusCmd()(context.Background(), grpCC(env, &captureMessenger{})); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("publishes = %+v", sender.sent)
	}
	got := sender.sent[0].Caption
	if !strings.HasPrefix(got, "halo anggota anggota") {
		t.Fatalf("quoted caption = %q", got)
	}
	if strings.Contains(got, "@628123456789") || strings.Contains(got, "@abc") {
		t.Fatalf("raw mention in status caption: %q", got)
	}
}

// A quoted preview is a display card, not a mention surface: its copy must not
// carry a raw token either.
func TestGroupStatusPreviewNeutralizesCopiedMention(t *testing.T) {
	const link = "https://public.example/story"
	leaf := &waE2E.ExtendedTextMessage{
		Text:        proto.String(link),
		MatchedText: proto.String(link),
		Title:       proto.String("@628123456789 judul"),
		Description: proto.String("hubungi @628777777777 dan @abc"),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"abc@lid"}},
	}
	q := &ingest.QuotedMessage{
		Text:      link,
		RawQuoted: &waE2E.Message{ExtendedTextMessage: leaf},
	}
	p := groupStatusSourcePreview(q, link)
	if p == nil {
		t.Fatal("preview dropped")
	}
	if strings.Contains(p.Title, "@628") || strings.Contains(p.Description, "@") {
		t.Fatalf("raw token in preview: %+v", p)
	}
	if !strings.Contains(p.Title, "anggota") || !strings.Contains(p.Description, "anggota") {
		t.Fatalf("preview copy not neutralized: %+v", p)
	}
}
