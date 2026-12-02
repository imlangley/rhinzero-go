package commands

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// fakeSearchClient is a fully offline SearchClient. Each method answers from a
// canned result and records its calls so tests can assert "provider never
// called". The NSFW args are captured so tests can prove the command layer
// passes the policy decision to the provider explicitly.
type fakeSearchClient struct {
	pinterest []string
	// pinterestSeq, when set, is indexed by Pinterest call order so a test can
	// model a live re-scrape that returns a re-ordered list.
	pinterestSeq   [][]string
	pinterestCalls int
	pins           []search.Pin
	videoURL       string
	google         []string
	results        []search.Result
	pixivResults   []search.Result
	pixivErr       error
	anime          []search.AnimeMatch
	imageBytes     []byte
	imageErr       error
	imageErrByURL  map[string]error
	// imageBytesByURL serves one distinct body per candidate URL so a test can
	// tell which pins a page actually sent.
	imageBytesByURL map[string][]byte
	videoBytes      []byte
	videoErr        error
	animeErr        error
	pinterestErr    error
	waifuErr        error
	providerErr     error
	googleErr       error

	// Per-call provider results (pager proofs): when resultSeq is set it is
	// indexed by call order across the Result-returning providers, otherwise
	// the single `results` value is reused (existing tests).
	resultSeq   [][]search.Result
	resultCalls int
	// argsLog records the Args each provider actually received.
	argsLog map[string][]search.Args
	// lastPinterestQuery records the text the Pinterest endpoint was queried
	// with (flag stripping proof).
	lastPinterestQuery string

	// Per-call sequences for pinvid: when non-nil they are indexed by call
	// order, otherwise the single value fields above are used.
	videoURLs  []string
	videoErrs  []error
	videoSeq   [][]byte
	dlCalls    int
	videoCalls int

	calls    []string
	lastNSFW map[string]bool // provider name → allowNSFW received

	// prefetchImages downloads concurrently, so notes/counters are guarded and
	// imageCalls counts fetches (the album-fallback "no re-download" check).
	mu         sync.Mutex
	imageCalls int
	imageHook  func(context.Context, string) error
}

func (f *fakeSearchClient) note(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
}

func (f *fakeSearchClient) called(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == name {
			return true
		}
	}
	return false
}

func (f *fakeSearchClient) recordNSFW(name string, allow bool) {
	if f.lastNSFW == nil {
		f.lastNSFW = map[string]bool{}
	}
	f.lastNSFW[name] = allow
}

// recordArgs logs the Args one provider received (pager Page/Amount proofs).
func (f *fakeSearchClient) recordArgs(name string, args search.Args) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.argsLog == nil {
		f.argsLog = map[string][]search.Args{}
	}
	f.argsLog[name] = append(f.argsLog[name], args)
}

// nextResults returns the per-call result list, or the shared `results` when no
// sequence is configured (keeps every existing fake behaviour intact).
func (f *fakeSearchClient) nextResults() []search.Result {
	if f.resultSeq == nil {
		return f.results
	}
	f.mu.Lock()
	i := f.resultCalls
	f.resultCalls++
	f.mu.Unlock()
	if i < len(f.resultSeq) {
		return f.resultSeq[i]
	}
	return f.resultSeq[len(f.resultSeq)-1]
}

func (f *fakeSearchClient) Pinterest(_ context.Context, text string) ([]string, error) {
	f.note("Pinterest")
	f.mu.Lock()
	f.lastPinterestQuery = text
	i := f.pinterestCalls
	f.pinterestCalls++
	f.mu.Unlock()
	if f.pinterestErr != nil {
		return nil, f.pinterestErr
	}
	if f.pinterestSeq != nil {
		if i < len(f.pinterestSeq) {
			return f.pinterestSeq[i], nil
		}
		return f.pinterestSeq[len(f.pinterestSeq)-1], nil
	}
	return f.pinterest, nil
}

func (f *fakeSearchClient) PinterestVideos(context.Context, string) ([]search.Pin, error) {
	f.note("PinterestVideos")
	if f.providerErr != nil {
		return nil, f.providerErr
	}
	return f.pins, nil
}

func (f *fakeSearchClient) PinterestVideoDownload(context.Context, string) (string, error) {
	f.note("PinterestVideoDownload")
	if f.videoURLs != nil {
		i := f.dlCalls
		f.dlCalls++
		if i < len(f.videoErrs) && f.videoErrs[i] != nil {
			return "", f.videoErrs[i]
		}
		if i < len(f.videoURLs) {
			return f.videoURLs[i], nil
		}
		return "", nil
	}
	return f.videoURL, nil
}

func (f *fakeSearchClient) GoogleImages(context.Context, string) ([]string, error) {
	f.note("GoogleImages")
	if f.googleErr != nil {
		return nil, f.googleErr
	}
	return f.google, nil
}

func (f *fakeSearchClient) Safebooru(_ context.Context, args search.Args) ([]search.Result, error) {
	f.note("Safebooru")
	f.recordArgs("Safebooru", args)
	if f.providerErr != nil {
		return nil, f.providerErr
	}
	return f.nextResults(), nil
}

func (f *fakeSearchClient) Danbooru(_ context.Context, args search.Args, allowNSFW bool) ([]search.Result, error) {
	f.note("Danbooru")
	f.recordNSFW("Danbooru", allowNSFW)
	f.recordArgs("Danbooru", args)
	if f.providerErr != nil {
		return nil, f.providerErr
	}
	return f.nextResults(), nil
}

func (f *fakeSearchClient) WaifuIm(_ context.Context, args search.Args, allowNSFW bool) ([]search.Result, error) {
	f.note("WaifuIm")
	f.recordNSFW("WaifuIm", allowNSFW)
	f.recordArgs("WaifuIm", args)
	if f.waifuErr != nil {
		return nil, f.waifuErr
	}
	return f.nextResults(), nil
}

func (f *fakeSearchClient) Neko(_ context.Context, args search.Args) ([]search.Result, error) {
	f.note("Neko")
	f.recordArgs("Neko", args)
	if f.providerErr != nil {
		return nil, f.providerErr
	}
	return f.nextResults(), nil
}

func (f *fakeSearchClient) Openverse(_ context.Context, args search.Args) ([]search.Result, error) {
	f.note("Openverse")
	f.recordArgs("Openverse", args)
	if f.providerErr != nil {
		return nil, f.providerErr
	}
	return f.nextResults(), nil
}

func (f *fakeSearchClient) Pixiv(_ context.Context, args search.Args, mode search.PixivMode) ([]search.Result, error) {
	f.note("Pixiv:" + string(mode))
	f.recordArgs("Pixiv", args)
	if f.pixivErr != nil {
		return nil, f.pixivErr
	}
	if f.resultSeq != nil {
		return f.nextResults(), nil
	}
	return f.pixivResults, nil
}

func (f *fakeSearchClient) PixivImage(context.Context, string) ([]byte, error) {
	f.note("PixivImage")
	return f.imageBytes, f.imageErr
}

func (f *fakeSearchClient) TraceMoe(context.Context, []byte) ([]search.AnimeMatch, error) {
	f.note("TraceMoe")
	if f.animeErr != nil {
		return nil, f.animeErr
	}
	return f.anime, nil
}

func (f *fakeSearchClient) Image(ctx context.Context, rawURL string) ([]byte, error) {
	f.note("Image")
	f.mu.Lock()
	f.imageCalls++
	hook := f.imageHook
	f.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, rawURL); err != nil {
			return nil, err
		}
	}
	if err := f.imageErrByURL[rawURL]; err != nil {
		return nil, err
	}
	if img, ok := f.imageBytesByURL[rawURL]; ok {
		return img, nil
	}
	return f.imageBytes, f.imageErr
}

func (f *fakeSearchClient) Video(context.Context, string) ([]byte, error) {
	f.note("Video")
	if f.videoSeq != nil {
		i := f.videoCalls
		f.videoCalls++
		if i < len(f.videoSeq) {
			return f.videoSeq[i], nil
		}
		return nil, errors.New("no fixture video")
	}
	if f.videoErr != nil {
		return nil, f.videoErr
	}
	return f.videoBytes, nil
}

// tinySearchPNG returns a valid 8x8 PNG for the sticker/image paths.
func tinySearchPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.NRGBA{R: 10, G: 200, B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png: %v", err)
	}
	return buf.Bytes()
}

