// sticker_runtime_regression_test.go — device-report regression tests for the
// passive sticker reply and the post-AI sticker surprise. Unlike
// sticker_reply_test.go these never inject a followUpStore: the boot-time
// a.packCache (a real pack.Store on t.TempDir) is populated with a valid WebP
// through the same Capture path the bot-produced send hook uses.
package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HugoSmits86/nativewebp"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func runtimeWebP(t *testing.T, tag byte) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 24, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 24; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: tag, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := nativewebp.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode webp: %v", err)
	}
	return buf.Bytes()
}

func followUpCalls(s *stickerReplyCapture) []followUpCall { return s.followUpSenderFake.snapshot() }

func callKind(calls []followUpCall) string {
	if len(calls) == 0 {
		return ""
	}
	return calls[0].kind
}

// runtimePool captures one valid sticker into the REAL boot pack cache for
// chat and reports its byte payload.
func runtimePool(t *testing.T, a *App, chat string, tag byte) []byte {
	t.Helper()
	webp := runtimeWebP(t, tag)
	if a.packCache == nil {
		t.Fatal("boot did not open the pack cache")
	}
	if err := a.packCache.Capture(context.Background(), chat, webp); err != nil {
		t.Fatalf("capture into real pool: %v", err)
	}
	return webp
}

// TestStickerRuntimeRealPoolDMQuoted reproduces the device report end to end:
// an inbound DM sticker is answered with one quoted sticker read from the real
// per-chat pool, zero AI provider work and zero credit, and a redelivery is a
// duplicate with no second send.
func TestStickerRuntimeRealPoolDMQuoted(t *testing.T) {
	a, sender, _ := stickerApp(t)
	a.followUp.store = nil // production shape: only a.packCache serves candidates
	chat, senderJID := "6282223334444@s.whatsapp.net", "6282223334444@s.whatsapp.net"
	webp := runtimePool(t, a, chat, 1)
	provider := &offlineCaptureProvider{reply: "must not be used"}
	wireOfflineProvider(t, a, provider)
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Cfg.AIInteractive.Private = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	evt := stickerEvent("runtime-dm", chat, senderJID, false, nil)
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
		t.Fatalf("result = %v, want OK", got)
	}
	calls := sender.snapshot()
	if len(calls) != 1 || calls[0].kind != "sticker" {
		t.Fatalf("sends = %d (kind %q), want one sticker", len(calls), callKind(calls))
	}
	if calls[0].chat != chat || calls[0].quote != "runtime-dm" || string(calls[0].webp) != string(webp) {
		t.Fatalf("send = chat:%v quote:%v bytes:%d, want quoted same-chat webp", calls[0].chat == chat, calls[0].quote == "runtime-dm", len(calls[0].webp))
	}
	if env, ok := sender.replyEnvelope(); !ok || env.MessageID != "runtime-dm" || env.ChatJID != chat {
		t.Fatalf("quote envelope = %+v ok=%v", env, ok)
	}
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if len(sender.snapshot()) != 1 {
		t.Fatal("redelivery sent a second sticker")
	}
	if rows := passiveLedger(t, a); len(rows) != 0 {
		t.Fatalf("ledger = %+v, want zero cost for a passive sticker reply", rows)
	}
	if len(provider.reqs) != 0 {
		t.Fatalf("AI provider calls = %d, want zero for a passive sticker reply", len(provider.reqs))
	}
}

// TestStickerRuntimeDMWrappedKinds pins the real ingest wrapper variants the
// pinned Whatsmeow delivers: an ephemeral-wrapped sticker still replies, while
// our own device-sent copy is never treated as a foreign sticker frame.
func TestStickerRuntimeDMWrappedKinds(t *testing.T) {
	a, sender, _ := stickerApp(t)
	a.followUp.store = nil
	chat := "6282223334444@s.whatsapp.net"
	_ = runtimePool(t, a, chat, 7)

	leaf := &waE2E.Message{StickerMessage: &waE2E.StickerMessage{}}
	ephemeral := dmEvent("runtime-wrapped-ephemeral", chat, chat, "")
	ephemeral.Message = &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: leaf}}
	if got := a.HandleInboundMessage(context.Background(), ephemeral); got != dispatch.ResultOK {
		t.Fatalf("ephemeral result = %v, want OK", got)
	}
	if len(sender.snapshot()) != 1 {
		t.Fatalf("ephemeral sends = %d, want one", len(sender.snapshot()))
	}

	own := dmEvent("runtime-wrapped-device", chat, chat, "")
	own.Info.IsFromMe = true
	own.Message = &waE2E.Message{DeviceSentMessage: &waE2E.DeviceSentMessage{DestinationJID: proto.String(chat), Message: leaf}}
	if got := a.HandleInboundMessage(context.Background(), own); got != dispatch.ResultOK {
		t.Fatalf("device-sent result = %v, want OK", got)
	}
	if len(sender.snapshot()) != 1 {
		t.Fatalf("device-sent copy replied: %d sends", len(sender.snapshot()))
	}
}

