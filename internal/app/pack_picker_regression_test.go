// pack_picker_regression_test.go — device-shaped regression for the `.pack`
// picker through the ACTUAL runtime transport wrapper: the emitted list row
// goes back through the real inbound forms (ListResponseMessage AND native-flow
// single_select, DM and group) and must cause exactly one native
// StickerPackMessage send in that chat's scope, with no sequential sticker
// fallback, no text replay and no duplicate re-send.
package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"strings"
	"testing"

	"github.com/HugoSmits86/nativewebp"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// packFakeAdapter is the live waAdapter shape: it implements both the native
// pack send and the interactive send. The test reaches it ONLY through
// NewPackTransport, so the wrapper's capability forwarding is what is proven.
type packFakeAdapter struct {
	pickers []*waE2E.Message
	bundles []sentPack
}

type sentPack struct {
	scope    string
	number   int
	hashes   []string
	animated int
	tray     int
	cover    int
}

func (f *packFakeAdapter) SendInteractive(_ context.Context, _ string, msg *waE2E.Message) error {
	f.pickers = append(f.pickers, msg)
	return nil
}

// errPickerSend simulates an ambiguous send failure (never a definitive
// server rejection).
var errPickerSend = errors.New("picker send: ambiguous transport failure")

// packFailingInteractive is the adapter with a failing interactive surface.
type packFailingInteractive struct {
	packFakeAdapter
	err error
}

func (f *packFailingInteractive) SendInteractive(_ context.Context, _ string, msg *waE2E.Message) error {
	f.pickers = append(f.pickers, msg)
	return f.err
}

func (f *packFakeAdapter) SendStickerPack(ctx context.Context, _ string, b *pack.Bundle) error {
	// The real waAdapter records the effect after an accepted pack.
	defer dispatch.RecordEffect(ctx)
	if b == nil {
		f.bundles = append(f.bundles, sentPack{number: -1})
		return nil
	}
	sent := sentPack{
		scope: b.Scope, number: b.PackNumber, animated: b.AnimatedCount,
		tray: len(b.TrayIcon), cover: len(b.CoverThumbnail),
	}
	for _, s := range b.Stickers {
		sent.hashes = append(sent.hashes, s.Hash)
	}
	f.bundles = append(f.bundles, sent)
	return nil
}

func packListRows(t *testing.T, msg *waE2E.Message) []struct{ Title, ID string } {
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
	for _, b := range leaf.GetInteractiveMessage().GetNativeFlowMessage().GetButtons() {
		if !strings.Contains(b.GetButtonParamsJSON(), `"sections"`) {
			continue
		}
		if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &params); err != nil {
			t.Fatal(err)
		}
	}
	rows := make([]struct{ Title, ID string }, 0)
	for _, sec := range params.Sections {
		for _, row := range sec.Rows {
			rows = append(rows, struct{ Title, ID string }{row.Title, row.ID})
		}
	}
	return rows
}

func testSticker(t *testing.T, size int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: uint8(size), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := nativewebp.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode webp: %v", err)
	}
	return buf.Bytes()
}

// TestPackListTapSendsExactlyOneNativePack drives `.pack` through the real
// NewPackTransport wrapper, picks the emitted row id, taps it through both real
// inbound response forms in DM and group, and requires one real native pack
// send (bundle scope/order/assets) per tap — nothing else.
func TestPackListTapSendsExactlyOneNativePack(t *testing.T) {
	const (
		chat        = "6282223334444@s.whatsapp.net"
		group       = "120363000000000123@g.us"
		foreignChat = "6285556667777@s.whatsapp.net"
	)
	for _, tc := range []struct {
		name, target string
		group        bool
		nativeFlow   bool
	}{
		{"dm list response", chat, false, false},
		{"group list response", group, true, false},
		{"dm native flow", chat, false, true},
		{"group native flow", group, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, replies := e2eApp(t)
			adapter := &packFakeAdapter{}
			a.mu.Lock()
			a.pending.pack.Transport = NewPackTransport(adapter, nil)
			a.mu.Unlock()

			// One real bot-produced webp in this chat's scope, plus a second
			// sticker so order/count is observable.
			for i, size := range []int{16, 20} {
				if err := a.packCache.Capture(context.Background(), tc.target, testSticker(t, size+i)); err != nil {
					t.Fatalf("capture %d: %v", i, err)
				}
			}

			event := dmEvent
			if tc.group {
				event = groupEvent
			}
			if got := a.HandleInboundMessage(context.Background(), event("pack-list", tc.target, chat, ".pack")); got != dispatch.ResultOK {
				t.Fatalf(".pack dispatch = %v", got)
			}
			if len(adapter.pickers) != 1 || len(replies.texts) != 0 {
				t.Fatalf(".pack delivery interactive=%d text=%v (wrapper did not forward SendInteractive)", len(adapter.pickers), replies.texts)
			}
			rows := packListRows(t, adapter.pickers[0])
			if len(rows) == 0 {
				t.Fatal("emitted picker has no rows")
			}
			rowID := rows[0].ID
			if !strings.HasSuffix(rowID, "pack send 1") {
				t.Fatalf("row id %q is not a guarded pack send", rowID)
			}

			tap := event("pack-tap", tc.target, chat, "")
			if tc.nativeFlow {
				tap.Message = &waE2E.Message{InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
					InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
						NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
							ParamsJSON: proto.String(`{"id":"` + rowID + `"}`),
						},
					},
				}}
			} else {
				tap.Message = &waE2E.Message{ListResponseMessage: &waE2E.ListResponseMessage{
					SingleSelectReply: &waE2E.ListResponseMessage_SingleSelectReply{SelectedRowID: proto.String(rowID)},
				}}
			}
			if got := a.HandleInboundMessage(context.Background(), tap); got != dispatch.ResultOK {
				t.Fatalf("tap dispatch = %v", got)
			}
			if len(adapter.bundles) != 1 {
				t.Fatalf("native pack sends = %d, want exactly 1", len(adapter.bundles))
			}
			got := adapter.bundles[0]
			if got.number != 1 || got.scope != pack.ScopeKey(tc.target) {
				t.Fatalf("bundle = pack %d scope %q, want pack 1 scoped to the invoking chat", got.number, got.scope)
			}
			if len(got.hashes) != 2 || got.hashes[0] == "" || got.hashes[1] == "" || got.hashes[0] == got.hashes[1] {
				t.Fatalf("bundle stickers = %v, want the two distinct chat stickers in order", got.hashes)
			}
			if got.tray == 0 || got.cover == 0 {
				t.Fatalf("bundle assets tray=%d cover=%d, want real tray/cover bytes", got.tray, got.cover)
			}
			if len(replies.texts) != 0 {
				t.Fatalf("tap produced a text bubble: %v", replies.texts)
			}
			// A redelivered tap is deduped: never a second send or recharge.
			if got := a.HandleInboundMessage(context.Background(), tap); got != dispatch.ResultDuplicate {
				t.Fatalf("replayed tap = %v, want Duplicate", got)
			}
			if len(adapter.bundles) != 1 {
				t.Fatalf("replayed tap re-sent the pack: %d sends", len(adapter.bundles))
			}

			// The actual emitted row tapped from ANOTHER chat must not fetch
			// this chat's pack: the store is chat-scoped.
			foreignTap := event("pack-foreign-tap", foreignChat, foreignChat, "")
			foreignTap.Message = tap.Message
			if got := a.HandleInboundMessage(context.Background(), foreignTap); got != dispatch.ResultOK {
				t.Fatalf("foreign tap dispatch = %v", got)
			}
			if len(adapter.bundles) != 1 {
				t.Fatalf("foreign chat tapped a row and fetched another chat's pack: %d sends", len(adapter.bundles))
			}
			if len(replies.texts) == 0 || !strings.Contains(replies.texts[len(replies.texts)-1], "ga ada") {
				t.Fatalf("foreign tap hint = %v", replies.texts)
			}
		})
	}
}

