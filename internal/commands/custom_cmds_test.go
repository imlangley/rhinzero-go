// custom_cmds_test.go — owner custom-response/media-command parity, proven
// through a REAL Dispatcher + frozen Router + real SQLite store:
//   - owner-only denial writes nothing, replies only the guard line, no debit;
//   - owner success on the same path stores and resolves same-chat only;
//   - capture requires a quoted target (never the invocation's own text);
//   - view-once/ephemeral and provenance-bearing payloads are refused;
//   - media command mapping stores a real 32-byte hash and never borrows a
//     quote on an unrelated command;
//   - multiline setcmd args are preserved exactly.
package commands

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

type customHarness struct {
	t      *testing.T
	db     *store.DB
	router *dispatch.Router
	deps   *Deps
	msgr   *captureMessenger
	disp   *dispatch.Dispatcher
	seq    int
}

// newCustomHarness wires the builtin routes + the custom family into a real
// frozen Router and a real Dispatcher whose owner matcher only trusts ownerJID.
func newCustomHarness(t *testing.T) *customHarness {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{
		AppDataPath: filepath.Join(t.TempDir(), "custom.sqlite"),
	})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	// store.Open already ran the v5 migration that creates the custom tables.
	h := &customHarness{t: t, db: db, msgr: &captureMessenger{}}
	deps := &Deps{DB: db, Credits: credits.NewService(db)}
	reg := dispatch.NewRegistry()
	if err := Register(reg, deps); err != nil {
		t.Fatalf("register builtins: %v", err)
	}
	if err := RegisterCustomCommands(reg, deps); err != nil {
		t.Fatalf("register custom: %v", err)
	}
	h.router = reg.Freeze()
	deps.Router = h.router
	h.deps = deps
	h.disp = &dispatch.Dispatcher{
		Router:        h.router,
		Credits:       deps.Credits,
		DB:            db,
		Deduper:       ingest.NewDeduper(0, 0, 0),
		Reply:         h.msgr,
		Owner:         func(jid, _ string) bool { return jid == ownerJID },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	return h
}

// dispatch runs one envelope through the real guard pipeline.
func (h *customHarness) dispatch(env ingest.Envelope) dispatch.Result {
	h.t.Helper()
	h.msgr.replies = nil
	env.Prefix, env.Kind, env.Timestamp = ".", ingest.KindMessage, time.Now()
	h.seq++
	if env.MessageID == "" {
		env.MessageID = fmt.Sprintf("custom-%s-%d", env.Command, h.seq)
	}
	if env.SenderJID == "" {
		env.SenderJID = ownerJID
	}
	return h.disp.Dispatch(context.Background(), env, time.Now())
}

func textEnv(cmd, args, text string) ingest.Envelope {
	return ingest.Envelope{
		ChatJID: "chatA@g.us", SenderJID: ownerJID,
		Command: cmd, RawArgs: args, Args: strings.Fields(args),
		RawText: text, Raw: &waE2E.Message{Conversation: proto.String(text)},
	}
}

func textLeaf(text string) *waE2E.Message {
	return &waE2E.Message{Conversation: proto.String(text)}
}

func imgLeaf(digest []byte) *waE2E.Message {
	return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Mimetype:   proto.String("image/jpeg"),
		FileSHA256: digest,
	}}
}

func quotedEnv(cmd, args string, quoted *waE2E.Message) ingest.Envelope {
	env := textEnv(cmd, args, "."+cmd+" "+args)
	env.Quoted = &ingest.QuotedMessage{StanzaID: "q1", RawQuoted: quoted}
	return env
}

// ── owner denial through the real dispatcher ───────────────────────────────

