// search_cmds.go — image-search command family (v1 helpers/Events/search.js):
// .pin/.pinterest/.pinterestsearch, .pinstik family, .gis/.image/.gimage/
// .googleimage/.gimg/.googleimg, .pinvid family, .animesearch, .safebooru/
// .booru, .danbooru, .waifu/.waifuim, .neko/.nekos, .openimg/.openverse,
// .pixiv/.pixiv_safe, .pixiv_nsfw.
//
// Output shape is minimal and text-first: carousel is the default image batch
// (see search_carousel.go) and the album/sequential path is its fallback. Each
// card/hit carries the title, rating/artist line and the source URL.
//
// Handler contract (mirrors the sibling tts_cmds.go family):
//   - A no-work path (no query, provider not configured, media not ready,
//     wrong media kind) returns *dispatch.UsageError. The dispatcher refunds
//     the lease in FULL once, sends the single message, skips the usage
//     counter, and journals the frame as served — the handler NEVER replies on
//     this path, so the user sees exactly one hint.
//   - A real failure (provider/transport/download/send error) returns a plain
//     error and marks the media failed so the dispatcher refunds and owns the
//     failure line.
//
// Trust boundary: provider results are untrusted. Every image/video byte comes
// through internal/media/search's guarded client (SSRF-validated URL pinned at
// dial time, bounded body, magic-byte sniff, dimension/decompression guard)
// before it reaches the WhatsApp media messenger.
package commands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"strings"
	"sync"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	"go.mau.fi/whatsmeow/types"
)

// SearchClient is the provider surface the search commands need. The concrete
// implementation is *search.Client (internal/media/search); the interface lets
// tests fake it without touching the network.
type SearchClient interface {
	Pinterest(ctx context.Context, text string) ([]string, error)
	PinterestVideos(ctx context.Context, text string) ([]search.Pin, error)
	PinterestVideoDownload(ctx context.Context, pinURL string) (string, error)
	GoogleImages(ctx context.Context, text string) ([]string, error)
	Safebooru(ctx context.Context, args search.Args) ([]search.Result, error)
	Danbooru(ctx context.Context, args search.Args, allowNSFW bool) ([]search.Result, error)
	WaifuIm(ctx context.Context, args search.Args, allowNSFW bool) ([]search.Result, error)
	Neko(ctx context.Context, args search.Args) ([]search.Result, error)
	Openverse(ctx context.Context, args search.Args) ([]search.Result, error)
	Pixiv(ctx context.Context, args search.Args, mode search.PixivMode) ([]search.Result, error)
	PixivImage(ctx context.Context, rawURL string) ([]byte, error)
	TraceMoe(ctx context.Context, imageBytes []byte) ([]search.AnimeMatch, error)
	Image(ctx context.Context, rawURL string) ([]byte, error)
	Video(ctx context.Context, rawURL string) ([]byte, error)
}

// searchCmds binds the shared Deps (reply/media surfaces) to the search
// provider client. Handlers are methods here so no new field is needed on the
// shared Deps struct; the parent passes the client once at registration.
type searchCmds struct {
	deps   *Deps
	client SearchClient
}

// RegisterSearchCommands registers the whole image-search family (v1
// helpers/Events/search.js). The parent calls it once from RegisterAll with the
// live provider client built from config/env:
//
//	sc := search.NewClient(search.ClientOptions{
//	    XTermURL: cfg.API.Xterm.URL, XTermKey: <env XTERM_API_KEY or cfg key>,
//	    PixivRefreshToken: env.PixivRefreshToken,
//	})
//	commands.RegisterSearchCommands(registry, deps, sc)
//
// A nil client is allowed: every route stays registered and answers the
// "belum siap" usage hint instead of failing boot.
func RegisterSearchCommands(reg *dispatch.Registry, deps *Deps, client SearchClient) error {
	sc := &searchCmds{deps: deps, client: client}
	specs := []dispatch.RouteSpec{
		{Name: "pin", Aliases: []string{"pinterest", "pinterestsearch"},
			Category: "search", Description: "Cari gambar Pinterest",
			Handler: sc.pinterestCmd()},
		{Name: "pinstik", Aliases: []string{"pinstick", "pinstiker", "pinsticker"},
			Category: "search", Description: "Pinterest image jadi sticker",
			Handler: sc.pinstikCmd()},
		{Name: "gis", Aliases: []string{"image", "gimage", "googleimage", "gimg", "googleimg"},
			Category: "search", Description: "Cari gambar di Google",
			Handler: sc.googleImageCmd()},
		{Name: "pinvid", Aliases: []string{"pinterestvid", "pinterestvideo"},
			Category: "search", Description: "Cari video Pinterest",
			Handler: sc.pinterestVideoCmd()},
		{Name: "animesearch", Category: "search",
			Description: "Cari anime dari gambar (trace.moe)",
			Handler:     sc.animeSearchCmd()},
		{Name: "safebooru", Aliases: []string{"booru"},
			Category: "search", Description: "Cari fanart safe di Safebooru",
			Handler: sc.safebooruCmd()},
		{Name: "danbooru", Category: "search",
			Description: "Cari gambar Danbooru (safe default)",
			Handler:     sc.danbooruCmd()},
		{Name: "waifu", Aliases: []string{"waifuim"},
			Category: "search", Description: "Gambar waifu (waifu.im)",
			Handler: sc.waifuCmd()},
		{Name: "neko", Aliases: []string{"nekos"},
			Category: "search", Description: "Gambar neko safe",
			Handler: sc.nekoCmd()},
		{Name: "openimg", Aliases: []string{"openverse"},
			Category: "search", Description: "Gambar open-license (Openverse)",
			Handler: sc.openverseCmd()},
		{Name: "pixiv", Aliases: []string{"pixiv_safe"},
			Category: "search", Description: "Artwork safe dari Pixiv",
			Handler: sc.pixivCmd(search.PixivSafe)},
		{Name: "pixiv_nsfw", Category: "search",
			Description: "Artwork R-18 Pixiv (perlu --confirm)",
			Handler:     sc.pixivCmd(search.PixivNSFW)},
	}
	for _, spec := range specs {
		if err := reg.Register(spec); err != nil {
			return err
		}
	}
	return nil
}

