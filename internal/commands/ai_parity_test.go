package commands

import (
	"bytes"
	"context"
	"errors"
	"image"
	"strings"
	"testing"
	"time"

	nativewebp "github.com/HugoSmits86/nativewebp"
	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/document"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func tinyWebPSticker(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	var buf bytes.Buffer
	if err := nativewebp.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode webp: %v", err)
	}
	return buf.Bytes()
}

// resetEnv builds a group/dm envelope for reset/control tests.
func resetEnv(chat, sender, command, raw string, args ...string) ingest.Envelope {
	return ingest.Envelope{
		MessageID: "reset-1", ChatJID: chat, SenderJID: sender,
		IsGroup:   strings.HasSuffix(chat, "@g.us"),
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: command, RawArgs: raw, Args: args,
	}
}

// callReset invokes the reset handler directly so *dispatch.UsageError stays
// observable (invokeUX converts it into the dispatcher's single reply).
func callReset(t *testing.T, h *harness, env ingest.Envelope, owner bool) error {
	t.Helper()
	route, ok := h.router.Lookup(env.Command)
	if !ok {
		t.Fatalf("route %q missing", env.Command)
	}
	cc := &dispatch.CommandContext{
		Envelope: env, IsOwner: owner,
		Timer: observability.StartTiming(env.Command, observability.ChatDM),
		Reply: h.msgr,
	}
	return route.Spec.Handler(context.Background(), cc)
}

// callRhin invokes the rhin handler directly so *dispatch.UsageError stays
// observable (invokeUX converts it into the dispatcher's single reply).
func callRhin(t *testing.T, h *harness, env ingest.Envelope, owner bool) error {
	t.Helper()
	route, ok := h.router.Lookup("rhin")
	if !ok {
		t.Fatal("rhin not registered")
	}
	cc := &dispatch.CommandContext{
		Envelope: env, IsOwner: owner,
		Timer: observability.StartTiming("rhin", observability.ChatDM),
		Reply: h.msgr,
	}
	return route.Spec.Handler(context.Background(), cc)
}

// fakeResetLister returns one GroupDetail; a non-nil err fails closed.
type fakeResetLister struct {
	detail GroupDetail
	err    error
	calls  int
}

func (f *fakeResetLister) ListGroups(context.Context) ([]GroupSummary, error) { return nil, nil }
func (f *fakeResetLister) GroupInfo(context.Context, string, string) (GroupDetail, error) {
	f.calls++
	return f.detail, f.err
}
func (f *fakeResetLister) GroupMembers(context.Context, string) ([]string, error) { return nil, nil }
func (f *fakeResetLister) LeaveGroup(context.Context, string) error               { return nil }
func (f *fakeResetLister) SendMentions(context.Context, string, string, string, string, []string) error {
	return nil
}

func seedAIMessage(t *testing.T, db *store.DB, chat string) {
	t.Helper()
	if err := db.AppendAIMessage(context.Background(), chat, "user", "user", "hi", 0); err != nil {
		t.Fatal(err)
	}
}

