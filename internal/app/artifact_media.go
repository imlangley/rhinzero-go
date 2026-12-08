// artifact_media.go — turn-scoped capture of ACTUAL produced media bytes.
//
// W5 media composition must never infer bytes from a shared source-page URL. This
// file is the real-bytes seam: the adapter captures the exact payload it just
// acknowledged at the outbound send boundary (sendMediaEffect) into the turn's
// artifact registry, and a compatible consumer stage in the SAME turn reads it
// back through adapter.downloadMedia instead of re-downloading anything. Bytes
// are held only in memory for the turn (bounded here), never persisted, never
// copied to disk and never sent to the model.
package app

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

// maxCapturedTextRunes bounds the text a text-producing stage can retain for a
// same-turn consumer. It is the value, not the exposed summary.
const maxCapturedTextRunes = 8192

func artifactSendAllowed(ctx context.Context, to types.JID) bool {
	if ctx == nil || dispatch.IsProgress(ctx) || !dispatch.IsAdmitted(ctx) {
		return false
	}
	env, ok := dispatch.ReplyEnvelope(ctx)
	reg, found := ai.ArtifactRegistryFrom(ctx)
	return ok && found && to.ToNonAD().String() == env.ChatJID && reg.Matches(env.ChatJID, env.SenderJID)
}

// captureTurnText records bounded text one outbound text send produced into the
// turn registry, so a later compatible stage can reuse a transcript/answer as a
// trusted input. Only the TEXT VALUE is stored; the exposed summary is generic so
// no private text leaks to the model via the handle.
func captureTurnText(ctx context.Context, msg *waE2E.Message) {
	if msg == nil {
		return
	}
	reg, ok := ai.ArtifactRegistryFrom(ctx)
	if !ok {
		return
	}
	text := strings.TrimSpace(msg.GetConversation())
	if text == "" {
		if ext := msg.GetExtendedTextMessage(); ext != nil {
			text = strings.TrimSpace(ext.GetText())
		}
	}
	if text == "" {
		return
	}
	if len([]rune(text)) > maxCapturedTextRunes {
		return // partial transcript is not the exact reusable output
	}
	if aiActionURLKey(text) != "" {
		if ai.ArtifactCaptureAllowed(ctx, ai.ArtifactURL) {
			_, _ = reg.Issue(ai.ArtifactURL, text, "produced URL", time.Now())
			return
		}
	}
	if ai.ArtifactCaptureAllowed(ctx, ai.ArtifactText) {
		_, _ = reg.Issue(ai.ArtifactText, text, "produced text", time.Now())
	}
}

// captureTurnMedia records the exact bytes one outbound media send produced into
// the turn registry, if (and only if) a registry is installed and the payload
// fits the existing audio/video send cap. Oversize payloads are skipped rather
// than retained, so a huge document never pins memory for the rest of the turn.
func captureTurnMedia(ctx context.Context, spec wapkg.MediaSpec) {
	if len(spec.Data) == 0 || int64(len(spec.Data)) > mediaAudioVideoCap {
		return
	}
	reg, ok := ai.ArtifactRegistryFrom(ctx)
	if !ok {
		return
	}
	kind, ok := artifactKindForMedia(spec.Kind)
	if !ok {
		return
	}
	if !ai.ArtifactCaptureAllowed(ctx, kind) {
		return
	}
	_, _ = reg.IssueMedia(kind, spec.Data, spec.MimeType, "produced "+string(kind), time.Now())
	if spec.Sound != nil && ai.ArtifactCaptureAllowed(ctx, ai.ArtifactAudio) {
		reg.IssueMedia(ai.ArtifactAudio, spec.Sound.Data, "audio/ogg", "produced audio", time.Now())
	}
}

// resolvedMediaKey carries the exact produced media a chained consumer should
// read, so adapter.downloadMedia returns it instead of fetching from an envelope.
type resolvedMediaKey struct{}

func withResolvedMedia(ctx context.Context, art ai.Artifact) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, resolvedMediaKey{}, art)
}