// ── shared plumbing ─────────────────────────────────────────────────────────

// searchUsage renders the v1-style usage block.
func searchUsage(description string, usage ...string) string {
	var b strings.Builder
	b.WriteString(description)
	b.WriteString("\n\ncara pake:\n")
	for _, u := range usage {
		b.WriteString(" ")
		b.WriteString(u)
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

// unavailable is the "wiring not ready" no-work path (nil client or media).
func unavailable(reason string) error {
	text := "fitur pencarian gambar belum siap "
	if reason != "" {
		text += " (" + reason + ")"
	}
	return &dispatch.UsageError{Message: text}
}

// failProvider classifies a provider error the same way for every family. A
// missing provider configuration (ErrProviderUnavailable) is a typed no-work
// outcome: full refund, one hint, NO MarkMediaFailed. Any other error is a real
// failure the dispatcher refunds with the media ratio. reason, when non-empty,
// is appended to the wiring hint (e.g. which env var is missing).
func failProvider(cc *dispatch.CommandContext, label, reason string, err error) error {
	if errors.Is(err, search.ErrProviderUnavailable) {
		return unavailable(reason)
	}
	cc.MarkMediaFailed()
	return fmt.Errorf("%s: %w", label, err)
}

// ready reports whether the provider client and media messenger are wired.
func (sc *searchCmds) ready() bool { return sc.client != nil && sc.deps != nil && sc.deps.Media != nil }

// resultCaption is the caption contract: provider title and its body lines.
// The source URL is deliberately not part of the caption; the batch caption
// names the platform and query instead. Nothing is invented; an empty provider
// field stays empty.
func resultCaption(fallbackTitle string, result search.Result, index int) string {
	head := result.Title
	if head == "" && fallbackTitle != "" {
		head = fmt.Sprintf("%s #%d", fallbackTitle, index)
	}
	var b strings.Builder
	b.WriteString(head)
	if result.Body != "" {
		b.WriteString("\n")
		b.WriteString(result.Body)
	}
	return b.String()
}

// batchCaption merges the batch detail into the first image's caption so the
// album and its range arrive as one bubble. first/last are the planned index
// range, total the planned count; delivery may still skip unreadable items.
func batchCaption(title, query string, result search.Result, first, last, total int) string {
	caption := resultCaption(title, result, first)
	if total <= 1 {
		return caption
	}
	detail := fmt.Sprintf("gambar %d-%d dari %d", first, last, total)
	if query != "" {
		detail = fmt.Sprintf("hasil %q · %s", query, detail)
	}
	if caption == "" {
		return detail
	}
	return caption + "\n" + detail
}

// prepareImage downloads one result image through the guarded client and
// returns the validated JPEG still. Pixiv CDN URLs need the Referer header, so
// they go through PixivImage.
//
// The validated bytes are ALWAYS re-encoded to a JPEG still before send: a raw
// animated GIF/WebP forwarded as a still image is not proven to render in
// WhatsApp. Normalization is mandatory, so a normalization failure is a real
// error — the unsupported/raw container is never passed through.
func (sc *searchCmds) prepareImage(ctx context.Context, result search.Result) ([]byte, error) {
	var (
		data []byte
		err  error
	)
	if search.IsPixivImageURL(result.URL) {
		data, err = sc.client.PixivImage(ctx, result.URL)
	} else {
		data, err = sc.client.Image(ctx, result.URL)
	}
	if err != nil {
		return nil, err
	}
	img, _, err := search.ValidateImageStickerInput(data, search.MaxImageBytes)
	if err != nil {
		return nil, err
	}
	return search.NormalizeStillImage(img)
}

// preparedImage is one prefetched candidate: the validated still, or the error
// that keeps it out of the batch.
type preparedImage struct {
	still []byte
	err   error
}

// prefetchImages prepares result images concurrently (at most 3 held in
// memory) and yields them in original index order. Call stop once when the
// batch ends; it cancels outstanding work and waits for every worker.
func (sc *searchCmds) prefetchImages(ctx context.Context, results []search.Result) (get func(int) preparedImage, stop func()) {
	type slot struct {
		done     chan struct{}
		img      preparedImage
		hadToken bool
		release  sync.Once
	}
	ctx, cancel := context.WithCancel(ctx)
	slots := make([]slot, len(results))
	for i := range slots {
		slots[i].done = make(chan struct{})
	}
	// The token is released only when get consumes the slot, so at most 3
	// stills are ready in memory at once.
	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	// Tokens are taken by ONE dispatcher in index order: with in-order
	// consumption that guarantees a held token always belongs to an index
	// before the one get is waiting on, so no slot can starve behind a later
	// one. Unordered acquires deadlocked exactly there.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range results {
			select {
			case sem <- struct{}{}:
				slots[i].hadToken = true
			case <-ctx.Done():
				for j := i; j < len(results); j++ {
					slots[j].img.err = ctx.Err()
					close(slots[j].done)
				}
				return
			}
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				slots[i].img.still, slots[i].img.err = sc.prepareImage(ctx, results[i])
				close(slots[i].done)
			}(i)
		}
	}()
	// get is replayable: the album path may consume a slot and the sequential
	// fallback then reuses the same prepared bytes instead of re-downloading.
	get = func(i int) preparedImage {
		s := &slots[i]
		<-s.done
		if s.hadToken {
			s.release.Do(func() { <-sem })
		}
		return s.img
	}
	stop = func() {
		cancel()
		wg.Wait()
	}
	return get, stop
}

