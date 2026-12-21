package commands

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

const (
	memoryOwner   = "6281111111111@s.whatsapp.net"
	memoryForeign = "6282222222222@s.whatsapp.net"
	memoryGroup   = "120363000000000066@g.us"
)

type memoryHarness struct {
	t      *testing.T
	db     *store.DB
	router *dispatch.Router
	deps   *Deps
	msgr   *captureMessenger
}

func newMemoryHarness(t *testing.T) *memoryHarness {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: t.TempDir() + "/memory.sqlite"})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	deps := &Deps{DB: db, Credits: credits.NewService(db)}
	reg := dispatch.NewRegistry()
	if err := RegisterMemoryCommands(reg, deps); err != nil {
		t.Fatalf("register memory: %v", err)
	}
	router := reg.Freeze()
	deps.Router = router
	return &memoryHarness{t: t, db: db, router: router, deps: deps, msgr: &captureMessenger{}}
}

func memoryEnv(args string) ingest.Envelope {
	return ingest.Envelope{
		MessageID: "mem-" + args, ChatJID: memoryOwner, SenderJID: memoryOwner,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: "memory", RawArgs: args, Args: strings.Fields(args),
	}
}

func (h *memoryHarness) call(env ingest.Envelope) error {
	h.t.Helper()
	route, ok := h.router.Lookup(env.Command)
	if !ok {
		h.t.Fatalf("command %q not registered", env.Command)
	}
	cc := &dispatch.CommandContext{Envelope: env, Reply: h.msgr}
	return route.Spec.Handler(context.Background(), cc)
}

func (h *memoryHarness) callCtx(ctx context.Context, env ingest.Envelope) error {
	h.t.Helper()
	route, _ := h.router.Lookup(env.Command)
	cc := &dispatch.CommandContext{Envelope: env, Reply: h.msgr}
	return route.Spec.Handler(ctx, cc)
}

// TestMemoryForgetResultsForgetsOnlyTheCallersOwnReferences: the explicit
// scoped forget for W4 removes this DM's own result refs, never a foreign
// requester's row, and a no-op forget is a usage outcome.
func TestMemoryForgetResultsForgetsOnlyTheCallersOwnReferences(t *testing.T) {
	h := newMemoryHarness(t)
	ctx := context.Background()
	seed := func(requester, messageID string) {
		if err := h.db.AppendResultRef(ctx, store.ResultRef{
			ChatJID: memoryOwner, RequesterJID: requester, MessageID: messageID,
			Command: "gis", Kind: "image", ItemOrdinal: 1, Summary: "kucing",
		}); err != nil {
			t.Fatalf("seed ref: %v", err)
		}
	}
	seed(memoryOwner, "mine")
	seed(memoryForeign, "foreign")

	if err := h.call(memoryEnv("forget-results")); err != nil {
		t.Fatalf("forget-results: %v", err)
	}
	if rows, _ := h.db.ResultRefsForMessage(ctx, memoryOwner, memoryOwner, "mine"); len(rows) != 0 {
		t.Fatalf("own refs survived forget: %v", rows)
	}
	if rows, _ := h.db.ResultRefsForMessage(ctx, memoryOwner, memoryForeign, "foreign"); len(rows) != 1 {
		t.Fatal("scoped forget removed another requester's refs")
	}
	if len(h.msgr.replies) != 1 || !strings.Contains(h.msgr.replies[0], "1 referensi hasil") {
		t.Fatalf("forget reply = %v", h.msgr.replies)
	}

	err := h.call(memoryEnv("forget-results"))
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("empty forget = %v, want UsageError", err)
	}
}

// TestMemoryForgetResultsGroupSelfOnly: a group member can forget their OWN
// result refs in the current group without touching another requester's rows,
// and a group room still cannot read or clear personal facts.
func TestMemoryForgetResultsGroupSelfOnly(t *testing.T) {
	h := newMemoryHarness(t)
	ctx := context.Background()
	seed := func(requester, messageID string) {
		if err := h.db.AppendResultRef(ctx, store.ResultRef{
			ChatJID: memoryGroup, RequesterJID: requester, MessageID: messageID,
			Command: "gis", Kind: "image", ItemOrdinal: 1, Summary: "kucing",
		}); err != nil {
			t.Fatalf("seed ref: %v", err)
		}
	}
	seed(memoryOwner, "mine")
	seed(memoryForeign, "foreign")
	if _, err := h.db.UpsertUserFacts(ctx, memoryOwner, memoryOwner,
		[]store.UserFact{{Key: "nama", Value: "Budi"}}); err != nil {
		t.Fatalf("seed facts: %v", err)
	}

	group := memoryEnv("forget-results")
	group.ChatJID, group.SenderJID, group.IsGroup = memoryGroup, memoryOwner, true
	if err := h.call(group); err != nil {
		t.Fatalf("group forget-results: %v", err)
	}
	if rows, _ := h.db.ResultRefsForMessage(ctx, memoryGroup, memoryOwner, "mine"); len(rows) != 0 {
		t.Fatalf("own group refs survived: %v", rows)
	}
	if rows, _ := h.db.ResultRefsForMessage(ctx, memoryGroup, memoryForeign, "foreign"); len(rows) != 1 {
		t.Fatal("group forget-results removed another requester's refs")
	}

	h.msgr.replies = nil
	bad := memoryEnv("")
	bad.ChatJID, bad.SenderJID, bad.IsGroup = memoryGroup, memoryOwner, true
	if err := h.call(bad); !asUsage(err) {
		t.Fatalf("group fact read err = %v, want UsageError", err)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("group fact read replied: %v", h.msgr.replies)
	}
	if facts := h.facts(t, memoryOwner, memoryOwner); len(facts) != 1 {
		t.Fatal("group access mutated facts")
	}
}

