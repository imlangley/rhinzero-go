package commands

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// optionSampleValue picks one real accepted value per live option so every
// setting family is exercised on both its picker and its value-applied leaf.
func optionSampleValue(key string) string {
	switch key {
	case "batch":
		return "carousel"
	case "public":
		return "onlygc"
	case "call":
		return "block"
	case "reactsw":
		return "on ❤️"
	case "max_tool_rounds":
		return "8"
	case "compaction_token_threshold":
		return "64000"
	case "max_history_tokens":
		return "64000"
	case "recent_messages_after_compact":
		return "25"
	default:
		return "on"
	}
}

// setViewEnvs enumerates every real .set view family dynamically: the hub, each
// live option's picker and value leaf, every hub category, the special pickers
// (menu/prefix/ephemeral/chid) and the v1 alias spellings.
func setViewEnvs() []ingest.Envelope {
	envs := []ingest.Envelope{uxEnvelope("set")}
	for _, option := range liveSettingOptions {
		envs = append(envs,
			uxEnvelope("set", option.key),
			uxEnvelope("set", option.key, optionSampleValue(option.key)),
		)
	}
	for _, cat := range setHubCategories {
		envs = append(envs, uxEnvelope("set", cat.id))
	}
	return append(envs,
		uxEnvelope("set", "menu"), uxEnvelope("set", "menu", "default"),
		uxEnvelope("set", "prefix"), uxEnvelope("set", "prefix", "."),
		uxEnvelope("set", "ephemeral"), uxEnvelope("set", "ephemeral", "on"),
		uxEnvelope("set", "chid"), uxEnvelope("set", "chid", "reset"),
		uxEnvelope("set", "mode", "onlygc"), uxEnvelope("set", "autoreactsw", "off"),
		uxEnvelope("set", "on-partresponse"), uxEnvelope("set", "off-partresponse"),
	)
}

func envName(env ingest.Envelope) string {
	name := env.Command
	for _, arg := range env.Args {
		name += " " + arg
	}
	return name
}

// TestSetViewsDeliverExactlyOneMessage is the whole-route inventory for .set:
// every picker/value/status leaf sends one interactive or one text message,
// never text-first followed by the same card as interactive.
func TestSetViewsDeliverExactlyOneMessage(t *testing.T) {
	for _, env := range setViewEnvs() {
		t.Run(envName(env), func(t *testing.T) {
			h := newHarness(t)
			var sent []*waE2E.Message
			h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
				sent = append(sent, msg)
				return nil
			})
			if err := invokeUX(t, h, env, true); err != nil {
				t.Fatal(err)
			}
			if total := len(sent) + len(h.msgr.replies); total != 1 {
				t.Fatalf("outbound messages = %d (interactive=%d text=%d), want 1", total, len(sent), len(h.msgr.replies))
			}
		})
	}
}

// TestSetPickerFallbackAndAmbiguousSend pins the delivery contract per picker
// family: no sender => exactly one text card; ambiguous send error => cause
// returned with no second delivery; definitive server reject => one text card.
func TestSetPickerFallbackAndAmbiguousSend(t *testing.T) {
	for _, env := range setViewEnvs() {
		if !pickerView(env) {
			continue
		}
		t.Run(envName(env), func(t *testing.T) {
			h := newHarness(t) // nil InteractiveSender => text fallback
			if err := invokeUX(t, h, env, true); err != nil {
				t.Fatal(err)
			}
			if len(h.msgr.replies) != 1 {
				t.Fatalf("text fallbacks = %d, want 1", len(h.msgr.replies))
			}

			h2 := newHarness(t)
			var attempts int
			h2.deps.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
				attempts++
				return context.DeadlineExceeded
			})
			if err := invokeUX(t, h2, env, true); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("ambiguous send error = %v, want deadline", err)
			}
			if attempts != 1 || len(h2.msgr.replies) != 0 {
				t.Fatalf("ambiguous send replayed: attempts=%d text=%v", attempts, h2.msgr.replies)
			}

			// A definitive server rejection is the one safe fallback: the
			// interactive stanza was not delivered, so exactly one text card goes out.
			h3 := newHarness(t)
			h3.deps.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
				return fmt.Errorf("wa adapter: send interactive: %w 479", whatsmeow.ErrServerReturnedError)
			})
			if err := invokeUX(t, h3, env, true); err != nil {
				t.Fatal(err)
			}
			if len(h3.msgr.replies) != 1 {
				t.Fatalf("definitive-reject text fallbacks = %d, want 1", len(h3.msgr.replies))
			}
		})
	}
}

// pickerView reports whether the envelope opens a view that actually builds an
// interactive payload: the hub, categories with active rows, option pickers
// (compound call/reactsw/public stay text-only), and the menu/prefix/ephemeral
// pickers. Value leaves, chid status and empty categories never do.
func pickerView(env ingest.Envelope) bool {
	if len(env.Args) == 0 {
		return env.Command == "set"
	}
	if len(env.Args) != 1 {
		return false
	}
	switch env.Args[0] {
	case "core", "tampilan", "otomasi", "perilaku", "media", "ai",
		"autotyping", "autoreadpc", "autoreadgc", "autoreadsw", "linkpreview",
		"ai_private", "partresponse", "batch", "menu", "prefix", "ephemeral",
		"max_tool_rounds", "compaction_token_threshold", "max_history_tokens", "recent_messages_after_compact":
		return true
	}
	return false
}

// TestSetHubDispatcherSendsOneInteractive pins the dispatcher-level outcome: a
// successful owner .set view is ResultOK with exactly one interactive stanza and
// no extra generic failure text after it.
func TestSetHubDispatcherSendsOneInteractive(t *testing.T) {
	h := newHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	d := &dispatch.Dispatcher{
		Router: h.router, Credits: h.deps.Credits, DB: h.db,
		Deduper: ingest.NewDeduper(0, 0, 0), Reply: h.msgr,
		Owner:         func(string, string) bool { return true },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	env := uxEnvelope("set")
	env.MessageID = "set-hub-once"
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("owner .set hub dispatch = %v, want ResultOK", got)
	}
	if len(sent) != 1 || len(h.msgr.replies) != 0 {
		t.Fatalf("hub delivery interactive=%d text=%d, want 1 interactive and no failure feedback", len(sent), len(h.msgr.replies))
	}
}