// TestPackListAmbiguousSendIsFinalNoReplay proves a failed picker send is
// final: the cause survives, no text fallback is attempted after the send, and
// a redelivery of the same frame does not re-send.
func TestPackListAmbiguousSendIsFinalNoReplay(t *testing.T) {
	a, replies := e2eApp(t)
	adapter := &packFailingInteractive{err: errPickerSend}
	a.mu.Lock()
	a.pending.pack.Transport = NewPackTransport(adapter, nil)
	a.mu.Unlock()
	if err := a.packCache.Capture(context.Background(), "6282223334444@s.whatsapp.net", testSticker(t, 16)); err != nil {
		t.Fatalf("capture: %v", err)
	}

	ev := dmEvent("pack-ambiguous", "6282223334444@s.whatsapp.net", "6282223334444@s.whatsapp.net", ".pack")
	if got := a.HandleInboundMessage(context.Background(), ev); got == dispatch.ResultOK {
		t.Fatal("ambiguous picker send reported success")
	}
	if len(adapter.pickers) != 1 {
		t.Fatalf("picker attempts = %d", len(adapter.pickers))
	}
	if len(replies.texts) != 1 {
		t.Fatalf("post-attempt deliveries = %v, want only the dispatcher's final failure line", replies.texts)
	}
	if got := a.HandleInboundMessage(context.Background(), ev); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivered ambiguous frame = %v, want Duplicate (no retry)", got)
	}
	if len(adapter.pickers) != 1 {
		t.Fatalf("redelivery re-attempted the picker: %d", len(adapter.pickers))
	}
}

// packFailingBundle fails the native pack send to prove the retry journal never
// replays an ambiguous one-shot send.
type packFailingBundle struct {
	packFakeAdapter
	err   error
	calls int
}

func (f *packFailingBundle) SendStickerPack(context.Context, string, *pack.Bundle) error {
	f.calls++
	return f.err
}

// TestPackSendAmbiguousFailureIsNotReplayed: a native send error is terminal;
// the redelivered frame is a duplicate and the transport is called once.
func TestPackSendAmbiguousFailureIsNotReplayed(t *testing.T) {
	a, _ := e2eApp(t)
	adapter := &packFailingBundle{err: errPickerSend}
	a.mu.Lock()
	a.pending.pack.Transport = NewPackTransport(adapter, nil)
	a.mu.Unlock()
	if err := a.packCache.Capture(context.Background(), "6282223334444@s.whatsapp.net", testSticker(t, 18)); err != nil {
		t.Fatalf("capture: %v", err)
	}
	ev := dmEvent("pack-send-fail", "6282223334444@s.whatsapp.net", "6282223334444@s.whatsapp.net", ".pack send 1")
	if got := a.HandleInboundMessage(context.Background(), ev); got == dispatch.ResultOK {
		t.Fatal("ambiguous pack send reported success")
	}
	if adapter.calls != 1 {
		t.Fatalf("transport calls = %d, want 1", adapter.calls)
	}
	if got := a.HandleInboundMessage(context.Background(), ev); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if adapter.calls != 1 {
		t.Fatalf("redelivery re-sent the pack: %d calls", adapter.calls)
	}
}