// newSearchHarness builds Deps + a registry carrying ONLY the search family.
func newSearchHarness(t *testing.T, client SearchClient, media MediaMessenger) (*dispatch.Registry, *Deps) {
	t.Helper()
	deps := &Deps{Media: media}
	reg := dispatch.NewRegistry()
	if err := RegisterSearchCommands(reg, deps, client); err != nil {
		t.Fatalf("RegisterSearchCommands: %v", err)
	}
	return reg, deps
}

// runSearch runs one handler (looked up from a frozen registry) against a
// directly constructed CommandContext, returning the CommandContext (for
// MediaFailed assertions) and the handler error.
func runSearch(t *testing.T, reg *dispatch.Registry, reply dispatch.ReplyMessenger, cmd, rawArgs string, opts ...func(*ingest.Envelope, *dispatch.CommandContext)) (*dispatch.CommandContext, error) {
	t.Helper()
	router := reg.Freeze()
	route, ok := router.Lookup(cmd)
	if !ok {
		t.Fatalf("command %q not registered", cmd)
	}
	env := ingest.Envelope{
		MessageID: "m-" + cmd,
		ChatJID:   userJID,
		SenderJID: userJID,
		Command:   cmd,
		RawArgs:   rawArgs,
		Args:      strings.Fields(rawArgs),
	}
	cc := &dispatch.CommandContext{Envelope: env, Reply: reply}
	for _, opt := range opts {
		opt(&cc.Envelope, cc)
	}
	return cc, route.Spec.Handler(context.Background(), cc)
}

// runConfirmedSearch runs one handler as if the user already tapped Ya: the
// consent marker skips the offer and reaches the provider.
func runConfirmedSearch(t *testing.T, reg *dispatch.Registry, reply dispatch.ReplyMessenger, cmd, rawArgs string, opts ...func(*ingest.Envelope, *dispatch.CommandContext)) (*dispatch.CommandContext, error) {
	t.Helper()
	router := reg.Freeze()
	route, ok := router.Lookup(cmd)
	if !ok {
		t.Fatalf("command %q not registered", cmd)
	}
	env := ingest.Envelope{
		MessageID: "m-" + cmd,
		ChatJID:   userJID,
		SenderJID: userJID,
		Command:   cmd,
		RawArgs:   rawArgs,
		Args:      strings.Fields(rawArgs),
	}
	cc := &dispatch.CommandContext{Envelope: env, Reply: reply}
	for _, opt := range opts {
		opt(&cc.Envelope, cc)
	}
	return cc, route.Spec.Handler(withConfirmedSearch(context.Background()), cc)
}

// wantUsage asserts the handler returned *dispatch.UsageError carrying want (a
// substring) and sent NO reply of its own.
func wantUsage(t *testing.T, media *fakeMedia, err error, want string) {
	t.Helper()
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %v, want *dispatch.UsageError", err)
	}
	if want != "" && !strings.Contains(ue.Message, want) {
		t.Fatalf("usage message = %q, want substring %q", ue.Message, want)
	}
	if len(media.replies) != 0 {
		t.Fatalf("handler must not reply on usage (double-message risk): %v", media.replies)
	}
}

// ── registration / alias coverage ──────────────────────────────────────────

// TestSearchClientConcreteSatisfiesInterface pins the parent's wiring contract:
// *search.Client must satisfy SearchClient exactly, so
// RegisterSearchCommands(reg, deps, search.NewClient(...)) typechecks.
func TestSearchClientConcreteSatisfiesInterface(t *testing.T) {
	var _ SearchClient = (*search.Client)(nil)
}

func TestSearchCommandsRegisterAllAliases(t *testing.T) {
	reg, _ := newSearchHarness(t, &fakeSearchClient{}, &fakeMedia{})
	router := reg.Freeze()
	want := map[string]string{
		"pin": "pin", "pinterest": "pin", "pinterestsearch": "pin",
		"pinstik": "pinstik", "pinstick": "pinstik", "pinstiker": "pinstik", "pinsticker": "pinstik",
		"gis": "gis", "image": "gis", "gimage": "gis", "googleimage": "gis", "gimg": "gis", "googleimg": "gis",
		"pinvid": "pinvid", "pinterestvid": "pinvid", "pinterestvideo": "pinvid",
		"animesearch": "animesearch",
		"safebooru":   "safebooru", "booru": "safebooru",
		"danbooru": "danbooru",
		"waifu":    "waifu", "waifuim": "waifu",
		"neko": "neko", "nekos": "neko",
		"openimg": "openimg", "openverse": "openimg",
		"pixiv": "pixiv", "pixiv_safe": "pixiv",
		"pixiv_nsfw": "pixiv_nsfw",
	}
	for cmd, canonical := range want {
		route, ok := router.Lookup(cmd)
		if !ok {
			t.Errorf("alias %q not registered", cmd)
			continue
		}
		if route.Name() != canonical {
			t.Errorf("alias %q → %q, want %q", cmd, route.Name(), canonical)
		}
	}
}

func TestSearchCommandsDuplicateRegistrationFails(t *testing.T) {
	reg, deps := newSearchHarness(t, &fakeSearchClient{}, &fakeMedia{})
	if err := RegisterSearchCommands(reg, deps, &fakeSearchClient{}); err == nil {
		t.Fatal("duplicate registration did not fail")
	}
}

// ── empty query: one typed usage error, no provider call, no reply ─────────

func TestEmptyQueryTypedUsageNoProviderCall(t *testing.T) {
	for _, cmd := range []string{"pin", "gis", "safebooru", "booru", "danbooru", "openimg", "pixiv", "pixiv_nsfw", "pinstik", "pinvid"} {
		client := &fakeSearchClient{}
		media := &fakeMedia{}
		reg, _ := newSearchHarness(t, client, media)
		cc, err := runSearch(t, reg, media, cmd, "")
		wantUsage(t, media, err, "")
		if len(client.calls) != 0 {
			t.Errorf("%s: provider called for empty query: %v", cmd, client.calls)
		}
		if cc.MediaFailed() {
			t.Errorf("%s: empty query wrongly marked media failed (would double-hint)", cmd)
		}
	}
}

// ── missing wiring is typed no-work, never a failure ───────────────────────

func TestSearchUnavailableIsTypedUsage(t *testing.T) {
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, nil, media)
	cc, err := runSearch(t, reg, media, "neko", "")
	wantUsage(t, media, err, "belum siap")
	if cc.MediaFailed() {
		t.Error("missing client wrongly marked media failed")
	}
}

func TestSearchUnavailableWhenMediaNil(t *testing.T) {
	client := &fakeSearchClient{}
	reg, _ := newSearchHarness(t, client, nil)
	media := &fakeMedia{}
	_, err := runSearch(t, reg, media, "safebooru", "miku")
	wantUsage(t, media, err, "belum siap")
	if client.called("Safebooru") {
		t.Error("provider called with no media surface")
	}
}

// ── danbooru safety gate: request + provider arg both gated ─────────────────

func TestDanbooruSafeDefaultPassesAllowFalse(t *testing.T) {
	client := &fakeSearchClient{
		results:    []search.Result{{URL: "https://cdn/x.jpg", Source: "https://danbooru.donmai.us/posts/1"}},
		imageBytes: tinySearchPNG(t),
	}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)
	cc, err := runSearch(t, reg, media, "danbooru", "hatsune miku")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if cc.MediaFailed() {
		t.Error("media failed on happy path")
	}
	if len(media.images) != 1 {
		t.Fatalf("images sent = %d", len(media.images))
	}
	if client.lastNSFW["Danbooru"] {
		t.Error("safe search passed allowNSFW=true")
	}
}

