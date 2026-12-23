package commands

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// gameHarness is the game family's own minimal harness: builtins + games on
// a frozen router (same shape as commands_test's harness, isolated so the
// builtin suites keep their exact command counts).
type gameHarness struct {
	deps   *Deps
	router *dispatch.Router
	msgr   *captureMessenger
}

func newGameHarness(t *testing.T) *gameHarness {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "app-data.sqlite")})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	cfgPath := filepath.Join(dir, "config.json")
	fc := &config.FileConfig{BotName: "TestBot"}
	if err := config.SaveFileAtomic(cfgPath, fc); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	loaded, _, err := config.LoadFileWithRecovery(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	mgr := config.NewManager(cfgPath, loaded)
	deps := &Deps{
		Credits:   credits.NewService(db),
		DB:        db,
		Config:    mgr,
		StartedAt: time.Now().Add(-90 * time.Minute),
	}
	reg := dispatch.NewRegistry()
	if err := Register(reg, deps); err != nil {
		t.Fatalf("register builtins: %v", err)
	}
	if err := registerGameCommands(reg, deps); err != nil {
		t.Fatalf("register games: %v", err)
	}
	h := &gameHarness{deps: deps, msgr: &captureMessenger{}}
	h.router = reg.Freeze()
	deps.Router = h.router
	return h
}

func (h *gameHarness) run(t *testing.T, msgID, sender, cmd string, args ...string) *dispatch.UsageError {
	t.Helper()
	env := ingest.Envelope{
		MessageID: msgID, ChatJID: userJID, SenderJID: sender,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: cmd, RawArgs: strings.Join(args, " "), Args: args,
	}
	route, ok := h.router.Lookup(env.Command)
	if !ok {
		t.Fatalf("command %q not registered", cmd)
	}
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming(env.Command, observability.ChatDM),
		IsOwner:  strings.HasPrefix(sender, "628999"),
		Reply:    h.msgr,
	}
	err := route.Spec.Handler(context.Background(), cc)
	// Mirror the dispatcher: a usage outcome refunds in full and sends one hint.
	if usage, ok := err.(*dispatch.UsageError); ok {
		if usage.Message != "" {
			if rerr := h.msgr.ReplyText(context.Background(), env.ChatJID, env.MessageID, env.SenderJID, usage.Message); rerr != nil {
				t.Fatalf("usage reply %s: %v", cmd, rerr)
			}
		}
		return usage
	}
	if err != nil {
		t.Fatalf("handler %s: %v", cmd, err)
	}
	return nil
}

type captureRichSender struct {
	sent []*waE2E.Message
	jids []string
	err  error
}

func (c *captureRichSender) SendRichHTML(_ context.Context, chatJID string, msg *waE2E.Message) error {
	if c.err != nil {
		return c.err
	}
	c.sent = append(c.sent, msg)
	c.jids = append(c.jids, chatJID)
	return nil
}

func (h *gameHarness) reply(t *testing.T, msgID, sender, cmd string, args ...string) string {
	t.Helper()
	_ = h.run(t, msgID, sender, cmd, args...)
	if len(h.msgr.replies) == 0 {
		t.Fatalf("command %q produced no reply", cmd)
	}
	return h.msgr.replies[len(h.msgr.replies)-1]
}

func TestGameRegistration(t *testing.T) {
	h := newGameHarness(t)
	for _, name := range []string{"game", "games"} {
		if _, ok := h.router.Lookup(name); !ok {
			t.Fatalf("command %q not registered", name)
		}
	}
}

func TestGameHelpIsDefaultReply(t *testing.T) {
	h := newGameHarness(t)
	for _, args := range [][]string{nil, {"list"}, {"menu"}} {
		got := h.reply(t, "g1", userJID, "game", args...)
		if !strings.Contains(got, "*Pilihan Game*") {
			t.Fatalf("game %v reply = %q, want help text", args, got)
		}
		for _, g := range []string{"tetris", "2048", "ular", "tictactoe", "catur", "mario"} {
			if !strings.Contains(got, "`.game "+g+"`") {
				t.Fatalf("help missing catalog entry %s:\n%s", g, got)
			}
		}
	}
}

func TestGameUnknownNameSaysSo(t *testing.T) {
	h := newGameHarness(t)
	got := h.reply(t, "g2", userJID, "game", "pong")
	if !strings.Contains(got, "ga kenal game") || !strings.Contains(got, "pong") {
		t.Fatalf("unknown-game reply = %q", got)
	}
}

func TestGameUnknownNameTruncatedTo30(t *testing.T) {
	h := newGameHarness(t)
	long := strings.Repeat("x", 50)
	got := h.reply(t, "g3", userJID, "game", long)
	if !strings.Contains(got, strings.Repeat("x", 30)) || strings.Contains(got, strings.Repeat("x", 31)) {
		t.Fatalf("unknown name not truncated to 30 chars in reply:\n%s", got)
	}
}

func TestGameWithoutRendererIsUsageOutcome(t *testing.T) {
	h := newGameHarness(t)
	usage := h.run(t, "g4", userJID, "game", "tetris")
	if usage == nil {
		t.Fatal("game without renderer must be a usage outcome (refund), not a success")
	}
	if len(h.msgr.replies) != 1 || !strings.Contains(h.msgr.replies[0], "*Pilihan Game*") {
		t.Fatalf("usage hint count=%d, want exactly one help text", len(h.msgr.replies))
	}
}

func TestGameSendsRichHTMLWithTitle(t *testing.T) {
	h := newGameHarness(t)
	sender := &captureRichSender{}
	h.deps.GameRenderer = sender
	if usage := h.run(t, "g5", userJID, "game", "ttt"); usage != nil {
		t.Fatalf("wired game returned a usage outcome: %v", usage)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("expected exactly one rich-HTML send, got %d", len(sender.sent))
	}
	if sender.jids[0] != userJID {
		t.Fatalf("sent to %q, want %q", sender.jids[0], userJID)
	}
	msg := sender.sent[0]
	// Title rides the bot disclaimer + the fallback text submessage.
	if got := msg.GetMessageContextInfo().GetBotMetadata().GetMessageDisclaimerText(); got != "Tic Tac Toe" {
		t.Fatalf("disclaimer title = %q", got)
	}
	rrm := msg.GetBotForwardedMessage().GetMessage().GetRichResponseMessage()
	if got := rrm.GetSubmessages()[0].GetMessageText(); got != "Tic Tac Toe" {
		t.Fatalf("fallback text = %q", got)
	}
	// The HTML payload rides the unified response; each game's asset starts
	// with the doctype.
	if ur := rrm.GetUnifiedResponse(); ur == nil || len(ur.GetData()) == 0 {
		t.Fatal("unifiedResponse missing")
	}
}

func TestGameAliasLookupEachGame(t *testing.T) {
	h := newGameHarness(t)
	for alias, title := range map[string]string{
		"ttt": "Tic Tac Toe", "snake": "Ular", "chess": "Catur",
		"run": "Mario Run", "platformer": "Mario Run", "2048": "2048", "tetris": "Tetris",
	} {
		sender := &captureRichSender{}
		h.deps.GameRenderer = sender
		if usage := h.run(t, "alias-"+alias, userJID, "game", alias); usage != nil {
			t.Fatalf("wired game alias %s returned a usage outcome: %v", alias, usage)
		}
		if len(sender.sent) != 1 {
			t.Fatalf("alias %s did not send", alias)
		}
		if got := sender.sent[0].GetMessageContextInfo().GetBotMetadata().GetMessageDisclaimerText(); got != title {
			t.Fatalf("alias %s title = %q, want %q", alias, got, title)
		}
	}
}