func resolvedMediaFrom(ctx context.Context) (ai.Artifact, bool) {
	if ctx == nil {
		return ai.Artifact{}, false
	}
	art, ok := ctx.Value(resolvedMediaKey{}).(ai.Artifact)
	return art, ok && len(art.Bytes) > 0
}

// resolvedMediaBytes is the adapter read seam: the produced bytes and mime, if a
// chained consumer selected them. Falls back to sniffing when the send omitted a
// mime so the command layer always gets a usable type.
func resolvedMediaBytes(ctx context.Context) ([]byte, string, bool) {
	art, ok := resolvedMediaFrom(ctx)
	if !ok {
		return nil, "", false
	}
	mime := strings.TrimSpace(art.Mime)
	if mime == "" {
		mime = http.DetectContentType(art.Bytes)
	}
	return art.Bytes, mime, true
}

// artifactMediaInfo maps a produced media artifact to the ingest media
// descriptor a child's readiness gate needs. Bytes are supplied separately by
// the adapter read seam; this only carries kind/mime/size.
func artifactMediaInfo(art ai.Artifact) (ingest.MediaInfo, bool) {
	kind, ok := ingestKindForArtifact(art.Kind)
	if !ok {
		return ingest.MediaInfo{}, false
	}
	return ingest.MediaInfo{Kind: kind, MimeType: art.Mime, Size: uint64(len(art.Bytes))}, true
}

func artifactKindForMedia(kind wapkg.MediaKind) (ai.ArtifactKind, bool) {
	switch kind {
	case wapkg.MediaKindImage:
		return ai.ArtifactImage, true
	case wapkg.MediaKindVideo:
		return ai.ArtifactVideo, true
	case wapkg.MediaKindAudio:
		return ai.ArtifactAudio, true
	case wapkg.MediaKindDocument:
		return ai.ArtifactDocument, true
	case wapkg.MediaKindSticker:
		return ai.ArtifactSticker, true
	default:
		return "", false
	}
}

func ingestKindForArtifact(kind ai.ArtifactKind) (ingest.MediaKind, bool) {
	switch kind {
	case ai.ArtifactImage:
		return ingest.MediaImage, true
	case ai.ArtifactVideo:
		return ingest.MediaVideo, true
	case ai.ArtifactAudio:
		return ingest.MediaAudio, true
	case ai.ArtifactDocument:
		return ingest.MediaDocument, true
	case ai.ArtifactSticker:
		return ingest.MediaSticker, true
	default:
		return ingest.MediaNone, false
	}
}

// mediaConsumer reports whether an action's declared consume kinds include a
// produced-media kind (as opposed to only url/text). Only these actions may
// receive a trusted sibling/artifact media input.
func mediaConsumer(consumes []string) bool {
	for _, c := range consumes {
		switch c {
		case "image", "video", "audio", "document", "sticker":
			return true
		}
	}
	return false
}

// consumeName maps an ingest media kind onto the action consume vocabulary.
func consumeName(kind ingest.MediaKind) (string, bool) {
	switch kind {
	case ingest.MediaImage:
		return "image", true
	case ingest.MediaVideo, ingest.MediaGif:
		return "video", true
	case ingest.MediaAudio, ingest.MediaVoiceNote:
		return "audio", true
	case ingest.MediaDocument:
		return "document", true
	case ingest.MediaSticker, ingest.MediaAnimatedSticker:
		return "sticker", true
	default:
		return "", false
	}
}

// envelopeCarriesConsumed reports whether env will actually supply media of a
// kind the action consumes, mirroring adapter.downloadMedia: a quoted leaf wins
// when the quote carries media, else the attached leaf.
func envelopeCarriesConsumed(env ingest.Envelope, consumes []string) bool {
	mi := env.Media
	if env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone {
		mi = env.Quoted.Media
	}
	name, ok := consumeName(mi.Kind)
	if !ok {
		return false
	}
	for _, c := range consumes {
		if c == name {
			return true
		}
	}
	return false
}