// TestSetResponseOwnerDeniedWritesNothing proves a non-owner is stopped by the
// OwnerOnly guard: only the guard reply is sent, no row is written, and no
// credit/usage is debited (the guard rejects before reserve).
func TestSetResponseOwnerDeniedWritesNothing(t *testing.T) {
	h := newCustomHarness(t)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, userJID, "Stranger"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	env := quotedEnv("setrespon", "halo", textLeaf("rahasia"))
	env.SenderJID = userJID // not an owner
	result := h.dispatch(env)
	if result != dispatch.ResultGuardRejected {
		t.Fatalf("result = %v, want guard rejected", result)
	}
	if len(h.msgr.replies) != 1 || !strings.Contains(h.msgr.replies[0], "khusus owner") {
		t.Fatalf("replies = %v, want exactly the owner guard line", h.msgr.replies)
	}
	if keys, err := h.db.ListCustomResponseKeys(ctx, env.ChatJID); err != nil || len(keys) != 0 {
		t.Fatalf("denied write stored rows: keys=%v err=%v", keys, err)
	}
	// No debit: the guard rejects before reserve, so the profile is untouched.
	p, err := h.db.GetProfile(ctx, userJID)
	if err != nil {
		t.Fatalf("profile read: %v", err)
	}
	if p.CommandCount != 0 || p.Credits != 0 {
		t.Fatalf("denied command debited: count=%d credits=%d", p.CommandCount, p.Credits)
	}
}

// TestSetResponseOwnerSuccessThroughDispatcher proves the SAME path stores and
// resolves a response for the verified owner, same-chat only.
func TestSetResponseOwnerSuccessThroughDispatcher(t *testing.T) {
	h := newCustomHarness(t)
	ctx := context.Background()
	env := quotedEnv("setrespon", "Halo Semua", textLeaf("pesan balasan"))
	if result := h.dispatch(env); result != dispatch.ResultOK {
		t.Fatalf("result = %v, want ok", result)
	}
	msg, found, err := h.db.TryCustomResponse(ctx, env.ChatJID, "halo semua")
	if err != nil || !found || msg.GetConversation() != "pesan balasan" {
		t.Fatalf("same chat: found=%v err=%v msg=%v", found, err, msg)
	}
	if _, found, _ := h.db.TryCustomResponse(ctx, "chatB@g.us", "halo semua"); found {
		t.Fatalf("response leaked to another chat")
	}
}

// TestSetResponseRequiresQuote proves the invocation's own text is never
// captured when no quoted target is present.
func TestSetResponseRequiresQuote(t *testing.T) {
	h := newCustomHarness(t)
	env := textEnv("setrespon", "halo", ".setrespon halo")
	env.SenderJID = ownerJID
	if result := h.dispatch(env); result != dispatch.ResultOK {
		t.Fatalf("result = %v (usage refund is ResultOK)", result)
	}
	if keys, _ := h.db.ListCustomResponseKeys(context.Background(), env.ChatJID); len(keys) != 0 {
		t.Fatalf("captured the invocation text without a quote: %v", keys)
	}
}

// TestSetResponseRefusesViewOnceAndEphemeral proves wrappers are refused,
// including a view-once payload nested inside an ephemeral wrapper.
func TestSetResponseRefusesViewOnceAndEphemeral(t *testing.T) {
	h := newCustomHarness(t)
	nested := &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{
		Message: &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{
			Message: imgLeaf(make([]byte, 32)),
		}},
	}}
	if result := h.dispatch(quotedEnv("setrespon", "vo", nested)); result != dispatch.ResultOK {
		t.Fatalf("result = %v", result)
	}
	if keys, _ := h.db.ListCustomResponseKeys(context.Background(), "chatA@g.us"); len(keys) != 0 {
		t.Fatalf("wrapper capture wrote rows: %v", keys)
	}
}

// TestSetResponseRefusesProvenance proves a quoted/mentioned/expiring leaf is
// refused (no private provenance stored).
func TestSetResponseRefusesProvenance(t *testing.T) {
	h := newCustomHarness(t)
	foreign := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("hi"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:      proto.String("other"),
			QuotedMessage: textLeaf("rahasia"),
		},
	}}
	if result := h.dispatch(quotedEnv("setrespon", "k", foreign)); result != dispatch.ResultOK {
		t.Fatalf("foreign quote result = %v", result)
	}
	mention := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("hi @x"),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"628111111111@s.whatsapp.net"}},
	}}
	if result := h.dispatch(quotedEnv("setrespon", "k2", mention)); result != dispatch.ResultOK {
		t.Fatalf("mention result = %v", result)
	}
	if keys, _ := h.db.ListCustomResponseKeys(context.Background(), "chatA@g.us"); len(keys) != 0 {
		t.Fatalf("provenance capture wrote rows: %v", keys)
	}
}

