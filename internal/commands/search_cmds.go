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
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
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
	// mem is the bounded continuity store (see searchMemory): the pin list a
	// chat already fetched, plus the URLs a random provider already delivered.
	mem *searchMemory
}

// searchMemory is the bounded, in-process continuity store for this family.
// Two shapes only:
//   - list: the pin list one chat already fetched, so page 2+ continues it
//     instead of re-scraping (Pinterest takes no page parameter, so a fresh
//     fetch CAN re-order the same pool and put page 1's pins back in 6-10).
//   - seen: the URLs a random provider (waifu/neko) already delivered, so a
//     "Lagi" tap does not repeat them.
//
// ONE retained-text budget covers both shapes (key text + URL text), plus a
// per-entry cap, an entry-count cap per shape and a TTL on both. No
// persistence, no goroutines. V1 kept no such state: it re-fetched/re-rolled on
// every request.
type searchMemory struct {
	mu        sync.Mutex
	lists     map[string]searchListEntry
	listOrder []string
	seen      map[string]searchSeenEntry
	seenOrder []string
	// bytes is every retained key + URL byte, lists and seen together.
	bytes int
	now   func() time.Time
}

type searchListEntry struct {
	urls  []string
	shown int // cumulative accepted output for cursor-based providers (.gis)
	page  int // next page expected by this cursor
	bytes int // len(key) + retained URL text for this entry
	at    time.Time
}

type searchSeenEntry struct {
	urls  map[string]struct{}
	bytes int
	at    time.Time
}

const (
	searchMemoryTTL = 10 * time.Minute
	// Entry-count caps per shape; the byte budget is the real bound.
	searchMemoryMaxLists = 128
	searchMemoryMaxSeen  = 128
	// One entry is key + a handful of provider URLs. A provider list that does
	// not fit (maxJSONBytes is 4 MiB per response) is simply not retained, so a
	// later page answers honestly instead of pinning it in memory.
	searchMemoryMaxEntryBytes = 64 << 10
	// Hard cap on ALL retained text (lists + seen + keys), far under the
	// process memory budget.
	searchMemoryMaxBytes = 1 << 20
)

func newSearchMemory() *searchMemory {
	return &searchMemory{
		lists: make(map[string]searchListEntry),
		seen:  make(map[string]searchSeenEntry),
		now:   time.Now,
	}
}

func searchMemoryKey(chat, sender, command, query string) string {
	return chat + "\x00" + sender + "\x00" + strings.ToLower(strings.TrimSpace(command)) +
		"\x00" + strings.ToLower(strings.TrimSpace(query))
}

func urlBytes(urls []string) int {
	n := 0
	for _, u := range urls {
		n += len(u)
	}
	return n
}

// list returns the stored pin list for a later page, or nil when there is none
// (never stored, expired or evicted). The slice is shared read-only: callers
// must never mutate it; storeList keeps its own copy.
func (m *searchMemory) list(key string) []string {
	urls, _, _, _ := m.listShown(key)
	return urls
}

