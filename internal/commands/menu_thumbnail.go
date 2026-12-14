// menu_thumbnail.go — local-first menu thumbnail loader (v1 others.js parity).
// The asset is operator-local and git-ignored; it is never committed with the repo.
// When no local candidate exists, the configured cfg.menu.thumbnailUrl remote
// fallback is fetched through the SSRF-guarded public client (v1
// resolveMenuThumbnailBuffer, others.js:9-26) and normalized to a real JPEG so
// a PNG never lands in a JPEGThumbnail field.
package commands

import (
	"bytes"
	"context"
	stdimage "image"
	"image/jpeg"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/disintegration/imaging"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/image"
)

// menuThumbnailMaxBytes bounds one thumbnail source (local file or remote
// fallback). It is the shared thumbnail-source bound, not a per-path guess.
const menuThumbnailMaxBytes = media.MaxThumbnailSourceBytes

// menuThumbnailSide bounds the normalized remote JPEG's longest side; local
// assets are already operator-sized and pass through untouched.
const menuThumbnailSide = 512

// menuThumbnailMaxDimension bounds decoded dimensions (shared media cap).
const menuThumbnailMaxDimension = 8192

// menuThumbnailFetchTimeout matches v1 getBuffer timeoutMs (others.js:20).
const menuThumbnailFetchTimeout = 15 * time.Second

// menuThumbnailCandidates is ordered local-first: env override, dev CWD asset,
// then the production install. Empty/absent entries are skipped.
func menuThumbnailCandidates() []string {
	return []string{
		strings.TrimSpace(os.Getenv("RHINZERO_MENU_THUMBNAIL")),
		filepath.Join("assets", "thumbnail.jpg"),
		"/opt/rhinzero-go/assets/thumbnail.jpg",
	}
}

// resolveMenuThumbnail returns the thumbnail bytes from the first local
// candidate that is a valid bounded image, or (nil, false). Each call reads
// fresh — v1 cachedReadFileSync re-checks the file per request — so a newly
// provided asset takes effect without a restart. Missing media is not an
// error: callers simply send without a thumbnail. The remote fallback below
// re-evaluates per call too, so a config change takes effect immediately.
func resolveMenuThumbnail() ([]byte, bool) {
	for _, path := range menuThumbnailCandidates() {
		if data, ok := readMenuThumbnail(path); ok {
			return data, true
		}
	}
	return nil, false
}

// readMenuThumbnail bounds the read to maxBytes+1 so an oversized file is
// rejected without loading it whole. A candidate is accepted only after a
// bounded decode: a valid JPEG keeps its exact bytes, a valid PNG (or other
// decodable image) is re-encoded as a real JPEG, and a corrupt, truncated or
// oversized-dimension file is skipped so the next candidate or the remote
// fallback is used — raw bytes never reach JPEGThumbnail fields on magic alone.
func readMenuThumbnail(path string) ([]byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, menuThumbnailMaxBytes+1))
	if err != nil || len(data) == 0 || len(data) > menuThumbnailMaxBytes {
		return nil, false
	}
	img, _, err := image.DecodeBounded(bytes.NewReader(data), menuImageInputCap, menuThumbnailMaxDimension)
	if err != nil {
		return nil, false
	}
	if isThumbnailJPEG(data) {
		return data, true
	}
	return encodeThumbnailJPEG(img)
}

func isThumbnailJPEG(data []byte) bool {
	return len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF
}

// menuThumbnailURL is the configured remote fallback (v1 cfg.menu.thumbnailUrl,
// default storage.langley.page). Only a real absolute http(s) URL with a host
// and no userinfo qualifies; empty means no remote source.
func (dp *Deps) menuThumbnailURL() string {
	if dp.Config == nil {
		return ""
	}
	snap := dp.Config.Snapshot()
	if snap == nil {
		return ""
	}
	u := strings.TrimSpace(snap.Cfg.Menu.ThumbnailURL)
	parsed, err := url.Parse(u)
	if err != nil || parsed.User != nil || parsed.Host == "" {
		return ""
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		return u
	}
	return ""
}

