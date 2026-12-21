package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// settingsListRows decodes the rows of the single_select section payload the
// real .set builder emits.
func settingsListRows(t *testing.T, msg *waE2E.Message) []struct{ Title, ID string } {
	t.Helper()
	leaf, _ := ingest.UnwrapMessage(msg)
	buttons := leaf.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()
	var params struct {
		Sections []struct {
			Title string `json:"title"`
			Rows  []struct {
				Title string `json:"title"`
				ID    string `json:"id"`
			} `json:"rows"`
		} `json:"sections"`
	}
	for _, b := range buttons {
		if strings.Contains(b.GetButtonParamsJSON(), `"sections"`) {
			if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &params); err != nil {
				t.Fatal(err)
			}
		}
	}
	var rows []struct{ Title, ID string }
	for _, sec := range params.Sections {
		for _, row := range sec.Rows {
			rows = append(rows, struct{ Title, ID string }{row.Title, row.ID})
		}
	}
	return rows
}

func settingsListBody(t *testing.T, msg *waE2E.Message) string {
	t.Helper()
	leaf, _ := ingest.UnwrapMessage(msg)
	return leaf.GetInteractiveMessage().GetBody().GetText()
}

// settingsSelection builds the message a phone sends for a picked list row: the
// legacy ListResponseMessage or the native-flow single_select response the
// current .set builder actually provokes.
func settingsSelection(base *events.Message, rowID string, nativeFlow bool) *events.Message {
	if nativeFlow {
		base.Message = &waE2E.Message{InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
			InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
				NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
					ParamsJSON: proto.String(`{"id":"` + rowID + `"}`),
				},
			},
		}}
		return base
	}
	base.Message = &waE2E.Message{ListResponseMessage: &waE2E.ListResponseMessage{
		SingleSelectReply: &waE2E.ListResponseMessage_SingleSelectReply{SelectedRowID: proto.String(rowID)},
	}}
	return base
}

// TestSetListMediaMenuTapOpensCategory is the device regression: the emitted
// `.set` payload row titled "Media menu" goes through the real inbound forms
// (list response and native-flow single_select, in DM and group) and must open
// the same view as typed `.set media` — not `.setthumb`, which needs attached
// media and answered "reply atau kirim gambarnya dulu ya" on the phone.
func TestSetListMediaMenuTapOpensCategory(t *testing.T) {
	const (
		owner = "628999999999@s.whatsapp.net"
		group = "120363000000000123@g.us"
	)
	for _, tc := range []struct {
		name, chat string
		group      bool
		nativeFlow bool
	}{
		{"dm list response", owner, false, false},
		{"group list response", group, true, false},
		{"dm native flow", owner, false, true},
		{"group native flow", group, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, replies := e2eApp(t)
			a.Env.BotOwnerNumbers = []string{owner}
			interactive := &captureInteractive{}
			a.mu.Lock()
			deps := a.pending.cmdDeps
			a.mu.Unlock()
			deps.InteractiveSender = interactive
			downloads := 0
			deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
				downloads++
				return nil, "", errors.New("no media")
			}
			event := dmEvent
			if tc.group {
				event = groupEvent
			}

			if got := a.HandleInboundMessage(context.Background(), event("set-hub-list", tc.chat, owner, ".set")); got != dispatch.ResultOK {
				t.Fatalf(".set dispatch = %v", got)
			}
			if len(interactive.sent) != 1 || len(replies.texts) != 0 {
				t.Fatalf(".set delivery interactive=%d text=%v", len(interactive.sent), replies.texts)
			}
			var rowID string
			for page := 1; page <= 20 && rowID == ""; page++ {
				var nextID string
				for _, row := range settingsListRows(t, interactive.sent[len(interactive.sent)-1]) {
					if row.Title == "Media menu" {
						rowID = row.ID
					}
					if strings.HasPrefix(row.Title, "Berikutnya") {
						nextID = row.ID
					}
				}
				if rowID != "" || nextID == "" {
					break
				}
				before := len(interactive.sent)
				click := settingsSelection(event(fmt.Sprintf("set-page-%d", page), tc.chat, owner, ""), nextID, tc.nativeFlow)
				if got := a.HandleInboundMessage(context.Background(), click); got != dispatch.ResultOK {
					t.Fatalf(".set page %d dispatch = %v", page+1, got)
				}
				if len(interactive.sent) != before+1 {
					t.Fatalf(".set page %d interactive=%d, want one page", page+1, len(interactive.sent)-before)
				}
			}
			if !strings.HasSuffix(rowID, "set media") {
				t.Fatalf("Media menu row id = %q, want the media category target", rowID)
			}
			if len(replies.texts) != 0 {
				t.Fatalf("pagination sent a text bubble: %v", replies.texts)
			}

			beforeTap := len(interactive.sent)
			click := settingsSelection(event("set-media-tap", tc.chat, owner, ""), rowID, tc.nativeFlow)
			if got := a.HandleInboundMessage(context.Background(), click); got != dispatch.ResultOK {
				t.Fatalf("Media menu tap dispatch = %v", got)
			}
			if len(interactive.sent) != beforeTap+1 {
				t.Fatalf("tap delivery interactive=%d, want one category card", len(interactive.sent)-beforeTap)
			}
			if len(replies.texts) != 0 {
				t.Fatalf("tap sent a second text bubble: %v", replies.texts)
			}
			if downloads != 0 {
				t.Fatal("tap ran the media upload")
			}
			if _, err := os.Stat(filepath.Join(a.Env.AuthDir, "menu-media.bin")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("tap touched the stored menu media: %v", err)
			}

			// Control: typed `.set media` reaches the same view.
			beforeDirect := len(interactive.sent)
			if got := a.HandleInboundMessage(context.Background(), event("set-media-direct", tc.chat, owner, ".set media")); got != dispatch.ResultOK {
				t.Fatalf("direct .set media dispatch = %v", got)
			}
			if len(interactive.sent) != beforeDirect+1 {
				t.Fatalf("direct .set media interactive=%d", len(interactive.sent)-beforeDirect)
			}
			tapped, direct := interactive.sent[beforeTap], interactive.sent[beforeDirect]
			if settingsListBody(t, tapped) != settingsListBody(t, direct) {
				t.Fatalf("tap body %q != .set media body %q", settingsListBody(t, tapped), settingsListBody(t, direct))
			}
			tappedRows, directRows := settingsListRows(t, tapped), settingsListRows(t, direct)
			if len(tappedRows) != len(directRows) {
				t.Fatalf("tap rows %v != .set media rows %v", tappedRows, directRows)
			}
			for i := range tappedRows {
				if tappedRows[i] != directRows[i] {
					t.Fatalf("tap rows %v != .set media rows %v", tappedRows, directRows)
				}
				if strings.Contains(tappedRows[i].ID, "setthumb") {
					t.Fatalf("category still offers the dead-end upload row: %q", tappedRows[i].ID)
				}
			}
			if !strings.Contains(settingsListBody(t, tapped), "setthumb") {
				t.Fatalf("category dropped the setthumb instruction: %q", settingsListBody(t, tapped))
			}
		})
	}
}