// listShown also returns the cursor's cumulative accepted output and expected
// next page, so short pages and stale taps do not reuse a later cursor.
func (m *searchMemory) listShown(key string) ([]string, int, int, bool) {
	if m == nil {
		return nil, 0, 0, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.lists[key]
	if !ok {
		return nil, 0, 0, false
	}
	if m.now().Sub(e.at) > searchMemoryTTL {
		m.dropList(key)
		return nil, 0, 0, false
	}
	return e.urls, e.shown, e.page, true
}

// storeList keeps the list the current page was cut from. An empty slice is a
// valid marker: the continuation exists but its candidate pool is exhausted.
func (m *searchMemory) storeList(key string, urls []string) {
	m.storeListShown(key, urls, 0, 0)
}

// storeListShown stores the remaining candidate suffix plus the cumulative
// accepted output that produced it and the next page it belongs to.
func (m *searchMemory) storeListShown(key string, urls []string, shown, page int) {
	if m == nil {
		return
	}
	size := len(key) + urlBytes(urls)
	if size > searchMemoryMaxEntryBytes {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.lists[key]; ok {
		m.dropList(key)
	}
	for len(m.listOrder) >= searchMemoryMaxLists {
		m.dropList(m.listOrder[0])
	}
	for m.bytes+size > searchMemoryMaxBytes {
		if !m.dropOldest() {
			return
		}
	}
	m.lists[key] = searchListEntry{urls: append([]string{}, urls...), shown: shown, page: page, bytes: size, at: m.now()}
	m.listOrder = append(m.listOrder, key)
	m.bytes += size
}

// drop removes one cursor under the memory lock.
func (m *searchMemory) drop(key string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dropList(key)
}

func (m *searchMemory) dropList(key string) {
	e, ok := m.lists[key]
	if !ok {
		return
	}
	m.bytes -= e.bytes
	delete(m.lists, key)
	for i, k := range m.listOrder {
		if k == key {
			m.listOrder = append(m.listOrder[:i], m.listOrder[i+1:]...)
			break
		}
	}
}

// unseen filters out URLs this chat already delivered for the same command and
// query. It never marks anything: only a fully delivered batch is remembered.
func (m *searchMemory) unseen(key string, urls []string) []string {
	if m == nil || len(urls) == 0 {
		return urls
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.seen[key]
	if !ok {
		return urls
	}
	if m.now().Sub(e.at) > searchMemoryTTL {
		m.dropSeen(key)
		return urls
	}
	out := make([]string, 0, len(urls))
	for _, u := range urls {
		if _, dup := e.urls[u]; dup {
			continue
		}
		out = append(out, u)
	}
	return out
}

// markSeen remembers a fully delivered batch. Growth is bounded for an EXISTING
// key too: the entry stops accepting URLs at the per-entry cap and the global
// budget evicts the oldest entry (which may be this one).
func (m *searchMemory) markSeen(key string, urls []string) {
	if m == nil || len(urls) == 0 || len(key) > searchMemoryMaxEntryBytes {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	e, ok := m.seen[key]
	if ok && now.Sub(e.at) > searchMemoryTTL {
		m.dropSeen(key)
		ok = false
	}
	if !ok {
		for len(m.seenOrder) >= searchMemoryMaxSeen {
			m.dropSeen(m.seenOrder[0])
		}
		e = searchSeenEntry{urls: make(map[string]struct{}, len(urls)), bytes: len(key), at: now}
	}
	added := 0
	for _, u := range urls {
		if _, dup := e.urls[u]; dup {
			continue
		}
		if e.bytes+added+len(u) > searchMemoryMaxEntryBytes {
			break
		}
		e.urls[u] = struct{}{}
		added += len(u)
	}
	if added == 0 {
		if ok {
			e.at = now
			m.seen[key] = e
		}
		return
	}
	e.bytes += added
	e.at = now
	if !ok {
		m.seen[key] = e
		m.seenOrder = append(m.seenOrder, key)
	} else {
		m.seen[key] = e
	}
	m.bytes += added
	if !ok {
		m.bytes += len(key)
	}
	for m.bytes > searchMemoryMaxBytes {
		if !m.dropOldest() {
			return
		}
	}
}

func (m *searchMemory) dropSeen(key string) {
	e, ok := m.seen[key]
	if !ok {
		return
	}
	m.bytes -= e.bytes
	delete(m.seen, key)
	for i, k := range m.seenOrder {
		if k == key {
			m.seenOrder = append(m.seenOrder[:i], m.seenOrder[i+1:]...)
			break
		}
	}
}

// dropOldest evicts the older of the two shape heads. It reports false when the
// store is empty.
func (m *searchMemory) dropOldest() bool {
	haveList := len(m.listOrder) > 0
	haveSeen := len(m.seenOrder) > 0
	switch {
	case !haveList && !haveSeen:
		return false
	case !haveSeen:
		m.dropList(m.listOrder[0])
		return true
	case !haveList:
		m.dropSeen(m.seenOrder[0])
		return true
	}
	if m.lists[m.listOrder[0]].at.After(m.seen[m.seenOrder[0]].at) {
		m.dropSeen(m.seenOrder[0])
		return true
	}
	m.dropList(m.listOrder[0])
	return true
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
	sc := &searchCmds{deps: deps, client: client, mem: newSearchMemory()}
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
func unavailable() error {
	return &dispatch.UsageError{Message: "fitur pencarian gambar belum siap nih, coba lagi bentar ya."}
}

// interactiveTap reports whether the frame is a button/list tap rather than a
// typed command. Only a tap may be told "continuation expired"; a typed
// `--page N` keeps v1's fetch-the-pool behavior.
func interactiveTap(raw *waE2E.Message) bool {
	if raw == nil {
		return false
	}
	return raw.GetInteractiveResponseMessage() != nil || raw.GetButtonsResponseMessage() != nil ||
		raw.GetListResponseMessage() != nil || raw.GetTemplateButtonReplyMessage() != nil
}

// actorIsGroupAdmin resolves admin state for the CURRENT actor on a route that
// is not AdminOnly: the dispatcher fills cc.IsGroupAdmin only for AdminOnly
// routes, so a conditionally-NSFW search route must resolve it here instead of
// receiving a silently false flag. The check is roster-based on the trusted
// inbound identity pair (the canonical sender JID this stanza resolved plus the
// LID WhatsApp paired with it) - never a digit or namespace guess. Owner and
// metadata failure both stay fail-closed for non-owners.
func (sc *searchCmds) actorIsGroupAdmin(ctx context.Context, cc *dispatch.CommandContext) bool {
	if cc.IsOwner || cc.IsGroupAdmin {
		return true
	}
	if sc.deps == nil || sc.deps.GroupLister == nil || !cc.Envelope.IsGroup || cc.Envelope.ChatJID == "" {
		return false
	}
	detail, err := sc.deps.GroupLister.GroupInfo(ctx, cc.Envelope.ChatJID, cc.Envelope.SenderJID)
	// Same trust bar as the AI reset guard (ai_cmds.go:846): a detail that is
	// not provably for THIS group fails closed.
	if err != nil || detail.JID == "" || detail.JID != cc.Envelope.ChatJID {
		if err != nil {
			slog.Warn("search_group_admin_check_failed", "err", err.Error())
		}
		return false
	}
	if detail.IsUserAdmin {
		return true
	}
	// Exact identity match only: the canonical sender JID this stanza resolved
	// and the LID WhatsApp paired with it. Never compare bare digits across the
	// PN/LID namespaces.
	for _, admin := range detail.Admins {
		if admin == cc.Envelope.SenderJID || (cc.Envelope.SenderLID != "" && admin == cc.Envelope.SenderLID) {
			return true
		}
	}
	return false
}

// failProvider classifies a provider error the same way for every family. A
// missing provider configuration (ErrProviderUnavailable) is a typed no-work
// outcome: full refund, one hint, NO MarkMediaFailed. Any other error is a real
// failure the dispatcher refunds with the media ratio.
func failProvider(cc *dispatch.CommandContext, label, reason string, err error) error {
	if errors.Is(err, search.ErrProviderUnavailable) {
		return unavailable()
	}
	cc.MarkMediaFailed()
	wrapped := fmt.Errorf("%s: %w", label, err)
	return providerFailureNote(wrapped)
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

// imageResultRef is the bounded, public reference for one delivered search
// image: the number the user saw, the provider title/body already shown in the
// caption, and a page URL only when the provider actually gave a valid one. It
// never carries image bytes.
func imageResultRef(fallbackTitle string, result search.Result, ordinal int) dispatch.ResultRef {
	summary := strings.TrimSpace(result.Title)
	if summary == "" && fallbackTitle != "" {
		summary = fmt.Sprintf("%s #%d", fallbackTitle, ordinal)
	}
	if body := strings.TrimSpace(result.Body); body != "" {
		summary += " — " + body
	}
	source := httpSourceURL(result.Source)
	if source == "" {
		source = httpSourceURL(result.URL)
	}
	return dispatch.ResultRef{Kind: "image", ItemOrdinal: ordinal, Summary: summary, SourceURL: source}
}

// batchResultRefs maps the accepted candidates of one batch onto the numbers
// the captions show (bounded pages renumber contiguously).
func batchResultRefs(fallbackTitle string, results []search.Result, accepted []int, indexBase int, bounded bool) []dispatch.ResultRef {
	refs := make([]dispatch.ResultRef, 0, len(accepted))
	for ord, idx := range accepted {
		number := indexBase + idx + 1
		if bounded {
			number = indexBase + ord + 1
		}
		refs = append(refs, imageResultRef(fallbackTitle, results[idx], number))
	}
	return refs
}

// sendWithResultRef declares one item reference for this send only.
func sendWithResultRef(ctx context.Context, ref dispatch.ResultRef) context.Context {
	if ref.ItemOrdinal < 1 {
		return ctx
	}
	return dispatch.ResultRefsContext(ctx, []dispatch.ResultRef{ref})
}

// batchCaption merges the shown range into the first item's caption. It does
// not claim a remote total: when another page may exist, "gambar 1-5" avoids
// the false "dari 5" that contradicted the Lagi button.
func batchCaption(title, query string, result search.Result, first, last, total int) string {
	caption := resultCaption(title, result, first)
	if total <= 1 {
		return caption
	}
	detail := fmt.Sprintf("gambar %d-%d", first, last)
	if query != "" {
		detail = fmt.Sprintf("hasil %q · %s", query, detail)
	}
	if caption == "" {
		return detail
	}
	return caption + "\n" + detail
}

// boundedShortNote marks a page that stopped at the per-request reserve cap
// while more pool remains; exhausted pools stay silent (no dead Next).
func boundedShortNote(accepted, requested int, morePool bool) string {
	if morePool && accepted < requested {
		return "sebagian URL gagal, coba lagi"
	}
	return ""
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

// sendImageBatch sends results as one album or sequential images. limit > 0 is
// bounded refill (.gis): failed candidates are skipped until limit accepted
// images or the reserve ends; consumed advances the caller's cursor. limit <= 0
// keeps the provider-page behavior. Ambiguous sends are never retried.
func (sc *searchCmds) sendImageBatch(ctx context.Context, cc *dispatch.CommandContext, title, query string, results []search.Result, indexBase, limit int, morePool bool, get func(int) preparedImage) (sent, consumed int, err error) {
	bounded := limit > 0
	if !bounded {
		if len(results) > search.MaxAmount {
			results = results[:search.MaxAmount]
		}
		limit = len(results)
	}
	total := len(results)
	if total == 0 {
		return 0, 0, nil
	}
	attempted := min(limit, total)
	if get == nil {
		var stop func()
		get, stop = sc.prefetchImages(ctx, results)
		defer stop()
	}
	album, hasAlbum := sc.deps.Media.(GalleryAlbumMessenger)
	var to types.JID
	if hasAlbum {
		to, _ = types.ParseJID(cc.Envelope.ChatJID)
	}
	if hasAlbum && to.User != "" && total > 1 {
		// Prepare every candidate before the album. SendAlbum aborts on the
		// first source error, so one bad GIS URL used to cancel the whole album
		// and fall through to one-bubble-per-image. The same prepared bytes are
		// reused by the sequential fallback, so a pre-send album failure never
		// re-downloads. In bounded mode the loop stops once enough candidates
		// are accepted; failed URLs pull the next reserve into the batch.
		prepared := make([]preparedImage, total)
		accepted := make([]int, 0, min(limit, total))
		firstPrepareErr := error(nil)
		for i := range results {
			if len(accepted) >= limit {
				break
			}
			if err := ctx.Err(); err != nil {
				return 0, consumed, fmt.Errorf("kirim 0/%d gambar lalu dibatalkan: %w", attempted, err)
			}
			consumed = i + 1
			prepared[i] = get(i)
			if prepared[i].err != nil {
				if firstPrepareErr == nil {
					firstPrepareErr = prepared[i].err
				}
				continue
			}
			accepted = append(accepted, i)
		}
		if len(accepted) == 0 {
			return 0, consumed, fmt.Errorf("kirim 0/%d gambar gagal: %w", attempted, firstPrepareErr)
		}
		firstIdx := accepted[0]
		firstCaption := batchCaption(title, query, results[firstIdx], indexBase+firstIdx+1, indexBase+total, total)
		if bounded {
			firstCaption = batchCaption(title, query, results[firstIdx], indexBase+1, indexBase+len(accepted), len(accepted))
			if note := boundedShortNote(len(accepted), limit, morePool); note != "" {
				firstCaption += "\n" + note
			}
		}
		sources := make([]wa.AlbumSource, 0, len(accepted))
		for ord, idx := range accepted {
			caption := ""
			if ord == 0 {
				caption = firstCaption
			}
			still := prepared[idx].still
			sources = append(sources, func(context.Context) (wa.MediaSpec, error) {
				return wa.MediaSpec{Kind: wa.MediaKindImage, MimeType: "image/jpeg", Caption: caption, Data: still}, nil
			})
		}
		denom := len(accepted)
		if !bounded {
			denom = total
		}
		if err := ctx.Err(); err != nil {
			return 0, consumed, fmt.Errorf("kirim 0/%d gambar lalu dibatalkan: %w", denom, err)
		}
		if len(sources) > 1 {
			albumCtx := ctx
			if refs := batchResultRefs(title, results, accepted, indexBase, bounded); len(refs) > 0 {
				albumCtx = dispatch.ResultRefsContext(ctx, refs)
			}
			result, err := album.SendAlbum(albumCtx, to, sources)
			if err == nil {
				return len(sources), consumed, nil
			}
			if result.ParentID != "" || result.Sent > 0 || result.SendAttempted {
				return result.Sent, consumed, fmt.Errorf("kirim %d/%d gambar gagal: %w", result.Sent, denom, err)
			}
			if bounded {
				return 0, consumed, fmt.Errorf("siapkan album gambar gagal: %w", err)
			}
			// Pre-send failure: no album stanza exists, so sequential is safe.
			slog.Warn("search_album_fallback", "command", title, "err", err.Error())
		}
		sent := 0
		for ord, idx := range accepted {
			if err := ctx.Err(); err != nil {
				return sent, consumed, fmt.Errorf("kirim %d/%d gambar lalu dibatalkan: %w", sent, denom, err)
			}
			caption := resultCaption(title, results[idx], indexBase+idx+1)
			if bounded {
				caption = resultCaption(title, results[idx], indexBase+ord+1)
			}
			if ord == 0 {
				caption = firstCaption
			}
			number := indexBase + idx + 1
			if bounded {
				number = indexBase + ord + 1
			}
			sendCtx := sendWithResultRef(ctx, imageResultRef(title, results[idx], number))
			if err := sc.deps.Media.SendImage(sendCtx, cc.Envelope.ChatJID, cc.Envelope.MessageID, caption, prepared[idx].still); err != nil {
				return sent, consumed, fmt.Errorf("kirim %d/%d gambar gagal: %w", sent, denom, err)
			}
			sent++
		}
		return sent, consumed, nil
	}
	if bounded {
		// Sequential bounded mode prepares the accepted candidates first so the
		// first caption can state the real range, then sends the same bytes.
		accepted := make([]int, 0, min(limit, total))
		firstErr := error(nil)
		for i := range results {
			if len(accepted) >= limit {
				break
			}
			if err := ctx.Err(); err != nil {
				return 0, consumed, fmt.Errorf("kirim 0/%d gambar lalu dibatalkan: %w", attempted, err)
			}
			consumed = i + 1
			p := get(i)
			if p.err != nil {
				if firstErr == nil {
					firstErr = p.err
				}
				continue
			}
			accepted = append(accepted, i)
		}
		if len(accepted) == 0 {
			return 0, consumed, fmt.Errorf("kirim 0/%d gambar gagal: %w", attempted, firstErr)
		}
		firstCaption := batchCaption(title, query, results[accepted[0]], indexBase+1, indexBase+len(accepted), len(accepted))
		if note := boundedShortNote(len(accepted), limit, morePool); note != "" {
			firstCaption += "\n" + note
		}
		for ord, idx := range accepted {
			if err := ctx.Err(); err != nil {
				return sent, consumed, fmt.Errorf("kirim %d/%d gambar lalu dibatalkan: %w", sent, len(accepted), err)
			}
			caption := resultCaption(title, results[idx], indexBase+ord+1)
			if ord == 0 {
				caption = firstCaption
			}
			sendCtx := sendWithResultRef(ctx, imageResultRef(title, results[idx], indexBase+ord+1))
			if err := sc.deps.Media.SendImage(sendCtx, cc.Envelope.ChatJID, cc.Envelope.MessageID, caption, get(idx).still); err != nil {
				return sent, consumed, fmt.Errorf("kirim %d/%d gambar gagal: %w", sent, len(accepted), err)
			}
			sent++
		}
		return sent, consumed, nil
	}
	// Sequential path keeps the lazy prefetch: a send failure stops the batch
	// before the remaining candidates are downloaded.
	firstCaption := batchCaption(title, query, results[0], indexBase+1, indexBase+total, total)
	firstErr := error(nil)
	for i := range results {
		if err := ctx.Err(); err != nil {
			return sent, consumed, fmt.Errorf("kirim %d/%d gambar lalu dibatalkan: %w", sent, total, err)
		}
		consumed = i + 1
		p := get(i)
		if p.err != nil {
			if firstErr == nil {
				firstErr = p.err
			}
			continue
		}
		caption := resultCaption(title, results[i], indexBase+i+1)
		if i == 0 {
			caption = firstCaption
		}
		sendCtx := sendWithResultRef(ctx, imageResultRef(title, results[i], indexBase+i+1))
		if err := sc.deps.Media.SendImage(sendCtx, cc.Envelope.ChatJID, cc.Envelope.MessageID, caption, p.still); err != nil {
			return sent, consumed, fmt.Errorf("kirim %d/%d gambar gagal: %w", sent, total, err)
		}
		sent++
	}
	if sent == 0 {
		return 0, consumed, fmt.Errorf("kirim 0/%d gambar gagal: %w", total, firstErr)
	}
	return sent, consumed, nil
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

// sendSearchPager sends a "Lagi" quick reply after a batch has already arrived.
// Older pages stay in the chat and are reachable by scrolling, so a
// "Sebelumnya" button would only duplicate already-visible images. The reply id
// carries the whole next command, so the button needs no server state.
// Text-first: the batch is sent, so a build/send error is logged and ignored —
// never turned into a command failure.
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
	ctx context.Context, cc *dispatch.CommandContext, title string, usage func(prefix string) string,
	fetch func(context.Context, search.Args) ([]search.Result, error),
) error {
	if !sc.ready() {
		return unavailable()
	}
	args := search.ParseArgs(stripBatchFlags(cc.Envelope.RawArgs), search.DefaultAmount)
	if args.Text == "" {
		return &dispatch.UsageError{Message: usage(menuPrefix(cc.Envelope.Prefix))}
	}
	results, err := fetch(ctx, args.Args())
	if err != nil {
		return failProvider(cc, title, "", err)
	}
	if len(results) == 0 {
		// A real, succeeded query with zero hits is an honest no-work outcome;
		// the frame is refunded and the single hint explains it.
		return &dispatch.UsageError{Message: "ga nemu gambar yang cocok."}
	}
	// hasNext is "more MAY exist": a full last page looks identical to a full
	// page with a successor because these APIs expose no total. A proven-more
	// check would need a lookahead request with the SAME page size (v1 used
	// amount+1, which changes pid*limit/page stride and skips one item per
	// boundary - not ported). Tradeoff: an occasional dead "Lagi" answers
	// "Hasil berikutnya udah habis." instead of silently skipping content.
	if _, _, err := sc.sendImageBatchWithStyle(ctx, cc, title, title, args.Text, results, 0, searchPager{
		text: args.Text, amount: args.Amount, page: args.Page,
	}, len(results) >= args.Amount, 0); err != nil {
		cc.MarkMediaFailed()
		return providerFailureNote(fmt.Errorf("%s: %w", title, err))
	}
	return nil
}

// randomResults serves the providers whose endpoint has no page parameter and
// returns random items (waifu.im, nekos). V1 re-rolled on every request and
// shipped no pager. This port keeps the Go "Lagi" tap, so page 2+ must not
// re-serve cards the chat already got: filter the seen set with a bounded retry
// and answer honestly (no-work/refund) when nothing new arrives. Page 1 stays
// V1's fresh reroll. Only a fully delivered batch is remembered, so a failed or
// ambiguous send is never claimed as delivered and never replayed.
func (sc *searchCmds) randomResults(
	ctx context.Context, cc *dispatch.CommandContext, title string, q search.Query, extra string,
	fetch func(context.Context, search.Args) ([]search.Result, error),
) error {
	key := searchMemoryKey(cc.Envelope.ChatJID, cc.Envelope.SenderJID, cc.Envelope.Command, q.Text)
	continuation := q.Page > 1
	const attempts = 3
	var results []search.Result
	taken := make(map[string]struct{}, q.Amount)
	for attempt := 0; attempt < attempts; attempt++ {
		batch, err := fetch(ctx, q.Args())
		if err != nil {
			return failProvider(cc, title, "", err)
		}
		if continuation {
			batch = sc.unseenResults(key, batch)
		}
		for _, r := range batch {
			if len(results) >= q.Amount {
				break
			}
			// A retry can re-serve an item this same call already collected.
			if _, dup := taken[r.URL]; dup {
				continue
			}
			taken[r.URL] = struct{}{}
			results = append(results, r)
		}
		if len(results) >= q.Amount || !continuation {
			break
		}
	}
	if len(results) == 0 {
		if continuation {
			return &dispatch.UsageError{Message: "ga ada gambar baru yang belum dikirim nih, coba lagi bentar ya."}
		}
		return &dispatch.UsageError{Message: "ga nemu gambar yang cocok."}
	}
	sent, _, err := sc.sendImageBatchWithStyle(ctx, cc, title, title, q.Text, results, 0, searchPager{
		text: q.Text, amount: q.Amount, page: q.Page, extra: extra,
	}, len(results) >= q.Amount, 0)
	if err != nil {
		return providerFailureNote(fmt.Errorf("%s: %w", title, err))
	}
	if sent == len(results) {
		urls := make([]string, 0, len(results))
		for _, r := range results {
			urls = append(urls, r.URL)
		}
		sc.mem.markSeen(key, urls)
	}
	return nil
}

// unseenResults drops results this chat+sender+command+query already delivered,
// keeping the provider's order.
func (sc *searchCmds) unseenResults(key string, in []search.Result) []search.Result {
	if len(in) == 0 {
		return in
	}
	urls := make([]string, 0, len(in))
	for _, r := range in {
		urls = append(urls, r.URL)
	}
	keep := sc.mem.unseen(key, urls)
	if len(keep) == len(urls) {
		return in
	}
	allowed := make(map[string]struct{}, len(keep))
	for _, u := range keep {
		allowed[u] = struct{}{}
	}
	out := make([]search.Result, 0, len(keep))
	for _, r := range in {
		if _, ok := allowed[r.URL]; ok {
			out = append(out, r)
		}
	}
	return out
}

// sendImageBatchWithStyle is the shared batch path for every image provider.
// Carousel is the default; --album/env=album forces the album, and a carousel
// that could not send anything (missing capability or every candidate failed
// to prepare) falls through to the album. A carousel replaces the separate
// pager (Next rides its last card); only the album path sends the pager.
// The media-failed mark and the caller's error prefix stay at the caller.
// sent is the number of cards/images this call actually delivered, so callers
// that remember delivered URLs can only remember a full batch.
func (sc *searchCmds) sendImageBatchWithStyle(
	ctx context.Context, cc *dispatch.CommandContext, title, pagerTitle, query string,
	results []search.Result, indexBase int, pager searchPager, hasNext bool, limit int,
) (sent, consumed int, err error) {
	bounded := limit > 0
	if !bounded && len(results) > search.MaxAmount {
		results = results[:search.MaxAmount]
	}
	// One prefetch feeds carousel and its album fallback, so accepted bytes are
	// not downloaded twice.
	get, stop := sc.prefetchImages(ctx, results)
	defer stop()
	if !sc.deps.batchAlbumRequested(cc.Envelope.RawArgs) {
		nextID := ""
		if hasNext || bounded {
			nextID = carouselNextID(cc, pager.text, pager.amount, pager.page+1, pager.extra)
		}
		cards, consumed, handled, cerr := sc.sendBatchAsCarousel(ctx, cc, title, query, results, indexBase, limit, hasNext, nextID, get)
		if handled {
			if cerr != nil {
				cc.MarkMediaFailed()
				return cards, consumed, cerr
			}
			return cards, consumed, nil
		}
		if cerr != nil {
			slog.Warn("search_carousel_fallback", "command", title, "err", cerr.Error())
		}
	}
	sent, consumed, err = sc.sendImageBatch(ctx, cc, title, query, results, indexBase, limit, hasNext, get)
	if err != nil {
		cc.MarkMediaFailed()
		return sent, consumed, err
	}
	if sent == 0 {
		cc.MarkMediaFailed()
		return 0, consumed, fmt.Errorf("tidak ada gambar yang berhasil dikirim")
	}
	if bounded {
		hasNext = hasNext || consumed < len(results)
	}
	sc.sendSearchPager(ctx, cc, pagerTitle, pager, hasNext)
	return sent, consumed, nil
}

// ── .pin / .pinterest / .pinterestsearch ───────────────────────────────────

func (sc *searchCmds) pinterestCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		usageText := searchUsage("cari gambar pinterest",
			prefix+"pinterest [kata kunci]",
			prefix+"pin [kata kunci] --geser 10 --page 2")
		if !sc.ready() {
			return unavailable()
		}
		q := search.ParseArgs(stripBatchFlags(cc.Envelope.RawArgs), search.DefaultAmount)
		if q.Text == "" {
			return &dispatch.UsageError{Message: usageText}
		}
		key := searchMemoryKey(cc.Envelope.ChatJID, cc.Envelope.SenderJID, cc.Envelope.Command, q.Text)
		var urls []string
		if q.Page > 1 {
			urls = sc.mem.list(key)
		}
		switch {
		case urls != nil:
			sc.mem.storeList(key, urls) // keep an active session's list alive
		case q.Page > 1 && interactiveTap(cc.Envelope.Raw):
			// A pager tap whose continuation is gone (expired, evicted, or this
			// page was never served). Re-fetching here CAN re-order the pool
			// and serve page 1 again, so answer honestly instead.
			return &dispatch.UsageError{Message: "halaman lanjutan udah kedaluwarsa, ulangi dari halaman 1 dulu ya."}
		default:
			// Page 1, or a typed --page jump: v1 fetched the whole pool on
			// every request, so a typed page keeps that behavior.
			fetched, err := sc.client.Pinterest(ctx, q.Text)
			if err != nil {
				return failProvider(cc, "pinterest", "", err)
			}
			urls = fetched
			sc.mem.storeList(key, urls)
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
		if _, _, err := sc.sendImageBatchWithStyle(ctx, cc, "", "Pinterest", q.Text, results, offset, searchPager{
			text: q.Text, amount: q.Amount, page: q.Page,
		}, len(urls) > end, 0); err != nil {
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
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		usageText := searchUsage("ubah hasil pinterest jadi sticker",
			prefix+"pinsticker [kata kunci]",
			prefix+"pinstik [kata kunci]")
		if !sc.ready() {
			return unavailable()
		}
		// Flags are command options, never part of the Pinterest query (an AI
		// planner can send --geser/--page even for this single-pick command).
		query := search.ParseArgs(cc.Envelope.RawArgs, search.DefaultAmount).Text
		if query == "" {
			return &dispatch.UsageError{Message: usageText}
		}
		urls, err := sc.client.Pinterest(ctx, query)
		if err != nil {
			return failProvider(cc, "pinstik", "", err)
		}
		if len(urls) == 0 {
			return &dispatch.UsageError{Message: "ga nemu hasil nih."}
		}
		pool := urls
		if len(pool) > search.MaxPinterestPicks {
			pool = pool[:search.MaxPinterestPicks]
		}
		rawURL := pool[rand.IntN(len(pool))] //nolint:gosec // cosmetic pick, not security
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

func (sc *searchCmds) googleImageCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		usageText := searchUsage("cari gambar di google",
			prefix+"googleimage [kata kunci]",
			prefix+"gimg [kata kunci] --geser 10")
		if !sc.ready() {
			return unavailable()
		}
		q := search.ParseArgs(stripBatchFlags(cc.Envelope.RawArgs), search.DefaultAmount)
		if q.Text == "" {
			return &dispatch.UsageError{Message: usageText}
		}
		key := searchMemoryKey(cc.Envelope.ChatJID, cc.Envelope.SenderJID, cc.Envelope.Command, q.Text)
		var pool []string
		shown, cursorPage := 0, 0
		if q.Page > 1 {
			pool, shown, cursorPage, _ = sc.mem.listShown(key)
		}
		if pool != nil && cursorPage > 0 && q.Page != cursorPage {
			// A repeated old Next must not walk a newer cursor. Typed page jumps
			// stay explicit and re-fetch below.
			if interactiveTap(cc.Envelope.Raw) {
				return &dispatch.UsageError{Message: "halaman lanjutan udah kedaluwarsa, ulangi dari halaman 1 dulu ya."}
			}
			sc.mem.drop(key)
			pool, shown = nil, 0
		}
		switch {
		case pool != nil:
			// Stored suffix already starts after every consumed URL, including
			// failed reserve candidates. Empty means exhausted, not missing.
		case q.Page > 1 && interactiveTap(cc.Envelope.Raw):
			return &dispatch.UsageError{Message: "halaman lanjutan udah kedaluwarsa, ulangi dari halaman 1 dulu ya."}
		default:
			fetched, err := sc.client.GoogleImages(ctx, q.Text)
			if err != nil {
				return failProvider(cc, "gis", "", err)
			}
			if len(fetched) == 0 {
				return &dispatch.UsageError{Message: "ga nemu hasil nih."}
			}
			pool = pickUnique(fetched, len(fetched))
			if q.Page > 1 {
				// Typed jump: no cursor, keep v1's arithmetic slice.
				offset := (q.Page - 1) * q.Amount
				if offset >= len(pool) {
					return &dispatch.UsageError{Message: "Hasil berikutnya udah habis."}
				}
				pool = pool[offset:]
				shown = offset
			}
		}
		if len(pool) == 0 {
			return &dispatch.UsageError{Message: "Hasil berikutnya udah habis."}
		}
		// 20 is the existing safe pool cap; a page never scans the whole provider.
		candidates := pool
		if max := search.MaxPinterestPicks; len(candidates) > max {
			candidates = candidates[:max]
		}
		morePool := len(pool) > len(candidates)
		results := make([]search.Result, 0, len(candidates))
		for _, rawURL := range candidates {
			results = append(results, search.GoogleImageResult(rawURL, q.Text))
		}
		styleFlag := ""
		if albumFlagRe.MatchString(cc.Envelope.RawArgs) {
			styleFlag = "--album"
		} else if carouselFlagRe.MatchString(cc.Envelope.RawArgs) {
			styleFlag = "--carousel"
		}
		indexBase := shown
		pager := searchPager{text: q.Text, amount: q.Amount, page: q.Page, extra: styleFlag}
		if q.Amount == 1 || len(results) == 1 {
			firstErr := error(nil)
			for i, result := range results {
				if err := ctx.Err(); err != nil {
					sc.mem.drop(key)
					cc.MarkMediaFailed()
					return fmt.Errorf("gis: %w", err)
				}
				still, err := sc.prepareImage(ctx, result)
				if err != nil {
					if firstErr == nil {
						firstErr = err
					}
					continue
				}
				caption := resultCaption("Google Image Search", result, indexBase+1)
				if err := sc.deps.Media.SendImage(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, caption, still); err != nil {
					sc.mem.drop(key)
					cc.MarkMediaFailed()
					return fmt.Errorf("gis: %w", err)
				}
				sc.mem.storeListShown(key, pool[i+1:], shown+1, q.Page+1)
				sc.sendSearchPager(ctx, cc, "Google Image Search", pager, len(pool) > i+1)
				return nil
			}
			sc.mem.drop(key)
			cc.MarkMediaFailed()
			return fmt.Errorf("gis: kirim 0/%d gambar gagal: %w", len(results), firstErr)
		}
		sent, consumed, err := sc.sendImageBatchWithStyle(ctx, cc, "", "Google Image Search", q.Text, results, indexBase, pager, morePool, q.Amount)
		if err != nil {
			// Ambiguous/failed batch: no cursor replay from its start.
			sc.mem.drop(key)
			return fmt.Errorf("gis: %w", err)
		}
		sc.mem.storeListShown(key, pool[consumed:], shown+sent, q.Page+1)
		return nil
	}
}

// pickUnique returns up to n distinct URLs from pool (order is a cosmetic
// random sample; GoogleImages already deduped and validated them).
func pickUnique(pool []string, n int) []string {
	n = min(n, len(pool))
	if n <= 0 {
		return nil
	}
	shuffled := append([]string(nil), pool...)
	rand.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] }) //nolint:gosec // cosmetic pick
	return shuffled[:n]
}

// ── .pinvid family ─────────────────────────────────────────────────────────

func (sc *searchCmds) pinterestVideoCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		usageText := searchUsage("cari video pinterest",
			prefix+"pinterestvideo [kata kunci]",
			prefix+"pinvid [kata kunci] --geser 3")
		if !sc.ready() {
			return unavailable()
		}
		q := search.ParseArgs(stripBatchFlags(cc.Envelope.RawArgs), search.DefaultAmount)
		if q.Text == "" {
			return &dispatch.UsageError{Message: usageText}
		}
		if q.Page > 1 {
			return &dispatch.UsageError{Message: "pinvid belum bisa pindah halaman nih, ulangi perintahnya buat hasil baru ya."}
		}
		albumStyle := sc.deps.batchAlbumRequested(cc.Envelope.RawArgs)
		if q.Amount > 1 {
			if albumStyle {
				if _, ok := sc.deps.Media.(GalleryAlbumMessenger); !ok {
					return &dispatch.UsageError{Message: "mode album-nya belum nyala buat pinvid nih; pakai " + uiCommand(prefix+"set batch carousel") + " ya."}
				}
			} else if sc.deps.InteractiveSender == nil {
				return &dispatch.UsageError{Message: "pinvid buat banyak video butuh carousel yang belum nyala di sini nih; coba `--geser 1` ya."}
			} else if _, ok := sc.deps.Media.(menuHeaderPreparer); !ok {
				return &dispatch.UsageError{Message: "pinvid buat banyak video butuh carousel yang belum nyala di sini nih; coba `--geser 1` ya."}
			}
		}
		pins, err := sc.client.PinterestVideos(ctx, q.Text)
		if err != nil {
			return failProvider(cc, "pinvid", "", err)
		}
		if len(pins) == 0 {
			return &dispatch.UsageError{Message: "ga nemu video nih."}
		}
		if len(pins) > q.Amount {
			pins = pins[:q.Amount]
		}
		if len(pins) == 1 {
			return sc.sendPinVideo(ctx, cc, pins[0])
		}
		if albumStyle {
			return sc.sendPinterestVideoAlbum(ctx, cc, pins)
		}
		return sc.sendPinterestVideoCarousel(ctx, cc, q.Text, pins)
	}
}

func (sc *searchCmds) sendPinVideo(ctx context.Context, cc *dispatch.CommandContext, pin search.Pin) error {
	data, err := sc.pinVideoBytes(ctx, pin)
	if err != nil {
		cc.MarkMediaFailed()
		return fmt.Errorf("pinvid: %w", err)
	}
	title := pin.Title
	if title == "" {
		title = "Pinterest video"
	}
	if err := sc.deps.Media.SendVideo(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, title, data); err != nil {
		cc.MarkMediaFailed()
		return fmt.Errorf("pinvid send: %w", err)
	}
	return nil
}

func (sc *searchCmds) pinVideoBytes(ctx context.Context, pin search.Pin) ([]byte, error) {
	videoURL, err := sc.client.PinterestVideoDownload(ctx, pin.Link)
	if err != nil {
		return nil, fmt.Errorf("resolusi: %w", err)
	}
	if videoURL == "" {
		return nil, fmt.Errorf("tidak ada URL video untuk %s", pin.Link)
	}
	data, err := sc.client.Video(ctx, videoURL)
	if err != nil {
		return nil, fmt.Errorf("unduh: %w", err)
	}
	if _, err := search.ValidateVideoInput(data, search.MaxVideoBytes); err != nil {
		return nil, err
	}
	data, err = ffmpeg.NormalizeVideoForWhatsApp(ctx, data)
	if err != nil {
		return nil, fmt.Errorf("normalisasi: %w", err)
	}
	if _, err := search.ValidateVideoInput(data, search.MaxVideoBytes); err != nil {
		return nil, err
	}
	return data, nil
}

func (sc *searchCmds) sendPinterestVideoCarousel(ctx context.Context, cc *dispatch.CommandContext, query string, pins []search.Pin) error {
	prep, ok := sc.deps.Media.(menuHeaderPreparer)
	if !ok || sc.deps.InteractiveSender == nil {
		return &dispatch.UsageError{Message: "pinvid buat banyak video butuh carousel yang belum nyala di sini nih; coba `--geser 1` ya."}
	}
	cards := make([]interactive.CarouselCard, 0, len(pins))
	for i, pin := range pins {
		if err := ctx.Err(); err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("pinvid: siapkan %d/%d video lalu dibatalkan: %w", i, len(pins), err)
		}
		data, err := sc.pinVideoBytes(ctx, pin)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("pinvid: siapkan %d/%d video gagal: %w", i, len(pins), err)
		}
		leaf, err := prep.PrepareMediaLeaf(ctx, "video", data)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("pinvid: unggah %d/%d video gagal: %w", i+1, len(pins), err)
		}
		video := leaf.GetVideoMessage()
		if video == nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("pinvid: media leaf %d/%d bukan video", i+1, len(pins))
		}
		title := pin.Title
		if title == "" {
			title = "Pinterest video"
		}
		cards = append(cards, interactive.CarouselCard{
			VideoLeaf: video,
			Body:      title,
			CTAURL:    httpSourceURL(pin.Link),
		})
	}
	msg, err := interactive.BuildCarousel("Pinterest Video", fmt.Sprintf("Hasil %q (%d video)", query, len(cards)), "", cards)
	if err != nil {
		cc.MarkMediaFailed()
		return fmt.Errorf("pinvid carousel build: %w", err)
	}
	if err := sc.deps.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg); err != nil {
		cc.MarkMediaFailed()
		return fmt.Errorf("pinvid carousel kirim: %w", err)
	}
	return nil
}