// TestSetResponseRefusesMultiFieldLeaf proves a quoted message carrying more
// than one populated field is refused (not first-field classified).
func TestSetResponseRefusesMultiFieldLeaf(t *testing.T) {
	h := newCustomHarness(t)
	multi := &waE2E.Message{
		Conversation: proto.String("hi"),
		ImageMessage: &waE2E.ImageMessage{FileSHA256: make([]byte, 32)},
	}
	if result := h.dispatch(quotedEnv("setrespon", "multi", multi)); result != dispatch.ResultOK {
		t.Fatalf("result = %v", result)
	}
	if keys, _ := h.db.ListCustomResponseKeys(context.Background(), "chatA@g.us"); len(keys) != 0 {
		t.Fatalf("multi-field capture wrote rows: %v", keys)
	}
}

// ── list / delete ──────────────────────────────────────────────────────────

// TestDelAndListResponse proves listing exposes keys only and delete removes one.
func TestDelAndListResponse(t *testing.T) {
	h := newCustomHarness(t)
	ctx := context.Background()
	for _, k := range []string{"alpha", "beta"} {
		if _, err := h.db.PutCustomResponse(ctx, "chatA@g.us", k, "text", mustMarshal(t, textLeaf("secret-"+k))); err != nil {
			t.Fatalf("seed %s: %v", k, err)
		}
	}
	if result := h.dispatch(textEnv("listrespon", "", ".listrespon")); result != dispatch.ResultOK {
		t.Fatalf("list result = %v", result)
	}
	list := strings.Join(h.msgr.replies, "\n")
	if !strings.Contains(list, "alpha") || !strings.Contains(list, "beta") {
		t.Fatalf("list missing keys: %q", list)
	}
	if strings.Contains(list, "secret-") {
		t.Fatalf("list leaked payload: %q", list)
	}
	if result := h.dispatch(textEnv("delrespon", "alpha", ".delrespon alpha")); result != dispatch.ResultOK {
		t.Fatalf("delete result = %v", result)
	}
	if _, err := h.db.GetCustomResponse(ctx, "chatA@g.us", "alpha"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted row still present: %v", err)
	}
}

// ── .setcmd / .delcmd ──────────────────────────────────────────────────────

// TestSetCmdRequiresQuote proves a media command mapping needs a quoted target;
// the current message alone is never captured.
func TestSetCmdRequiresQuote(t *testing.T) {
	h := newCustomHarness(t)
	env := textEnv("setcmd", "menu", ".setcmd menu")
	env.SenderJID = ownerJID
	env.Raw = imgLeaf(make([]byte, 32))
	if result := h.dispatch(env); result != dispatch.ResultOK {
		t.Fatalf("result = %v", result)
	}
	var n int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM custom_media_cmds`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatalf("captured the current message without a quote: %d rows", n)
	}
}

// TestSetCmdNilHashRefused proves a quoted media leaf without a 32-byte
// FileSHA256 is refused, never faked from content or a phone/LID.
func TestSetCmdNilHashRefused(t *testing.T) {
	h := newCustomHarness(t)
	noHash := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg")}}
	if result := h.dispatch(quotedEnv("setcmd", "menu", noHash)); result != dispatch.ResultOK {
		t.Fatalf("result = %v", result)
	}
	var n int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM custom_media_cmds`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatalf("nil-hash capture wrote %d rows", n)
	}
}

