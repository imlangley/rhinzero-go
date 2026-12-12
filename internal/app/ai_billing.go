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
// The admitted passive frame may raise its pending reservation once real vision
// evidence arrives (get_profile_photo); explicit/offline/reaction never can.
func (a *App) passiveAIAdmission(env ingest.Envelope, autoAI, offline bool) *dispatch.Admission {
	if !autoAI || offline || env.Kind == ingest.KindReaction {
		return nil
	}
	return &dispatch.Admission{
		CostSpec: &credits.CostSpec{
			Cost:     passiveAICost(env),
			Category: "ai",
		},
		AllowCostIncrease: true,
	}
}