func (sc *searchCmds) sendPinterestVideoAlbum(ctx context.Context, cc *dispatch.CommandContext, pins []search.Pin) error {
	album, ok := sc.deps.Media.(GalleryAlbumMessenger)
	if !ok {
		return &dispatch.UsageError{Message: "mode album-nya belum nyala buat pinvid nih; pakai " + uiCommand(menuPrefix(cc.Envelope.Prefix)+"set batch carousel") + " ya."}
	}
	to, err := types.ParseJID(cc.Envelope.ChatJID)
	if err != nil {
		return fmt.Errorf("pinvid album: %w", err)
	}
	sources := make([]wa.AlbumSource, len(pins))
	for i, pin := range pins {
		sources[i] = func(ctx context.Context) (wa.MediaSpec, error) {
			data, err := sc.pinVideoBytes(ctx, pin)
			if err != nil {
				return wa.MediaSpec{}, fmt.Errorf("video %d: %w", i+1, err)
			}
			title := pin.Title
			if title == "" {
				title = "Pinterest video"
			}
			return wa.MediaSpec{Kind: wa.MediaKindVideo, MimeType: "video/mp4", Caption: title, Data: data}, nil
		}
	}
	result, err := album.SendAlbum(ctx, to, sources)
	if err != nil {
		cc.MarkMediaFailed()
		return fmt.Errorf("pinvid album: kirim %d/%d video gagal: %w", result.Sent, len(sources), err)
	}
	return nil
}

