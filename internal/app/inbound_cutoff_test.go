package app

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

// TestInboundCutoffDropsReplayedMessages covers the preserved-session replay
// guard: events strictly before WA_PROCESS_AFTER_MS never reach normalize,
// dedupe or the dispatcher, while the boundary and later events still do.
func TestInboundCutoffDropsReplayedMessages(t *testing.T) {
	a, replies := e2eApp(t)
	var logs bytes.Buffer
	a.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	chat := "6282223334444@s.whatsapp.net"
	sender := "6281111111111@s.whatsapp.net"
	cutoff := time.Unix(1700000000, 0).UnixMilli()
	a.Env.ProcessAfterMS = cutoff

	old := dmEvent("OLD1", chat, sender, ".menu")
	old.Info.Timestamp = time.Unix(1700000000, 0).Add(-time.Millisecond)
	if got := a.HandleInboundMessage(context.Background(), old); got != dispatch.ResultOK {
		t.Fatalf("old event = %v, want ResultOK", got)
	}
	if len(replies.texts) != 0 {
		t.Fatalf("old event replied: %q", replies.texts)
	}
	out := logs.String()
	if !strings.Contains(out, "inbound_older_than_cutoff") {
		t.Fatalf("drop not logged: %q", out)
	}
	for _, pii := range []string{"6282223334444", "6281111111111", ".menu", "OLD1"} {
		if strings.Contains(out, pii) {
			t.Fatalf("cutoff log leaked %q: %q", pii, out)
		}
	}

	// Equal to the cutoff is accepted; only strictly older is dropped.
	equal := dmEvent("EQ1", chat, sender, ".menu")
	if got := a.HandleInboundMessage(context.Background(), equal); got != dispatch.ResultOK {
		t.Fatalf("equal event = %v, want ResultOK", got)
	}
	if len(replies.texts) == 0 {
		t.Fatal("event at cutoff was dropped")
	}

	after := dmEvent("AFTER1", chat, sender, ".about")
	after.Info.Timestamp = time.Unix(1700000000, 0).Add(time.Minute)
	if got := a.HandleInboundMessage(context.Background(), after); got != dispatch.ResultOK {
		t.Fatalf("after event = %v, want ResultOK", got)
	}
}

// TestInboundCutoffDisabledAcceptsOld proves 0 (unset) keeps the old
// accept-everything behaviour.
func TestInboundCutoffDisabledAcceptsOld(t *testing.T) {
	a, replies := e2eApp(t)
	a.Env.ProcessAfterMS = 0
	evt := dmEvent("DIS1", "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net", ".menu")
	evt.Info.Timestamp = time.Unix(1600000000, 0)
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
		t.Fatalf("disabled cutoff event = %v, want ResultOK", got)
	}
	if len(replies.texts) == 0 {
		t.Fatal("disabled cutoff dropped an old event")
	}
}
