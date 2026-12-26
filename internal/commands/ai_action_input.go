package commands

import (
	"strings"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func aiActionInput(env ingest.Envelope) (kind string, hasURL bool) {
	kind = aiActionMediaKind(env.Media)
	if kind == "" && env.Quoted != nil {
		kind = aiActionMediaKind(env.Quoted.Media)
	}
	hasURL = len(env.URLs) > 0
	if env.Quoted != nil {
		hasURL = hasURL || len(env.Quoted.URLs) > 0 || len(ingest.ExtractURLs(env.Quoted.Text)) > 0
	}
	return kind, hasURL
}

func aiActionMediaKind(media ingest.MediaInfo) string {
	switch media.Kind {
	case ingest.MediaImage:
		return "image"
	case ingest.MediaSticker, ingest.MediaAnimatedSticker:
		return "sticker"
	case ingest.MediaVideo:
		return "video"
	case ingest.MediaAudio, ingest.MediaVoiceNote:
		return "audio"
	case ingest.MediaDocument:
		mime := strings.ToLower(strings.TrimSpace(media.MimeType))
		switch {
		case isMenuDocument(media):
			return ""
		case strings.HasPrefix(mime, "image/"):
			return "image"
		case mime == "application/pdf":
			return "pdf"
		default:
			return "document"
		}
	}
	return ""
}