// TestStickerRuntimeRealPoolGroupReplyAndMention covers the verified group
// gates in the real group namespace: quote/mention by the bot PN or LID, plus
// same-digit spoof, foreign mention and missing-identity rejections.
func TestStickerRuntimeRealPoolGroupReplyAndMention(t *testing.T) {
	for _, tc := range []struct {
		name            string
		ci              *waE2E.ContextInfo
		missingIdentity bool
		want            int
	}{
		{"reply-PN", quotedCtx("628123456789:12@s.whatsapp.net"), false, 1},
		{"reply-LID", quotedCtx("998877@lid"), false, 1},
		{"mention-PN", &waE2E.ContextInfo{MentionedJID: []string{"628123456789@s.whatsapp.net"}}, false, 1},
		{"mention-LID", &waE2E.ContextInfo{MentionedJID: []string{"998877@lid"}}, false, 1},
		{"digit-spoof", quotedCtx("998877@s.whatsapp.net"), false, 0},
		{"foreign-mention", &waE2E.ContextInfo{MentionedJID: []string{"628000000000@s.whatsapp.net"}}, false, 0},
		{"missing-identity", quotedCtx("628123456789@s.whatsapp.net"), true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, sender, _ := stickerApp(t)
			a.followUp.store = nil
			chat := "120363000000000055@g.us"
			_ = runtimePool(t, a, chat, 2)
			if tc.missingIdentity {
				a.pending.cmdDeps.BotJID, a.pending.botLID = "", ""
			}
			evt := stickerEvent("runtime-group-"+tc.name, chat, "6282223334444@s.whatsapp.net", true, tc.ci)
			if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
				t.Fatalf("result = %v, want OK", got)
			}
			calls := sender.snapshot()
			if len(calls) != tc.want {
				t.Fatalf("sends = %d, want %d", len(calls), tc.want)
			}
			if tc.want != 0 && calls[0].chat != chat {
				t.Fatalf("send chat = %q, want the same group", calls[0].chat)
			}
		})
	}
}

// TestStickerRuntimeRealPoolMissingStaysSilent pins the honest silent outcome
// when the real pool has no candidate for the chat (no capture, no legacy) and
// when a foreign chat's capture is not visible.
func TestStickerRuntimeRealPoolMissingStaysSilent(t *testing.T) {
	t.Run("empty pool", func(t *testing.T) {
		a, sender, _ := stickerApp(t)
		a.followUp.store = nil
		evt := stickerEvent("runtime-empty", "6282223334444@s.whatsapp.net", "6282223334444@s.whatsapp.net", false, nil)
		if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
			t.Fatalf("result = %v, want OK", got)
		}
		if len(sender.snapshot()) != 0 {
			t.Fatalf("sent %d with an empty real pool", len(sender.snapshot()))
		}
	})
	t.Run("banned sender", func(t *testing.T) {
		a, sender, _ := stickerApp(t)
		a.followUp.store = nil
		chat, senderJID := "6282223334444@s.whatsapp.net", "6285555555555@s.whatsapp.net"
		_ = runtimePool(t, a, chat, 6)
		if err := a.Store.SetBanned(context.Background(), senderJID, time.Now().Add(time.Hour).UnixMilli()); err != nil {
			t.Fatal(err)
		}
		evt := stickerEvent("runtime-banned", chat, senderJID, false, nil)
		if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
			t.Fatalf("result = %v, want OK", got)
		}
		if len(sender.snapshot()) != 0 {
			t.Fatal("banned sender got a sticker reply")
		}
	})
	t.Run("foreign chat scoped out", func(t *testing.T) {
		a, sender, _ := stickerApp(t)
		a.followUp.store = nil
		_ = runtimePool(t, a, "6283334445555@s.whatsapp.net", 3)
		evt := stickerEvent("runtime-foreign", "6282223334444@s.whatsapp.net", "6282223334444@s.whatsapp.net", false, nil)
		a.HandleInboundMessage(context.Background(), evt)
		if len(sender.snapshot()) != 0 {
			t.Fatal("another chat's sticker leaked")
		}
	})
}