// ── .animesearch ───────────────────────────────────────────────────────────

// animeSearchCmd ports v1 search.js:725-790 (trace.moe). v1 uploaded the probe
// image to a CDN first; this port POSTs the bytes straight to trace.moe, so no
// third-party CDN and no TERMAI_CDN_KEY is needed. The image is the
// user-provided reply/attachment only — never an automatic chat photo.
func (sc *searchCmds) animeSearchCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		usageText := searchUsage("cari anime dari gambar atau sticker",
			prefix+"animesearch (reply gambar/sticker dengan caption "+prefix+"animesearch)")
		if sc.client == nil || sc.deps == nil || sc.deps.DownloadMedia == nil || sc.deps.Media == nil {
			return unavailable()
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
			return &dispatch.UsageError{Message: "ga nemu info anime dari gambar ini nih."}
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
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		usageText := func(prefix string) string {
			return searchUsage("cari gambar anime/fanart safe dari Safebooru", prefix+"safebooru hatsune miku", prefix+"booru touhou --geser 10")
		}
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
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		usageText := searchUsage("cari gambar anime/fanart dari Danbooru",
			prefix+"danbooru hatsune miku",
			prefix+"danbooru hatsune miku --nsfw --confirm (R-18, owner/admin)")
		if !sc.ready() {
			return unavailable()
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
			// NSFW is private-only in code. A group request is refused before any
			// roster lookup, consent prompt or provider call, even for an admin.
			if cc.Envelope.IsGroup {
				return &dispatch.UsageError{Message: "mode NSFW cuma bisa di chat private ya, bukan di grup."}
			}
			// v1 search.js:949 gates private use to owner/admin. The route is not
			// AdminOnly, so cc.IsGroupAdmin is never filled here; resolve the
			// trusted roster state instead (re-checked on every tap replay).
			if !sc.actorIsGroupAdmin(ctx, cc) {
				return &dispatch.UsageError{Message: "Mode R-18 cuma bisa dipakai owner bot atau admin grup."}
			}
			if !q.Confirm {
				return &dispatch.UsageError{Message: "Mode ini bisa nunjukin konten NSFW/eksplisit. Tambahin `--confirm` kalau mau lanjut."}
			}
			allowNSFW = true
		}
		results, err := sc.client.Danbooru(ctx, q.Args(), allowNSFW)
		if err != nil {
			return failProvider(cc, "danbooru", "", err)
		}
		if len(results) == 0 {
			return &dispatch.UsageError{Message: "ga nemu gambar yang cocok."}
		}
		extra := ""
		if allowNSFW {
			extra = "--nsfw --confirm"
		}
		if _, _, err := sc.sendImageBatchWithStyle(ctx, cc, "Danbooru", "Danbooru", q.Text, results, 0, searchPager{
			text: q.Text, amount: q.Amount, page: q.Page, extra: extra,
		}, len(results) >= q.Amount, 0); err != nil {
			return fmt.Errorf("danbooru: %w", err)
		}
		return nil
	}
}

