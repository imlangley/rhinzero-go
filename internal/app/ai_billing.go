package app

// ai_billing.go - trusted passive-AI pricing origin.
//
// v1 interactive.js:1705 prices the passive AI turn as
// `aiInput.image || cht?.type === "audio" ? 5 : 1`, where aiInput.image is the
// ACTUAL selected vision leaf (current image/sticker/image-document first, then
// the quoted one) and cht.type is the CURRENT message only. A quoted audio note
// is transcribed but does not make the turn cost 5. Explicit `.rhin`, aliases,
// reactions and the offline responder never inherit this passive override.
//
// The classification mirrors commands.collectImages/aiImageLeaf and
// commands.mediaImageLike; it reads metadata only and never downloads.

import (
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

const (
	passiveAIImageCost = 5
	passiveAITextCost  = 1
)

// passiveVisionLeaf reports whether mi is a vision input: image, sticker
// (still/animated) or image-MIME document.
func passiveVisionLeaf(mi ingest.MediaInfo) bool {
	switch mi.Kind {
	case ingest.MediaImage, ingest.MediaSticker, ingest.MediaAnimatedSticker:
		return true
	case ingest.MediaDocument:
		return strings.HasPrefix(strings.ToLower(mi.MimeType), "image/")
	}
	return false
}

// passiveAICost returns the v1 passive price for the selected input.
func passiveAICost(env ingest.Envelope) int {
	if passiveVisionLeaf(env.Media) {
		return passiveAIImageCost
	}
	if env.Quoted != nil && passiveVisionLeaf(env.Quoted.Media) {
		return passiveAIImageCost
	}
	if env.Media.Kind == ingest.MediaAudio || env.Media.Kind == ingest.MediaVoiceNote {
		return passiveAIImageCost
	}
	return passiveAITextCost
}

// passiveAIAdmission returns the trusted cost override for an auto-AI turn, or
// nil when the frame is explicit/offline/reaction and must keep its route cost.
func (a *App) passiveAIAdmission(env ingest.Envelope, autoAI, offline bool) *dispatch.Admission {
	if !autoAI || offline || env.Kind == ingest.KindReaction {
		return nil
	}
	return &dispatch.Admission{CostSpec: &credits.CostSpec{
		Cost:     passiveAICost(env),
		Category: "ai",
	}}
}

// burstEligible reports whether a passive auto-AI frame may wait in the chat's
// coalescing burst instead of starting its own turn. Only passive (auto-AI)
// frames qualify: commands, reactions, offline, custom/autofeature rewrites and
// control tokens keep their own turn. Supported media (image/sticker/image-doc,
// PDF, audio/voice note) joins the burst because the handler consumes each
// source's own leaf; video/contact and other unsupported media keep their own
// turn (they contribute nothing to the AI input).
func (a *App) burstEligible(env ingest.Envelope, admission *dispatch.Admission, offline bool) bool {
	if admission == nil || offline || env.Kind != ingest.KindMessage {
		return false
	}
	if env.IsEdit || env.IsViewOnce || env.IsGroupStatusMention {
		return false
	}
	if env.Media.Kind != ingest.MediaNone && !burstMediaSupported(env.Media) {
		return false
	}
	if env.SenderJID == "" || credits.CanonicalUserJID(env.SenderJID) == "" {
		return false
	}
	text := strings.TrimSpace(env.RawArgs)
	if text == "" && env.Media.Kind == ingest.MediaNone {
		return false
	}
	if text != "" && passiveControlToken(text) {
		return false
	}
	return true
}

// burstMediaSupported lists the media kinds the AI turn can consume per source.
func burstMediaSupported(mi ingest.MediaInfo) bool {
	switch mi.Kind {
	case ingest.MediaImage, ingest.MediaSticker, ingest.MediaAnimatedSticker,
		ingest.MediaAudio, ingest.MediaVoiceNote:
		return true
	case ingest.MediaDocument:
		mime := strings.ToLower(strings.TrimSpace(mi.MimeType))
		return strings.HasPrefix(mime, "image/") || mime == "application/pdf"
	}
	return false
}

// aiBurstMediaBytes bounds one burst's metadata-known media so a legitimate
// individually-valid frame is split into its own burst instead of failing the
// whole turn. The handler still enforces the REAL bytes when metadata is
// missing, and the per-image safety limit (vision.MaxImageBytes) is unchanged.
//
// shortcut: keep in sync with commands.burstMaxImageBytes (12 MiB).
const aiBurstMediaBytes = 12 << 20

// burstFrameBytes is one frame's own current media size as known at admission.
func burstFrameBytes(env ingest.Envelope) int64 {
	if burstMediaSupported(env.Media) {
		return int64(min(env.Media.Size, uint64(aiBurstMediaBytes+1)))
	}
	return 0
}

// burstQuoteMediaBytes is the SHARED quoted leaf size, counted once per burst.
func burstQuoteMediaBytes(env ingest.Envelope) int64 {
	if env.Quoted != nil && burstMediaSupported(env.Quoted.Media) {
		return int64(min(env.Quoted.Media.Size, uint64(aiBurstMediaBytes+1)))
	}
	return 0
}

// burstQuoteKey is the quote identity a burst must share: an identical quoted
// stanza from the identical quoted participant. A quote without a stanza id is
// never mergeable (it can only match itself), and no quote matches only no
// quote.
func burstQuoteKey(env ingest.Envelope) string {
	q := env.Quoted
	if q == nil {
		return ""
	}
	if q.StanzaID == "" {
		return "msg:" + env.MessageID
	}
	return "id:" + q.StanzaID + "|" + credits.CanonicalUserJID(q.Participant)
}

// burstTextCap bounds the merged prompt by the SAME configured input limit the
// handler sanitizes with: the cap is frozen when the burst starts, and the byte
// length is a conservative upper bound for the UTF-16 limit.
func (a *App) burstTextCap() int {
	if a.Env.AIInputMaxChars > 0 {
		return a.Env.AIInputMaxChars
	}
	return ai.DefaultInputMaxChars
}

// passiveControlToken mirrors commands.aiControlToken's fixed token list
// (commands/ai_cmds.go): such a frame is a setting/info action, never chat text
// to merge.
//
// shortcut: keep in sync with commands.aiControlToken; a new token must be
// added here too or it would be merged into a chat turn.
func passiveControlToken(text string) bool {
	switch text {
	case "on", "off", "on-group", "off-group", "on-private", "off-private",
		"on-all", "off-all", "on-partResponse", "off-partResponse":
		return true
	}
	return false
}
