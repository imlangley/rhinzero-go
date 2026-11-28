// search_carousel.go — carousel output for image batches.
//
// Carousel is the default for image batches (operator decision 2026-11-28);
// album is the fallback and the operator override (--album or
// RHINZERO_BATCH_STYLE=album), and stays the path whenever the media seam
// cannot upload image leaves.
package commands

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
)

var (
	carouselFlagRe = regexp.MustCompile(`(?i)--carousel\b`)
	albumFlagRe    = regexp.MustCompile(`(?i)--album\b`)
)

// batchAlbumRequested reports the album override: --album or
// RHINZERO_BATCH_STYLE=album. Empty rawArgs means env only (downloader).
//
// shortcut: env-only persistence, move to the config schema when the operator
// asks for saved per-chat settings.
func batchAlbumRequested(rawArgs string) bool {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("RHINZERO_BATCH_STYLE")), "album") {
		return true
	}
	return albumFlagRe.MatchString(rawArgs)
}

// stripBatchFlags removes --carousel/--album so they never become query text.
func stripBatchFlags(raw string) string {
	return albumFlagRe.ReplaceAllString(carouselFlagRe.ReplaceAllString(raw, " "), " ")
}

// httpSourceURL returns the page URL only when it is an absolute http(s) URL
// with a host; anything else gets no Source button.
func httpSourceURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return ""
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		return raw
	}
	return ""
}

// carouselNextID is the same command id sendSearchPager puts on "Lagi", so the
// carousel's last-card Next needs no server state. extra carries the flags the
// family needs to run the same query again (e.g. `--nsfw --confirm`).
func carouselNextID(cc *dispatch.CommandContext, query string, amount, page int, extra string) string {
	if cc.Envelope.Command == "" {
		return ""
	}
	parts := []string{cc.Envelope.Prefix + cc.Envelope.Command}
	if query != "" {
		parts = append(parts, query)
	}
	parts = append(parts, fmt.Sprintf("--geser %d --page %d", amount, page))
	if extra != "" {
		parts = append(parts, extra)
	}
	return strings.Join(parts, " ")
}

// sendBatchAsCarousel uploads one image leaf per result and sends ONE carousel
// stanza. handled=false means nothing was sent and the caller may fall back to
// the album path (missing capability, prepare/upload/build failure).
// handled=true means the batch was consumed: a send error must be reported, not
// replayed, because the stanza may already exist.
func (sc *searchCmds) sendBatchAsCarousel(ctx context.Context, cc *dispatch.CommandContext, title, query string, results []search.Result, indexBase int, nextID string) (bool, error) {
	if len(results) == 0 || sc.deps == nil || sc.deps.InteractiveSender == nil || sc.deps.Media == nil {
		return false, nil
	}
	prep, ok := sc.deps.Media.(menuHeaderPreparer)
	if !ok {
		return false, nil
	}
	if len(results) > search.MaxAmount {
		results = results[:search.MaxAmount]
	}
	first, last := indexBase+1, indexBase+len(results)
	body := fmt.Sprintf("Hasil %d-%d", first, last)
	if query != "" {
		body = fmt.Sprintf("Hasil %q (%d-%d)", query, first, last)
	}
	cards := make([]interactive.CarouselCard, 0, len(results))
	// A candidate that cannot be prepared or uploaded is skipped, matching the
	// album path; card numbers keep the original index so one failure never
	// renumbers the rest.
	skipped := 0
	var firstErr error
	get, stop := sc.prefetchImages(ctx, results)
	defer stop()
	for i, result := range results {
		p := get(i)
		if p.err != nil {
			skipped++
			if firstErr == nil {
				firstErr = fmt.Errorf("carousel siapkan gambar %d: %w", indexBase+i+1, p.err)
			}
			continue
		}
		leaf, err := prep.PrepareMediaLeaf(ctx, "image", p.still)
		if err != nil {
			skipped++
			if firstErr == nil {
				firstErr = fmt.Errorf("carousel unggah gambar %d: %w", indexBase+i+1, err)
			}
			continue
		}
		image := leaf.GetImageMessage()
		if image == nil {
			skipped++
			if firstErr == nil {
				firstErr = fmt.Errorf("carousel: media leaf %d bukan gambar", indexBase+i+1)
			}
			continue
		}
		cardBody := fmt.Sprintf("Result #%d", indexBase+i+1)
		if result.Body != "" {
			cardBody += "\n" + result.Body
		}
		cards = append(cards, interactive.CarouselCard{
			ImageLeaf: image,
			Body:      cardBody,
			Footer:    query,
			CTAURL:    httpSourceURL(result.Source),
		})
	}
	if len(cards) == 0 {
		return false, firstErr
	}
	if skipped > 0 {
		slog.Warn("search_carousel_partial", "skipped", skipped, "sent", len(cards))
	}
	if nextID != "" {
		cards[len(cards)-1].Buttons = []interactive.QuickReply{{Title: "Next", ID: nextID}}
	}
	msg, err := interactive.BuildCarousel(title, body, "", cards)
	if err != nil {
		return false, fmt.Errorf("carousel build: %w", err)
	}
	if err := sc.deps.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg); err != nil {
		return true, fmt.Errorf("carousel kirim: %w", err)
	}
	return true, nil
}

// sendGalleryAsCarousel sends the metadata bubble, then one card per finished
// gallery image. handled=false means no media went out and the caller keeps the
// existing album/sequential path (the metadata bubble may already exist).
func (d *Deps) sendGalleryAsCarousel(ctx context.Context, chatJID, quotedID string, paths []string, caption string, platform download.Platform) (bool, error) {
	if len(paths) < 2 || d.Media == nil || d.InteractiveSender == nil {
		return false, nil
	}
	prep, ok := d.Media.(menuHeaderPreparer)
	if !ok || !allGalleryImages(paths) {
		return false, nil
	}
	cards := make([]interactive.CarouselCard, 0, len(paths))
	for _, path := range paths {
		spec, err := d.galleryItemSpec(ctx, path, "")
		if err != nil || spec.Kind != wa.MediaKindImage {
			return false, nil
		}
		leaf, err := prep.PrepareMediaLeaf(ctx, "image", spec.Data)
		if err != nil {
			return false, nil
		}
		image := leaf.GetImageMessage()
		if image == nil {
			return false, nil
		}
		cards = append(cards, interactive.CarouselCard{
			ImageLeaf: image,
			Body:      filepath.Base(path),
			Footer:    string(platform),
		})
	}
	msg, err := interactive.BuildCarousel("Galeri", fmt.Sprintf("%d media", len(cards)), "", cards)
	if err != nil {
		return false, nil
	}
	// Metadata stays its own first bubble; the cards carry no caption.
	if err := d.sendCaptionText(ctx, chatJID, quotedID, caption); err != nil {
		slog.Warn("gallery_carousel_caption_failed", "err", err.Error())
		return false, nil
	}
	if err := d.InteractiveSender.SendInteractive(ctx, chatJID, msg); err != nil {
		return true, fmt.Errorf("gallery carousel: %w", err)
	}
	return true, nil
}

// allGalleryImages sniffs only the leading bytes of every finished file, so a
// mixed batch (any video) keeps the existing path without decoding media.
func allGalleryImages(paths []string) bool {
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			return false
		}
		head := make([]byte, 512)
		n, _ := io.ReadFull(f, head)
		f.Close()
		if n == 0 {
			return false
		}
		head = head[:n]
		if n >= 12 && string(head[4:8]) == "ftyp" {
			return false
		}
		if !strings.HasPrefix(http.DetectContentType(head), "image/") {
			return false
		}
	}
	return true
}