func TestDanbooruNsfwRequiresOwnerAdminAndConfirm(t *testing.T) {
	client := &fakeSearchClient{}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)

	// Plain user, --nsfw but no confirm: typed usage, provider not called.
	_, err := runSearch(t, reg, media, "danbooru", "miku --nsfw")
	if client.called("Danbooru") {
		t.Error("provider called for unconfirmed nsfw")
	}
	wantUsage(t, media, err, "owner")

	// Non-owner, --nsfw --confirm: still refused (owner/admin only).
	client.calls = nil
	media.replies = nil
	_, err = runSearch(t, reg, media, "danbooru", "miku --nsfw --confirm", func(e *ingest.Envelope, _ *dispatch.CommandContext) {
		e.IsGroup = true
	})
	if client.called("Danbooru") {
		t.Error("non-admin nsfw not blocked")
	}
	wantUsage(t, media, err, "owner")

	// Owner with --nsfw --confirm: allowed, allowNSFW=true.
	client.calls = nil
	media.replies = nil
	client.results = []search.Result{{URL: "https://cdn/x.jpg", Source: "https://src"}}
	client.imageBytes = tinySearchPNG(t)
	if _, err := runSearch(t, reg, media, "danbooru", "miku --nsfw --confirm", func(_ *ingest.Envelope, cc *dispatch.CommandContext) {
		cc.IsOwner = true
	}); err != nil {
		t.Fatalf("err = %v", err)
	}
	if !client.called("Danbooru") {
		t.Error("owner nsfw search did not reach the provider")
	}
	if !client.lastNSFW["Danbooru"] {
		t.Error("owner nsfw search passed allowNSFW=false")
	}
}

// ── waifu safety gate ──────────────────────────────────────────────────────

func TestWaifuNsfwRequiresConfirm(t *testing.T) {
	client := &fakeSearchClient{}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)

	// --nsfw without confirm: typed usage, provider not called.
	_, err := runSearch(t, reg, media, "waifu", "waifu --nsfw")
	if client.called("WaifuIm") {
		t.Error("waifu nsfw called without confirm")
	}
	wantUsage(t, media, err, "confirm")

	// --nsfw --confirm: allowed, allowNSFW=true.
	client.calls = nil
	media.replies = nil
	client.results = []search.Result{{URL: "https://cdn/x.jpg", Source: "https://src"}}
	client.imageBytes = tinySearchPNG(t)
	if _, err := runSearch(t, reg, media, "waifu", "waifu --nsfw --confirm"); err != nil {
		t.Fatalf("err = %v", err)
	}
	if !client.lastNSFW["WaifuIm"] {
		t.Error("confirmed waifu nsfw passed allowNSFW=false")
	}
}

// ── pixiv gates ────────────────────────────────────────────────────────────

func TestPixivNsfwGroupGate(t *testing.T) {
	client := &fakeSearchClient{}
	media := &fakeMedia{}
	reg, deps := newSearchHarness(t, client, media)

	// Group, non-admin: refused before any offer or provider call.
	_, err := runSearch(t, reg, media, "pixiv_nsfw", "miku --confirm", func(e *ingest.Envelope, _ *dispatch.CommandContext) {
		e.IsGroup = true
	})
	if client.called("Pixiv:nsfw") {
		t.Error("pixiv nsfw called for group non-admin")
	}
	wantUsage(t, media, err, "admin")

	// A direct DM request (even with the legacy --confirm) must offer one
	// Ya/Batal prompt and never reach the provider before the tap.
	deps.Confirms = NewConfirms(deps)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)
	_, err = runSearch(t, reg, media, "pixiv_nsfw", "miku --confirm")
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || usage.Message != "" {
		t.Fatalf("typed --confirm err = %v, want the empty offer-usage", err)
	}
	if len(sent) != 1 {
		t.Fatalf("offers = %d, want one Ya/Batal prompt", len(sent))
	}
	if client.called("Pixiv:nsfw") {
		t.Error("provider called before the consent tap")
	}
}

// TestSearchNsfwGroupAdminUsesTrustedRoster: search routes are NOT AdminOnly,
// so the dispatcher never fills cc.IsGroupAdmin for them. The NSFW opt-in must
// still honour a real group admin from the trusted GroupInfo roster
// (v1 search.js:949 / :1297) and keep failing closed on missing, errored or
// foreign-group metadata. No provider call on a deny.
func TestSearchNsfwGroupAdminUsesTrustedRoster(t *testing.T) {
	const (
		group  = "120363000000000001@g.us"
		member = "6281111111111@s.whatsapp.net"
		lid    = "99665544332211@lid"
	)
	groupEnv := func(e *ingest.Envelope, _ *dispatch.CommandContext) {
		e.IsGroup = true
		e.ChatJID = group
		e.SenderJID = member
		e.SenderLID = lid
	}
	cases := []struct {
		name   string
		lister GroupLister
		owner  bool
		want   bool
	}{
		{"owner bypass", nil, true, true},
		{"roster admin by PN", &fakeResetLister{detail: GroupDetail{JID: group, Admins: []string{member}}}, false, true},
		{"roster admin by LID", &fakeResetLister{detail: GroupDetail{JID: group, Admins: []string{lid}}}, false, true},
		{"user-admin flag", &fakeResetLister{detail: GroupDetail{JID: group, IsUserAdmin: true}}, false, true},
		{"plain member", &fakeResetLister{detail: GroupDetail{JID: group}}, false, false},
		{"no lister", nil, false, false},
		{"lister error", &fakeResetLister{err: errors.New("lookup failed")}, false, false},
		{"foreign group detail", &fakeResetLister{detail: GroupDetail{JID: "120363999999999999@g.us", IsUserAdmin: true}}, false, false},
	}
	for _, tc := range cases {
		t.Run("danbooru/"+tc.name, func(t *testing.T) {
			client := &fakeSearchClient{
				results:    []search.Result{{URL: "https://cdn/x.jpg", Source: "https://src"}},
				imageBytes: tinySearchPNG(t),
			}
			media := &fakeMedia{}
			reg, deps := newSearchHarness(t, client, media)
			deps.GroupLister = tc.lister
			opts := []func(*ingest.Envelope, *dispatch.CommandContext){groupEnv}
			if tc.owner {
				opts = append(opts, func(_ *ingest.Envelope, cc *dispatch.CommandContext) { cc.IsOwner = true })
			}
			_, err := runSearch(t, reg, media, "danbooru", "miku --nsfw --confirm", opts...)
			if !tc.want {
				if client.called("Danbooru") {
					t.Error("provider called for a denied NSFW request")
				}
				wantUsage(t, media, err, "owner")
				return
			}
			if err != nil {
				t.Fatalf("allowed NSFW failed: %v", err)
			}
			if !client.lastNSFW["Danbooru"] {
				t.Error("allowed NSFW passed allowNSFW=false")
			}
		})
		t.Run("pixiv_nsfw/"+tc.name, func(t *testing.T) {
			client := &fakeSearchClient{
				pixivResults: []search.Result{{URL: "https://i.pximg/x.jpg", Source: "https://www.pixiv.net/artworks/1"}},
				imageBytes:   tinySearchPNG(t),
			}
			media := &fakeMedia{}
			reg, deps := newSearchHarness(t, client, media)
			deps.GroupLister = tc.lister
			deps.Confirms = NewConfirms(deps)
			var sent []*waE2E.Message
			withPagerSender(deps, &sent, nil)
			opts := []func(*ingest.Envelope, *dispatch.CommandContext){groupEnv}
			if tc.owner {
				opts = append(opts, func(_ *ingest.Envelope, cc *dispatch.CommandContext) { cc.IsOwner = true })
			}
			_, err := runSearch(t, reg, media, "pixiv_nsfw", "miku --confirm", opts...)
			if !tc.want {
				if client.called("Pixiv:nsfw") {
					t.Error("provider called for a denied NSFW request")
				}
				wantUsage(t, media, err, "admin")
				return
			}
			var usage *dispatch.UsageError
			if !errors.As(err, &usage) || usage.Message != "" {
				t.Fatalf("allowed NSFW err = %v, want the empty offer-usage", err)
			}
			if len(sent) != 1 {
				t.Fatalf("allowed NSFW offers = %d, want one Ya/Batal prompt", len(sent))
			}
			if client.called("Pixiv:nsfw") {
				t.Error("allowed NSFW reached the provider before consent")
			}
		})
	}

	// A pager "Lagi" replays the same command, so the guard must be re-checked
	// per execution: admin on page 1, demoted before the tap → denied.
	client := &fakeSearchClient{
		results:    []search.Result{{URL: "https://cdn/x.jpg", Source: "https://src"}},
		imageBytes: tinySearchPNG(t),
	}
	media := &fakeMedia{}
	reg, deps := newSearchHarness(t, client, media)
	lister := &fakeResetLister{detail: GroupDetail{JID: group, IsUserAdmin: true}}
	deps.GroupLister = lister
	if _, err := runSearch(t, reg, media, "danbooru", "miku --nsfw --confirm", groupEnv); err != nil {
		t.Fatalf("admin page 1: %v", err)
	}
	lister.detail = GroupDetail{JID: group}
	client.calls = nil
	media.replies = nil
	_, err := runSearch(t, reg, media, "danbooru", "miku --nsfw --confirm", groupEnv)
	if client.called("Danbooru") {
		t.Error("demoted admin still reached the provider on replay")
	}
	wantUsage(t, media, err, "owner")

	// V1 parity: .pixiv_nsfw gates groups only (:1297), so a private-chat
	// non-owner keeps the path. .danbooru stays stricter than v1 in private chat
	// on purpose (it refuses a non-owner there too) - a documented security
	// deviation, unchanged here. Both now offer one Ya/Batal before the provider.
	client = &fakeSearchClient{
		pixivResults: []search.Result{{URL: "https://i.pximg/x.jpg", Source: "https://www.pixiv.net/artworks/1"}},
		imageBytes:   tinySearchPNG(t),
	}
	media = &fakeMedia{}
	reg, deps = newSearchHarness(t, client, media)
	deps.Confirms = NewConfirms(deps)
	var privateSent []*waE2E.Message
	withPagerSender(deps, &privateSent, nil)
	_, err = runSearch(t, reg, media, "pixiv_nsfw", "miku --confirm")
	var privateUsage *dispatch.UsageError
	if !errors.As(err, &privateUsage) || privateUsage.Message != "" {
		t.Fatalf("private pixiv nsfw err = %v, want one consent offer", err)
	}
	if len(privateSent) != 1 {
		t.Fatalf("private pixiv nsfw offers = %d, want one", len(privateSent))
	}
	if client.called("Pixiv:nsfw") {
		t.Error("private pixiv nsfw reached the provider before consent")
	}
}