func (sc *searchCmds) sendImage(ctx context.Context, cc *dispatch.CommandContext, caption string, result search.Result) error {
	still, err := sc.prepareImage(ctx, result)
	if err != nil {
		return err
	}
	return sc.deps.Media.SendImage(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, caption, still)
}

// sendImageBatch sends the already-bounded result slice. Two or more results
// use one native album when the media surface supports it, with the caption
// only on the first item; otherwise (or on a pre-send album failure) it sends
// them sequentially. indexBase keeps `.pin` pagination captions stable, query
// names the search in the first item's caption so the batch stays one bubble.
//
// Preparation failures skip individual candidates. Ambiguous send failures are
// never retried, so a message cannot be duplicated.
func (sc *searchCmds) sendImageBatch(ctx context.Context, cc *dispatch.CommandContext, title, query string, results []search.Result, indexBase int) (int, error) {
	if len(results) > search.MaxAmount {
		results = results[:search.MaxAmount]
	}
	total := len(results)
	firstCaption := ""
	if total > 0 {
		firstCaption = batchCaption(title, query, results[0], indexBase+1, indexBase+total, total)
	}
	get, stop := sc.prefetchImages(ctx, results)
	defer stop()
	sent, skipped := 0, 0
	firstPrepareErr := error(nil)
	if len(results) > 1 {
		if album, ok := sc.deps.Media.(GalleryAlbumMessenger); ok {
			if to, err := types.ParseJID(cc.Envelope.ChatJID); err == nil {
				sources := make([]wa.AlbumSource, len(results))
				for i := range results {
					caption := ""
					if i == 0 {
						caption = firstCaption
					}
					sources[i] = func(ctx context.Context) (wa.MediaSpec, error) {
						p := get(i)
						if p.err != nil {
							return wa.MediaSpec{}, p.err
						}
						return wa.MediaSpec{Kind: wa.MediaKindImage, MimeType: "image/jpeg", Caption: caption, Data: p.still}, nil
					}
				}
				result, err := album.SendAlbum(ctx, to, sources)
				if err == nil {
					return len(results), nil
				}
				if result.ParentID != "" || result.Sent > 0 {
					return result.Sent, fmt.Errorf("kirim %d/%d gambar gagal: %w", result.Sent, total, err)
				}
				// Pre-send failure: no album stanza exists, so sequential is safe.
				firstPrepareErr = err
			}
		}
	}
	for idx := range results {
		if err := ctx.Err(); err != nil {
			return sent, fmt.Errorf("kirim %d/%d gambar lalu dibatalkan: %w", sent, total, err)
		}
		p := get(idx)
		if p.err != nil {
			skipped++
			if firstPrepareErr == nil {
				firstPrepareErr = p.err
			}
			continue
		}
		caption := resultCaption(title, results[idx], indexBase+idx+1)
		if idx == 0 {
			caption = firstCaption
		}
		if err := sc.deps.Media.SendImage(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, caption, p.still); err != nil {
			return sent, fmt.Errorf("kirim %d/%d gambar gagal: %w", sent, total, err)
		}
		sent++
	}
	if sent == 0 && skipped > 0 {
		return 0, fmt.Errorf("kirim 0/%d gambar gagal: %w", total, firstPrepareErr)
	}
	return sent, nil
}

