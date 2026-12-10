package app

import (
	"bytes"
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

type w5PipelineProvider struct {
	reqs          []ai.ChatRequest
	first, second ai.ToolCall
}

func (p *w5PipelineProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	p.reqs = append(p.reqs, req)
	switch len(p.reqs) {
	case 1:
		return ai.ChatResponse{ToolCalls: []ai.ToolCall{p.first}, Model: "test"}, nil
	case 2:
		return ai.ChatResponse{ToolCalls: []ai.ToolCall{p.second}, Model: "test"}, nil
	default:
		return ai.ChatResponse{Text: "must not replay", Model: "test"}, nil
	}
}

func TestW5ActualACKPipelineAndIndependentLeases(t *testing.T) {
	for _, failure := range []bool{false, true} {
		name := "success"
		if failure {
			name = "ambiguous-second"
		}
		t.Run(name, func(t *testing.T) {
			a, _ := e2eApp(t)
			bridgeWireAction(t, a, nil)
			p := &w5PipelineProvider{
				first:  *bridgeActionCall(t, "action_text2img", `{"args":"cat","continue":true}`),
				second: *bridgeActionCall(t, "action_imageedit", `{"ref":"prev","prompt":"make blue","continue":false}`),
			}
			deps := a.pending.cmdDeps
			deps.AI.Provider = p
			png := bridgePNG(t)
			image := &bridgeImageProvider{data: png}
			deps.ImageEditP = image
			sends := 0
			var texts []string
			adapter := &waAdapter{db: a.Store, logger: a.Logger,
				sendMedia: func(_ context.Context, _ types.JID, spec wapkg.MediaSpec) (wapkg.SendResult, error) {
					sends++
					if failure && sends == 2 {
						return wapkg.SendResult{}, context.DeadlineExceeded
					}
					return wapkg.SendResult{ID: types.MessageID("ack-" + name + "-" + string(rune('0'+sends)))}, nil
				},
				sendProto: func(_ context.Context, _ types.JID, msg *waE2E.Message, _ *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
					text := msg.GetConversation()
					if text == "" {
						text = msg.GetExtendedTextMessage().GetText()
					}
					texts = append(texts, text)
					return wapkg.SendResult{ID: "feedback"}, nil
				},
			}
			deps.Media, deps.DownloadMedia, a.Dispatcher.Reply = adapter, adapter.downloadMedia, adapter
			event := dmEvent("w5-pipeline-"+name, passiveChat, passiveUser, "buat gambar lalu edit menjadi biru")
			got := a.HandleInboundMessage(context.Background(), event)
			if failure && got != dispatch.ResultFailed {
				t.Fatalf("partial failure=%v", got)
			}
			if !failure && got != dispatch.ResultOK {
				t.Fatalf("success=%v", got)
			}
			if len(p.reqs) != 2 || !offeredTool(p.reqs[1], "action_imageedit") {
				t.Fatalf("dependent rounds=%d", len(p.reqs))
			}
			var sawRef bool
			for _, msg := range p.reqs[1].Messages {
				sawRef = sawRef || strings.Contains(msg.Text, "artifact:")
			}
			if !sawRef {
				t.Fatal("next round did not see actual ACK handle")
			}
			if len(image.reqs) != 2 || !bytes.Equal(image.reqs[1].Image.Data, png) {
				t.Fatal("consumer did not receive exact produced bytes")
			}
			rows := passiveLedger(t, a)
			if len(rows) != 3 || rows[0].Cost != 1 || rows[1].Cost != 35 || rows[2].Cost != 20 {
				t.Fatalf("per-stage ledger=%+v", rows)
			}
			if rows[1].Status != "committed" {
				t.Fatal("earlier completed action lost its settlement")
			}
			if failure {
				if rows[0].Status != "refunded" || rows[2].Status != "refunded" || len(texts) != 1 {
					t.Fatalf("partial settlements=%+v texts=%v", rows, texts)
				}
			} else if rows[0].Status != "committed" || rows[2].Status != "committed" || len(texts) != 0 {
				t.Fatalf("success settlements=%+v texts=%v", rows, texts)
			}
			if a.HandleInboundMessage(context.Background(), event) != dispatch.ResultDuplicate || sends != 2 {
				t.Fatal("chain redelivery replayed work")
			}
		})
	}
}

// TestW5StageOnlyProducerKeepsIntermediateInternal pins the final-only contract
// (operator: TikTok -> sound sticker must not also deliver the downloaded
// video): a producer marked stage_only prepares its result for the next action
// and nothing reaches the chat until the consumer delivers. Originals are still
// delivered when the model omits stage_only.
func TestW5StageOnlyProducerKeepsIntermediateInternal(t *testing.T) {
	a, _ := e2eApp(t)
	bridgeWireAction(t, a, nil)
	p := &w5PipelineProvider{
		first:  *bridgeActionCall(t, "action_text2img", `{"args":"cat","stage_only":true}`),
		second: *bridgeActionCall(t, "action_imageedit", `{"ref":"prev","prompt":"make blue","continue":false}`),
	}
	deps := a.pending.cmdDeps
	deps.AI.Provider = p
	png := bridgePNG(t)
	image := &bridgeImageProvider{data: png}
	deps.ImageEditP = image
	var sends int
	adapter := &waAdapter{db: a.Store, logger: a.Logger,
		sendMedia: func(_ context.Context, _ types.JID, _ wapkg.MediaSpec) (wapkg.SendResult, error) {
			sends++
			return wapkg.SendResult{ID: types.MessageID("staged-ack")}, nil
		},
		sendProto: protoSender("feedback", nil),
	}
	deps.Media, deps.DownloadMedia, a.Dispatcher.Reply = adapter, adapter.downloadMedia, adapter
	event := dmEvent("w5-stage-only", passiveChat, passiveUser, "buat gambar terus edit jadi biru, kirim hasil editnya aja")
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultOK {
		t.Fatalf("outcome=%v", got)
	}
	if len(p.reqs) != 2 || !offeredTool(p.reqs[1], "action_imageedit") {
		t.Fatalf("dependent rounds=%d", len(p.reqs))
	}
	if sends != 1 {
		t.Fatalf("media sends=%d, want only the final edited image", sends)
	}
	if len(image.reqs) != 2 || !bytes.Equal(image.reqs[1].Image.Data, png) {
		t.Fatalf("consumer did not receive the staged bytes: reqs=%d", len(image.reqs))
	}
	rows := passiveLedger(t, a)
	if len(rows) != 3 || rows[0].Status != "committed" || rows[1].Status != "committed" || rows[2].Status != "committed" {
		t.Fatalf("per-stage ledger=%+v", rows)
	}
	if a.HandleInboundMessage(context.Background(), event) != dispatch.ResultDuplicate || sends != 1 {
		t.Fatal("staged chain redelivery replayed work")
	}
}

func TestW5TextOutputFeedsConfirmedGroupConsumer(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		name := "confirm"
		if cancel {
			name = "cancel"
		}
		t.Run(name, func(t *testing.T) {
			f := matrixSetup(t)
			bridgeWireAction(t, f.a, nil)
			if _, err := f.a.Store.GetOrCreateProfile(context.Background(), matrixSender, "tester"); err != nil {
				t.Fatal(err)
			}
			if err := f.a.Store.AddCredits(context.Background(), matrixSender, 100); err != nil {
				t.Fatal(err)
			}
			if err := f.a.Store.AppendResultRef(context.Background(), store.ResultRef{ChatJID: matrixChat, RequesterJID: matrixSender, MessageID: "seed", Command: "rhin", Kind: "vision_analysis", Summary: "deskripsi hasil", ItemOrdinal: 1}); err != nil {
				t.Fatal(err)
			}
			p := &w5PipelineProvider{first: *bridgeActionCall(t, "action_textdoc", `{"ref":"item:1","continue":true}`), second: *bridgeActionCall(t, "action_setdesc", `{"value":"hasil ringkas"}`)}
			f.a.pending.cmdDeps.AI.Provider = p
			adapter := &waAdapter{db: f.a.Store, logger: f.a.Logger, sendProto: protoSender("acktext", nil), sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
				return wapkg.SendResult{ID: "ackdoc"}, nil
			}}
			f.a.pending.cmdDeps.Media = adapter
			f.a.Dispatcher.Reply = adapter
			if got := f.a.HandleInboundMessage(context.Background(), matrixEvent("w5-confirm-src-"+name, ".rhin buat dokumen hasil lalu ubah deskripsi grup", false)); got != dispatch.ResultOK {
				t.Fatalf("source=%v", got)
			}
			rows := passiveLedger(t, f.a)
			if len(p.reqs) != 2 || len(rows) != 1 || rows[0].Status != "committed" || len(f.inter.sent) != 1 || f.tr.effects() != 0 {
				t.Fatalf("pending rounds=%d ledger=%+v effects=%d", len(p.reqs), rows, f.tr.effects())
			}
			yes, no := confirmIDsFromMessage(t, f.inter.sent[0])
			choice := yes
			if cancel {
				choice = no
			}
			if got := f.a.HandleInboundMessage(context.Background(), matrixEvent("w5-choice-"+name, choice, false)); got != dispatch.ResultOK {
				t.Fatalf("tap=%v", got)
			}
			want := 1
			if cancel {
				want = 0
			}
			if f.tr.effects() != want || len(passiveLedger(t, f.a)) != len(rows) || len(p.reqs) != 2 {
				t.Fatal("confirmation repeated model/charge or wrong effect")
			}
			f.a.HandleInboundMessage(context.Background(), matrixEvent("w5-duplicate-choice-"+name, choice, false))
			if f.tr.effects() != want || len(passiveLedger(t, f.a)) != len(rows) {
				t.Fatal("duplicate confirmation replayed chain")
			}
		})
	}
}