func TestPixivUnavailableIsTypedUsage(t *testing.T) {
	client := &fakeSearchClient{pixivErr: search.ErrProviderUnavailable}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)
	cc, err := runSearch(t, reg, media, "pixiv", "hatsune miku")
	wantUsage(t, media, err, "PIXIV_REFRESH_TOKEN")
	if cc.MediaFailed() {
		t.Error("unavailable provider wrongly marked media failed")
	}
}

// ── pixiv_nsfw consent: one Ya/Batal before any provider work ───────────────

// TestPixivNsfwDirectAlwaysOffersEvenWithConfirm: a direct request offers one
// Ya/Batal prompt and calls no provider, whether or not the legacy --confirm is
// present (the flag no longer authorizes by itself).
func TestPixivNsfwDirectAlwaysOffersEvenWithConfirm(t *testing.T) {
	for _, raw := range []string{"sakura", "sakura --confirm", "sakura --geser 3 --page 2 --confirm"} {
		t.Run(raw, func(t *testing.T) {
			client := &fakeSearchClient{}
			media := &fakeMedia{}
			reg, deps := newSearchHarness(t, client, media)
			deps.Confirms = NewConfirms(deps)
			var sent []*waE2E.Message
			withPagerSender(deps, &sent, nil)

			_, err := runSearch(t, reg, media, "pixiv_nsfw", raw)
			var usage *dispatch.UsageError
			if !errors.As(err, &usage) || usage.Message != "" {
				t.Fatalf("err = %v, want the empty offer-usage", err)
			}
			if len(sent) != 1 {
				t.Fatalf("offers = %d, want one Ya/Batal prompt", len(sent))
			}
			if client.called("Pixiv:nsfw") {
				t.Fatal("provider called before the consent tap")
			}
		})
	}
}

// TestPixivNsfwMissingConfirmWiringIsUsage: with no confirmation surface the
// route answers one usage error and never falls back to unprotected execution.
func TestPixivNsfwMissingConfirmWiringIsUsage(t *testing.T) {
	client := &fakeSearchClient{}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media) // no Confirms, no InteractiveSender
	_, err := runSearch(t, reg, media, "pixiv_nsfw", "miku --confirm")
	wantUsage(t, media, err, "belum tersedia")
	if client.called("Pixiv:nsfw") {
		t.Fatal("provider called with no confirmation surface")
	}
}

// pixivConsentHarness wires the search family with a real Dispatcher, the
// ai_confirm route and the nested executor, so the Ya tap is billed exactly
// once (ai_confirm is cost 0; the child pixiv_nsfw is cost 5).
type pixivConsentHarness struct {
	dispatcher *dispatch.Dispatcher
	deps       *Deps
	db         *store.DB
	media      *fakeMedia
	msgr       *captureMessenger
	sent       []*waE2E.Message
	seq        int
}

func newPixivConsentHarness(t *testing.T, client SearchClient) *pixivConsentHarness {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "app.sqlite")})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	cfgPath := filepath.Join(dir, "config.json")
	if err := config.SaveFileAtomic(cfgPath, &config.FileConfig{BotName: "SearchBot"}); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	loaded, _, err := config.LoadFileWithRecovery(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	mgr := config.NewManager(cfgPath, loaded)

	media := &fakeMedia{}
	h := &pixivConsentHarness{
		deps:  &Deps{Credits: credits.NewService(db), DB: db, Config: mgr, StartedAt: time.Now(), Media: media},
		db:    db,
		media: media,
		msgr:  &captureMessenger{},
	}
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		h.sent = append(h.sent, msg)
		return nil
	})
	confirms := NewConfirms(h.deps)
	h.deps.Confirms = confirms

	reg := dispatch.NewRegistry()
	if err := RegisterSearchCommands(reg, h.deps, client); err != nil {
		t.Fatalf("RegisterSearchCommands: %v", err)
	}
	if err := confirms.Register(reg); err != nil {
		t.Fatalf("register ai_confirm: %v", err)
	}
	if _, err := db.GetOrCreateProfile(context.Background(), userJID, "SearchUser"); err != nil {
		t.Fatalf("create profile: %v", err)
	}
	if err := db.AddCredits(context.Background(), userJID, 1_000); err != nil {
		t.Fatalf("fund user: %v", err)
	}

	d := &dispatch.Dispatcher{
		Router:  reg.Freeze(),
		Credits: h.deps.Credits,
		DB:      db,
		Deduper: ingest.NewDeduper(0, 0, 0),
		Reply:   h.msgr,
		Owner:   func(string, string) bool { return false },
	}
	confirms.SetGroupExecutor(func(ctx context.Context, inv dispatch.NestedInvocation) error {
		res := d.ExecuteNested(dispatch.SuppressFailureFeedback(ctx), inv, time.Now())
		if res.MediaFailed && res.Err == nil {
			res.Err = errors.New("pixiv consent media failure")
		}
		if res.Err != nil {
			return res.Err
		}
		if res.Usage || res.Result == dispatch.ResultGuardRejected ||
			res.Result == dispatch.ResultInsufficientCredits || res.Result == dispatch.ResultUnknownCommand {
			if res.FeedbackSent {
				return &dispatch.UsageError{}
			}
			return &dispatch.UsageError{Message: "aksi tidak bisa dijalankan, coba lagi."}
		}
		if !res.EffectDone {
			return errors.New("pixiv consent completed without an effect")
		}
		return nil
	})
	h.dispatcher = d
	return h
}

func (h *pixivConsentHarness) dispatchFrom(t *testing.T, sender, cmd, rawArgs string) dispatch.Result {
	t.Helper()
	h.seq++
	env := ingest.Envelope{
		MessageID: "pixiv-" + strconv.Itoa(h.seq),
		ChatJID:   userJID,
		SenderJID: sender,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: cmd, RawArgs: rawArgs, Args: strings.Fields(rawArgs),
	}
	return h.dispatcher.Dispatch(context.Background(), env, time.Now())
}

func (h *pixivConsentHarness) dispatch(t *testing.T, cmd, rawArgs string) dispatch.Result {
	return h.dispatchFrom(t, userJID, cmd, rawArgs)
}

func (h *pixivConsentHarness) balance(t *testing.T) int64 {
	t.Helper()
	var total int64
	if err := h.db.QueryRow(`SELECT credits + daily_credits FROM user_profiles WHERE jid = ?`, userJID).Scan(&total); err != nil {
		t.Fatalf("balance: %v", err)
	}
	return total
}

