package pel

import (
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

func TestHistorySentAtMarksOnlyOldMessages(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 10, 0, 0, time.UTC)
	if got := historySentAt(now.Add(-time.Hour).UnixMilli(), now); got != "" {
		t.Fatalf("fresh message marked: %q", got)
	}
	if got := historySentAt(now.Add(-72*time.Hour).UnixMilli(), now); got != "[sent 2026-12-23 15:10 WIB]\n" {
		t.Fatalf("old message = %q", got)
	}
}

// The provider sees when an earlier conversation happened; stored rows stay raw.
func TestTurnSendsHistoryTimeToTheProvider(t *testing.T) {
	db := testDB(t)
	const chat = "628111111111@s.whatsapp.net"
	for _, m := range [][2]string{{"user", "bisa ngapain aja"}, {"assistant", "banyak"}} {
		if err := db.AppendAIMessage(t.Context(), chat, chat, m[0], m[1], 1); err != nil {
			t.Fatal(err)
		}
	}
	p := &captureProvider{text: "ok"}
	e := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
	e.Now = func() time.Time { return time.Now().Add(72 * time.Hour) }
	if _, err := e.RunTurn(t.Context(), TurnRequest{ChatJID: chat, SenderJID: chat, Text: "halo", ForceDirect: true}); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range p.req.Messages[1:] {
		got = append(got, m.Text)
	}
	if len(got) != 3 || !strings.HasPrefix(got[0], "[sent ") || got[1] != "banyak" || got[2] != "halo" {
		t.Fatalf("messages = %q", got)
	}
}