func TestW5InsufficientLaterStageDoesNotRunOrRefundEarlier(t *testing.T) {
	a, _ := e2eApp(t)
	bridgeWireAction(t, a, nil)
	if err := a.Store.SetDailyCredits(context.Background(), passiveUser, 0, credits.WIBWindow(time.Now()).Key); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.WriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE user_profiles SET credits=36 WHERE jid=?`, passiveUser)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	p := &w5PipelineProvider{first: *bridgeActionCall(t, "action_text2img", `{"args":"cat","continue":true}`), second: *bridgeActionCall(t, "action_imageedit", `{"ref":"prev","prompt":"make blue","continue":false}`)}
	deps := a.pending.cmdDeps
	deps.AI.Provider = p
	image := &bridgeImageProvider{data: bridgePNG(t)}
	deps.ImageEditP = image
	sends := 0
	adapter := &waAdapter{db: a.Store, logger: a.Logger, sendProto: protoSender("credit-hint", nil), sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
		sends++
		return wapkg.SendResult{ID: "image-ack"}, nil
	}}
	deps.Media, deps.DownloadMedia, a.Dispatcher.Reply = adapter, adapter.downloadMedia, adapter
	if got := a.HandleInboundMessage(context.Background(), dmEvent("w5-shortfall", passiveChat, passiveUser, "buat gambar lalu edit")); got != dispatch.ResultOK {
		t.Fatalf("outcome=%v", got)
	}
	rows := passiveLedger(t, a)
	if sends != 1 || len(image.reqs) != 1 || len(rows) != 2 || rows[0].Status != "committed" || rows[1].Status != "committed" {
		t.Fatalf("sends=%d provider=%d ledger=%+v", sends, len(image.reqs), rows)
	}
}
