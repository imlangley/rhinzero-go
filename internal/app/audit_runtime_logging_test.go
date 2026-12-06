package app

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
)

func TestAuditSchedulerWarnsOnlyForDroppedJobs(t *testing.T) {
	for _, count := range []int{0, 2} {
		var logs bytes.Buffer
		s := &scheduler{
			logger:   slog.New(slog.NewJSONHandler(&logs, nil)),
			control:  make(chan func(context.Context), count),
			ordinary: make(chan func(context.Context)),
		}
		for i := 0; i < count; i++ {
			s.control <- func(context.Context) { t.Fatal("drained job ran") }
		}
		s.drainQueues()
		if s.dropped != count {
			t.Fatalf("dropped=%d, want %d", s.dropped, count)
		}
		if got := strings.Contains(logs.String(), "scheduler_jobs_dropped"); got != (count > 0) {
			t.Fatalf("count=%d, warning=%t", count, got)
		}
	}
}

func TestAuditModerationLogOmitsMatchedContent(t *testing.T) {
	a, fake := moderationTestApp(t)
	var logs bytes.Buffer
	a.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	a.pending.dispatcher.Groups = fake
	const chat = "120363021212121218@g.us"
	const link = "https://chat.whatsapp.com/SyntheticPrivateInvite"
	if err := a.Store.UpsertGroupSettings(context.Background(), store.GroupSettings{
		GroupJID: chat, AntilinkMode: groups.AntilinkDelete,
	}); err != nil {
		t.Fatal(err)
	}
	if got := a.HandleInboundMessage(context.Background(), groupEvent("AUDITLOG1", chat, "6281111111111@s.whatsapp.net", link)); got != dispatch.ResultOK {
		t.Fatalf("moderation=%v", got)
	}
	if !strings.Contains(logs.String(), "moderation_hit") || strings.Contains(logs.String(), link) || strings.Contains(logs.String(), `"matched"`) {
		t.Fatalf("unexpected moderation log: %s", logs.String())
	}
}