func countAIMessages(t *testing.T, db *store.DB, chat string) int {
	t.Helper()
	rows, err := db.ListAIMessages(context.Background(), chat, 0)
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

// TestAIParityResetCurrentGroupAdminOnly: the explicit current reset is
// group-admin/owner only, fails closed without trusted metadata, and leaves the
// rows untouched when denied.
func TestAIParityResetCurrentGroupAdminOnly(t *testing.T) {
	const group = "120363000000000000@g.us"
	for _, tc := range []struct {
		name    string
		owner   bool
		lister  GroupLister
		wantErr bool
	}{
		{"owner bypass", true, nil, false},
		{"admin allowed", false, &fakeResetLister{detail: GroupDetail{JID: group, IsUserAdmin: true}}, false},
		{"member denied", false, &fakeResetLister{detail: GroupDetail{JID: group}}, true},
		{"missing lister fails closed", false, nil, true},
		{"lister error fails closed", false, &fakeResetLister{err: errors.New("lookup failed")}, true},
		{"missing detail JID fails closed", false, &fakeResetLister{detail: GroupDetail{IsUserAdmin: true}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := rhinHarness(t)
			h.deps.GroupLister = tc.lister
			seedAIMessage(t, h.deps.DB, group)
			err := callReset(t, h, resetEnv(group, userJID, "resetaichat", "current", "current"), tc.owner)
			got := countAIMessages(t, h.deps.DB, group)
			if tc.wantErr {
				if err == nil {
					t.Fatal("denied reset returned nil")
				}
				if got != 1 {
					t.Fatalf("denied reset mutated rows: %d", got)
				}
				if len(h.msgr.replies) != 0 {
					t.Fatalf("denied reset self-replied: %v", h.msgr.replies)
				}
				return
			}
			if err != nil {
				t.Fatalf("allowed reset: %v", err)
			}
			if got != 0 {
				t.Fatalf("allowed reset left %d rows", got)
			}
		})
	}
}

// TestAIParityResetScopeAndArgs: DM self reset works, unrelated chats stay, and
// bulk/unknown args are a no-work usage error without mutation.
func TestAIParityResetScopeAndArgs(t *testing.T) {
	h, _ := rhinHarness(t)
	seedAIMessage(t, h.deps.DB, userJID)
	seedAIMessage(t, h.deps.DB, "other@s.whatsapp.net")
	if err := callReset(t, h, resetEnv(userJID, userJID, "resetaichat", "", ""), false); err != nil {
		t.Fatalf("noarg picker returned %v", err)
	}
	if countAIMessages(t, h.deps.DB, userJID) != 1 {
		t.Fatal("noarg deleted rows")
	}
	for _, arg := range []string{"private_all", "group_all", "bogus"} {
		err := callReset(t, h, resetEnv(userJID, userJID, "resetaichat", arg, arg), true)
		var usage *dispatch.UsageError
		if !errors.As(err, &usage) {
			t.Fatalf("%q returned %v, want UsageError", arg, err)
		}
		if countAIMessages(t, h.deps.DB, userJID) != 1 {
			t.Fatalf("%q mutated rows", arg)
		}
	}
	if err := callReset(t, h, resetEnv(userJID, userJID, "resetaichat", "current", "current"), false); err != nil {
		t.Fatal(err)
	}
	if countAIMessages(t, h.deps.DB, userJID) != 0 {
		t.Fatal("current reset left rows")
	}
	if countAIMessages(t, h.deps.DB, "other@s.whatsapp.net") != 1 {
		t.Fatal("current reset touched another chat")
	}
}

// failingReply keeps every captureMessenger capability but fails ReplyText.
type failingReply struct{ *captureMessenger }

func (f failingReply) ReplyText(context.Context, string, string, string, string) error {
	return context.DeadlineExceeded
}

// TestAIParityResetSendFailureMarksEffectAfterSQL: SQL happens before the reply;
// a failed reply must not re-run the delete.
func TestAIParityResetSendFailureMarksEffectAfterSQL(t *testing.T) {
	h, _ := rhinHarness(t)
	seedAIMessage(t, h.deps.DB, userJID)
	route, _ := h.router.Lookup("resetaichat")
	env := resetEnv(userJID, userJID, "resetaichat", "current", "current")
	cc := &dispatch.CommandContext{
		Envelope: env, Reply: failingReply{h.msgr},
		Timer: observability.StartTiming("resetaichat", observability.ChatDM),
	}
	err := route.Spec.Handler(context.Background(), cc)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("send failure = %v, want the cause", err)
	}
	if countAIMessages(t, h.deps.DB, userJID) != 0 {
		t.Fatal("reset did not persist before the reply")
	}
}

// TestAIParityRhinControlToggle: known controls flip live prefs and never reach
// the provider as chat; unknown freeform still chats.
func TestAIParityRhinControlToggle(t *testing.T) {
	h, provider := rhinHarness(t)
	h.deps.Env = &config.Env{}

	if err := callRhin(t, h, uxEnvelope("rhin"), true); err != nil {
		t.Fatal(err)
	}
	if len(h.msgr.replies) != 1 || !strings.Contains(h.msgr.replies[0], "RHINZERO AI") {
		t.Fatalf("noarg info card not sent: %v", h.msgr.replies)
	}
	if provider.called != 0 {
		t.Fatal("info card reached provider")
	}

	h.msgr.replies = nil
	if err := callRhin(t, h, uxEnvelope("rhin", "on"), false); err != nil {
		t.Fatal(err)
	}
	if provider.called != 0 {
		t.Fatal("known control forwarded as chat")
	}
	on, set, err := h.deps.DB.GetAIInteractiveOverride(context.Background(), ownerJID)
	if err != nil || !set || !on {
		t.Fatalf("private override = %v/%v/%v, want on", on, set, err)
	}

	h.msgr.replies = nil
	if err := callRhin(t, h, uxEnvelope("rhin", "halo bot"), true); err != nil {
		t.Fatal(err)
	}
	if provider.called != 1 {
		t.Fatalf("freeform turn provider calls = %d, want 1", provider.called)
	}
}

