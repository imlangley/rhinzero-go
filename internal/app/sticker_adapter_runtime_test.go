// sticker_adapter_runtime_test.go — closes the fake-ReplyTransport blind spot:
// the passive reply and the AI follow-up are sent through the REAL waAdapter
// methods over an injected lowest media seam, with a real temporary pack.Store.
// No WhatsApp socket and no capture recapture.
package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

type mediaSpecProbe struct {
	specs []wapkg.MediaSpec
	err   error
}

func (p *mediaSpecProbe) send(_ context.Context, _ types.JID, s wapkg.MediaSpec) (wapkg.SendResult, error) {
	p.specs = append(p.specs, s)
	return wapkg.SendResult{ID: "wamid.sticker"}, p.err
}

func (p *mediaSpecProbe) last(t *testing.T) wapkg.MediaSpec {
	t.Helper()
	if len(p.specs) != 1 {
		t.Fatalf("media sends = %d, want 1", len(p.specs))
	}
	return p.specs[0]
}

func adapterReplyCtx(chat, sender, msgID string) context.Context {
	env := ingest.Envelope{
		ChatJID: chat, SenderJID: sender, MessageID: msgID,
		Raw: &waE2E.Message{StickerMessage: &waE2E.StickerMessage{}},
	}
	return dispatch.BotActionContext(dispatch.WithReplyEnvelope(context.Background(), env), "sticker_reply")
}

// TestStickerAdapterFollowUpSendNoCapture proves the real adapter maps the
// cached WebP onto a quoted sticker media send and NEVER recaptures it.
func TestStickerAdapterFollowUpSendNoCapture(t *testing.T) {
	st := newPackStore(t)
	probe := &mediaSpecProbe{}
	w := &waAdapter{logger: discardLogger(), packCache: st.Store, sendMedia: probe.send}
	chat := "120363000000000055@g.us"
	sender := "6282223334444@s.whatsapp.net"
	webp := runtimeWebP(t, 11)

	if err := w.SendFollowUpSticker(adapterReplyCtx(chat, sender, "inbound-1"), chat, "inbound-1", webp); err != nil {
		t.Fatalf("follow-up send: %v", err)
	}
	spec := probe.last(t)
	if spec.Kind != wapkg.MediaKindSticker || spec.MimeType != "image/webp" || string(spec.Data) != string(webp) || spec.Sound != nil {
		t.Fatalf("spec = %s/%s %dB sound=%v, want one plain WebP sticker", spec.Kind, spec.MimeType, len(spec.Data), spec.Sound != nil)
	}
	if spec.Quote == nil || spec.Quote.ID != "inbound-1" || spec.Quote.RemoteJID != chat || spec.Quote.Participant != sender {
		t.Fatalf("quote = id:%q chat-match:%v participant-match:%v, want the inbound leaf identity",
			quoteID(spec.Quote), spec.Quote != nil && spec.Quote.RemoteJID == chat, spec.Quote != nil && spec.Quote.Participant == sender)
	}
	if spec.Quote.Quoted == nil || spec.Quote.Quoted.GetStickerMessage() == nil {
		t.Fatalf("quote leaf = %T, want the original sticker leaf", spec.Quote.Quoted)
	}
	if stats, err := st.Stats(context.Background(), chat); err != nil || stats.Total != 0 {
		t.Fatalf("pool after follow-up = %+v (err %v), want no recapture", stats, err)
	}
}

// TestStickerAdapterSoundFollowUpSendNoCapture is the paired-audio counterpart.
func TestStickerAdapterSoundFollowUpSendNoCapture(t *testing.T) {
	st := newPackStore(t)
	probe := &mediaSpecProbe{}
	w := &waAdapter{logger: discardLogger(), packCache: st.Store, sendMedia: probe.send}
	chat := "6282223334444@s.whatsapp.net"
	webp := runtimeWebP(t, 12)
	waveform := make([]byte, 64)

	if err := w.SendFollowUpSoundSticker(adapterReplyCtx(chat, chat, "inbound-2"), chat, "inbound-2", webp, []byte("opus"), 1400, waveform); err != nil {
		t.Fatalf("sound follow-up send: %v", err)
	}
	spec := probe.last(t)
	if spec.Kind != wapkg.MediaKindSticker || spec.Sound == nil ||
		string(spec.Sound.Data) != "opus" || spec.Sound.DurationMS != 1400 || len(spec.Sound.Waveform) != 64 {
		t.Fatalf("spec = %s sound=%v, want the paired sound payload", spec.Kind, spec.Sound != nil)
	}
	if stats, err := st.Stats(context.Background(), chat); err != nil || stats.Total != 0 {
		t.Fatalf("pool after sound follow-up = %+v (err %v), want no recapture", stats, err)
	}
}

// TestStickerAdapterSendFailureKeepsCause pins the error contract the AI lane
// relies on: a real transport failure must surface, never be swallowed.
func TestStickerAdapterSendFailureKeepsCause(t *testing.T) {
	st := newPackStore(t)
	sentinel := errors.New("socket down")
	w := &waAdapter{logger: discardLogger(), packCache: st.Store,
		sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
			return wapkg.SendResult{}, sentinel
		}}
	err := w.SendFollowUpSticker(adapterReplyCtx("6282223334444@s.whatsapp.net", "6282223334444@s.whatsapp.net", "inbound-3"),
		"6282223334444@s.whatsapp.net", "inbound-3", runtimeWebP(t, 13))
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want the transport cause", err)
	}
}

// TestStickerAdapterReplyTransportKeepsOptionalSurface runs a real admitted
// dispatch (the guards wrap Reply in trackedReply) and proves ReplyTransport
// still exposes the optional sticker sender, so withStickerFollowUp's type
// assertion cannot silently fail in production.
func TestStickerAdapterReplyTransportKeepsOptionalSurface(t *testing.T) {
	st := newPackStore(t)
	probe := &mediaSpecProbe{}
	w := &waAdapter{logger: discardLogger(), packCache: st.Store, sendMedia: probe.send}
	chat := "6282223334444@s.whatsapp.net"

	var seen *waAdapter
	reg := dispatch.NewRegistry()
	if err := reg.Register(dispatch.RouteSpec{Name: "probe", Handler: func(ctx context.Context, cc *dispatch.CommandContext) error {
		sender, ok := cc.ReplyTransport().(followUpStickerSender)
		if !ok {
			return errors.New("tracked reply lost the follow-up surface")
		}
		adapter, ok := sender.(*waAdapter)
		if !ok {
			return errors.New("follow-up surface is not the live adapter")
		}
		seen = adapter
		return sender.SendFollowUpSticker(ctx, chat, "probe-inbound", runtimeWebP(t, 14))
	}}); err != nil {
		t.Fatal(err)
	}
	d := &dispatch.Dispatcher{Router: reg.Freeze(), Credits: credits.NewService(nil), Owner: func(string, string) bool { return true }, Reply: w}
	env := ingest.Envelope{ChatJID: chat, SenderJID: chat, MessageID: "probe-inbound", Command: "probe", Kind: ingest.KindMessage}
	if got := d.DispatchAdmitted(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
	if seen != w {
		t.Fatal("handler did not receive the live adapter through ReplyTransport")
	}
	if spec := probe.last(t); spec.Quote == nil || spec.Quote.ID != "probe-inbound" {
		t.Fatalf("quote id = %q, want the admitted inbound id", quoteID(spec.Quote))
	}
}

func quoteID(q *wapkg.ReplyKey) string {
	if q == nil {
		return ""
	}
	return q.ID
}