// TestSetCmdUnknownCommandRefused proves a caption naming an unregistered
// command is refused before any row is stored.
func TestSetCmdUnknownCommandRefused(t *testing.T) {
	h := newCustomHarness(t)
	if result := h.dispatch(quotedEnv("setcmd", "definitelynotacommand", imgLeaf(make([]byte, 32)))); result != dispatch.ResultOK {
		t.Fatalf("result = %v", result)
	}
	var n int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM custom_media_cmds`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatalf("unknown command wrote %d rows", n)
	}
}

// TestSetCmdStoresRealHashAndMultilineArgs proves a valid 32-byte hash maps a
// real command, the stored key is the base64 digest (not phone/LID digits), the
// multiline args survive byte-for-byte, and TryCustom resolves it for the SAME
// chat only.
func TestSetCmdStoresRealHashAndMultilineArgs(t *testing.T) {
	h := newCustomHarness(t)
	digest := make([]byte, 32)
	for i := range digest {
		digest[i] = byte(0xA0 + i)
	}
	multiline := "menu first line\nsecond line\n  third"
	if result := h.dispatch(quotedEnv("setcmd", multiline, imgLeaf(digest))); result != dispatch.ResultOK {
		t.Fatalf("result = %v", result)
	}
	ctx := context.Background()
	hit, err := TryCustom(ctx, h.db, ingest.Envelope{ChatJID: "chatA@g.us", Raw: imgLeaf(digest)})
	if err != nil || hit.Kind != CustomMediaCommand || hit.Command != "menu" {
		t.Fatalf("hit = %+v err = %v", hit, err)
	}
	if hit.Args != "first line\nsecond line\n  third" {
		t.Fatalf("args = %q, want exact multiline remainder", hit.Args)
	}
	if other, _ := TryCustom(ctx, h.db, ingest.Envelope{ChatJID: "chatB@g.us", Raw: imgLeaf(digest)}); other.Kind != CustomNone {
		t.Fatalf("media mapping leaked to another chat: %+v", other)
	}
	var stored string
	if err := h.db.QueryRow(`SELECT media_hash FROM custom_media_cmds WHERE chat_jid='chatA@g.us'`).Scan(&stored); err != nil {
		t.Fatalf("read stored: %v", err)
	}
	if strings.Contains(stored, "63999") || strings.Contains(stored, "628111") {
		t.Fatalf("stored key looks like a phone/LID: %q", stored)
	}
}

// TestSetCmdQuotedMediaThenDel proves the command capture path finds the quoted
// media and .delcmd removes exactly that mapping.
func TestSetCmdQuotedMediaThenDel(t *testing.T) {
	h := newCustomHarness(t)
	digest := make([]byte, 32)
	digest[0] = 0x7f
	if result := h.dispatch(quotedEnv("setcmd", "menu", imgLeaf(digest))); result != dispatch.ResultOK {
		t.Fatalf("setcmd result = %v", result)
	}
	if result := h.dispatch(quotedEnv("delcmd", "", imgLeaf(digest))); result != dispatch.ResultOK {
		t.Fatalf("delcmd result = %v", result)
	}
	var n int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM custom_media_cmds`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatalf("delcmd left %d rows", n)
	}
}

// ── runtime lookup accuracy ────────────────────────────────────────────────

// TestRuntimeHashIgnoresQuoteOnUnrelatedCommand proves a quote on an unrelated
// command never becomes a mapped action (only CURRENT attached media counts).
func TestRuntimeHashIgnoresQuoteOnUnrelatedCommand(t *testing.T) {
	h := newCustomHarness(t)
	digest := make([]byte, 32)
	digest[0] = 0x11
	if result := h.dispatch(quotedEnv("setcmd", "menu", imgLeaf(digest))); result != dispatch.ResultOK {
		t.Fatalf("setcmd result = %v", result)
	}
	// .about quoting the mapped image: the current frame carries no media.
	env := textEnv("about", "", ".about")
	env.Quoted = &ingest.QuotedMessage{StanzaID: "q9", RawQuoted: imgLeaf(digest)}
	if hash, ok := EnvelopeCustomMediaHash(env); ok {
		t.Fatalf("quoted hash leaked into runtime lookup: %x", hash)
	}
	hit, err := TryCustom(context.Background(), h.db, env)
	if err != nil || hit.Kind != CustomNone {
		t.Fatalf("hit = %+v err = %v, want none", hit, err)
	}
}