// TestPixivNsfwConfirmedTapRunsProviderOnce: one Ya tap runs the exact query
// (amount/page preserved) once, sends the images and charges exactly one
// 5-credit search; a replay does nothing and charges nothing.
func TestPixivNsfwConfirmedTapRunsProviderOnce(t *testing.T) {
	client := &fakeSearchClient{
		pixivResults: []search.Result{
			{URL: "https://i.pximg/a.jpg", Source: "https://www.pixiv.net/artworks/1"},
			{URL: "https://i.pximg/b.jpg", Source: "https://www.pixiv.net/artworks/2"},
			{URL: "https://i.pximg/c.jpg", Source: "https://www.pixiv.net/artworks/3"},
		},
		imageBytes: tinySearchPNG(t),
	}
	h := newPixivConsentHarness(t, client)
	before := h.balance(t)

	if got := h.dispatch(t, "pixiv_nsfw", "sakura --geser 3 --page 2 --confirm"); got != dispatch.ResultOK {
		t.Fatalf("offer dispatch = %v", got)
	}
	if len(h.sent) != 1 {
		t.Fatalf("offers = %d, want one", len(h.sent))
	}
	if client.called("Pixiv:nsfw") {
		t.Fatal("provider called before the tap")
	}
	if afterOffer := h.balance(t); afterOffer < before {
		t.Fatalf("offer charged %d -> %d", before, afterOffer)
	} else {
		before = afterOffer
	}
	confirm, _ := confirmButtonIDs(t, h.sent[0])

	if got := h.dispatch(t, "ai_confirm", confirm); got != dispatch.ResultOK {
		t.Fatalf("Ya dispatch = %v", got)
	}
	args := client.argsLog["Pixiv"]
	if len(args) != 1 || args[0].Text != "sakura" || args[0].Amount != 3 || args[0].Page != 2 {
		t.Fatalf("provider args = %+v, want sakura/3/page2 exactly once", args)
	}
	if len(h.media.images) != 3 {
		t.Fatalf("images sent = %d, want 3", len(h.media.images))
	}
	if got := before - h.balance(t); got != 5 {
		t.Fatalf("charged %d, want one 5-credit search", got)
	}

	// Replay: consumed token, no second search or charge.
	if got := h.dispatch(t, "ai_confirm", confirm); got != dispatch.ResultOK {
		t.Fatalf("replay dispatch = %v (usage is served as ResultOK)", got)
	}
	if len(client.argsLog["Pixiv"]) != 1 || len(h.media.images) != 3 || h.balance(t) != before-5 {
		t.Fatal("replayed token re-ran the search or charged again")
	}
}

// TestPixivNsfwCancelAndForeignNoWork: Batal, a foreign sender and a random
// token all do zero provider work and cost nothing.
func TestPixivNsfwCancelAndForeignNoWork(t *testing.T) {
	client := &fakeSearchClient{
		pixivResults: []search.Result{{URL: "https://i.pximg/a.jpg", Source: "https://www.pixiv.net/artworks/1"}},
		imageBytes:   tinySearchPNG(t),
	}
	h := newPixivConsentHarness(t, client)
	before := h.balance(t)

	if got := h.dispatch(t, "pixiv_nsfw", "sakura"); got != dispatch.ResultOK {
		t.Fatalf("offer = %v", got)
	}
	_, cancel := confirmButtonIDs(t, h.sent[0])
	if got := h.dispatch(t, "ai_confirm", cancel); got != dispatch.ResultOK {
		t.Fatalf("cancel = %v", got)
	}
	if client.called("Pixiv:nsfw") || len(h.media.images) != 0 || h.balance(t) < before {
		t.Fatal("Batal did work or charged")
	}

	if got := h.dispatch(t, "pixiv_nsfw", "sakura"); got != dispatch.ResultOK {
		t.Fatalf("offer 2 = %v", got)
	}
	confirm, _ := confirmButtonIDs(t, h.sent[len(h.sent)-1])
	if got := h.dispatchFrom(t, "628222222222@s.whatsapp.net", "ai_confirm", confirm); got != dispatch.ResultOK {
		t.Fatalf("foreign tap = %v", got)
	}
	if client.called("Pixiv:nsfw") || len(h.media.images) != 0 || h.balance(t) < before {
		t.Fatal("foreign tap did work or charged")
	}

	if got := h.dispatch(t, "ai_confirm", "nope"); got != dispatch.ResultOK {
		t.Fatalf("random token = %v", got)
	}
	if client.called("Pixiv:nsfw") || len(h.media.images) != 0 {
		t.Fatal("random token ran the search")
	}
}

// TestPixivNsfwForgedInteractiveTapOnlyOffers: a fresh interactive response that
// names pixiv_nsfw directly is not consent. It must offer Ya/Batal and never
// reach the provider, even though the frame type looks like a pager tap.
func TestPixivNsfwForgedInteractiveTapOnlyOffers(t *testing.T) {
	client := &fakeSearchClient{}
	h := newPixivConsentHarness(t, client)
	before := h.balance(t)

	env, decision, reason := ingest.Normalize(pinTapEvent("PIXIV-FORGED", ".pixiv_nsfw sakura --confirm"), ingest.NormalizeOptions{})
	if decision != ingest.DecisionNext || env.Command != "pixiv_nsfw" {
		t.Fatalf("forged tap decision=%v cmd=%q reason=%q", decision, env.Command, reason)
	}
	if got := h.dispatcher.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("forged tap dispatch = %v", got)
	}
	if client.called("Pixiv:nsfw") || len(h.media.images) != 0 {
		t.Fatal("forged interactive tap reached the provider without consent")
	}
	if len(h.sent) != 1 {
		t.Fatalf("offers = %d, want one Ya/Batal prompt", len(h.sent))
	}
	if after := h.balance(t); after < before {
		t.Fatalf("forged tap charged %d -> %d", before, after)
	}
}

// TestPixivNsfwPagerTapAsksAgainThenRunsPage: a pager tap is a new request, so
// it asks Ya/Batal again. The offer preserves the page-2 query, and only the
// actual Ya tap runs page 2 (once).
func TestPixivNsfwPagerTapAsksAgainThenRunsPage(t *testing.T) {
	page1, bytes1 := cdnResults(t, "a", "b", "c", "d", "e")
	page2, bytes2 := cdnResults(t, "f", "g", "h", "i", "j")
	client := &fakeSearchClient{
		resultSeq:       [][]search.Result{page1, page2},
		imageBytesByURL: mergeBytes(bytes1, bytes2),
	}
	h := newPixivConsentHarness(t, client)

	// Page 1: offer then Ya.
	if got := h.dispatch(t, "pixiv_nsfw", "miku --geser 5 --page 1"); got != dispatch.ResultOK {
		t.Fatalf("page 1 offer = %v", got)
	}
	confirm, _ := confirmButtonIDs(t, h.sent[len(h.sent)-1])
	if got := h.dispatch(t, "ai_confirm", confirm); got != dispatch.ResultOK {
		t.Fatalf("page 1 Ya = %v", got)
	}
	if len(h.media.images) != 5 || len(client.argsLog["Pixiv"]) != 1 {
		t.Fatalf("page 1 images/calls = %d/%d, want 5/1", len(h.media.images), len(client.argsLog["Pixiv"]))
	}

	// The batch pager carries the page-2 request; tapping it asks again.
	pager := pagerButtons(t, h.sent[len(h.sent)-1])["Lagi"]
	if pager == "" {
		t.Fatal("page 1 has no Lagi button")
	}
	env, decision, reason := ingest.Normalize(pinTapEvent("PIXIV-PAGER", pager), ingest.NormalizeOptions{})
	if decision != ingest.DecisionNext || env.Command != "pixiv_nsfw" {
		t.Fatalf("pager tap decision=%v cmd=%q reason=%q", decision, env.Command, reason)
	}
	if got := h.dispatcher.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("pager tap dispatch = %v", got)
	}
	if len(client.argsLog["Pixiv"]) != 1 || len(h.media.images) != 5 {
		t.Fatalf("pager tap ran without consent: calls=%d images=%d", len(client.argsLog["Pixiv"]), len(h.media.images))
	}
	pageConfirm, _ := confirmButtonIDs(t, h.sent[len(h.sent)-1])

	// The actual Ya tap runs page 2 exactly once, with the preserved request.
	beforePage2 := h.balance(t)
	if got := h.dispatch(t, "ai_confirm", pageConfirm); got != dispatch.ResultOK {
		t.Fatalf("page 2 Ya = %v", got)
	}
	args := client.argsLog["Pixiv"]
	if len(args) != 2 || args[1].Text != "miku" || args[1].Amount != 5 || args[1].Page != 2 {
		t.Fatalf("page 2 provider args = %+v, want miku/5/page2 exactly once", args)
	}
	if len(h.media.images) != 10 {
		t.Fatalf("images = %d, want 10 (page 1 + page 2)", len(h.media.images))
	}
	noOverlap(t, h.media.images[:5], h.media.images[5:], "pixiv nsfw page 2")
	if got := beforePage2 - h.balance(t); got != 5 {
		t.Fatalf("page 2 charge = %d, want one 5-credit search", got)
	}
}