// searchPager is the pagination state of one successful batch, expressed the
// way every handler already parses it: `--geser` is the page size and `--page`
// the 1-based page (offset = (page-1)*amount). extra carries flags the family
// needs to run the same query again (e.g. `--nsfw --confirm`).
type searchPager struct {
	text   string
	amount int
	page   int
	extra  string
}

// sendSearchPager sends "Lagi"/"Sebelumnya" quick replies after a batch has
// already arrived. The reply id carries the whole next command, so the buttons
// need no server state. Text-first: the batch is sent, so a build/send error is
// logged and ignored — never turned into a command failure.
func (sc *searchCmds) sendSearchPager(ctx context.Context, cc *dispatch.CommandContext, title string, p searchPager, hasNext bool) {
	if sc.deps == nil || sc.deps.InteractiveSender == nil || p.amount < 1 || p.page < 1 {
		return
	}
	cmd := cc.Envelope.Prefix + cc.Envelope.Command
	if cc.Envelope.Command == "" {
		return
	}
	pageID := func(page int) string {
		parts := []string{cmd}
		if p.text != "" {
			parts = append(parts, p.text)
		}
		parts = append(parts, fmt.Sprintf("--geser %d --page %d", p.amount, page))
		if p.extra != "" {
			parts = append(parts, p.extra)
		}
		return strings.Join(parts, " ")
	}
	var buttons []interactive.QuickReply
	if p.page > 1 {
		buttons = append(buttons, interactive.QuickReply{Title: "Sebelumnya", ID: pageID(p.page - 1)})
	}
	if hasNext {
		buttons = append(buttons, interactive.QuickReply{Title: "Lagi", ID: pageID(p.page + 1)})
	}
	if len(buttons) == 0 {
		return
	}
	msg, err := interactive.BuildNativeFlowQuickReplies(title, fmt.Sprintf("Halaman %d", p.page), "Rhin", buttons)
	if err != nil {
		slog.Warn("search_pager_build_failed", "err", err.Error())
		return
	}
	if err := sc.deps.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg); err != nil {
		slog.Warn("search_pager_send_failed", "err", err.Error())
	}
}

// imageResults is the shared body for the plain image providers.
func (sc *searchCmds) imageResults(
	ctx context.Context, cc *dispatch.CommandContext, title, usageText string,
	fetch func(context.Context, search.Args) ([]search.Result, error),
) error {
	if !sc.ready() {
		return unavailable("")
	}
	args := search.ParseArgs(stripBatchFlags(cc.Envelope.RawArgs), search.DefaultAmount)
	if args.Text == "" {
		return &dispatch.UsageError{Message: usageText}
	}
	results, err := fetch(ctx, args.Args())
	if err != nil {
		return failProvider(cc, title, "", err)
	}
	if len(results) == 0 {
		// A real, succeeded query with zero hits is an honest no-work outcome;
		// the frame is refunded and the single hint explains it.
		return &dispatch.UsageError{Message: fmt.Sprintf("ga nemu gambar yang cocok di %s.", title)}
	}
	if err := sc.sendImageBatchWithStyle(ctx, cc, title, title, args.Text, results, 0, searchPager{
		text: args.Text, amount: args.Amount, page: args.Page,
	}, len(results) >= args.Amount); err != nil {
		return fmt.Errorf("%s: %w", title, err)
	}
	return nil
}

// sendImageBatchWithStyle is the shared batch path for every image provider.
// Carousel is the default; --album/env=album forces the album, and a carousel
// that could not send anything (missing capability or every candidate failed
// to prepare) falls through to the album. A carousel replaces the separate
// pager (Next rides its last card); only the album path sends the pager.
// The media-failed mark and the caller's error prefix stay at the caller.
func (sc *searchCmds) sendImageBatchWithStyle(
	ctx context.Context, cc *dispatch.CommandContext, title, pagerTitle, query string,
	results []search.Result, indexBase int, pager searchPager, hasNext bool,
) error {
	if !sc.deps.batchAlbumRequested(cc.Envelope.RawArgs) {
		nextID := ""
		if hasNext {
			nextID = carouselNextID(cc, pager.text, pager.amount, pager.page+1, pager.extra)
		}
		handled, cerr := sc.sendBatchAsCarousel(ctx, cc, title, query, results, indexBase, nextID)
		if handled {
			if cerr != nil {
				cc.MarkMediaFailed()
				return cerr
			}
			return nil
		}
		if cerr != nil {
			slog.Warn("search_carousel_fallback", "command", title, "err", cerr.Error())
		}
	}
	sent, err := sc.sendImageBatch(ctx, cc, title, query, results, indexBase)
	if err != nil {
		cc.MarkMediaFailed()
		return err
	}
	if sent == 0 {
		cc.MarkMediaFailed()
		return fmt.Errorf("tidak ada gambar yang berhasil dikirim")
	}
	sc.sendSearchPager(ctx, cc, pagerTitle, pager, hasNext)
	return nil
}