// ── .waifu / .waifuim ──────────────────────────────────────────────────────

func (sc *searchCmds) waifuCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if !sc.ready() {
			return unavailable()
		}
		q := search.ParseArgs(stripBatchFlags(cc.Envelope.RawArgs), search.DefaultAmount)
		// v1 warns before NSFW and needs an explicit confirmation
		// (search.js:1046-1060); --nsfw --confirm is that opt-in.
		allowNSFW := false
		if q.NSFW {
			// NSFW is private-only in code; a group request never reaches the
			// consent step or the provider.
			if cc.Envelope.IsGroup {
				return &dispatch.UsageError{Message: "mode NSFW cuma bisa di chat private ya, bukan di grup."}
			}
			if !q.Confirm {
				return &dispatch.UsageError{Message: "mode NSFW bisa nunjukin konten eksplisit. tambahin `--confirm` kalau mau lanjut ya."}
			}
			allowNSFW = true
		}
		extra := ""
		if allowNSFW {
			extra = "--nsfw --confirm"
		}
		return sc.randomResults(ctx, cc, "Waifu.im", q, extra, func(ctx context.Context, args search.Args) ([]search.Result, error) {
			return sc.client.WaifuIm(ctx, args, allowNSFW)
		})
	}
}

// ── .neko / .nekos ─────────────────────────────────────────────────────────