// TestAIParityRhinControlOwnerOnly: group/private/all/partResponse toggles are
// owner-only, and group non-admins are denied every control.
func TestAIParityRhinControlOwnerOnly(t *testing.T) {
	const group = "120363000000000000@g.us"
	h, provider := rhinHarness(t)
	for _, arg := range []string{"on-group", "off-private", "on-all", "off-partResponse"} {
		err := callRhin(t, h, uxEnvelope("rhin", arg), false)
		var usage *dispatch.UsageError
		if !errors.As(err, &usage) {
			t.Fatalf("%q non-owner returned %v, want UsageError", arg, err)
		}
	}
	if provider.called != 0 {
		t.Fatal("owner-only control reached provider")
	}

	h.deps.GroupLister = &fakeResetLister{detail: GroupDetail{JID: group}}
	env := uxEnvelope("rhin", "on")
	env.ChatJID = group
	env.IsGroup = true
	err := callRhin(t, h, env, false)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("group member control returned %v, want UsageError", err)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("denied control self-replied: %v", h.msgr.replies)
	}
}

// TestAIParityI2IAliasesRouteToEdit: the i2i aliases require an image and route
// to the editor, while generation aliases stay text generation.
func TestAIParityI2IAliasesRouteToEdit(t *testing.T) {
	h, _ := rhinHarness(t)
	for _, alias := range []string{"img2img", "i2i", "image2image", "sdimg2img"} {
		route, ok := h.router.Lookup(alias)
		if !ok {
			t.Fatalf("%q not registered", alias)
		}
		if route.Spec.Name != "imageedit" {
			t.Fatalf("%q registered on %q, want imageedit", alias, route.Spec.Name)
		}
	}
	for _, alias := range []string{"txt2img", "text2img", "stablediffusion"} {
		route, ok := h.router.Lookup(alias)
		if !ok {
			t.Fatalf("%q not registered", alias)
		}
		if route.Spec.Name != "txt2img" {
			t.Fatalf("%q registered on %q, want txt2img", alias, route.Spec.Name)
		}
	}
}

// TestAIParityCurrentStickerIsVisionInput: a current sticker reaches the model
// as a real decoded image, not an empty turn.
func TestAIParityCurrentStickerIsVisionInput(t *testing.T) {
	h, provider := rhinHarness(t)
	h.deps.DownloadMedia = mediaDownload(tinyWebPSticker(t), "image/webp")
	env := uxEnvelope("rhin", "apa ini")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaSticker, MimeType: "image/webp"}
	if err := invokeUX(t, h, env, true); err != nil {
		t.Fatal(err)
	}
	if provider.called != 1 {
		t.Fatalf("provider calls = %d", provider.called)
	}
	if len(provider.req.Messages) == 0 {
		t.Fatal("no request messages")
	}
}

// TestAIParitySanitizedTurn: mention-only text does not leak to the provider and
// normal text/email survives sanitization.
func TestAIParitySanitizedTurn(t *testing.T) {
	h, provider := rhinHarness(t)
	env := uxEnvelope("rhin", "halo @6281234567890 email a@b.com")
	if err := invokeUX(t, h, env, true); err != nil {
		t.Fatal(err)
	}
	if provider.called != 1 {
		t.Fatalf("provider calls = %d", provider.called)
	}
	body := ""
	for _, m := range provider.req.Messages {
		body += m.Text + "\n"
	}
	if strings.Contains(body, "6281234567890") {
		t.Fatalf("mention digits leaked into provider prompt: %s", body)
	}
	if !strings.Contains(body, "a@b.com") {
		t.Fatalf("natural email stripped: %s", body)
	}

	provider.called = 0
	mentionOnly := uxEnvelope("rhin", "@6281234567890")
	err := callRhin(t, h, mentionOnly, true)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("mention-only returned %v, want UsageError", err)
	}
	if provider.called != 0 {
		t.Fatal("mention-only reached provider")
	}
}