// TestMemoryGroupPathThroughFullDispatcher: the group route is NOT guard
// rejected (so a caller can forget their OWN refs), yet a group fact read is
// denied by the handler and mutates nothing.
func TestMemoryGroupPathThroughFullDispatcher(t *testing.T) {
	h := newMemoryHarness(t)
	ctx := context.Background()
	seed := func(requester, messageID string) {
		if err := h.db.AppendResultRef(ctx, store.ResultRef{
			ChatJID: memoryGroup, RequesterJID: requester, MessageID: messageID,
			Command: "gis", Kind: "image", ItemOrdinal: 1, Summary: "kucing",
		}); err != nil {
			t.Fatalf("seed ref: %v", err)
		}
	}
	seed(memoryOwner, "mine")
	seed(memoryForeign, "foreign")
	if _, err := h.db.UpsertUserFacts(ctx, memoryOwner, memoryOwner,
		[]store.UserFact{{Key: "nama", Value: "Budi"}}); err != nil {
		t.Fatalf("seed facts: %v", err)
	}

	d := &dispatch.Dispatcher{
		Router: h.router, Credits: h.deps.Credits, DB: h.db,
		Deduper: ingest.NewDeduper(0, 0, 0), Reply: h.msgr,
		Logger: slog.New(slog.DiscardHandler),
	}
	groupEnv := func(id, args string) ingest.Envelope {
		return ingest.Envelope{
			MessageID: id, ChatJID: memoryGroup, SenderJID: memoryOwner, IsGroup: true,
			Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: ".",
			Command: "memory", RawArgs: args, Args: strings.Fields(args),
		}
	}

	if got := d.Dispatch(ctx, groupEnv("mem-g-facts", ""), time.Now()); got != dispatch.ResultOK {
		t.Fatalf("group fact dispatch = %v, want ResultOK (handler denial, not guard rejection)", got)
	}
	if facts := h.facts(t, memoryOwner, memoryOwner); len(facts) != 1 {
		t.Fatal("group fact dispatch mutated facts")
	}
	// The deny must be free and leak nothing: memory is a zero-cost command, so a
	// handler UsageError never charges and no fact value reaches the reply.
	if got := credits.CommandCost("memory").Cost; got != 0 {
		t.Fatalf("memory route cost = %d, want 0 (deny must not charge)", got)
	}
	for _, r := range h.msgr.replies {
		if strings.Contains(r, "Budi") {
			t.Fatalf("group deny leaked a fact value: %q", r)
		}
	}

	if got := d.Dispatch(ctx, groupEnv("mem-g-forget", "forget-results"), time.Now()); got != dispatch.ResultOK {
		t.Fatalf("group forget dispatch = %v, want ResultOK", got)
	}
	if rows, _ := h.db.ResultRefsForMessage(ctx, memoryGroup, memoryOwner, "mine"); len(rows) != 0 {
		t.Fatalf("own group refs survived: %v", rows)
	}
	if rows, _ := h.db.ResultRefsForMessage(ctx, memoryGroup, memoryForeign, "foreign"); len(rows) != 1 {
		t.Fatal("dispatcher forget removed another requester's refs")
	}
}

func (h *memoryHarness) seed(t *testing.T, chat, owner string, facts ...store.UserFact) {
	t.Helper()
	if _, err := h.db.UpsertUserFacts(context.Background(), chat, owner, facts); err != nil {
		t.Fatalf("seed facts: %v", err)
	}
}

func (h *memoryHarness) facts(t *testing.T, chat, owner string) []store.UserFact {
	t.Helper()
	facts, err := h.db.ListUserFacts(context.Background(), chat, owner)
	if err != nil {
		t.Fatalf("list facts: %v", err)
	}
	return facts
}