// nekoCmd has no query (v1 search.js:1103-1152 ignores args), so there is no
// usage branch: the provider is always queried for random safe nekos.
func (sc *searchCmds) nekoCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if !sc.ready() {
			return unavailable()
		}
		q := search.ParseArgs(stripBatchFlags(cc.Envelope.RawArgs), search.DefaultAmount)
		return sc.randomResults(ctx, cc, "NekosAPI", q, "", func(ctx context.Context, args search.Args) ([]search.Result, error) {
			return sc.client.Neko(ctx, args)
		})
	}
}

// ── .openimg / .openverse ──────────────────────────────────────────────────

func (sc *searchCmds) openverseCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		usageText := func(prefix string) string {
			return searchUsage("cari gambar open-license dari Openverse", prefix+"openimg sunset beach", prefix+"openverse mountain landscape --geser 10")
		}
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
	title := "Pixiv Safe"
	if nsfw {
		description = "cari artwork NSFW dari Pixiv"
		title = "Pixiv NSFW"
	}
	usageText := func(prefix string) string {
		if nsfw {
			return searchUsage(description, prefix+"pixiv_nsfw hatsune miku")
		}
		return searchUsage(description, prefix+"pixiv_safe hatsune miku", prefix+"pixiv hatsune miku --geser 10")
	}
	emptyText := "ga nemu artwork safe yang cocok."
	if nsfw {
		emptyText = "ga nemu artwork NSFW yang cocok."
	}
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		if !sc.ready() {
			return unavailable()
		}
		q := search.ParseArgs(stripBatchFlags(cc.Envelope.RawArgs), search.DefaultAmount)
		if q.Text == "" {
			return &dispatch.UsageError{Message: usageText(prefix)}
		}
		if nsfw {
			// NSFW is private-only in code: a group request is refused before any
			// consent prompt or provider call, even for an admin.
			if cc.Envelope.IsGroup {
				return &dispatch.UsageError{Message: "mode NSFW cuma bisa di chat private ya, bukan di grup."}
			}
			// Every fresh request needs one Ya/Batal tap, even when the legacy
			// --confirm flag or an interactive frame type is present. Only the
			// trusted confirmed child (the Ya tap itself) may reach the provider;
			// a pager tap is a new request and asks again.
			if !isConfirmedSearch(ctx) {
				if sc.deps == nil || sc.deps.Confirms == nil || sc.deps.InteractiveSender == nil {
					return &dispatch.UsageError{Message: "konfirmasi Pixiv NSFW-nya belum bisa dipakai nih, coba lagi bentar ya."}
				}
				rawArgs := fmt.Sprintf("%s --geser %d --page %d --confirm", q.Text, q.Amount, q.Page)
				inv := dispatch.NestedInvocation{
					Command: "pixiv_nsfw", RawArgs: rawArgs, Args: strings.Fields(rawArgs),
				}
				if err := sc.deps.Confirms.Offer(ctx, cc.Reply, cc.Envelope,
					"Cari artwork Pixiv NSFW (R-18/eksplisit)?",
					"pencarian NSFW bakal jalan setelah lu tap", "Ya, cari",
					ConfirmPayload{Kind: "image_search", Inv: inv}); err != nil {
					return err
				}
				// The prompt is out; refund this offer frame in full so the
				// confirmed child is the single 5-credit charge (ai_confirm is 0).
				return &dispatch.UsageError{}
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
		if _, _, err := sc.sendImageBatchWithStyle(ctx, cc, title, title, q.Text, results, 0, searchPager{
			text: q.Text, amount: q.Amount, page: q.Page, extra: extra,
		}, len(results) >= q.Amount, 0); err != nil {
			return fmt.Errorf("pixiv: %w", err)
		}
		return nil
	}
}
