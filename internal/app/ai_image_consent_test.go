package app

// The AI may search a source that can show adult content; the gate is the
// command's own: groups wait for an admin or the owner, private chats run.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestAIRiskyImageSearchGate(t *testing.T) {
	setup := func(t *testing.T) (*App, *captureInteractive, *bridgeMedia, *searchTransport) {
		a, replies, media := bridgeApp(t)
		interactive := &captureInteractive{}
		a.pending.cmdDeps.InteractiveSender = interactive
		tr := newSearchTransport(t)
		tr.attach(t, a)
		bridgeWireAction(t, a, bridgeActionCall(t, "action_image_search", `{"source":"pixiv","query":"sakura","amount":2}`))
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("replies=%q ledger=%+v", replies.texts, passiveLedger(t, a))
			}
		})
		return a, interactive, media, tr
	}
	images := func(m *bridgeMedia) int { return m.images }

	t.Run("private runs directly", func(t *testing.T) {
		a, interactive, media, _ := setup(t)
		bridgeDispatch(t, a, dmEvent("risky-dm", passiveUser, passiveUser, "cari pixiv sakura"))
		if media.count(images) != 2 {
			t.Fatalf("images=%d sent=%d, want the search to run at once", media.count(images), len(interactive.sent))
		}
	})

	t.Run("group waits for the owner", func(t *testing.T) {
		a, interactive, media, tr := setup(t)
		if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
			fc.Owner = []string{passiveOwner}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Store.GetOrCreateProfile(context.Background(), passiveOwner, "owner"); err != nil {
			t.Fatal(err)
		}
		bridgeDispatch(t, a, groupEvent("risky-group", passiveGroup, passiveUser, ".rhin cari pixiv sakura"))
		if len(interactive.sent) != 1 || tr.total() != 0 {
			t.Fatalf("offers=%d fetches=%d, want one offer and no fetch", len(interactive.sent), tr.total())
		}
		if rows := passiveLedger(t, a); len(rows) == 0 || rows[0].Command != "rhin" || rows[0].Status != "committed" {
			t.Fatalf("the AI turn that asked for approval must stay billed: %+v", rows)
		}
		confirm, _ := confirmIDsFromMessage(t, interactive.sent[0])
		a.HandleInboundMessage(context.Background(), groupEvent("risky-self", passiveGroup, passiveUser, confirm))
		if tr.total() != 0 {
			t.Fatal("the asker approved their own search")
		}
		got := a.HandleInboundMessage(context.Background(), groupEvent("risky-owner", passiveGroup, passiveOwner, confirm))
		if got != dispatch.ResultOK || media.count(images) != 2 {
			t.Fatalf("approve: result=%v images=%d fetches=%d", got, media.count(images), tr.total())
		}
	})
}

// ── source chooser helpers ──────────────────────────────────────────────────

// chooserRowID returns the opaque one-shot token of the row whose label names
// the source: the emitted id is never the internal imgsrc_* name, so a device
// tap selects by label and this helper must do the same.
func chooserRowID(t *testing.T, msg *waE2E.Message, want string) string {
	t.Helper()
	leaf, _ := ingest.UnwrapMessage(msg)
	var params struct {
		Sections []struct {
			Rows []struct {
				Title string `json:"title"`
				ID    string `json:"id"`
			} `json:"rows"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(leaf.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()[0].GetButtonParamsJSON()), &params); err != nil {
		t.Fatalf("chooser params: %v", err)
	}
	for _, sec := range params.Sections {
		for _, row := range sec.Rows {
			if strings.Contains(row.Title, want) {
				return row.ID
			}
		}
	}
	t.Fatalf("chooser row %q missing", want)
	return ""
}

func chooserListClick(id, rowID string) *events.Message {
	ev := dmEvent(id, passiveUser, passiveUser, "")
	ev.Message = &waE2E.Message{ListResponseMessage: &waE2E.ListResponseMessage{
		SingleSelectReply: &waE2E.ListResponseMessage_SingleSelectReply{SelectedRowID: proto.String(rowID)},
	}}
	return ev
}

// The AI's image_search door: one image unless a count is asked for, and a
// risky source there still waits for approval in a group.
func TestAIImageSearchDefaultsAndGate(t *testing.T) {
	setup := func(t *testing.T, args string) (*App, *captureInteractive, *bridgeMedia, *searchTransport) {
		a, _, media := bridgeApp(t)
		interactive := &captureInteractive{}
		a.pending.cmdDeps.InteractiveSender = interactive
		tr := newSearchTransport(t)
		tr.attach(t, a)
		bridgeWireAction(t, a, bridgeActionCall(t, "action_image_search", args))
		return a, interactive, media, tr
	}

	t.Run("omitted count is one image", func(t *testing.T) {
		a, _, media, _ := setup(t, `{"source":"bing","query":"sakura"}`)
		bridgeDispatch(t, a, dmEvent("cg-one", passiveUser, passiveUser, "cari gambar sakura di bing"))
		if got := media.count(func(m *bridgeMedia) int { return m.images }); got != 1 {
			t.Fatalf("images = %d, want 1", got)
		}
	})

	t.Run("group risky source waits", func(t *testing.T) {
		a, interactive, _, tr := setup(t, `{"source":"yande","query":"sakura"}`)
		bridgeDispatch(t, a, groupEvent("cg-group", passiveGroup, passiveUser, ".rhin cari gambar sakura di yande"))
		if len(interactive.sent) != 1 || tr.total() != 0 {
			t.Fatalf("offers=%d fetches=%d, want one offer and no fetch", len(interactive.sent), tr.total())
		}
	})
}

// Every chooser row must reach a provider, not "source ga dikenal".
func TestAIChooserNewSourcesRun(t *testing.T) {
	for _, label := range []string{"Bing", "Wikimedia", "Wallpaper", "Yande", "Konachan"} {
		t.Run(label, func(t *testing.T) {
			a, _, media := bridgeApp(t)
			interactive := &captureInteractive{}
			a.pending.cmdDeps.InteractiveSender = interactive
			newSearchTransport(t).attach(t, a)
			bridgeWireAction(t, a, bridgeActionCall(t, "action_image_source_chooser", `{"msg":"pilih source dulu","query":"sakura"}`))
			bridgeDispatch(t, a, dmEvent("pick-src", passiveUser, passiveUser, "cari gambar sakura"))
			if len(interactive.sent) != 1 {
				t.Fatalf("chooser sent=%d", len(interactive.sent))
			}
			bridgeDispatch(t, a, chooserListClick("pick-row", chooserRowID(t, interactive.sent[0], label)))
			if got := media.count(func(m *bridgeMedia) int { return m.images }); got != 1 {
				t.Fatalf("images = %d, want 1", got)
			}
		})
	}
}