func TestAIParityMemoryControlRouteAndScope(t *testing.T) {
	h := newMemoryHarness(t)
	route, ok := h.router.Lookup("memory")
	if !ok {
		t.Fatal("memory route missing")
	}
	// The route itself is reachable in a group so the caller can forget their
	// OWN result refs; facts stay DM-only inside the handler.
	if route.Spec.PrivateOnly || len(route.Spec.Aliases) != 0 {
		t.Fatalf("memory spec = %+v", route.Spec)
	}
	h.seed(t, memoryOwner, memoryOwner, store.UserFact{Key: "nama", Value: "Budi"})

	group := memoryEnv("")
	group.ChatJID, group.SenderJID, group.IsGroup = memoryGroup, memoryOwner, true
	// Group fact access is denied by the handler: the same route stays reachable
	// in a group only for the caller's own `.memory forget-results` (covered in
	// TestMemoryForgetResultsGroupSelfOnly).
	if err := h.call(group); !asUsage(err) {
		t.Fatalf("handler group err = %v, want UsageError", err)
	}
	foreign := memoryEnv("")
	foreign.ChatJID = memoryForeign
	if err := h.call(foreign); !asUsage(err) {
		t.Fatalf("foreign DM scope err = %v, want UsageError", err)
	}
	if err := h.call(memoryEnv("bogus")); !asUsage(err) {
		t.Fatalf("unknown args err = %v, want UsageError", err)
	}

	bare := &Deps{}
	cc := &dispatch.CommandContext{Envelope: memoryEnv(""), Reply: h.msgr}
	if err := bare.memoryCmd()(context.Background(), cc); !asUsage(err) {
		t.Fatalf("unconfigured store err = %v, want UsageError", err)
	}
	if len(h.facts(t, memoryOwner, memoryOwner)) != 1 {
		t.Fatal("denied/read-only paths mutated facts")
	}
}