// TestAIParityRhinControlWithMediaStillControls: an explicit control token is
// handled even when media/quoted context is present, never forwarded as chat.
func TestAIParityRhinControlWithMediaStillControls(t *testing.T) {
	h, provider := rhinHarness(t)
	env := uxEnvelope("rhin", "off")
	env.Quoted = &ingest.QuotedMessage{Text: "halo bot"}
	if err := callRhin(t, h, env, false); err != nil {
		t.Fatal(err)
	}
	if provider.called != 0 {
		t.Fatal("control with quote reached provider")
	}
	on, set, err := h.deps.DB.GetAIInteractiveOverride(context.Background(), ownerJID)
	if err != nil || !set || on {
		t.Fatalf("override = %v/%v/%v, want off", on, set, err)
	}
}

// TestAIParityControlScopeExistingOverrides covers v1 ai.js:225-246: the scoped
// toggles write the global default AND matching existing overrides, leaving
// unrelated scope rows untouched and preserving every other field.
func TestAIParityControlScopeExistingOverrides(t *testing.T) {
	h, _ := rhinHarness(t)
	ctx := context.Background()
	const other = "628777777777@s.whatsapp.net"
	if err := h.deps.DB.SetAIInteractiveOverride(ctx, other, false); err != nil {
		t.Fatal(err)
	}

	// Private scope: default + the issuing user's own override only.
	if err := callRhin(t, h, uxEnvelope("rhin", "on-private"), true); err != nil {
		t.Fatal(err)
	}
	if !h.deps.Config.Snapshot().Cfg.AIInteractive.Private {
		t.Fatal("private default not on")
	}
	if on, set, err := h.deps.DB.GetAIInteractiveOverride(ctx, ownerJID); err != nil || !set || !on {
		t.Fatalf("owner override = %v/%v/%v, want on", on, set, err)
	}
	if on, set, err := h.deps.DB.GetAIInteractiveOverride(ctx, other); err != nil || !set || on {
		t.Fatalf("unrelated override = %v/%v/%v, want untouched off", on, set, err)
	}

	// All scope: default both + every existing user/group override.
	const group = "120363000000000000@g.us"
	off := false
	if err := h.deps.DB.SetGroupFeature(ctx, group, func(f *store.GroupFeatures) { f.AIInteractive = &off }); err != nil {
		t.Fatal(err)
	}
	if err := callRhin(t, h, uxEnvelope("rhin", "on-all"), true); err != nil {
		t.Fatal(err)
	}
	snap := h.deps.Config.Snapshot().Cfg.AIInteractive
	if !snap.Private || !snap.Group {
		t.Fatalf("all-default = %+v, want both on", snap)
	}
	for _, jid := range []string{ownerJID, other} {
		if on, set, err := h.deps.DB.GetAIInteractiveOverride(ctx, jid); err != nil || !set || !on {
			t.Fatalf("%s override = %v/%v/%v, want on", jid, on, set, err)
		}
	}
	if f, err := h.deps.DB.GetGroupFeatures(ctx, group); err != nil || f.AIInteractive == nil || !*f.AIInteractive {
		t.Fatalf("group override = %+v/%v, want on", f, err)
	}
}

// TestAIParityControlGroupScope: a group invocation pins that group's existing
// override plus the global group default.
func TestAIParityControlGroupScope(t *testing.T) {
	const group = "120363000000000000@g.us"
	h, _ := rhinHarness(t)
	ctx := context.Background()
	off := false
	if err := h.deps.DB.SetGroupFeature(ctx, group, func(f *store.GroupFeatures) { f.AIInteractive = &off }); err != nil {
		t.Fatal(err)
	}
	env := uxEnvelope("rhin", "on-group")
	env.ChatJID, env.IsGroup = group, true
	if err := callRhin(t, h, env, true); err != nil {
		t.Fatal(err)
	}
	if !h.deps.Config.Snapshot().Cfg.AIInteractive.Group {
		t.Fatal("group default not on")
	}
	if f, err := h.deps.DB.GetGroupFeatures(ctx, group); err != nil || f.AIInteractive == nil || !*f.AIInteractive {
		t.Fatalf("group override = %+v/%v, want on", f, err)
	}
}

