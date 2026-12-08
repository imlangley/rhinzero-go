package app

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestBurstContextKeepsOriginalURLsAndConsent(t *testing.T) {
	for _, tc := range []struct {
		name, first, last string
		media             ingest.MediaKind
		consent           bool
	}{
		{"own-original", "ingat nama aku Raka", "oke", ingest.MediaNone, true},
		{"split-is-not-consent", "ingat", "nama aku Raka", ingest.MediaNone, false},
		{"later-negation", "ingat nama aku Raka", "jangan simpan", ingest.MediaNone, false},
		{"sibling-media", "ingat nama aku Raka", "oke", ingest.MediaImage, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newBotActionStore(t)
			const chat = "6281200000010@s.whatsapp.net"
			a := &App{Store: db, pending: &pendingWiring{cmdDeps: &commands.Deps{}}}
			var turn pel.TurnContext
			reg := dispatch.NewRegistry()
			if err := reg.Register(dispatch.RouteSpec{Name: "rhin", Handler: func(ctx context.Context, cc *dispatch.CommandContext) error {
				var err error
				turn, err = a.aiTurnContext(ctx, pel.TurnRequest{
					ChatJID: chat, SenderJID: chat, ToolContext: ai.ToolContext{},
				})
				cc.MarkEffect()
				return err
			}}); err != nil {
				t.Fatal(err)
			}
			d := &dispatch.Dispatcher{Router: reg.Freeze(), DB: db, Credits: credits.NewService(db),
				Deduper: ingest.NewDeduper(0, 0, 0), Owner: func(string, string) bool { return true },
				Logger: slog.New(slog.DiscardHandler)}
			first := ingest.Envelope{ChatJID: chat, SenderJID: chat, MessageID: "first", Command: "rhin",
				Kind: ingest.KindMessage, RawArgs: tc.first, RawText: tc.first,
				URLs: []string{"https://example.com/original"}, Media: ingest.MediaInfo{Kind: tc.media}}
			last := ingest.Envelope{ChatJID: chat, SenderJID: chat, MessageID: "last", Command: "rhin",
				Kind: ingest.KindMessage, RawArgs: tc.last, RawText: tc.last}
			frames := []dispatch.BurstFrame{{Env: first}, {Env: last}}
			for _, frame := range frames {
				d.Deduper.Acquire(chat, frame.Env.MessageID, time.Now())
			}
			if got := d.DispatchAdmittedBurst(context.Background(), frames, time.Now()); got != dispatch.ResultOK {
				t.Fatalf("dispatch=%v", got)
			}
			if turn.UserText != strings.Join([]string{tc.first, tc.last}, "\n") || !turn.UserTextSet {
				t.Fatalf("original typed prose lost: %q", turn.UserText)
			}
			if len(turn.SourceURLs) != 1 || turn.SourceURLs[0] != first.URLs[0] {
				t.Fatalf("original URL lost: %v", turn.SourceURLs)
			}
			if turn.MemoryConsent != tc.consent {
				t.Fatalf("consent=%v, want %v", turn.MemoryConsent, tc.consent)
			}
		})
	}
}