func TestAIParityMemoryControlInspect(t *testing.T) {
	h := newMemoryHarness(t)
	h.seed(t, memoryOwner, memoryOwner,
		store.UserFact{Key: "nama", Value: "Budi"},
		store.UserFact{Key: "hobi", Value: "baca"},
	)
	h.seed(t, memoryForeign, memoryForeign, store.UserFact{Key: "rahasia", Value: "jangan-tampil"})

	// Legacy rows the store would reject today must not render verbatim.
	if err := h.db.WriteTx(context.Background(), func(tx *sql.Tx) error {
		now := time.Now().UnixMilli()
		for _, row := range [][2]string{
			{"password", "hunter2-legacy"},
			{"kontak", "081234567890"},
			{"bad\nkey", "nilai[prompt]"},
		} {
			if _, err := tx.Exec(`INSERT INTO user_facts (chat_jid, owner_jid, fact_key, fact_value, updated_at)
				VALUES (?,?,?,?,?)`, memoryOwner, memoryOwner, row[0], row[1], now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("legacy rows: %v", err)
	}

	if err := h.call(memoryEnv("")); err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if len(h.msgr.replies) != 1 {
		t.Fatalf("replies = %v", h.msgr.replies)
	}
	out := h.msgr.replies[0]
	for _, want := range []string{"fakta pribadi", "- hobi: baca", "- nama: Budi", "memory forget-all confirm"} {
		if !strings.Contains(out, want) {
			t.Fatalf("inspect missing %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "- hobi:") > strings.Index(out, "- nama:") {
		t.Fatalf("keys not sorted:\n%s", out)
	}
	for _, leak := range []string{"jangan-tampil", "hunter2-legacy", "081234567890", "nilai[prompt]", "bad\nkey"} {
		if strings.Contains(out, leak) {
			t.Fatalf("inspect leaked %q:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "password: (gua ga tampilin demi keamanan)") || !strings.Contains(out, "kontak: (gua ga tampilin demi keamanan)") {
		t.Fatalf("sensitive legacy values not masked:\n%s", out)
	}
	if len(h.facts(t, memoryOwner, memoryOwner)) != 5 {
		t.Fatal("inspect mutated facts")
	}
}

func TestAIParityMemoryControlForget(t *testing.T) {
	h := newMemoryHarness(t)
	h.seed(t, memoryOwner, memoryOwner,
		store.UserFact{Key: "nama", Value: "Budi"},
		store.UserFact{Key: "hobi", Value: "baca"},
	)
	if err := h.call(memoryEnv("forget NAMA")); err != nil {
		t.Fatalf("forget: %v", err)
	}
	if !strings.Contains(h.msgr.replies[0], "fakta `nama` udah gua hapus") {
		t.Fatalf("forget reply = %q", h.msgr.replies[0])
	}
	if facts := h.facts(t, memoryOwner, memoryOwner); len(facts) != 1 || facts[0].Key != "hobi" {
		t.Fatalf("after forget = %+v", facts)
	}

	h.msgr.replies = nil
	if err := h.call(memoryEnv("forget tidakada")); !asUsage(err) {
		t.Fatalf("missing forget err = %v, want UsageError", err)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("missing forget replied itself: %v", h.msgr.replies)
	}
	if len(h.facts(t, memoryOwner, memoryOwner)) != 1 {
		t.Fatal("missing key mutated facts")
	}

	h.msgr.replies = nil
	if err := h.call(memoryEnv("forget-all")); !asUsage(err) {
		t.Fatalf("forget-all without confirm err = %v", err)
	}
	if err := h.call(memoryEnv("forget-all yes")); !asUsage(err) {
		t.Fatalf("forget-all wrong confirm err = %v", err)
	}
	if len(h.facts(t, memoryOwner, memoryOwner)) != 1 {
		t.Fatal("unconfirmed forget-all mutated facts")
	}

	// Profile/action rows must survive a fact clear (no history cascade).
	if _, err := h.db.GetOrCreateProfile(context.Background(), memoryOwner, "Budi"); err != nil {
		t.Fatal(err)
	}
	if err := h.db.AppendBotAction(context.Background(), store.BotAction{
		ChatJID: memoryOwner, MessageID: "act-1", RequesterJID: memoryOwner, Command: "menu", Kind: "text",
	}); err != nil {
		t.Fatal(err)
	}
	h.msgr.replies = nil
	if err := h.call(memoryEnv("forget-all confirm")); err != nil {
		t.Fatalf("forget-all: %v", err)
	}
	if !strings.Contains(h.msgr.replies[0], "1 fakta dihapus") {
		t.Fatalf("forget-all reply = %q", h.msgr.replies[0])
	}
	if len(h.facts(t, memoryOwner, memoryOwner)) != 0 {
		t.Fatal("forget-all left facts")
	}
	if _, err := h.db.GetProfile(context.Background(), memoryOwner); err != nil {
		t.Fatalf("profile lost: %v", err)
	}
	if actions, err := h.db.ListBotActions(context.Background(), memoryOwner, memoryOwner); err != nil || len(actions) != 1 {
		t.Fatalf("actions lost: %v %+v", err, actions)
	}

	h.msgr.replies = nil
	if err := h.call(memoryEnv("forget-all confirm")); !asUsage(err) {
		t.Fatalf("empty forget-all err = %v, want UsageError", err)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("empty forget-all replied itself: %v", h.msgr.replies)
	}
}

func TestAIParityMemoryControlCancelAndErrors(t *testing.T) {
	h := newMemoryHarness(t)
	h.seed(t, memoryOwner, memoryOwner, store.UserFact{Key: "nama", Value: "Budi"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.callCtx(ctx, memoryEnv("forget nama")); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel err = %v", err)
	}
	if len(h.facts(t, memoryOwner, memoryOwner)) != 1 {
		t.Fatal("canceled forget mutated facts")
	}

	db, err := store.Open(context.Background(), store.Options{AppDataPath: t.TempDir() + "/closed.sqlite"})
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	broken := &Deps{DB: db}
	cc := &dispatch.CommandContext{Envelope: memoryEnv(""), Reply: h.msgr}
	if err := broken.memoryCmd()(context.Background(), cc); err == nil {
		t.Fatal("closed store read reported success")
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("closed store replied: %v", h.msgr.replies)
	}
}

func TestAIParityMemoryControlEffectBeforeReplyFailure(t *testing.T) {
	h := newMemoryHarness(t)
	h.seed(t, memoryOwner, memoryOwner, store.UserFact{Key: "nama", Value: "Budi"})
	if _, err := h.db.GetOrCreateProfile(context.Background(), memoryOwner, "Budi"); err != nil {
		t.Fatal(err)
	}
	if err := h.db.AddCredits(context.Background(), memoryOwner, 10); err != nil {
		t.Fatal(err)
	}
	d := &dispatch.Dispatcher{
		Router:  h.router,
		Credits: h.deps.Credits,
		DB:      h.db,
		Deduper: ingest.NewDeduper(0, 0, 0),
		Reply:   failingDetailsReply{captureMessenger: h.msgr},
	}
	env := memoryEnv("forget nama")
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultFailed {
		t.Fatalf("reply failure = %v, want failed", got)
	}
	if len(h.facts(t, memoryOwner, memoryOwner)) != 0 {
		t.Fatal("confirmed delete did not persist")
	}
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
}
