package commands

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestRegisterAllConfiguredVoiceCatalogAndAliasCost(t *testing.T) {
	h := newHarness(t)
	if err := h.cfg.Update(func(c *config.FileConfig) error {
		c.TTSVoices = []string{"FixtureVoice", "OtherVoice"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reg := dispatch.NewRegistry()
	if err := RegisterAll(reg, h.deps); err != nil {
		t.Fatal(err)
	}
	router := reg.Freeze()
	for _, alias := range []string{"fixturevoice", "othervoice", "tts", "vn"} {
		if route, ok := router.Lookup(alias); !ok || route.Name() != "voice" {
			t.Fatalf("configured voice alias %q missing or misrouted", alias)
		}
	}
	if _, ok := router.Lookup("prabowo"); ok {
		t.Fatal("configured catalog did not replace the default catalog")
	}
	route, _ := router.Lookup("voice")
	var usage *dispatch.UsageError
	if err := route.Spec.Handler(context.Background(), &dispatch.CommandContext{Envelope: ingest.Envelope{Command: "voice", RawArgs: "list"}}); !errors.As(err, &usage) || !strings.Contains(usage.Message, "`fixturevoice`") || !strings.Contains(usage.Message, "2 available") {
		t.Fatal("voice listing did not use the configured catalog")
	}
	if _, err := h.db.GetOrCreateProfile(context.Background(), userJID, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := h.db.AddCredits(context.Background(), userJID, 100); err != nil {
		t.Fatal(err)
	}
	// Keep the registered alias/cost boundary real, simulating delivered synthesis without a provider or socket.
	spec := route.Spec
	spec.Handler = func(_ context.Context, cc *dispatch.CommandContext) error {
		cc.MarkEffect() // Explicit fake synthesis completion for the billing-only fixture.
		return nil
	}
	costRegistry := dispatch.NewRegistry()
	if err := costRegistry.Register(spec); err != nil {
		t.Fatal(err)
	}
	d := &dispatch.Dispatcher{Router: costRegistry.Freeze(), Credits: h.deps.Credits, DB: h.db, Reply: h.msgr, Logger: slog.New(slog.DiscardHandler)}
	for _, tc := range []struct {
		trigger string
		cost    int
	}{{"fixturevoice", 8}, {"tts", 8}, {"vn", 8}} {
		env := ingest.Envelope{MessageID: "catalog-" + tc.trigger, ChatJID: userJID, SenderJID: userJID, Kind: ingest.KindMessage, Command: tc.trigger}
		if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
			t.Fatalf("%s dispatch = %v", tc.trigger, got)
		}
		var cost int
		var status string
		if err := h.db.QueryRow(`SELECT cost, status FROM credit_transactions WHERE command = ?`, tc.trigger).Scan(&cost, &status); err != nil {
			t.Fatal(err)
		}
		if cost != tc.cost || status != "committed" {
			t.Fatalf("%s ledger cost/status = %d/%s", tc.trigger, cost, status)
		}
	}
	var rows, refunded, count int
	if err := h.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(refunded), 0) FROM credit_transactions`).Scan(&rows, &refunded); err != nil {
		t.Fatal(err)
	}
	if err := h.db.QueryRow(`SELECT command_count FROM user_profiles WHERE jid = ?`, userJID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if rows != 3 || refunded != 0 || count != 3 || len(h.msgr.replies) != 0 {
		t.Fatalf("simulated synthesis rows/refunded/count/replies = %d/%d/%d/%q, want 3/0/3/none", rows, refunded, count, h.msgr.replies)
	}
}