// menuThumbnail resolves the menu thumbnail: local asset candidates first
// (v1 others.js:11-15), then the configured remote URL. Both are evaluated
// per call, so a replaced asset or changed URL takes effect immediately.
func (dp *Deps) menuThumbnail(ctx context.Context) []byte {
	if data, ok := resolveMenuThumbnail(); ok {
		return data
	}
	rawURL := dp.menuThumbnailURL()
	if rawURL == "" {
		return nil
	}
	if data, ok := menuThumbnailFetch(ctx, rawURL); ok {
		return data
	}
	return nil
}

// menuThumbnailFetch is the remote fetch seam (tests substitute it; production
// always uses the SSRF-guarded SafeFetch with the public-IP pin and redirect
// guard). The fetched image is decoded and re-encoded as JPEG so a PNG is
// never placed in a JPEGThumbnail field.
var menuThumbnailFetch = func(ctx context.Context, rawURL string) ([]byte, bool) {
	if err := ctx.Err(); err != nil {
		return nil, false
	}
	cctx, cancel := context.WithTimeout(ctx, menuThumbnailFetchTimeout)
	defer cancel()
	data, _, err := tools.SafeFetch(cctx, tools.NewPublicHTTPClient(nil), rawURL, menuThumbnailMaxBytes)
	if err != nil || len(data) == 0 {
		return nil, false
	}
	return normalizeThumbnailJPEG(data)
}

// normalizeThumbnailJPEG decodes the bounded image and re-encodes it as a
// thumbnail-sized JPEG.
func normalizeThumbnailJPEG(data []byte) ([]byte, bool) {
	img, _, err := image.DecodeBounded(bytes.NewReader(data), menuImageInputCap, menuThumbnailMaxDimension)
	if err != nil {
		return nil, false
	}
	return encodeThumbnailJPEG(img)
}

// encodeThumbnailJPEG is the shared resize/JPEG encoder for normalized menu
// thumbnails (also the document preview path).
func encodeThumbnailJPEG(img stdimage.Image) ([]byte, bool) {
	fit := imaging.Fit(img, menuThumbnailSide, menuThumbnailSide, imaging.Lanczos)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, fit, nil); err != nil {
		return nil, false
	}
	return out.Bytes(), true
}

// menuDocumentMaxPreview mirrors the shared WA document JPEGThumbnail cap
// (internal/wa maxDocumentThumbnail). The transport rejects a larger preview,
// so the menu normalizes the preview instead of forwarding a raw up-to-1MiB
// asset and failing/replaying the document send.
const menuDocumentMaxPreview = media.MaxThumbnailBytes

// menuDocumentThumbnail resolves the menu thumbnail and re-encodes it as a
// real JPEG that fits the transport cap. Nil means no preview: the document
// branch then skips the document rather than sending an invalid preview.
func (dp *Deps) menuDocumentThumbnail(ctx context.Context) []byte {
	return boundDocumentPreview(dp.menuThumbnail(ctx))
}

// boundDocumentPreview reuses the thumbnail resize/JPEG encoder and shrinks
// the longest side until the encoded JPEG fits the document preview cap.
func boundDocumentPreview(data []byte) []byte {
	if len(data) == 0 {
		return nil
	}
	img, _, err := image.DecodeBounded(bytes.NewReader(data), menuImageInputCap, menuThumbnailMaxDimension)
	if err != nil {
		return nil
	}
	for side := menuThumbnailSide; side >= 32; side /= 2 {
		fit := imaging.Fit(img, side, side, imaging.Lanczos)
		var out bytes.Buffer
		if err := jpeg.Encode(&out, fit, nil); err != nil {
			return nil
		}
		if out.Len() <= menuDocumentMaxPreview {
			return out.Bytes()
		}
	}
	return nil
}