// TestAIParityCurrentStickerPayload proves the actual webp bytes reach the
// provider as an image input, not just "a call happened".
func TestAIParityCurrentStickerPayload(t *testing.T) {
	h, provider := rhinHarness(t)
	webp := tinyWebPSticker(t)
	h.deps.DownloadMedia = mediaDownload(webp, "image/webp")
	env := uxEnvelope("rhin", "apa ini")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaSticker, MimeType: "image/webp"}
	if err := invokeUX(t, h, env, true); err != nil {
		t.Fatal(err)
	}
	var part *ai.MediaPart
	for _, m := range provider.req.Messages {
		if len(m.ImageInputs) > 0 {
			part = &m.ImageInputs[0]
		}
	}
	if part == nil || part.MimeType != "image/webp" || !bytes.Equal(part.Data, webp) {
		t.Fatalf("sticker image input = %+v, want webp bytes", part)
	}
}

// TestAIParityImageDocumentPayload proves an image-MIME document is a vision
// input (real decoded MIME, not the declared document type).
func TestAIParityImageDocumentPayload(t *testing.T) {
	h, provider := rhinHarness(t)
	png := realPNG(t, 24, 24)
	h.deps.DownloadMedia = mediaDownload(png, "image/png")
	env := uxEnvelope("rhin", "apa ini")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaDocument, MimeType: "image/png", FileName: "x.png"}
	if err := invokeUX(t, h, env, true); err != nil {
		t.Fatal(err)
	}
	var part *ai.MediaPart
	for _, m := range provider.req.Messages {
		if len(m.ImageInputs) > 0 {
			part = &m.ImageInputs[0]
		}
	}
	if part == nil || part.MimeType != "image/png" || !bytes.Equal(part.Data, png) {
		t.Fatalf("image-document input = %+v, want png bytes", part)
	}
}

// TestAIParityPDFDocumentContext proves a PDF leaf feeds the extracted text
// into the prompt through the shared document extractor seam.
func TestAIParityPDFDocumentContext(t *testing.T) {
	h, provider := rhinHarness(t)
	h.deps.DownloadMedia = mediaDownload(samplePDF, "application/pdf")
	prev := newDocumentExtractor
	newDocumentExtractor = func() *document.Extractor {
		return &document.Extractor{Run: func(_ context.Context, bin string, _ ...string) ([]byte, []byte, error) {
			if strings.HasSuffix(bin, "pdfinfo") {
				return []byte("Pages: 1\n"), nil, nil
			}
			return []byte("isi dokumen rahasia"), nil, nil
		}}
	}
	t.Cleanup(func() { newDocumentExtractor = prev })
	env := uxEnvelope("rhin", "ringkas dong")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaDocument, MimeType: "application/pdf", FileName: "a.pdf"}
	if err := callRhin(t, h, env, true); err != nil {
		t.Fatal(err)
	}
	body := ""
	for _, m := range provider.req.Messages {
		body += m.Text + "\n"
	}
	if !strings.Contains(body, "[DOCUMENT TEXT") || !strings.Contains(body, "isi dokumen rahasia") {
		t.Fatalf("document context missing: %s", body)
	}
}

// TestAIParityPDFDocumentContextClamped proves a >30k PDF extraction is capped
// by document.ContextText while the untrusted block markers stay intact.
func TestAIParityPDFDocumentContextClamped(t *testing.T) {
	h, _ := rhinHarness(t)
	h.deps.DownloadMedia = mediaDownload(samplePDF, "application/pdf")
	prev := newDocumentExtractor
	newDocumentExtractor = func() *document.Extractor {
		return &document.Extractor{Run: func(_ context.Context, bin string, _ ...string) ([]byte, []byte, error) {
			if strings.HasSuffix(bin, "pdfinfo") {
				return []byte("Pages: 1\n"), nil, nil
			}
			return []byte(strings.Repeat("x", document.MaxContextChars+20_000)), nil, nil
		}}
	}
	t.Cleanup(func() { newDocumentExtractor = prev })
	env := uxEnvelope("rhin", "ringkas dong")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaDocument, MimeType: "application/pdf", FileName: "a.pdf"}
	text, err := h.deps.extractAIDocument(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	const open, close = "[DOCUMENT TEXT: a.pdf]\n", "\n[/DOCUMENT TEXT]"
	if !strings.HasPrefix(text, open) || !strings.HasSuffix(text, close) {
		t.Fatalf("untrusted block markers lost: %q", text[:min(len(text), 80)])
	}
	body := strings.TrimSuffix(strings.TrimPrefix(text, open), close)
	if n := len([]rune(body)); n != document.MaxContextChars {
		t.Fatalf("document context = %d runes, want %d", n, document.MaxContextChars)
	}
}