// TestStickerFollowUpRealPoolForcedHitAndCooldown runs the actual auto-AI DM
// turn (real runtime route, real engine provider seam) with the 12% roll forced
// to hit, so the reply text is followed by one sticker read from the real pool.
// The miss path and the 3-minute global cooldown stay text-only.
func TestStickerFollowUpRealPoolForcedHitAndCooldown(t *testing.T) {
	a, _ := e2eApp(t)
	sender := &stickerReplyCapture{}
	a.Dispatcher.Reply = sender
	wirePassive(t, a, "jawaban santai", false)
	chat, user := passiveChat, passiveUser
	_ = runtimePool(t, a, chat, 4)

	a.followUp.rng = func() float64 { return 0 } // forced deterministic hit
	a.followUp.now = time.Now
	a.followUp.wait = func(context.Context, time.Duration) error { return nil }

	if got := a.HandleInboundMessage(context.Background(), dmEvent("follow-hit", chat, user, "halo bot")); got != dispatch.ResultOK {
		t.Fatalf("AI turn result = %v, want OK", got)
	}
	if texts := sender.snapshot(); len(texts) != 1 || texts[0] != "jawaban santai" {
		t.Fatalf("texts = %v, want the normal reply", texts)
	}
	calls := followUpCalls(sender)
	if len(calls) != 1 || calls[0].kind != "sticker" {
		t.Fatalf("follow-up sends = %d, want one sticker", len(calls))
	}
	if calls[0].chat != chat || calls[0].quote != "follow-hit" {
		t.Fatalf("follow-up = chat:%v quote:%v, want same-chat quoted sticker", calls[0].chat == chat, calls[0].quote == "follow-hit")
	}

	ledger := passiveLedger(t, a)
	if len(ledger) != 1 || ledger[0].Cost != 1 || ledger[0].Status != "committed" {
		t.Fatalf("ledger = %+v, want exactly one committed cost-1 AI text", ledger)
	}

	// One AI turn means the sticker send must not have been recaptured into
	// the pool, so a second forced hit inside the cooldown also stays silent.
	cands, err := a.packCache.FollowUpCandidates(context.Background(), chat, stickerFollowUpCandidateLimit)
	if err != nil || len(cands) != 1 {
		t.Fatalf("pool after follow-up = %+v (err %v), want one uncaptured sticker", cands, err)
	}
	if got := a.HandleInboundMessage(context.Background(), dmEvent("follow-cool", chat, user, "lagi")); got != dispatch.ResultOK {
		t.Fatalf("second AI turn result = %v, want OK", got)
	}
	if got := len(followUpCalls(sender)); got != 1 {
		t.Fatalf("cooldown sends = %d, want still 1", got)
	}
}

// TestStickerFollowUpRealPoolGroupHit is the group casual-chat counterpart: a
// real bot-mention trigger runs the wrapped AI route and appends one sticker
// from the same group's real pool.
func TestStickerFollowUpRealPoolGroupHit(t *testing.T) {
	a, _ := e2eApp(t)
	sender := &stickerReplyCapture{}
	a.Dispatcher.Reply = sender
	wirePassive(t, a, "jawaban grup", false)
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Cfg.AIInteractive.Group = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	chat := "120363000000000055@g.us"
	_ = runtimePool(t, a, chat, 8)
	a.pending.cmdDeps.BotJID = a.Env.WAPhoneNumber + "@s.whatsapp.net"

	a.followUp.rng = func() float64 { return 0 }
	a.followUp.now = time.Now
	a.followUp.wait = func(context.Context, time.Duration) error { return nil }

	evt := groupEvent("follow-group", chat, passiveUser, "halo bot")
	evt.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("halo bot"),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{a.pending.cmdDeps.BotJID}},
	}}
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
		t.Fatalf("group AI turn = %v, want OK", got)
	}
	if texts := sender.snapshot(); len(texts) != 1 {
		t.Fatalf("texts = %v, want the normal group reply", texts)
	}
	calls := followUpCalls(sender)
	if len(calls) != 1 || calls[0].chat != chat || calls[0].quote != "follow-group" {
		t.Fatalf("group follow-up = %d sends (chat:%v quote:%v), want one same-chat quoted sticker",
			len(calls), len(calls) == 1 && calls[0].chat == chat, len(calls) == 1 && calls[0].quote == "follow-group")
	}
}