// ── .pin / .pinterest / .pinterestsearch ───────────────────────────────────

func (sc *searchCmds) pinterestCmd() dispatch.HandlerFunc {
	usageText := searchUsage("cari gambar pinterest",
		".pinterest [kata kunci]",
		".pin [kata kunci] --geser 10 --page 2")
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if !sc.ready() {
			return unavailable("")
		}
		q := search.ParseArgs(stripBatchFlags(cc.Envelope.RawArgs), search.DefaultAmount)
		if q.Text == "" {
			return &dispatch.UsageError{Message: usageText}
		}
		urls, err := sc.client.Pinterest(ctx, q.Text)
		if err != nil {
			return failProvider(cc, "pinterest", "", err)
		}
		// v1 paginates the already-fetched list client-side
		// (sendPinterestCarousel: data.slice(offset, offset+amount)).
		offset := (q.Page - 1) * q.Amount
		if offset >= len(urls) {
			return &dispatch.UsageError{Message: "Hasil berikutnya udah habis."}
		}
		end := min(offset+q.Amount, len(urls))
		total := end - offset
		results := make([]search.Result, 0, total)
		for _, rawURL := range urls[offset:end] {
			results = append(results, search.Result{
				URL:    rawURL,
				Source: rawURL,
			})
		}
		// Title stays empty so the batch caption carries no synthetic provider
		// header; the pager keeps naming Pinterest.
		if err := sc.sendImageBatchWithStyle(ctx, cc, "", "Pinterest", q.Text, results, offset, searchPager{
			text: q.Text, amount: q.Amount, page: q.Page,
		}, len(urls) > end); err != nil {
			// A partial batch is NOT success: surface the real error with the
			// actual count so the dispatcher refunds and the user is told what
			// arrived. Never retried (no duplicate sends).
			return fmt.Errorf("pinterest: %w", err)
		}
		return nil
	}
}

// ── .pinstik family ────────────────────────────────────────────────────────

// pinstikCmd ports v1 search.js:468-509: pick one image from the first 20
// Pinterest results, convert it to a sticker, send it.
//
// Deviation from v1, deliberate: v1's pinstik path wrote its own metadata
// (`packname: "rhinzu pack", author: "rhin"`). This port uses the shared
// Deps.stickerMetadata() (『 R 』 pack + publisher) so every sticker the bot
// emits carries one watermark.
func (sc *searchCmds) pinstikCmd() dispatch.HandlerFunc {
	usageText := searchUsage("ubah hasil pinterest jadi sticker",
		".pinsticker [kata kunci]",
		".pinstik [kata kunci]")
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if !sc.ready() {
			return unavailable("")
		}
		query := strings.TrimSpace(cc.Envelope.RawArgs)
		if query == "" {
			return &dispatch.UsageError{Message: usageText}
		}
		urls, err := sc.client.Pinterest(ctx, query)
		if err != nil {
			return failProvider(cc, "pinstik", "", err)
		}
		if len(urls) == 0 {
			return &dispatch.UsageError{Message: "Tidak ditemukan!"}
		}
		pool := urls
		if len(pool) > search.MaxPinterestPicks {
			pool = pool[:search.MaxPinterestPicks]
		}
		rawURL := pool[rand.Intn(len(pool))] //nolint:gosec // cosmetic pick, not security
		data, err := sc.client.Image(ctx, rawURL)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("pinstik: %w", err)
		}
		if _, _, err := search.ValidateImageStickerInput(data, search.MaxImageBytes); err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("pinstik: %w", err)
		}
		webp, _, err := ffmpeg.ConvertToSticker(ctx, data, false, sc.deps.stickerMetadata())
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("pinstik: %w", err)
		}
		if err := sc.deps.Media.SendSticker(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, webp); err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("pinstik send: %w", err)
		}
		return nil
	}
}

// ── .gis / .googleimage family ─────────────────────────────────────────────