// TestAIParityCurrentAudioTranscript proves an attached voice note is
// transcribed into the prompt once, with no image input.
func TestAIParityCurrentAudioTranscript(t *testing.T) {
	h, provider := rhinHarness(t)
	var calls int
	fakeQuotedVoiceProvider(t, h, `{"text":"isi vn current"}`, nil, &calls)
	h.deps.DownloadMedia = mediaDownload(quotedAudioBytes(), "audio/ogg")
	env := uxEnvelope("rhin", "")
	env.Media = ingest.MediaInfo{Kind: ingest.MediaVoiceNote, MimeType: "audio/ogg", Seconds: 2}
	if err := callRhin(t, h, env, true); err != nil {
		t.Fatal(err)
	}
	body := ""
	images := 0
	for _, m := range provider.req.Messages {
		body += m.Text + "\n"
		images += len(m.ImageInputs)
	}
	if !strings.Contains(body, "[VOICE NOTE TRANSCRIPT]") || !strings.Contains(body, "isi vn current") {
		t.Fatalf("current transcript missing: %s", body)
	}
	if images != 0 {
		t.Fatalf("audio turn carried %d image inputs", images)
	}
	if calls != 1 {
		t.Fatalf("transcribe calls = %d", calls)
	}
}

// TestAIParityI2IAliasCost pins the typed alias cost (not flattened).
func TestAIParityI2IAliasCost(t *testing.T) {
	for alias, want := range map[string]int{
		"txt2img": 35, "stablediffusion": 35,
		"imageedit": 20, "i2i": 40, "img2img": 40, "image2image": 40, "sdimg2img": 40,
	} {
		if got := credits.CommandCost(alias).Cost; got != want {
			t.Fatalf("%s cost = %d, want %d", alias, got, want)
		}
	}
}

// TestAIParityImageEditStickerOutput proves a sticker source becomes a real
// WebP sticker after the edit (PNG input to the editor, sticker out, no image).
func TestAIParityImageEditStickerOutput(t *testing.T) {
	ih := newAIIntegrityHarness(t)
	webp := tinyWebPSticker(t)
	ih.download = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return webp, "image/webp", nil
	}
	ih.edits.reply = ai.ImageEditResponse{Data: realPNG(t, 24, 24), MimeType: "image/png"}
	env := ingest.Envelope{Media: ingest.MediaInfo{Kind: ingest.MediaSticker, MimeType: "image/webp"}}
	if err := ih.invoke(t, "imageedit", "bikin lucu", env); err != nil {
		t.Fatal(err)
	}
	if len(ih.edits.calls) != 1 {
		t.Fatalf("editor calls = %d", len(ih.edits.calls))
	}
	if got := ih.edits.calls[0].Image.Data; !bytes.HasPrefix(got, []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatalf("editor input is not the PNG re-encode: %x", got[:min(4, len(got))])
	}
	if len(ih.media.stickers) != 1 {
		t.Fatalf("sticker sends = %d, want 1", len(ih.media.stickers))
	}
	if !bytes.HasPrefix(ih.media.stickers[0], []byte("RIFF")) {
		t.Fatal("sticker output is not WebP")
	}
	if len(ih.media.images) != 0 {
		t.Fatalf("sticker edit also sent %d images", len(ih.media.images))
	}
}

// TestAIParityImageEditAnimatedStickerRefused: animated stickers are rejected
// without touching the editor.
func TestAIParityImageEditAnimatedStickerRefused(t *testing.T) {
	ih := newAIIntegrityHarness(t)
	env := ingest.Envelope{Media: ingest.MediaInfo{Kind: ingest.MediaAnimatedSticker, MimeType: "image/webp"}}
	var usage *dispatch.UsageError
	if err := ih.invoke(t, "imageedit", "bikin lucu", env); !errors.As(err, &usage) {
		t.Fatalf("animated sticker returned %v, want UsageError", err)
	}
	if len(ih.edits.calls) != 0 {
		t.Fatal("animated sticker reached the editor")
	}
	if len(ih.media.stickers) != 0 {
		t.Fatal("animated sticker sent output")
	}
}