// TestRuntimeHashRefusesViewOnceAndEphemeral proves view-once/ephemeral frames
// never produce a mapping hit even when the leaf hash matches a stored mapping.
func TestRuntimeHashRefusesViewOnceAndEphemeral(t *testing.T) {
	h := newCustomHarness(t)
	digest := make([]byte, 32)
	digest[0] = 0x22
	if result := h.dispatch(quotedEnv("setcmd", "menu", imgLeaf(digest))); result != dispatch.ResultOK {
		t.Fatalf("setcmd result = %v", result)
	}
	for _, env := range []ingest.Envelope{
		{ChatJID: "chatA@g.us", Raw: imgLeaf(digest), IsViewOnce: true},
		{ChatJID: "chatA@g.us", Raw: imgLeaf(digest), EphemeralExpiration: 86400},
	} {
		if hash, ok := EnvelopeCustomMediaHash(env); ok {
			t.Fatalf("privacy frame produced a hash: %x", hash)
		}
		if hit, _ := TryCustom(context.Background(), h.db, env); hit.Kind != CustomNone {
			t.Fatalf("privacy frame hit = %+v", hit)
		}
	}
}

// TestRuntimeNoMediaMappingFallsThroughToTextResponse proves an unmapped media
// frame still resolves its caption as a stored text response.
func TestRuntimeNoMediaMappingFallsThroughToTextResponse(t *testing.T) {
	h := newCustomHarness(t)
	ctx := context.Background()
	if _, err := h.db.PutCustomResponse(ctx, "chatA@g.us", "halo", "text", mustMarshal(t, textLeaf("hai"))); err != nil {
		t.Fatalf("seed: %v", err)
	}
	// Unmapped media with the caption "halo".
	env := ingest.Envelope{
		ChatJID: "chatA@g.us",
		RawText: "halo",
		Raw:     imgLeaf(make([]byte, 32)),
	}
	hit, err := TryCustom(ctx, h.db, env)
	if err != nil || hit.Kind != CustomResponse || hit.Reply.GetConversation() != "hai" {
		t.Fatalf("hit = %+v err = %v, want text response fallthrough", hit, err)
	}
}

// TestTryCustomTextResponseSameChatOnly proves the runtime seam returns a
// response proto for the same chat and nothing for another.
func TestTryCustomTextResponseSameChatOnly(t *testing.T) {
	h := newCustomHarness(t)
	ctx := context.Background()
	if _, err := h.db.PutCustomResponse(ctx, "chatA@g.us", "halo", "text", mustMarshal(t, textLeaf("hai"))); err != nil {
		t.Fatalf("seed: %v", err)
	}
	hit, err := TryCustom(ctx, h.db, ingest.Envelope{ChatJID: "chatA@g.us", RawText: "HALO"})
	if err != nil || hit.Kind != CustomResponse || hit.Reply.GetConversation() != "hai" {
		t.Fatalf("hit = %+v err = %v", hit, err)
	}
	if other, _ := TryCustom(ctx, h.db, ingest.Envelope{ChatJID: "chatB@g.us", RawText: "halo"}); other.Kind != CustomNone {
		t.Fatalf("response leaked: %+v", other)
	}
}

// TestCustomHandlersTolerateNilReply proves a nil reply surface does not panic.
func TestCustomHandlersTolerateNilReply(t *testing.T) {
	h := newCustomHarness(t)
	for _, cmd := range []string{"setrespon", "delrespon", "listrespon", "setcmd", "delcmd"} {
		route, ok := h.router.Lookup(cmd)
		if !ok {
			t.Fatalf("%q not registered", cmd)
		}
		cc := &dispatch.CommandContext{
			Envelope: ingest.Envelope{ChatJID: "chatA@g.us", SenderJID: ownerJID, Command: cmd},
			Timer:    observability.StartTiming(cmd, observability.ChatDM),
			IsOwner:  true,
			Reply:    nil,
		}
		_ = route.Spec.Handler(context.Background(), cc) // must not panic
	}
}

// TestRegisterCustomRefusesNilStore proves a missing store fails loudly.
func TestRegisterCustomRefusesNilStore(t *testing.T) {
	if err := RegisterCustomCommands(dispatch.NewRegistry(), &Deps{}); err == nil {
		t.Fatalf("nil store must fail registration")
	}
}

func mustMarshal(t *testing.T, msg *waE2E.Message) []byte {
	t.Helper()
	b, err := proto.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}
