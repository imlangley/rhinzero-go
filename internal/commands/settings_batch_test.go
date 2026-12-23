package commands

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// quickReplyIDs maps a quick-reply command ID to its displayed title.
func quickReplyIDs(t *testing.T, msg *waE2E.Message) map[string]string {
	t.Helper()
	out := make(map[string]string)
	for _, b := range menuInteractive(msg).GetNativeFlowMessage().GetButtons() {
		if b.GetName() != "quick_reply" {
			continue
		}
		var params struct {
			DisplayText string `json:"display_text"`
			ID          string `json:"id"`
		}
		if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &params); err != nil {
			t.Fatal(err)
		}
		out[params.ID] = params.DisplayText
	}
	return out
}

func TestSetBatchShowsChoicesAndPersists(t *testing.T) {
	h := newHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})

	if err := invokeUX(t, h, uxEnvelope("set", "batch"), true); err != nil {
		t.Fatal(err)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("batch picker sent a redundant text bubble: %v", h.msgr.replies)
	}
	if text := menuInteractive(sent[0]).GetBody().GetText(); !strings.Contains(text, "Tampilan banyak media") || !strings.Contains(text, "Carousel (bawaan)") {
		t.Fatalf("batch picker interactive body = %q", text)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the choice buttons", len(sent))
	}
	ids := quickReplyIDs(t, sent[0])
	for _, want := range []string{"!set batch carousel", "!set batch album"} {
		if _, ok := ids[want]; !ok {
			t.Fatalf("missing choice %q in %v", want, ids)
		}
	}

	if err := invokeUX(t, h, uxEnvelope("set", "batch", "album"), true); err != nil {
		t.Fatal(err)
	}
	if got := h.cfg.Snapshot().Cfg.BatchStyle; got != "album" {
		t.Fatalf("live batch_style = %q", got)
	}
	loaded, _, err := config.LoadFileWithRecovery(filepath.Join(h.cfgDir, "config.json"))
	if err != nil || loaded.Cfg.BatchStyle != "album" {
		t.Fatalf("persisted batch_style = %q, err=%v", loaded.Cfg.BatchStyle, err)
	}
	if last := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(last, "Album") {
		t.Fatalf("set batch reply = %q", last)
	}

	if err := invokeUX(t, h, uxEnvelope("set", "media"), true); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 2 || len(h.msgr.replies) != 1 {
		t.Fatalf("media category deliveries: interactive=%d text=%v", len(sent), h.msgr.replies)
	}
	// The row carries the current mode, so the body must not repeat it.
	body := menuInteractive(sent[1]).GetBody().GetText()
	if !strings.Contains(body, "Media") || strings.Contains(body, "Album") {
		t.Fatalf("media category body = %q, want heading without repeated values", body)
	}
	foundMode := false
	for _, section := range decodeList(t, sent[1]).Sections {
		if len(section.Rows) != 1 {
			t.Fatalf("media category section %q has %d rows, want one", section.Title, len(section.Rows))
		}
		row := section.Rows[0]
		if utf8.RuneCountInString(row.Title) > listMaxTitleRunes {
			t.Fatalf("media category row %q exceeds %d runes", row.Title, listMaxTitleRunes)
		}
		if row.Title == "Tampilan banyak media" {
			foundMode = true
			if row.Description == nil || !strings.Contains(*row.Description, "Album") {
				t.Fatalf("media category description = %v, want current Album state", row.Description)
			}
		}
	}
	if !foundMode {
		t.Fatal("media category lost the batch mode row")
	}
}

func TestSetBatchRejectsUnknownAndKeepsState(t *testing.T) {
	h := newHarness(t)
	if err := invokeUX(t, h, uxEnvelope("set", "batch", "album"), true); err != nil {
		t.Fatal(err)
	}
	if err := invokeUX(t, h, uxEnvelope("set", "batch", "list"), true); err != nil {
		t.Fatal(err)
	}
	if hint := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(hint, "carousel") || !strings.Contains(hint, "album") {
		t.Fatalf("invalid batch hint = %q", hint)
	}
	if got := h.cfg.Snapshot().Cfg.BatchStyle; got != "album" {
		t.Fatalf("invalid value changed batch_style to %q", got)
	}
	loaded, _, err := config.LoadFileWithRecovery(filepath.Join(h.cfgDir, "config.json"))
	if err != nil || loaded.Cfg.BatchStyle != "album" {
		t.Fatalf("invalid value persisted %q, err=%v", loaded.Cfg.BatchStyle, err)
	}
}

// TestBatchStylePrecedence pins the resolution order: --album, then the saved
// owner choice, then the legacy env fallback.
func TestBatchStylePrecedence(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "album")
	h := newHarness(t)

	if err := invokeUX(t, h, uxEnvelope("set", "batch", "carousel"), true); err != nil {
		t.Fatal(err)
	}
	if h.deps.batchAlbumRequested("") {
		t.Fatal("saved carousel lost to the legacy env fallback")
	}
	if !h.deps.batchAlbumRequested("--album") {
		t.Fatal("--album no longer overrides the saved carousel")
	}

	if err := h.cfg.Update(func(fc *config.FileConfig) error {
		fc.Cfg.BatchStyle = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !h.deps.batchAlbumRequested("") {
		t.Fatal("unset saved choice stopped honoring RHINZERO_BATCH_STYLE=album")
	}
}

// TestSetBatchNonOwnerDeniedKeepsState drives `.set batch album` through the
// real Dispatcher as a non-owner: the OwnerOnly guard must reject before the
// handler, so no picker is sent and neither the live nor persisted config moves.
func TestSetBatchNonOwnerDeniedKeepsState(t *testing.T) {
	h := newHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	d := &dispatch.Dispatcher{
		Router: h.router, Credits: h.deps.Credits, DB: h.db,
		Deduper:       ingest.NewDeduper(0, 0, 0),
		Reply:         h.msgr,
		Owner:         func(string, string) bool { return false },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	env := uxEnvelope("set", "batch", "album")
	env.MessageID = "batch-deny"
	env.ChatJID, env.SenderJID = userJID, userJID
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultGuardRejected {
		t.Fatalf("non-owner .set batch = %v, want ResultGuardRejected", got)
	}
	if len(sent) != 0 {
		t.Fatalf("guard let the batch picker send %d interactive messages", len(sent))
	}
	if got := h.cfg.Snapshot().Cfg.BatchStyle; got != "" {
		t.Fatalf("denied .set changed live batch_style to %q", got)
	}
	loaded, _, err := config.LoadFileWithRecovery(filepath.Join(h.cfgDir, "config.json"))
	if err != nil || loaded.Cfg.BatchStyle != "" {
		t.Fatalf("denied .set persisted batch_style=%q, err=%v", loaded.Cfg.BatchStyle, err)
	}
	if len(h.msgr.replies) == 0 || !strings.Contains(h.msgr.replies[len(h.msgr.replies)-1], "khusus owner") {
		t.Fatalf("denial replies = %v", h.msgr.replies)
	}
}