// ── pinstik → sticker pipeline ─────────────────────────────────────────────

func TestPinstikConvertsToSticker(t *testing.T) {
	client := &fakeSearchClient{
		pinterest:  []string{"https://i.pinimg.com/a.jpg"},
		imageBytes: tinySearchPNG(t),
	}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)
	cc, err := runSearch(t, reg, media, "pinstik", "anime")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if cc.MediaFailed() {
		t.Error("pinstik failed on valid png")
	}
	if len(media.stickers) != 1 {
		t.Fatalf("stickers sent = %d", len(media.stickers))
	}
	if len(media.stickers[0]) < 12 || string(media.stickers[0][0:4]) != "RIFF" {
		t.Error("sticker is not WebP")
	}
}

func TestPinstikEmptyResultsTypedUsage(t *testing.T) {
	client := &fakeSearchClient{}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)
	cc, err := runSearch(t, reg, media, "pinstik", "anime")
	wantUsage(t, media, err, "Tidak ditemukan")
	if cc.MediaFailed() {
		t.Error("empty pinstik wrongly marked media failed")
	}
}

// ── pinvid: video guard ────────────────────────────────────────────────────

func TestPinvidSendsGuardedVideo(t *testing.T) {
	client := &fakeSearchClient{
		pins:       []search.Pin{{Link: "https://pin.it/x", Title: "a pin"}},
		videoURL:   "https://cdn.example/v.mp4",
		videoBytes: converterVideoBytes(t),
	}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)
	cc, err := runSearch(t, reg, media, "pinvid", "anime --geser 1")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if cc.MediaFailed() {
		t.Error("pinvid failed on valid mp4")
	}
	if len(media.videos) != 1 {
		t.Fatalf("videos = %d", len(media.videos))
	}
}

func TestPinvidRejectsNonVideoBytes(t *testing.T) {
	client := &fakeSearchClient{
		pins:       []search.Pin{{Link: "https://pin.it/x"}},
		videoURL:   "https://cdn.example/v.bin",
		videoBytes: []byte("not a video"),
	}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)
	cc, err := runSearch(t, reg, media, "pinvid", "anime --geser 1")
	if err == nil {
		t.Fatal("expected error for non-video body")
	}
	if !cc.MediaFailed() {
		t.Error("invalid video did not refund")
	}
	if len(media.videos) != 0 {
		t.Error("non-video bytes were sent")
	}
}

// TestPinvidBatchPrepareFailureSendsNothing proves a batch is all-or-nothing:
// a pin that cannot be resolved never produces a partial flood of videos.
func TestPinvidBatchPrepareFailureSendsNothing(t *testing.T) {
	client := &fakeSearchClient{
		pins:      []search.Pin{{Link: "https://pin.it/1"}, {Link: "https://pin.it/2"}},
		videoURLs: []string{"https://cdn.example/1.mp4", ""},
		videoErrs: []error{nil, errors.New("resolve gagal")},
		videoSeq:  [][]byte{converterVideoBytes(t)},
	}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)
	cc, err := runSearch(t, reg, media, "pinvid", "anime --geser 2")
	if err == nil {
		t.Fatal("partial pinvid reported full success")
	}
	if !cc.MediaFailed() {
		t.Error("partial pinvid did not mark media failed")
	}
	if !strings.Contains(err.Error(), "1/2") {
		t.Errorf("error lacks actual counts 1/2: %v", err)
	}
	if len(media.videos) != 0 || len(sent) != 0 {
		t.Errorf("failed batch sent videos=%d interactive=%d, want none", len(media.videos), len(sent))
	}
}

// TestPinvidBatchValidationFailureSendsNothing proves a container-guard failure
// on a later pin aborts the whole batch before any stanza exists.
func TestPinvidBatchValidationFailureSendsNothing(t *testing.T) {
	client := &fakeSearchClient{
		pins:      []search.Pin{{Link: "https://pin.it/1"}, {Link: "https://pin.it/2"}},
		videoURLs: []string{"https://cdn.example/1.mp4", "https://cdn.example/2.bin"},
		videoSeq:  [][]byte{converterVideoBytes(t), []byte("not a video")},
	}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)
	cc, err := runSearch(t, reg, media, "pinvid", "anime --geser 2")
	if err == nil {
		t.Fatal("later guard failure reported full success")
	}
	if !cc.MediaFailed() {
		t.Error("later guard failure did not mark media failed")
	}
	if !strings.Contains(err.Error(), "2/2") && !strings.Contains(err.Error(), "1/2") {
		t.Errorf("error lacks the failing index: %v", err)
	}
	if len(media.videos) != 0 || len(sent) != 0 {
		t.Errorf("failed batch sent videos=%d interactive=%d, want none", len(media.videos), len(sent))
	}
}

// ── gis random pick ────────────────────────────────────────────────────────

func TestGoogleImageSendsOne(t *testing.T) {
	client := &fakeSearchClient{google: []string{"https://cdn.example/g.jpg"}, imageBytes: tinySearchPNG(t)}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)
	if _, err := runSearch(t, reg, media, "gis", "xun'er"); err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(media.images) != 1 {
		t.Fatalf("images = %d", len(media.images))
	}
}

func TestGoogleImageEmptyIsTypedUsage(t *testing.T) {
	client := &fakeSearchClient{}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)
	_, err := runSearch(t, reg, media, "gis", "x")
	wantUsage(t, media, err, "Tidak ditemukan")
}

// ── animesearch ────────────────────────────────────────────────────────────

func TestAnimeSearchNeedsMedia(t *testing.T) {
	client := &fakeSearchClient{}
	media := &fakeMedia{}
	deps := &Deps{Media: media, DownloadMedia: func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return tinySearchPNG(t), "image/png", nil
	}}
	reg := dispatch.NewRegistry()
	if err := RegisterSearchCommands(reg, deps, client); err != nil {
		t.Fatalf("register: %v", err)
	}
	// No attached/quoted media → typed usage, trace.moe not called.
	_, err := runSearch(t, reg, media, "animesearch", "")
	wantUsage(t, media, err, "reply gambar")
	if client.called("TraceMoe") {
		t.Error("trace.moe called without media")
	}
}

func TestAnimeSearchSendsMatch(t *testing.T) {
	client := &fakeSearchClient{
		anime:      []search.AnimeMatch{{Anilist: 21, Filename: "ep1.mkv", Episode: 1, Similarity: 0.98, Image: "https://api.trace.moe/image/x", Video: "https://api.trace.moe/video/x"}},
		imageBytes: tinySearchPNG(t),
	}
	media := &fakeMedia{}
	deps := &Deps{Media: media, DownloadMedia: func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return tinySearchPNG(t), "image/png", nil
	}}
	reg := dispatch.NewRegistry()
	if err := RegisterSearchCommands(reg, deps, client); err != nil {
		t.Fatalf("register: %v", err)
	}
	cc, err := runSearch(t, reg, media, "animesearch", "", func(e *ingest.Envelope, _ *dispatch.CommandContext) {
		e.Media = ingest.MediaInfo{Kind: ingest.MediaImage}
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if cc.MediaFailed() {
		t.Error("animesearch failed on valid path")
	}
	if len(media.images) != 1 {
		t.Fatalf("images = %d", len(media.images))
	}
}

// ── provider error refunds once ─────────────────────────────────────────────

func TestProviderErrorMarksMediaFailed(t *testing.T) {
	client := &fakeSearchClient{pinterestErr: errors.New("upstream 500")}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)
	cc, err := runSearch(t, reg, media, "pin", "anime")
	if err == nil {
		t.Fatal("expected error")
	}
	if !cc.MediaFailed() {
		t.Error("provider error did not refund")
	}
	var ue *dispatch.UsageError
	if errors.As(err, &ue) {
		t.Error("provider failure wrongly typed as UsageError")
	}
}