// googleImageCmd ports v1 search.js:511-582: one random image from the Google
// image result list.
func (sc *searchCmds) googleImageCmd() dispatch.HandlerFunc {
	usageText := searchUsage("cari gambar di google",
		".googleimage [kata kunci]",
		".gimg [kata kunci]")
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if !sc.ready() {
			return unavailable("")
		}
		query := strings.TrimSpace(cc.Envelope.RawArgs)
		if query == "" {
			return &dispatch.UsageError{Message: usageText}
		}
		urls, err := sc.client.GoogleImages(ctx, query)
		if err != nil {
			return failProvider(cc, "gis", "", err)
		}
		if len(urls) == 0 {
			return &dispatch.UsageError{Message: "Tidak ditemukan!"}
		}
		rawURL := urls[rand.Intn(len(urls))] //nolint:gosec // cosmetic pick, not security
		result := search.GoogleImageResult(rawURL, query)
		if err := sc.sendImage(ctx, cc, resultCaption("Google Image Search", result, 1), result); err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("gis: %w", err)
		}
		return nil
	}
}

// ── .pinvid family ─────────────────────────────────────────────────────────

// pinterestVideoCmd ports v1 search.js:584-723. v1 resolved the download URL
// per pin and sent a carousel with --geser or a single video otherwise; this
// text-first port sends the first `Amount` resolvable videos sequentially.
func (sc *searchCmds) pinterestVideoCmd() dispatch.HandlerFunc {
	usageText := searchUsage("cari video pinterest",
		".pinterestvideo [kata kunci]",
		".pinvid [kata kunci] --geser 3")
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if !sc.ready() {
			return unavailable("")
		}
		q := search.ParseArgs(cc.Envelope.RawArgs, search.DefaultAmount)
		if q.Text == "" {
			return &dispatch.UsageError{Message: usageText}
		}
		pins, err := sc.client.PinterestVideos(ctx, q.Text)
		if err != nil {
			return failProvider(cc, "pinvid", "", err)
		}
		if len(pins) == 0 {
			return &dispatch.UsageError{Message: "Video tidak ditemukan!"}
		}
		if len(pins) > q.Amount {
			pins = pins[:q.Amount]
		}
		total := len(pins)
		sent := 0
		for _, pin := range pins {
			if err := ctx.Err(); err != nil {
				cc.MarkMediaFailed()
				return fmt.Errorf("pinvid: kirim %d/%d video lalu dibatalkan: %w", sent, total, err)
			}
			videoURL, err := sc.client.PinterestVideoDownload(ctx, pin.Link)
			if err != nil {
				// A pin we cannot resolve is a real failure, not something to
				// silently skip: report where we stopped with the actual count.
				cc.MarkMediaFailed()
				return fmt.Errorf("pinvid: kirim %d/%d video gagal (resolusi): %w", sent, total, err)
			}
			if videoURL == "" {
				cc.MarkMediaFailed()
				return fmt.Errorf("pinvid: kirim %d/%d video gagal: tidak ada URL video untuk %s", sent, total, pin.Link)
			}
			data, err := sc.client.Video(ctx, videoURL)
			if err != nil {
				cc.MarkMediaFailed()
				return fmt.Errorf("pinvid: kirim %d/%d video gagal (unduh): %w", sent, total, err)
			}
			// Size + container guard BEFORE the bytes reach WhatsApp.
			if _, err := search.ValidateVideoInput(data, search.MaxVideoBytes); err != nil {
				cc.MarkMediaFailed()
				return fmt.Errorf("pinvid: kirim %d/%d video gagal (format): %w", sent, total, err)
			}
			title := pin.Title
			if title == "" {
				title = "Pinterest video"
			}
			caption := title
			if err := sc.deps.Media.SendVideo(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, caption, data); err != nil {
				// Partial delivery is a failure, not a success: keep what
				// arrived, report the real count, never retry.
				cc.MarkMediaFailed()
				return fmt.Errorf("pinvid: kirim %d/%d video gagal: %w", sent, total, err)
			}
			sent++
		}
		return nil
	}
}

// ── .animesearch ───────────────────────────────────────────────────────────

