// search_carousel.go — carousel output for image batches.
//
// Carousel is the default for image batches (operator decision 2026-11-28);
// album is the fallback and the owner override (`.set batch album`, --album or
// RHINZERO_BATCH_STYLE=album), and stays the path whenever the media seam
// cannot upload image leaves.
package commands

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

var (
	carouselFlagRe = regexp.MustCompile(`(?i)--carousel\b`)
	albumFlagRe    = regexp.MustCompile(`(?i)--album\b`)
)

// batchStyleMode resolves the effective delivery mode: an explicit saved
// choice first, then the legacy RHINZERO_BATCH_STYLE=album fallback, then the
// carousel default. An unset saved value is the only case env may decide.
func batchStyleMode(cfg *config.RuntimeCfg) string {
	if mode := cfg.BatchStyleMode(); mode != "" {
		return mode
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("RHINZERO_BATCH_STYLE")), "album") {
		return "album"
	}
	return "carousel"
}

// batchAlbumRequested reports the album override: --album always wins, then
// the saved owner setting, then the legacy env fallback. Empty rawArgs means
// no per-request flag (downloader).
func (d *Deps) batchAlbumRequested(rawArgs string) bool {
	if albumFlagRe.MatchString(rawArgs) {
		return true
	}
	if carouselFlagRe.MatchString(rawArgs) {
		return false
	}
	var cfg *config.RuntimeCfg
	if d != nil && d.Config != nil {
		if snap := d.Config.Snapshot(); snap != nil {
			cfg = &snap.Cfg
		}
	}
	return batchStyleMode(cfg) == "album"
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

// sendBatchAsCarousel sends one carousel stanza. limit > 0 is bounded refill
// (.gis): download/upload failures pull the next reserve, and card numbers/body
// describe accepted cards. consumed advances the caller's cursor. handled=false
// means nothing was sent, so the album fallback is safe; handled=true must not
// be replayed after a send error.
func (sc *searchCmds) sendBatchAsCarousel(ctx context.Context, cc *dispatch.CommandContext, title, query string, results []search.Result, indexBase, limit int, morePool bool, nextID string, get func(int) preparedImage) (cards, consumed int, handled bool, err error) {
	ctx = ai.WithArtifactBatch(ctx)
	if len(results) == 0 || sc.deps == nil || sc.deps.InteractiveSender == nil || sc.deps.Media == nil {
		return 0, 0, false, nil
	}
	prep, ok := sc.deps.Media.(menuHeaderPreparer)
	if !ok {
		return 0, 0, false, nil
	}
	bounded := limit > 0
	if !bounded {
		if len(results) > search.MaxAmount {
			results = results[:search.MaxAmount]
		}
		limit = len(results)
	}
	first, last := indexBase+1, indexBase+len(results)
	built := make([]interactive.CarouselCard, 0, limit)
	refs := make([]dispatch.ResultRef, 0, limit)
	// A candidate that cannot be prepared or uploaded is skipped, matching the
	// album path. Bounded mode numbers accepted cards contiguously; the legacy
	// page mode keeps the original index so one failure never renumbers it.
	skipped := 0
	firstErr := error(nil)
	if get == nil {
		var stop func()
		get, stop = sc.prefetchImages(ctx, results)
		defer stop()
	}
	type upload struct {
		index int
		still []byte
		leaf  *waE2E.Message
		err   error
	}
	var round []upload // uploaded together, then read in order
	for len(built) < limit {
		if len(round) == 0 {
			for consumed < len(results) && len(round) < min(mediaWorkers, limit-len(built)) {
				if err := ctx.Err(); err != nil {
					return len(built), consumed, true, fmt.Errorf("carousel siapkan gambar %d: %w", indexBase+len(built)+1, err)
				}
				i := consumed
				consumed++
				p := get(i)
				if p.err != nil {
					skipped++
					if firstErr == nil {
						firstErr = fmt.Errorf("carousel siapkan gambar %d: %w", indexBase+i+1, p.err)
					}
					continue
				}
				round = append(round, upload{index: i, still: p.still})
			}
			if len(round) == 0 {
				break
			}
			inParallel(ctx, mediaWorkers, len(round), func(ctx context.Context, k int) {
				round[k].leaf, round[k].err = prep.PrepareMediaLeaf(ctx, "image", round[k].still)
			})
		}
		i, leaf, err := round[0].index, round[0].leaf, round[0].err
		result := results[i]
		round = round[1:]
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
		number := indexBase + i + 1
		if bounded {
			number = indexBase + len(built) + 1
		}
		cardBody := fmt.Sprintf("Hasil %d", number)
		if result.Body != "" {
			cardBody += "\n" + result.Body
		}
		chunks := resultCardChunks(cardBody)
		if len(chunks) != 1 {
			// The card body would exceed the shared card standard; keep the
			// caller's full sequential/album fallback instead of truncating.
			return 0, 0, false, nil
		}
		built = append(built, interactive.CarouselCard{
			ImageLeaf: image,
			Body:      chunks[0],
			Footer:    query,
			CTAURL:    httpSourceURL(result.Source),
		})
		refs = append(refs, imageResultRef(title, result, number))
	}
	if len(built) < 2 {
		// A carousel needs at least two cards; a single prepared card falls back
		// to the caller's album/sequential path before any send.
		return 0, consumed, false, firstErr
	}
	if err := ctx.Err(); err != nil {
		return len(built), consumed, true, fmt.Errorf("carousel siapkan gambar %d: %w", indexBase+len(built)+1, err)
	}
	if bounded {
		first, last = indexBase+1, indexBase+len(built)
	}
	body := fmt.Sprintf("Hasil %d-%d", first, last)
	if query != "" {
		body = fmt.Sprintf("Hasil %q (%d-%d)", query, first, last)
	}
	if bounded && boundedShortNote(len(built), limit, morePool) != "" {
		body += " · coba lagi"
	}
	if skipped > 0 {
		slog.Warn("search_carousel_partial", "skipped", skipped, "sent", len(built))
	}
	if nextID != "" && (!bounded || morePool || consumed < len(results)) {
		built[len(built)-1].Buttons = []interactive.QuickReply{{Title: "Lagi", ID: nextID}}
	}
	msg, err := interactive.BuildCarousel(title, body, "", built)
	if err != nil {
		return 0, consumed, false, fmt.Errorf("carousel build: %w", err)
	}
	sendCtx := ctx
	if len(refs) > 0 {
		// One stanza carries every card, so all item references anchor to this
		// message id; item numbers stay the ones the cards show.
		sendCtx = dispatch.ResultRefsContext(ctx, refs)
	}
	if err := sc.deps.InteractiveSender.SendInteractive(sendCtx, cc.Envelope.ChatJID, msg); err != nil {
		return len(built), consumed, true, fmt.Errorf("carousel kirim: %w", err)
	}
	return len(built), consumed, true, nil
}

// sendGalleryItemsAsCarousel sends ONE stanza for a classified gallery: the
// metadata caption rides the outer body, and each card gets a kind/position
// label (v1 downloader.js sendGalleryCarousel: 2-10 slides). handled=false means
// nothing was sent and the caller keeps the existing album/sequential path.
// Documents never enter a native carousel.
func (d *Deps) sendGalleryItemsAsCarousel(ctx context.Context, chatJID, quotedID string, items []downloadItem, caption string, platform download.Platform) (bool, error) {
	ctx = ai.WithArtifactBatch(ctx)
	if len(items) < 2 || len(items) > 10 || d.Media == nil || d.InteractiveSender == nil {
		return false, nil
	}
	prep, ok := d.Media.(menuHeaderPreparer)
	if !ok {
		return false, nil
	}
	workers := mediaWorkers
	for _, item := range items {
		info, err := os.Stat(item.path)
		if item.kind != wa.MediaKindImage || err != nil || info.Size() > galleryParallelBytes {
			workers = 1
		}
	}
	cards := make([]interactive.CarouselCard, len(items))
	var failed atomic.Bool
	inParallel(ctx, workers, len(items), func(ctx context.Context, i int) {
		if failed.Load() {
			return
		}
		card, ok := galleryCard(ctx, prep, items[i], i, len(items), platform)
		if !ok {
			failed.Store(true)
		}
		cards[i] = card
	})
	if failed.Load() {
		return false, nil
	}
	msg, err := interactive.BuildCarousel("Galeri", caption, "", cards)
	if err != nil {
		return false, nil
	}
	// The carousel replaces the old separate metadata bubble, so it must carry
	// the command quote itself. Only the trusted envelope that names this exact
	// command leaf in this chat is used; no id-only quote is invented.
	if ci := carouselQuoteContextInfo(ctx, chatJID, quotedID); ci != nil {
		if err := interactive.SetInteractiveContextInfo(msg, ci); err != nil {
			return false, nil
		}
	}
	if err := d.InteractiveSender.SendInteractive(ctx, chatJID, msg); err != nil {
		return true, fmt.Errorf("gallery carousel: %w", err)
	}
	return true, nil
}

// galleryParallelBytes keeps videos and big photos one at a time in RAM.
const galleryParallelBytes = 4 << 20

// galleryCard uploads one gallery item and labels its slide.
func galleryCard(ctx context.Context, prep menuHeaderPreparer, item downloadItem, i, total int, platform download.Platform) (interactive.CarouselCard, bool) {
	card := interactive.CarouselCard{
		Body:   fmt.Sprintf("%s %d/%d", galleryKindLabel(item.kind), i+1, total),
		Footer: downloadPlatformTitle(platform),
	}
	switch item.kind {
	case wa.MediaKindImage:
		data, err := downloadItemImageData(item)
		if err != nil {
			return card, false
		}
		leaf, err := prep.PrepareMediaLeaf(ctx, "image", data)
		if err != nil || leaf.GetImageMessage() == nil {
			return card, false
		}
		card.ImageLeaf = leaf.GetImageMessage()
	case wa.MediaKindVideo:
		data, err := downloadItemVideoData(item)
		if err != nil {
			return card, false
		}
		// No data cache here: PrepareMediaLeaf already uploaded the leaf, so
		// the bytes drop; a pre-send fallback re-reads one path at a time
		// instead of pinning the whole batch (10 videos ≈ 1 GB in RAM).
		leaf, err := prep.PrepareMediaLeaf(ctx, "video", data)
		if err != nil || leaf.GetVideoMessage() == nil {
			return card, false
		}
		card.VideoLeaf = leaf.GetVideoMessage()
	default:
		return card, false
	}
	return card, true
}

// galleryKindLabel names a card's media kind without leaking a filename.
func galleryKindLabel(kind wa.MediaKind) string {
	if kind == wa.MediaKindVideo {
		return "Video"
	}
	return "Foto"
}

// carouselQuoteContextInfo returns the quote for the inbound command leaf the
// dispatcher installed, and only when quotedID names that same leaf in this
// chat. A bare id, another chat or a missing envelope yields no quote.
func carouselQuoteContextInfo(ctx context.Context, chatJID, quotedID string) *waE2E.ContextInfo {
	env, ok := dispatch.ReplyEnvelope(ctx)
	if !ok || quotedID == "" || env.MessageID == "" || env.ChatJID != chatJID || quotedID != env.MessageID {
		return nil
	}
	return wa.QuoteContextInfo(wa.ReplyKey{
		RemoteJID:   env.ChatJID,
		ID:          env.MessageID,
		Participant: quoteParticipant(env),
		FromMe:      env.IsFromMe,
		Quoted:      env.Raw,
	})
}