// ── empty results are a typed usage, not a failure ─────────────────────────

func TestEmptyResultsTypedUsage(t *testing.T) {
	client := &fakeSearchClient{results: nil}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)
	cc, err := runSearch(t, reg, media, "safebooru", "xyzzy")
	wantUsage(t, media, err, "ga nemu")
	if cc.MediaFailed() {
		t.Error("empty results treated as failure")
	}
}

// ── bounded amount ─────────────────────────────────────────────────────────

func TestSearchSendsAtMostMaxAmount(t *testing.T) {
	results := make([]search.Result, 20)
	for i := range results {
		results[i] = search.Result{URL: "https://cdn/x.jpg", Source: "https://src"}
	}
	client := &fakeSearchClient{results: results, imageBytes: tinySearchPNG(t)}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)
	if _, err := runSearch(t, reg, media, "safebooru", "miku --geser 10"); err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(media.images) != search.MaxAmount {
		t.Fatalf("images sent = %d, want %d", len(media.images), search.MaxAmount)
	}
}

// ── caption keeps title/body, never the source URL ────────────────────────

func TestCaptionOmitsSource(t *testing.T) {
	res := search.Result{Title: "Pick", Body: "Rating: safe", Source: "https://example.com/page"}
	got := resultCaption("Fallback", res, 1)
	if !strings.Contains(got, "Pick") || !strings.Contains(got, "Rating: safe") {
		t.Errorf("caption = %q", got)
	}
	if strings.Contains(got, "Source:") || strings.Contains(got, "https://example.com/page") {
		t.Errorf("caption still carries the source: %q", got)
	}
	got = resultCaption("Fallback", search.Result{URL: "https://x"}, 3)
	if !strings.Contains(got, "Fallback #3") {
		t.Errorf("caption = %q", got)
	}
}

// TestCaptionEmptyFallbackHasNoSyntheticHead pins the .pin path: without a
// provider title or fallback the caption is the batch detail alone.
func TestCaptionEmptyFallbackHasNoSyntheticHead(t *testing.T) {
	if got := resultCaption("", search.Result{URL: "https://x"}, 3); got != "" {
		t.Fatalf("caption = %q, want empty", got)
	}
	got := batchCaption("", "cats", search.Result{URL: "https://x"}, 1, 2, 2)
	if got != `hasil "cats" · gambar 1-2 dari 2` {
		t.Fatalf("batch caption = %q", got)
	}
}

// TestBatchCaptionMergesDetailIntoFirstImage pins the merged shape: the batch
// range rides on the first image's caption, not a second text bubble.
func TestBatchCaptionMergesDetailIntoFirstImage(t *testing.T) {
	pick := search.Result{Title: "Pick"}
	got := batchCaption("Fallback", "cats", pick, 1, 3, 3)
	if got != "Pick\nhasil \"cats\" · gambar 1-3 dari 3" {
		t.Errorf("caption = %q", got)
	}
	got = batchCaption("Fallback", "", pick, 1, 3, 3)
	if got != "Pick\ngambar 1-3 dari 3" {
		t.Errorf("caption without query = %q", got)
	}
	got = batchCaption("Fallback", "cats", pick, 1, 1, 1)
	if got != "Pick" {
		t.Errorf("single caption = %q, want title only", got)
	}
}

// TestSearchBatchCaptionOmitsEmptyQuery covers .neko, which has no query: the
// first caption keeps the range and drops the hasil row.
func TestSearchBatchCaptionOmitsEmptyQuery(t *testing.T) {
	client := &fakeSearchClient{results: sourcedResults(2), imageBytes: tinySearchPNG(t)}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)

	if _, err := runSearch(t, reg, media, "neko", ""); err != nil {
		t.Fatalf("neko: %v", err)
	}
	if len(media.replies) != 0 {
		t.Fatalf("replies = %v, want none", media.replies)
	}
	if len(media.imageCaptions) != 2 {
		t.Fatalf("captions = %v, want 2", media.imageCaptions)
	}
	got := media.imageCaptions[0]
	if strings.Contains(got, "hasil") || !strings.Contains(got, "gambar 1-2 dari 2") {
		t.Fatalf("first caption = %q, want range only", got)
	}
	if strings.Contains(media.imageCaptions[1], "gambar ") {
		t.Fatalf("later caption %q still carries detail", media.imageCaptions[1])
	}
}

// ── real dispatcher: full refund, one hint, no provider call ───────────────

// searchLedgerHarness wires a real Dispatcher over the search family with a
// funded user, so the UsageError refund path is exercised end to end.
type searchLedgerHarness struct {
	router *dispatch.Router
	deps   *Deps
	db     *store.DB
	media  *fakeMedia
	msgr   *captureMessenger
}

func newSearchLedgerHarness(t *testing.T, client SearchClient) *searchLedgerHarness {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "app.sqlite")})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	cfgPath := filepath.Join(dir, "config.json")
	if err := config.SaveFileAtomic(cfgPath, &config.FileConfig{BotName: "SearchBot"}); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	loaded, _, err := config.LoadFileWithRecovery(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	mgr := config.NewManager(cfgPath, loaded)

	media := &fakeMedia{}
	deps := &Deps{Credits: credits.NewService(db), DB: db, Config: mgr, StartedAt: time.Now(), Media: media}
	reg := dispatch.NewRegistry()
	if err := RegisterSearchCommands(reg, deps, client); err != nil {
		t.Fatalf("RegisterSearchCommands: %v", err)
	}
	if _, err := db.GetOrCreateProfile(context.Background(), userJID, "SearchUser"); err != nil {
		t.Fatalf("create profile: %v", err)
	}
	if err := db.AddCredits(context.Background(), userJID, 1_000); err != nil {
		t.Fatalf("fund user: %v", err)
	}
	return &searchLedgerHarness{
		router: reg.Freeze(),
		deps:   deps,
		db:     db,
		media:  media,
		msgr:   &captureMessenger{},
	}
}

func (h *searchLedgerHarness) dispatch(t *testing.T, cmd, rawArgs string) dispatch.Result {
	t.Helper()
	env := ingest.Envelope{
		MessageID: "ledger-" + cmd,
		ChatJID:   userJID,
		SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: cmd, RawArgs: rawArgs, Args: strings.Fields(rawArgs),
	}
	d := &dispatch.Dispatcher{
		Router:  h.router,
		Credits: h.deps.Credits,
		DB:      h.db,
		Deduper: ingest.NewDeduper(0, 0, 0),
		Reply:   h.msgr,
		Owner:   func(string, string) bool { return false },
	}
	return d.Dispatch(context.Background(), env, time.Now())
}

// TestLedgerEmptyQueryFullRefundOneHintNoProvider proves the empty-query no-work
// path through a real Dispatcher: the frame is served (ResultOK), the balance is
// unchanged (full refund, not committed), exactly one usage hint is sent, and
// the provider is never touched.
func TestLedgerEmptyQueryFullRefundOneHintNoProvider(t *testing.T) {
	client := &fakeSearchClient{}
	h := newSearchLedgerHarness(t, client)
	before, err := h.db.GetOrCreateProfile(context.Background(), userJID, "SearchUser")
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	result := h.dispatch(t, "safebooru", "")
	if result != dispatch.ResultOK {
		t.Fatalf("result = %v, want ResultOK", result)
	}
	after, err := h.db.GetOrCreateProfile(context.Background(), userJID, "SearchUser")
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	if after.Credits != before.Credits {
		t.Fatalf("credits changed %d → %d (usage must refund in full)", before.Credits, after.Credits)
	}
	if len(h.msgr.replies) != 1 {
		t.Fatalf("usage hints = %d, want exactly 1: %v", len(h.msgr.replies), h.msgr.replies)
	}
	if len(client.calls) != 0 {
		t.Fatalf("provider called on empty query: %v", client.calls)
	}
}

// TestLedgerProviderFailureRefundsAndFails proves a real provider failure
// refunds (no credit burned) and journals a failure, without a usage hint.
func TestLedgerProviderFailureRefundsAndFails(t *testing.T) {
	client := &fakeSearchClient{pinterestErr: errors.New("boom")}
	h := newSearchLedgerHarness(t, client)
	before, _ := h.db.GetOrCreateProfile(context.Background(), userJID, "SearchUser")
	result := h.dispatch(t, "pin", "anime")
	if result != dispatch.ResultFailed {
		t.Fatalf("result = %v, want ResultFailed", result)
	}
	after, _ := h.db.GetOrCreateProfile(context.Background(), userJID, "SearchUser")
	if after.Credits != before.Credits {
		t.Fatalf("credits changed %d → %d (failure must refund)", before.Credits, after.Credits)
	}
}