// animeSearchCmd ports v1 search.js:725-790 (trace.moe). v1 uploaded the probe
// image to a CDN first; this port POSTs the bytes straight to trace.moe, so no
// third-party CDN and no TERMAI_CDN_KEY is needed. The image is the
// user-provided reply/attachment only — never an automatic chat photo.
func (sc *searchCmds) animeSearchCmd() dispatch.HandlerFunc {
	usageText := searchUsage("cari anime dari gambar atau sticker",
		".animesearch (reply gambar/sticker dengan caption .animesearch)")
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if sc.client == nil || sc.deps == nil || sc.deps.DownloadMedia == nil || sc.deps.Media == nil {
			return unavailable("")
		}
		env := cc.Envelope
		hasMedia := env.Media.Kind != ingest.MediaNone ||
			(env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone)
		if !hasMedia {
			return &dispatch.UsageError{Message: usageText}
		}
		data, _, err := sc.deps.DownloadMedia(ctx, env)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("animesearch download: %w", err)
		}
		if err := search.GuardBytes(data, search.MaxAnimeImageBytes); err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("animesearch: %w", err)
		}
		matches, err := sc.client.TraceMoe(ctx, data)
		if err != nil {
			return failProvider(cc, "animesearch", "", err)
		}
		if len(matches) == 0 {
			return &dispatch.UsageError{Message: " Tidak ditemukan informasi anime untuk gambar yang diberikan."}
		}
		best := matches[0]
		caption := search.AnimeCaption(best)
		// The preview frame is a trace.moe-hosted JPEG: same guarded fetch as
		// every other provider. A failed preview still leaves real text data,
		// so answer with the caption rather than failing the whole command.
		preview, err := sc.client.Image(ctx, best.Image)
		if err == nil {
			if img, _, verr := search.ValidateImageStickerInput(preview, search.MaxImageBytes); verr == nil {
				if still, nerr := search.NormalizeStillImage(img); nerr == nil {
					if sendErr := sc.deps.Media.SendImage(ctx, env.ChatJID, env.MessageID, caption, still); sendErr == nil {
						return nil
					}
				}
			}
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, caption)
	}
}

// ── .safebooru / .booru ────────────────────────────────────────────────────

func (sc *searchCmds) safebooruCmd() dispatch.HandlerFunc {
	usageText := searchUsage("cari gambar anime/fanart safe dari Safebooru",
		".safebooru hatsune miku",
		".booru touhou --geser 10")
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		return sc.imageResults(ctx, cc, "Safebooru", usageText,
			func(ctx context.Context, args search.Args) ([]search.Result, error) {
				return sc.client.Safebooru(ctx, args)
			})
	}
}

// ── .danbooru ──────────────────────────────────────────────────────────────

// danbooruCmd ports v1 search.js:945-1032 with the same safety posture: SAFE
// by default, and R-18 output only after an explicit `--nsfw --confirm` from an
// owner or group admin. v1 asked for the confirmation interactively; here the
// flag IS the confirmation, so no pending-state is invented.
func (sc *searchCmds) danbooruCmd() dispatch.HandlerFunc {
	usageText := searchUsage("cari gambar anime/fanart dari Danbooru",
		".danbooru hatsune miku",
		".danbooru hatsune miku --nsfw --confirm (R-18, owner/admin)")
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if !sc.ready() {
			return unavailable("")
		}
		q := search.ParseArgs(stripBatchFlags(cc.Envelope.RawArgs), search.DefaultAmount)
		if q.Text == "" {
			return &dispatch.UsageError{Message: usageText}
		}
		// SAFE by default. R-18 is an explicit opt-in: `--nsfw` AND
		// owner/admin AND `--confirm`. `--confirm` alone is not an NSFW
		// request, so a plain safe search never needs it.
		allowNSFW := false
		if q.NSFW {
			if !cc.IsOwner && !cc.IsGroupAdmin {
				return &dispatch.UsageError{Message: " Danbooru mode R-18 cuma bisa dipakai owner bot atau admin grup."}
			}
			if !q.Confirm {
				return &dispatch.UsageError{Message: " Danbooru bisa nunjukin konten NSFW/eksplisit. Tambahin `--confirm` kalau mau lanjut."}
			}
			allowNSFW = true
		}
		results, err := sc.client.Danbooru(ctx, q.Args(), allowNSFW)
		if err != nil {
			return failProvider(cc, "danbooru", "", err)
		}
		if len(results) == 0 {
			return &dispatch.UsageError{Message: "ga nemu gambar yang cocok di Danbooru."}
		}
		extra := ""
		if allowNSFW {
			extra = "--nsfw --confirm"
		}
		if err := sc.sendImageBatchWithStyle(ctx, cc, "Danbooru", "Danbooru", q.Text, results, 0, searchPager{
			text: q.Text, amount: q.Amount, page: q.Page, extra: extra,
		}, len(results) >= q.Amount); err != nil {
			return fmt.Errorf("danbooru: %w", err)
		}
		return nil
	}
}

// ── .waifu / .waifuim ──────────────────────────────────────────────────────

