// sticker_input.go — one content classifier shared by the maker sticker
// families (.s/.swm/.smeme/.triggered and the sound sticker). A WhatsApp
// document carries a user-chosen MIME and filename, so the declared type is
// never evidence: the downloaded bytes are sniffed and only a real image, GIF
// or video container is accepted. This is what lets a PNG/MP4 sent "as
// document" work without widening the ingest/client media classification.
package commands

import (
	"net/http"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
)

// stickerInputKind is the content class of one downloaded sticker source.
type stickerInputKind uint8

const (
	stickerInputNone  stickerInputKind = iota // empty, oversized, spoofed or non-media
	stickerInputStill                         // a still image the decoders accept
	stickerInputGIF                           // GIF animation (no audio stream)
	stickerInputVideo                         // a real video container
)

// animated reports whether the class feeds the animated sticker ladder.
func (k stickerInputKind) animated() bool { return k == stickerInputGIF || k == stickerInputVideo }

// image reports whether the class decodes as a still image (first frame for a
// GIF), so the text-meme and triggered renderers can accept it.
func (k stickerInputKind) image() bool { return k == stickerInputStill || k == stickerInputGIF }

// sniffStickerInput classifies downloaded bytes by content only. The size cap
// matches the converter input bound; a declared MIME is never consulted, so a
// text/PDF file labelled image/png is refused here instead of reaching a
// decoder.
func sniffStickerInput(data []byte) stickerInputKind {
	if len(data) == 0 || int64(len(data)) > ffmpeg.MaxConvertInputBytes {
		return stickerInputNone
	}
	ct := http.DetectContentType(data)
	switch {
	case ct == "image/gif":
		return stickerInputGIF
	case strings.HasPrefix(ct, "image/"):
		return stickerInputStill
	case strings.HasPrefix(ct, "video/"):
		return stickerInputVideo
	// shortcut: Go's sniffer misses some ISO-BMFF box sizes and MPEG-TS, so the
	// shared container check fills the gap; a MOV with no ftyp box stays
	// unclassified, upgrade if such documents appear.
	case validateVideoInput(data) == nil:
		return stickerInputVideo
	}
	return stickerInputNone
}