// ── partial delivery is a failure, never a fabricated success ──────────────

// nthFailMedia fails SendImage on the Nth call so a partial batch is
// observable. All non-send methods come from the embedded fakeMedia.
type nthFailMedia struct {
	*fakeMedia
	failAt int
	calls  int
}

func (m *nthFailMedia) SendImage(ctx context.Context, chatJID, quotedID, caption string, img []byte) error {
	m.calls++
	if m.calls == m.failAt {
		return errors.New("send medio gagal")
	}
	return m.fakeMedia.SendImage(ctx, chatJID, quotedID, caption, img)
}

// TestSendResultsPartialFailureIsErrorWithCounts proves a send error after some
// images already arrived is reported as a real failure (not success) with the
// actual sent/total counts, and is NOT typed as a usage error.
func TestSendResultsPartialFailureIsErrorWithCounts(t *testing.T) {
	results := []search.Result{
		{URL: "https://cdn/1.jpg", Source: "https://src/1"},
		{URL: "https://cdn/2.jpg", Source: "https://src/2"},
		{URL: "https://cdn/3.jpg", Source: "https://src/3"},
	}
	client := &fakeSearchClient{results: results, imageBytes: tinySearchPNG(t)}
	media := &nthFailMedia{fakeMedia: &fakeMedia{}, failAt: 2}
	reg, _ := newSearchHarness(t, client, media)
	cc, err := runSearch(t, reg, media, "safebooru", "miku")
	if err == nil {
		t.Fatal("partial delivery reported full success")
	}
	if !cc.MediaFailed() {
		t.Error("partial delivery did not mark media failed")
	}
	if !strings.Contains(err.Error(), "1/3") {
		t.Errorf("error lacks actual counts 1/3: %v", err)
	}
	if len(media.images) != 1 {
		t.Errorf("images delivered = %d, want 1 (the one that arrived)", len(media.images))
	}
	var ue *dispatch.UsageError
	if errors.As(err, &ue) {
		t.Error("partial delivery wrongly typed as UsageError")
	}
}

// TestSendResultsAllSuccessIsNil keeps the all-success case a clean nil.
func TestSendResultsAllSuccessIsNil(t *testing.T) {
	results := []search.Result{
		{URL: "https://cdn/1.jpg", Source: "https://src/1"},
		{URL: "https://cdn/2.jpg", Source: "https://src/2"},
	}
	client := &fakeSearchClient{results: results, imageBytes: tinySearchPNG(t)}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)
	cc, err := runSearch(t, reg, media, "safebooru", "miku")
	if err != nil {
		t.Fatalf("all-success returned err = %v", err)
	}
	if cc.MediaFailed() {
		t.Error("all-success marked media failed")
	}
	if len(media.images) != 2 {
		t.Fatalf("images sent = %d, want 2", len(media.images))
	}
}

// ── concurrent prefetch: bounded memory, early stop ────────────────────────

// TestPrefetchImagesStopCancelsOutstandingWork proves stop() ends the batch:
// fetches outside the 3-image window never start and no worker is left running.
func TestPrefetchImagesStopCancelsOutstandingWork(t *testing.T) {
	var mu sync.Mutex
	started := 0
	client := &fakeSearchClient{imageBytes: tinySearchPNG(t)}
	client.imageHook = func(ctx context.Context, _ string) error {
		mu.Lock()
		started++
		mu.Unlock()
		<-ctx.Done()
		return ctx.Err()
	}
	sc := &searchCmds{deps: &Deps{Media: &fakeMedia{}}, client: client}
	results := make([]search.Result, 10)
	for i := range results {
		results[i] = search.Result{URL: "https://cdn/x.jpg"}
	}
	_, stop := sc.prefetchImages(context.Background(), results)

	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := started
		mu.Unlock()
		if n >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("prefetch workers did not start: %d", n)
		}
		time.Sleep(time.Millisecond)
	}
	done := make(chan struct{})
	go func() {
		stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("stop() left workers running")
	}
	mu.Lock()
	defer mu.Unlock()
	if started > 3 {
		t.Fatalf("fetches started after stop = %d, want at most the 3-image window", started)
	}
}

// TestSendImageBatchSendFailureStopsPrefetch proves a sequential send failure
// ends the batch immediately: the remaining candidates are never downloaded.
func TestSendImageBatchSendFailureStopsPrefetch(t *testing.T) {
	results := make([]search.Result, 6)
	for i := range results {
		results[i] = search.Result{URL: "https://cdn/x.jpg"}
	}
	client := &fakeSearchClient{results: results, imageBytes: tinySearchPNG(t)}
	media := &nthFailMedia{fakeMedia: &fakeMedia{}, failAt: 1}
	reg, _ := newSearchHarness(t, client, media)
	cc, err := runSearch(t, reg, media, "safebooru", "miku --album")
	if err == nil {
		t.Fatal("send failure reported success")
	}
	if !cc.MediaFailed() {
		t.Error("send failure did not mark media failed")
	}
	if client.imageCalls >= len(results) {
		t.Fatalf("image fetches = %d of %d, prefetch kept working after the batch stopped", client.imageCalls, len(results))
	}
}

// ── provider-not-configured is typed no-work for every family ──────────────

func TestProviderUnavailableAllFamiliesTypedUsage(t *testing.T) {
	families := []struct {
		cmd   string
		args  string
		build func(err error) *fakeSearchClient
	}{
		{"safebooru", "miku", func(err error) *fakeSearchClient { return &fakeSearchClient{providerErr: err} }},
		{"openverse", "sunset", func(err error) *fakeSearchClient { return &fakeSearchClient{providerErr: err} }},
		{"danbooru", "miku", func(err error) *fakeSearchClient { return &fakeSearchClient{providerErr: err} }},
		{"neko", "", func(err error) *fakeSearchClient { return &fakeSearchClient{providerErr: err} }},
		{"pin", "anime", func(err error) *fakeSearchClient { return &fakeSearchClient{pinterestErr: err} }},
		{"pinstik", "anime", func(err error) *fakeSearchClient { return &fakeSearchClient{pinterestErr: err} }},
		{"gis", "cat", func(err error) *fakeSearchClient { return &fakeSearchClient{googleErr: err} }},
		{"pinvid", "anime", func(err error) *fakeSearchClient { return &fakeSearchClient{providerErr: err} }},
		{"waifu", "waifu", func(err error) *fakeSearchClient { return &fakeSearchClient{waifuErr: err} }},
	}
	for _, tc := range families {
		client := tc.build(search.ErrProviderUnavailable)
		media := &fakeMedia{}
		reg, _ := newSearchHarness(t, client, media)
		cc, err := runSearch(t, reg, media, tc.cmd, tc.args)
		if err == nil {
			t.Errorf("%s: expected typed usage, got nil", tc.cmd)
			continue
		}
		var ue *dispatch.UsageError
		if !errors.As(err, &ue) {
			t.Errorf("%s: err = %v, want *dispatch.UsageError", tc.cmd, err)
		}
		if cc.MediaFailed() {
			t.Errorf("%s: unavailable provider marked media failed (would double-hint)", tc.cmd)
		}
	}
}

// ── animated GIF still is normalized to a renderable JPEG ──────────────────

func tinySearchGIF(t *testing.T) []byte {
	t.Helper()
	img := image.NewPaletted(image.Rect(0, 0, 4, 4), color.Palette{color.Black, color.White})
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatalf("gif: %v", err)
	}
	return buf.Bytes()
}

func TestSendImageNormalizesGIFToJPEG(t *testing.T) {
	client := &fakeSearchClient{
		results:    []search.Result{{URL: "https://cdn/x.gif", Source: "https://src"}},
		imageBytes: tinySearchGIF(t),
	}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)
	if _, err := runSearch(t, reg, media, "safebooru", "miku"); err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(media.images) != 1 {
		t.Fatalf("images = %d", len(media.images))
	}
	sent := media.images[0]
	if len(sent) < 3 || !bytes.Equal(sent[:3], []byte("\xff\xd8\xff")) {
		t.Fatalf("sent bytes are not a JPEG still (raw container forwarded?)")
	}
}
