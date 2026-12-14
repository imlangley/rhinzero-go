// artifact_media.go — turn-scoped capture of ACTUAL produced media bytes.
//
// W5 media composition must never infer bytes from a shared source-page URL. This
// file is the real-bytes seam: the adapter captures the exact payload it just
// acknowledged at the outbound send boundary (sendMediaEffect), or — for an
// internal stage-only producer — the exact payload it would have sent, into the
// turn's artifact registry, and a compatible consumer stage in the SAME turn
// reads it back through adapter.downloadMedia instead of re-downloading
// anything. Bytes are held only in memory for the turn (bounded here), never
// persisted, never copied to disk and never sent to the model.
package app

import (
	"context"
	"errors"
	"fmt"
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

// artifactStageChat returns the admitted turn's own chat when a registry is
// installed for it. A stage may only ever produce into that chat; anything else
// is not a permitted capture target.
func artifactStageChat(ctx context.Context) (string, bool) {
	if ctx == nil || dispatch.IsProgress(ctx) || !dispatch.IsAdmitted(ctx) {
		return "", false
	}
	env, ok := dispatch.ReplyEnvelope(ctx)
	reg, found := ai.ArtifactRegistryFrom(ctx)
	if !ok || !found || !reg.Matches(env.ChatJID, env.SenderJID) {
		return "", false
	}
	return env.ChatJID, true
}

func artifactSendAllowed(ctx context.Context, to types.JID) bool {
	chat, ok := artifactStageChat(ctx)
	return ok && to.ToNonAD().String() == chat
}

// stageTurnText captures the text/url one text-producing stage produced, so a
// later compatible stage can reuse a transcript/answer as a trusted input. Only
// the TEXT VALUE is stored; the exposed summary is generic so no private text
// leaks to the model via the handle. It reports whether a permitted artifact was
// issued: false with nil error is ancillary text (not a permitted capture), while
// a rejected issue is a real failure the stage must not claim as success.
func stageTurnText(ctx context.Context, msg *waE2E.Message) (bool, error) {
	if msg == nil {
		return false, nil
	}
	reg, ok := ai.ArtifactRegistryFrom(ctx)
	if !ok {
		return false, nil
	}
	text := strings.TrimSpace(msg.GetConversation())
	if text == "" {
		if ext := msg.GetExtendedTextMessage(); ext != nil {
			text = strings.TrimSpace(ext.GetText())
		}
	}
	if text == "" {
		return false, nil
	}
	if len([]rune(text)) > maxCapturedTextRunes {
		return false, nil // partial transcript is not the exact reusable output
	}
	if aiActionURLKey(text) != "" {
		if ai.ArtifactCaptureAllowed(ctx, ai.ArtifactURL) {
			if _, ok := reg.Issue(ai.ArtifactURL, text, "produced URL", time.Now()); !ok {
				return false, errors.New("wa adapter: internal stage: url artifact rejected")
			}
			return true, nil
		}
	}
	if ai.ArtifactCaptureAllowed(ctx, ai.ArtifactText) {
		if _, ok := reg.Issue(ai.ArtifactText, text, "produced text", time.Now()); !ok {
			return false, errors.New("wa adapter: internal stage: text artifact rejected")
		}
		return true, nil
	}
	return false, nil
}

// captureTurnText records the delivered text at the ACK boundary; a rejected
// capture stays silent there because the send itself already succeeded.
func captureTurnText(ctx context.Context, msg *waE2E.Message) {
	_, _ = stageTurnText(ctx, msg)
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

// stageMediaEffect captures the exact media a producing stage would have sent,
// without sending it. Every check is fail-closed: an unadmitted/foreign chat, a
// kind the stage did not declare, a canceled turn, an empty payload or a payload
// over the turn's aggregate cap is an error, never a real-send fallback. The
// zero SendResult is truthful — no stanza was attempted, so there is no id.
func (w *waAdapter) stageMediaEffect(ctx context.Context, to types.JID, spec wapkg.MediaSpec) (wapkg.SendResult, error) {
	if err := ctx.Err(); err != nil {
		return wapkg.SendResult{}, err
	}
	if !artifactSendAllowed(ctx, to) {
		return wapkg.SendResult{}, errors.New("wa adapter: internal stage: not the admitted turn's chat")
	}
	kind, ok := artifactKindForMedia(spec.Kind)
	if !ok || !ai.ArtifactCaptureAllowed(ctx, kind) {
		return wapkg.SendResult{}, fmt.Errorf("wa adapter: internal stage: kind %q is not a declared artifact", spec.Kind)
	}
	if len(spec.Data) == 0 {
		return wapkg.SendResult{}, errors.New("wa adapter: internal stage: empty payload")
	}
	reg, _ := ai.ArtifactRegistryFrom(ctx)
	if _, ok := reg.IssueMedia(kind, spec.Data, spec.MimeType, "prepared "+string(kind), time.Now()); !ok {
		return wapkg.SendResult{}, fmt.Errorf("wa adapter: internal stage: %s rejected by the %d byte aggregate turn cap (%d bytes already held, this payload is %d)", kind, ai.MaxTurnArtifactBytes, reg.Bytes(), len(spec.Data))
	}
	if spec.Sound != nil {
		// A sound sticker is one artifact with two payloads; a silently dropped
		// audio half would be a wrong sticker, so both are captured or neither.
		if len(spec.Sound.Data) == 0 || !ai.ArtifactCaptureAllowed(ctx, ai.ArtifactAudio) {
			return wapkg.SendResult{}, errors.New("wa adapter: internal stage: sound sticker audio is not a declared artifact")
		}
		if _, ok := reg.IssueMedia(ai.ArtifactAudio, spec.Sound.Data, "audio/ogg", "prepared audio", time.Now()); !ok {
			return wapkg.SendResult{}, fmt.Errorf("wa adapter: internal stage: audio rejected by the %d byte aggregate turn cap (%d bytes already held, this payload is %d)", ai.MaxTurnArtifactBytes, reg.Bytes(), len(spec.Sound.Data))
		}
	}
	// The preparation completed; nested dispatch treats that as the effect even
	// though no stanza left the process.
	dispatch.RecordEffect(ctx)
	return wapkg.SendResult{}, nil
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

// artifactMediaInfo maps produced media bytes onto the child's trusted media
// descriptor so the adapter read seam can supply the exact bytes.
