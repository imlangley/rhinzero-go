// badword_cmds_test.go — v1's global `.badword` owner command (owner.js:
// 1273-1311) and the dispatcher route opt-in, through a real store.
package commands

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func newBadwordDeps(t *testing.T) (*Deps, *captureMessenger) {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(t.TempDir(), "bw.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return &Deps{DB: db}, &captureMessenger{}
}

func runBadword(d *Deps, h *captureMessenger, raw, quoted string) error {
	env := ingest.Envelope{
		MessageID: "bw-" + raw, ChatJID: "628111@s.whatsapp.net", SenderJID: "628999@s.whatsapp.net",
		Command: "badword", RawArgs: raw,
	}
	if quoted != "" {
		env.Quoted = &ingest.QuotedMessage{Text: quoted}
	}
	cc := &dispatch.CommandContext{Envelope: env, Reply: h}
	return d.badwordCmd()(context.Background(), cc)
}

func lastReply(h *captureMessenger) string {
	if len(h.replies) == 0 {
		return ""
	}
	return h.replies[len(h.replies)-1]
}

func TestBadwordParsingAndTruthfulCounts(t *testing.T) {
	d, h := newBadwordDeps(t)

	// add|... drops a 1-char word and dedupes within one call.
	if err := runBadword(d, h, "add|kata1,kata2,kata1,ab", ""); err != nil {
		t.Fatalf("add: %v", err)
	}
	got, _ := d.DB.ListBadwords(context.Background())
	if len(got) != 3 { // kata1, kata2, ab
		t.Fatalf("stored = %v, want 3 words", got)
	}
	if r := lastReply(h); !strings.Contains(r, "udah gua tambahin") || !strings.Contains(r, "kata1") {
		t.Fatalf("add reply = %q", r)
	}

	// Re-adding the same words reports a truthful no-op, not a fake change.
	h.replies = nil
	if err := runBadword(d, h, "add|kata1", ""); err != nil {
		t.Fatalf("re-add: %v", err)
	}
	if r := lastReply(h); !strings.Contains(r, "ga ada") {
		t.Fatalf("duplicate add reply = %q, want a no-op", r)
	}

	// Quoted text is a valid input source.
	h.replies = nil
	if err := runBadword(d, h, "add", "halo,dunia"); err != nil {
		t.Fatalf("quoted add: %v", err)
	}
	if got, _ := d.DB.ListBadwords(context.Background()); len(got) != 5 {
		t.Fatalf("quoted add stored = %v", got)
	}

	// delete reports only what was actually removed.
	h.replies = nil
	if err := runBadword(d, h, "delete|kata1", ""); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if r := lastReply(h); !strings.Contains(r, "udah gua hapus") {
		t.Fatalf("delete reply = %q", r)
	}
	h.replies = nil
	if err := runBadword(d, h, "del|nosuch", ""); err != nil {
		t.Fatalf("delete absent: %v", err)
	}
	if r := lastReply(h); !strings.Contains(r, "ga ada") {
		t.Fatalf("absent delete reply = %q, want a no-op", r)
	}

	// list renders the frame.
	h.replies = nil
	if err := runBadword(d, h, "list", ""); err != nil {
		t.Fatalf("list: %v", err)
	}
	if r := lastReply(h); !strings.Contains(r, "Kata yang Difilter") || !strings.Contains(r, "kata2") {
		t.Fatalf("list reply = %q", r)
	}
}

func TestBadwordUsageOutcomes(t *testing.T) {
	d, h := newBadwordDeps(t)
	for _, raw := range []string{"add", "delete", "bogus"} {
		if err := runBadword(d, h, raw, ""); !isUsageOutcome(err) {
			t.Fatalf("%q err = %v, want UsageError", raw, err)
		}
	}
}

func isUsageOutcome(err error) bool {
	var u *dispatch.UsageError
	return errors.As(err, &u)
}

// TestModerationRegistrationOptIn resolves the real registry path: RegisterAll
// then RegisterModerationCommands, then Freeze — no dummy routes.
func TestModerationRegistrationOptIn(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := RegisterAll(reg, &Deps{}); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	// Mirror the runtime boot order: search routes are registered separately.
	if err := RegisterSearchCommands(reg, &Deps{}, nil); err != nil {
		t.Fatalf("RegisterSearchCommands: %v", err)
	}
	if err := RegisterModerationCommands(reg, &Deps{}, func(string, string) bool { return false }); err != nil {
		t.Fatalf("RegisterModerationCommands: %v", err)
	}
	rt := reg.Freeze()

	for _, name := range badwordGuardRoutes {
		r, ok := rt.Lookup(name)
		if !ok {
			t.Errorf("opt-in route %q is not registered", name)
			continue
		}
		if !r.Spec.BadwordGuard {
			t.Errorf("route %q is not opted into the badword guard", name)
		}
	}
	if r, ok := rt.Lookup("blacklist"); !ok || !r.Spec.GroupOnly || !r.Spec.AdminOnly || !r.Spec.BotAdminRequired {
		t.Errorf("blacklist guards wrong: %+v", r)
	}
	if r, ok := rt.Lookup("unblacklist"); !ok || !r.Spec.GroupOnly || !r.Spec.AdminOnly || !r.Spec.BotAdminRequired {
		t.Errorf("unblacklist guards wrong: %+v", r)
	}
	if r, ok := rt.Lookup("badword"); !ok || !r.Spec.OwnerOnly {
		t.Errorf("badword must be OwnerOnly: %+v", r)
	}
}