func (sc *searchCmds) waifuCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if !sc.ready() {
			return unavailable("")
		}
		q := search.ParseArgs(stripBatchFlags(cc.Envelope.RawArgs), search.DefaultAmount)
		// v1 warns before NSFW and needs an explicit confirmation
		// (search.js:1046-1060); --nsfw --confirm is that opt-in.
		allowNSFW := false
		if q.NSFW {
			if !q.Confirm {
				return &dispatch.UsageError{Message: " Waifu.im mode NSFW bisa nunjukin konten eksplisit. Tambahin `--confirm` kalau mau lanjut."}
			}
			allowNSFW = true
		}
		results, err := sc.client.WaifuIm(ctx, q.Args(), allowNSFW)
		if err != nil {
			return failProvider(cc, "waifu", "", err)
		}
		if len(results) == 0 {
			return &dispatch.UsageError{Message: "ga nemu gambar yang cocok di Waifu.im."}
		}
		extra := ""
		if allowNSFW {
			extra = "--nsfw --confirm"
		}
		if err := sc.sendImageBatchWithStyle(ctx, cc, "Waifu.im", "Waifu.im", q.Text, results, 0, searchPager{
			text: q.Text, amount: q.Amount, page: q.Page, extra: extra,
		}, len(results) >= q.Amount); err != nil {
			return fmt.Errorf("waifu: %w", err)
		}
		return nil
	}
}

// ── .neko / .nekos ─────────────────────────────────────────────────────────

// nekoCmd has no query (v1 search.js:1103-1152 ignores args), so there is no
// usage branch: the provider is always queried for random safe nekos.
func (sc *searchCmds) nekoCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if !sc.ready() {
			return unavailable("")
		}
		q := search.ParseArgs(stripBatchFlags(cc.Envelope.RawArgs), search.DefaultAmount)
		results, err := sc.client.Neko(ctx, q.Args())
		if err != nil {
			return failProvider(cc, "neko", "", err)
		}
		if len(results) == 0 {
			return &dispatch.UsageError{Message: "ga nemu neko yang cocok."}
		}
		if err := sc.sendImageBatchWithStyle(ctx, cc, "NekosAPI", "NekosAPI", q.Text, results, 0, searchPager{
			text: q.Text, amount: q.Amount, page: q.Page,
		}, len(results) >= q.Amount); err != nil {
			return fmt.Errorf("neko: %w", err)
		}
		return nil
	}
}

// ── .openimg / .openverse ──────────────────────────────────────────────────

func (sc *searchCmds) openverseCmd() dispatch.HandlerFunc {
	usageText := searchUsage("cari gambar open-license dari Openverse",
		".openimg sunset beach",
		".openverse mountain landscape --geser 10")
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		return sc.imageResults(ctx, cc, "Openverse", usageText,
			func(ctx context.Context, args search.Args) ([]search.Result, error) {
				return sc.client.Openverse(ctx, args)
			})
	}
}

// ── .pixiv / .pixiv_safe / .pixiv_nsfw ─────────────────────────────────────

func (sc *searchCmds) pixivCmd(mode search.PixivMode) dispatch.HandlerFunc {
	nsfw := mode == search.PixivNSFW
	description := "cari artwork safe dari Pixiv"
	usageLines := []string{".pixiv_safe hatsune miku", ".pixiv hatsune miku --geser 10"}
	title := "Pixiv Safe"
	if nsfw {
		description = "cari artwork NSFW dari Pixiv"
		usageLines = []string{".pixiv_nsfw hatsune miku --confirm"}
		title = "Pixiv NSFW"
	}
	usageText := searchUsage(description, usageLines...)
	emptyText := "ga nemu artwork safe yang cocok di Pixiv."
	if nsfw {
		emptyText = "ga nemu artwork NSFW yang cocok di Pixiv."
	}
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if !sc.ready() {
			return unavailable("")
		}
		q := search.ParseArgs(stripBatchFlags(cc.Envelope.RawArgs), search.DefaultAmount)
		if q.Text == "" {
			return &dispatch.UsageError{Message: usageText}
		}
		if nsfw {
			// v1 search.js:1314-1332: group use is owner/admin only, and the
			// R-18 warning must be confirmed.
			if cc.Envelope.IsGroup && !cc.IsOwner && !cc.IsGroupAdmin {
				return &dispatch.UsageError{Message: " Pixiv NSFW di grup cuma bisa dipakai admin grup atau owner bot. Kalau bukan admin, pakai chat private aja."}
			}
			if !q.Confirm {
				return &dispatch.UsageError{Message: " Pixiv NSFW bisa menampilkan konten R-18. Tambahin `--confirm` kalau mau lanjut."}
			}
		}
		results, err := sc.client.Pixiv(ctx, q.Args(), mode)
		if err != nil {
			// A missing refresh token is a configuration no-work outcome, not
			// a command failure: refund and say so without burning credit.
			return failProvider(cc, "pixiv", "PIXIV_REFRESH_TOKEN belum di-set", err)
		}
		if len(results) == 0 {
			return &dispatch.UsageError{Message: emptyText}
		}
		extra := ""
		if nsfw {
			extra = "--confirm"
		}
		if err := sc.sendImageBatchWithStyle(ctx, cc, title, title, q.Text, results, 0, searchPager{
			text: q.Text, amount: q.Amount, page: q.Page, extra: extra,
		}, len(results) >= q.Amount); err != nil {
			return fmt.Errorf("pixiv: %w", err)
		}
		return nil
	}
}