// TestStickerRuntimeImportedLegacyPool covers the real opt-in legacy path with
// a synthetic staging copy imported into the boot cache: enabled entries are
// served from a chat with no private capture, disabled entries stay preserved
// but are never candidates, and the reply uses the imported bytes.
func TestStickerRuntimeImportedLegacyPool(t *testing.T) {
	a, sender, _ := stickerApp(t)
	a.followUp.store = nil
	enabledA, enabledB, disabled := runtimeWebP(t, 21), runtimeWebP(t, 22), runtimeWebP(t, 23)
	src := writeLegacyStaging(t, []legacyStagingItem{
		{webp: enabledA, active: true},
		{webp: enabledB, active: true},
		{webp: disabled, active: true, disabled: true},
	})
	target := filepath.Join(a.Env.AuthDir, "sticker-pack")
	rep, err := pack.ImportLegacy(context.Background(), pack.LegacyImportOptions{
		SourceDir: src, TargetDir: target, Apply: true, AllowSharedLegacy: true,
	})
	if err != nil || !rep.Applied || rep.Candidates != 3 || rep.Imported != 3 || rep.ImportedDisabled != 1 {
		t.Fatalf("legacy import = %+v (err %v), want 3 imported with 1 disabled (Imported counts disabled)", rep, err)
	}

	chat := "6287777777777@s.whatsapp.net"
	cands, err := a.packCache.FollowUpCandidates(context.Background(), chat, stickerFollowUpCandidateLimit)
	if err != nil || len(cands) != 2 {
		t.Fatalf("legacy candidates = %+v (err %v), want only the 2 enabled", cands, err)
	}
	got := map[string]bool{}
	for _, c := range cands {
		got[c.Hash] = true
	}
	if !got[sha256HexOf(enabledA)] || !got[sha256HexOf(enabledB)] || got[sha256HexOf(disabled)] {
		t.Fatalf("legacy candidate set = %+v, want enabled only", got)
	}
	if _, err := a.packCache.Sticker(context.Background(), chat, sha256HexOf(disabled)); err == nil {
		t.Fatal("disabled legacy sticker was served")
	}

	evt := stickerEvent("runtime-legacy", chat, chat, false, nil)
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
		t.Fatalf("result = %v, want OK", got)
	}
	calls := sender.snapshot()
	if len(calls) != 1 {
		t.Fatalf("sends = %d, want one legacy sticker", len(calls))
	}
	if string(calls[0].webp) != string(enabledA) && string(calls[0].webp) != string(enabledB) {
		t.Fatalf("legacy reply bytes are not an enabled sticker")
	}
	if len(sender.snapshot()) != 1 {
		t.Fatal("legacy reply replayed")
	}
}

type legacyStagingItem struct {
	webp     []byte
	active   bool
	disabled bool
}

func sha256HexOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// writeLegacyStaging writes the minimal v1 staging copy ImportLegacy validates:
// index.json + packs.json with exactly one explicit default pack + files/.
func writeLegacyStaging(t *testing.T, items []legacyStagingItem) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	var index []map[string]any
	var packItems []map[string]any
	for _, item := range items {
		hash := sha256HexOf(item.webp)
		if err := os.WriteFile(filepath.Join(root, "files", hash+".webp"), item.webp, 0o600); err != nil {
			t.Fatal(err)
		}
		index = append(index, map[string]any{
			"hash": hash, "file": "files/" + hash + ".webp", "path": "files/" + hash + ".webp",
			"active": item.active, "disabled": item.disabled,
		})
		packItems = append(packItems, map[string]any{
			"hash": hash, "emoji": "🦏", "isAnimated": false, "active": item.active, "disabled": item.disabled,
		})
	}
	writeLegacyJSON(t, filepath.Join(root, "index.json"), map[string]any{"stickers": index})
	writeLegacyJSON(t, filepath.Join(root, "packs.json"), map[string]any{"packs": []any{map[string]any{
		"id": "rhinzu-default-pack", "uuid": "11111111-2222-3333-4444-555555555555",
		"name": "legacy test", "publisher": "rinz", "isDefault": true, "items": packItems,
	}}})
	return root
}

func writeLegacyJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
func TestStickerFollowUpRealPoolMissKeepsTextOnly(t *testing.T) {
	a, _ := e2eApp(t)
	sender := &stickerReplyCapture{}
	a.Dispatcher.Reply = sender
	wirePassive(t, a, "jawaban biasa", false)
	_ = runtimePool(t, a, passiveChat, 5)

	var rolled atomic.Bool
	a.followUp.rng = func() float64 { rolled.Store(true); return 0.9 } // deterministic miss
	a.followUp.now = time.Now
	a.followUp.wait = func(context.Context, time.Duration) error { return nil }

	if got := a.HandleInboundMessage(context.Background(), dmEvent("follow-miss", passiveChat, passiveUser, "halo")); got != dispatch.ResultOK {
		t.Fatalf("AI turn result = %v, want OK", got)
	}
	if texts := sender.snapshot(); len(texts) != 1 {
		t.Fatalf("texts = %v, want one reply", texts)
	}
	if !rolled.Load() {
		t.Fatal("chance roll never ran")
	}
	if got := len(followUpCalls(sender)); got != 0 {
		t.Fatalf("miss sent %d stickers", got)
	}
	if ledger := passiveLedger(t, a); len(ledger) != 1 {
		t.Fatalf("ledger = %+v, want only the AI text charge", ledger)
	}
}
