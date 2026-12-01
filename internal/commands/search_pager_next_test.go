package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// pinURLs builds n distinct candidate URLs.
func pinURLs(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("https://i.pinimg.com/%02d.jpg", i)
	}
	return out
}

// pinBytes returns one visually distinct PNG per URL, so a test can tell which
// pins a page actually sent (the still normalizer re-encodes, never re-uses).
// pinBytes builds one PNG per URL. The colour is derived from the URL ITSELF,
// not from the slice position: two different pages whose first candidate differs
// must not render identical bytes, otherwise a repeat cannot be told apart from
// a fresh card.
func pinBytes(t *testing.T, urls []string) map[string][]byte {
	t.Helper()
	out := make(map[string][]byte, len(urls))
	for _, raw := range urls {
		seed := uint32(2166136261) // FNV-1a, inlined so the test needs no import
		for _, b := range []byte(raw) {
			seed ^= uint32(b)
			seed *= 16777619
		}
		img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
		for y := 0; y < 8; y++ {
			for x := 0; x < 8; x++ {
				img.Set(x, y, color.NRGBA{
					R: uint8(seed),
					G: uint8(seed >> 8),
					B: uint8(seed >> 16),
					A: 255,
				})
			}
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatalf("png %q: %v", raw, err)
		}
		out[raw] = buf.Bytes()
	}
	return out
}

// pinTapEvent is the exact inbound WhatsApp sends for a native-flow quick_reply
// tap: interactiveResponseMessage.nativeFlowResponseMessage.paramsJSON with the
// selected button id.
func pinTapEvent(id, buttonID string) *events.Message {
	chat, _ := types.ParseJID(userJID)
	params, _ := json.Marshal(map[string]string{"id": buttonID})
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: chat},
			ID:            id,
			Timestamp:     time.Unix(1700000000, 0),
		},
		Message: &waE2E.Message{
			InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
				Body: &waE2E.InteractiveResponseMessage_Body{Text: proto.String("Lagi")},
				InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
					NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
						Name:       proto.String("quick_reply"),
						ParamsJSON: proto.String(string(params)),
						Version:    proto.Int32(3),
					},
				},
			},
		},
	}
}

// pinTapEnvelope normalizes a real tap and proves it reached the pin route with
// the paging flags intact; every pager regression starts here, not from a
// hand-built Envelope.
func pinTapEnvelope(t *testing.T, id, buttonID string) ingest.Envelope {
	t.Helper()
	return tapEnvelope(t, id, buttonID, "pin")
}

// tapEnvelope is the real inbound shape for any emitted quick-row id, and
// proves it reached the expected route with its flags intact.
func tapEnvelope(t *testing.T, id, buttonID, wantCmd string) ingest.Envelope {
	t.Helper()
	env, decision, reason := ingest.Normalize(pinTapEvent(id, buttonID), ingest.NormalizeOptions{})
	if decision != ingest.DecisionNext {
		t.Fatalf("tap decision = %v (%s), want DecisionNext", decision, reason)
	}
	if env.Command != wantCmd {
		t.Fatalf("tap command = %q, want %q", env.Command, wantCmd)
	}
	return env
}

// runTap feeds an emitted button id back through the real inbound path and runs
// the matched route, exactly like the phone would.
func runTap(t *testing.T, reg *dispatch.Registry, media *fakeMedia, id string) error {
	t.Helper()
	env, decision, reason := ingest.Normalize(pinTapEvent("TAP-"+id, id), ingest.NormalizeOptions{})
	if decision != ingest.DecisionNext || env.Command == "" {
		t.Fatalf("tap %q: decision=%v reason=%q cmd=%q", id, decision, reason, env.Command)
	}
	route, ok := reg.Freeze().Lookup(env.Command)
	if !ok {
		t.Fatalf("route %q missing", env.Command)
	}
	return route.Spec.Handler(context.Background(), &dispatch.CommandContext{Envelope: env, Reply: media})
}

// TestPinNextTapServesTheNextPins is the device regression for "Lagi shows page
// 1-5 again": the second request must continue the list page 1 showed, not a
// freshly re-scraped Pinterest list (the provider takes no page parameter, so a
// re-fetch can put page 1's pins back in slots 6-10).
func TestPinNextTapServesTheNextPins(t *testing.T) {
	first := pinURLs(12)
	// POSSIBLE live failure mode (not an observed payload): a re-scrape returns
	// the pool rotated, so slots 6-10 of a fresh response are page 1's pins.
	second := append(append([]string{}, first[5:]...), first[:5]...)
	client := &fakeSearchClient{
		pinterestSeq:    [][]string{first, second},
		imageBytesByURL: pinBytes(t, first),
	}
	media := &fakeMedia{}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)
	if _, err := runSearch(t, reg, media, "pin", "kucing", pagerOpts); err != nil {
		t.Fatalf("first page: %v", err)
	}
	page1 := append([][]byte(nil), media.images...)
	if len(page1) != 5 {
		t.Fatalf("page 1 images = %d, want 5", len(page1))
	}
	id := pagerButtons(t, sent[0])["Lagi"]
	if id == "" {
		t.Fatal("page 1 has no Lagi button")
	}

	env := pinTapEnvelope(t, "PIN-TAP-1", id)
	if !strings.Contains(env.RawArgs, "--page 2") {
		t.Fatalf("tap args = %q, want the page 2 request", env.RawArgs)
	}
	route, ok := reg.Freeze().Lookup(env.Command)
	if !ok {
		t.Fatal("pin route missing")
	}
	if err := route.Spec.Handler(context.Background(), &dispatch.CommandContext{Envelope: env, Reply: media}); err != nil {
		t.Fatalf("second page: %v", err)
	}
	page2 := media.images[len(page1):]
	if len(page2) != 5 {
		t.Fatalf("page 2 images = %d, want 5", len(page2))
	}
	for i, got := range page2 {
		for j, prev := range page1 {
			if bytes.Equal(got, prev) {
				t.Fatalf("page 2 image %d repeats page 1 image %d (same pins again)", i, j)
			}
		}
	}
	if len(sent) != 2 {
		t.Fatalf("interactive sends = %d, want the page-2 pager", len(sent))
	}
	if got := pagerButtons(t, sent[1]); got["Lagi"] == "" || got["Sebelumnya"] == "" {
		t.Fatalf("page 2 pager buttons = %v, want Sebelumnya+Lagi", got)
	}
	// A deliberate re-run stays fresh: page 1 always asks the provider again.
	if _, err := runSearch(t, reg, media, "pin", "kucing", pagerOpts); err != nil {
		t.Fatalf("re-run: %v", err)
	}
	if client.pinterestCalls != 2 {
		t.Fatalf("Pinterest calls = %d, want 2 (page 1, page 2 from the stored list, re-run fetches)", client.pinterestCalls)
	}
}

// TestPinNextTapServesTheNextCarousel proves the carousel's last-card Next id
// takes the same real-inbound path and re-renders the next range.
func TestPinNextTapServesTheNextCarousel(t *testing.T) {
	first := pinURLs(12)
	second := append(append([]string{}, first[5:]...), first[:5]...)
	client := &fakeSearchClient{
		pinterestSeq:    [][]string{first, second},
		imageBytesByURL: pinBytes(t, first),
	}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)
	if _, err := runSearch(t, reg, media, "pin", "kucing", pagerOpts); err != nil {
		t.Fatalf("first page: %v", err)
	}
	cards := carouselCards(t, sent[0])
	var params struct {
		DisplayText string `json:"display_text"`
		ID          string `json:"id"`
	}
	if err := json.Unmarshal([]byte(cardButtonNames(t, cards[len(cards)-1])["quick_reply"]), &params); err != nil {
		t.Fatalf("Next params: %v", err)
	}
	if params.ID == "" {
		t.Fatal("last card has no Next id")
	}
	env := pinTapEnvelope(t, "PIN-TAP-2", params.ID)
	route, ok := reg.Freeze().Lookup(env.Command)
	if !ok {
		t.Fatal("pin route missing")
	}
	if err := route.Spec.Handler(context.Background(), &dispatch.CommandContext{Envelope: env, Reply: media}); err != nil {
		t.Fatalf("second page: %v", err)
	}
	if len(sent) != 2 {
		t.Fatalf("interactive sends = %d, want the page-2 carousel", len(sent))
	}
	body := sent[1].GetInteractiveMessage().GetBody().GetText()
	if !strings.Contains(body, "6-10") {
		t.Fatalf("page 2 carousel body = %q, want the 6-10 range", body)
	}
}

// cdnResults builds one Result per name plus the byte map that serves each URL.
func cdnResults(t *testing.T, names ...string) ([]search.Result, map[string][]byte) {
	t.Helper()
	urls := make([]string, len(names))
	out := make([]search.Result, len(names))
	for i, n := range names {
		urls[i] = "https://cdn.test/" + n + ".jpg"
		out[i] = search.Result{URL: urls[i], Source: "https://src.test/" + n}
	}
	return out, pinBytes(t, urls)
}

func mergeBytes(dst, src map[string][]byte) map[string][]byte {
	if dst == nil {
		dst = map[string][]byte{}
	}
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// noOverlap fails when two delivered batches share an image body.
func noOverlap(t *testing.T, prev, next [][]byte, label string) {
	t.Helper()
	for i, got := range next {
		for j, old := range prev {
			if bytes.Equal(got, old) {
				t.Fatalf("%s: image %d repeats image %d of the previous batch", label, i, j)
			}
		}
	}
}

// TestPinTapWithoutContinuationIsHonest proves a pager tap never silently
// re-fetches a fresh pool: an expired/evicted continuation is a typed no-work
// answer, while a manually typed --page keeps v1's fetch-the-pool behaviour.
func TestPinTapWithoutContinuationIsHonest(t *testing.T) {
	urls := pinURLs(12)
	client := &fakeSearchClient{pinterest: urls, imageBytesByURL: pinBytes(t, urls)}
	media := &fakeMedia{}
	sc := &searchCmds{deps: &Deps{Media: media}, client: client, mem: newSearchMemory()}

	tap := pinTapEnvelope(t, "PIN-MISS", ".pin kucing --geser 5 --page 2")
	err := sc.pinterestCmd()(context.Background(), &dispatch.CommandContext{Envelope: tap, Reply: media})
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) || !strings.Contains(ue.Message, "halaman 1") {
		t.Fatalf("expired tap err = %v, want a usage hint to rerun page 1", err)
	}
	if client.pinterestCalls != 0 {
		t.Fatalf("provider called %d times for an expired tap, want 0", client.pinterestCalls)
	}
	if len(media.images) != 0 {
		t.Fatalf("expired tap sent %d images", len(media.images))
	}

	// A typed --page is a different frame: v1 fetched the pool, so keep that.
	typed := tap
	typed.Raw = nil
	typed.RawArgs = "kucing --geser 5 --page 2"
	if err := sc.pinterestCmd()(context.Background(), &dispatch.CommandContext{Envelope: typed, Reply: media}); err != nil {
		t.Fatalf("typed page: %v", err)
	}
	if client.pinterestCalls != 1 || len(media.images) != 5 {
		t.Fatalf("typed page calls/images = %d/%d, want 1/5", client.pinterestCalls, len(media.images))
	}
}

// TestSearchMemoryBounds proves the continuity store stays bounded with the
// claimed numbers: entry-count caps, ONE combined retained-text budget (keys
// counted, lists and seen together), per-entry growth caps, TTL on both shapes
// and chat/sender isolation.
func TestSearchMemoryBounds(t *testing.T) {
	clock := time.Unix(1700000000, 0)
	m := newSearchMemory()
	m.now = func() time.Time { return clock }

	for i := 0; i < searchMemoryMaxLists+40; i++ {
		m.storeList(fmt.Sprintf("k%d", i), []string{fmt.Sprintf("https://x/%d", i)})
	}
	if len(m.lists) > searchMemoryMaxLists {
		t.Fatalf("lists = %d, want <= %d", len(m.lists), searchMemoryMaxLists)
	}

	key := searchMemoryKey("chat-a", "user-a", "pin", "kucing")
	m.storeList(key, []string{"https://a"})
	if got := m.list(searchMemoryKey("chat-b", "user-a", "pin", "kucing")); got != nil {
		t.Fatalf("chat isolation leaked: %v", got)
	}
	if got := m.list(searchMemoryKey("chat-a", "user-b", "pin", "kucing")); got != nil {
		t.Fatalf("sender isolation leaked: %v", got)
	}

	m.storeList(key, []string{"https://ttl"})
	clock = clock.Add(searchMemoryTTL + time.Second)
	if got := m.list(key); got != nil {
		t.Fatalf("expired list still served: %v", got)
	}

	// A single oversized list is never retained.
	bigKey := searchMemoryKey("chat-a", "user-a", "pin", "big")
	m.storeList(bigKey, []string{strings.Repeat("u", searchMemoryMaxEntryBytes+1)})
	if got := m.list(bigKey); got != nil {
		t.Fatal("oversized list retained")
	}

	// Repeated marks for the SAME key stop at the per-entry cap (the previous
	// store only bounded a brand-new key).
	seenKey := searchMemoryKey("chat-a", "user-a", "waifu", "kucing")
	for i := 0; i < 30; i++ {
		m.markSeen(seenKey, []string{fmt.Sprintf("%s-%02d", strings.Repeat("s", 4<<10), i)})
	}
	entry, ok := m.seen[seenKey]
	if !ok {
		t.Fatal("seen entry missing after marks")
	}
	if entry.bytes > searchMemoryMaxEntryBytes {
		t.Fatalf("seen entry bytes = %d, want <= %d (cumulative growth cap)", entry.bytes, searchMemoryMaxEntryBytes)
	}
	if got := entry.bytes; got < len(seenKey)+(4<<10) {
		t.Fatalf("seen entry bytes = %d, want the key text counted too", got)
	}

	// An oversized key (long user query) is never retained, in either shape.
	hugeKey := searchMemoryKey("chat-a", "user-a", "pin", strings.Repeat("q", searchMemoryMaxEntryBytes+1))
	m.storeList(hugeKey, []string{"https://a"})
	m.markSeen(hugeKey, []string{"https://a"})
	if m.list(hugeKey) != nil {
		t.Fatal("oversized key retained a list")
	}
	if _, ok := m.seen[hugeKey]; ok {
		t.Fatal("oversized key retained a seen entry")
	}

	// Seen entries expire too (there was no TTL before).
	clock = clock.Add(2 * searchMemoryTTL)
	if got := m.unseen(seenKey, []string{"https://new"}); len(got) != 1 || got[0] != "https://new" {
		t.Fatalf("expired seen entry still filtered: %v", got)
	}
	if _, ok := m.seen[seenKey]; ok {
		t.Fatal("expired seen entry not dropped")
	}

	// ONE combined budget covers lists AND seen together.
	m2 := newSearchMemory()
	tick := time.Unix(1700000000, 0)
	m2.now = func() time.Time { tick = tick.Add(time.Second); return tick }
	chunk := strings.Repeat("v", 60<<10)
	for i := 0; i < 40; i++ {
		m2.storeList(fmt.Sprintf("b%d", i), []string{chunk})
		m2.markSeen(fmt.Sprintf("s%d", i), []string{chunk})
	}
	if m2.bytes > searchMemoryMaxBytes {
		t.Fatalf("retained bytes = %d, want <= %d (lists+seen+keys combined)", m2.bytes, searchMemoryMaxBytes)
	}
	if len(m2.lists) == 0 || len(m2.seen) == 0 {
		t.Fatalf("combined budget emptied one shape: lists=%d seen=%d", len(m2.lists), len(m2.seen))
	}
}

// TestGoogleImageCountLane proves the count extension: the default stays v1's
// single image, and an explicit --geser N sends N distinct images with no
// invented pager.
func TestGoogleImageCountLane(t *testing.T) {
	urls := pinURLs(12)
	client := &fakeSearchClient{google: urls, imageBytesByURL: pinBytes(t, urls)}
	media := &fakeMedia{}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "gis", "sakura --geser 4", pagerOpts); err != nil {
		t.Fatalf("gis count: %v", err)
	}
	if len(media.images) != 4 {
		t.Fatalf("gis count images = %d, want 4", len(media.images))
	}
	for i := range media.images {
		for j := i + 1; j < len(media.images); j++ {
			if bytes.Equal(media.images[i], media.images[j]) {
				t.Fatalf("gis sent duplicate image %d/%d", i, j)
			}
		}
	}
	if len(sent) != 0 {
		t.Fatalf("gis count sent %d interactive messages, want none (no pager)", len(sent))
	}

	media.images = nil
	if _, err := runSearch(t, reg, media, "gis", "sakura", pagerOpts); err != nil {
		t.Fatalf("gis default: %v", err)
	}
	if len(media.images) != 1 {
		t.Fatalf("gis default images = %d, want v1's single image", len(media.images))
	}
}

// TestRandomProviderPagerStopsRepeating proves a "Lagi" tap on waifu/neko (whose
// endpoint has no page parameter) never re-serves a successfully delivered card:
// seen URLs are filtered with a bounded retry, and an all-repeat answer is an
// honest no-work instead of a duplicate album.
func TestRandomProviderPagerStopsRepeating(t *testing.T) {
	page1, bytes1 := cdnResults(t, "a", "b", "c", "d", "e")
	page2, bytes2 := cdnResults(t, "a", "b", "f", "g", "h")
	page3, bytes3 := cdnResults(t, "f", "g", "h", "i", "j")
	client := &fakeSearchClient{
		resultSeq:       [][]search.Result{page1, page2, page3},
		imageBytesByURL: mergeBytes(mergeBytes(bytes1, bytes2), bytes3),
	}
	media := &fakeMedia{}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "waifu", "kucing", pagerOpts); err != nil {
		t.Fatalf("first page: %v", err)
	}
	first := append([][]byte(nil), media.images...)
	if len(first) != 5 || len(sent) != 1 {
		t.Fatalf("page 1 images/interactive = %d/%d, want 5/1", len(first), len(sent))
	}
	id := pagerButtons(t, sent[0])["Lagi"]
	if id == "" {
		t.Fatal("page 1 has no Lagi button")
	}
	if err := runTap(t, reg, media, id); err != nil {
		t.Fatalf("page 2 tap: %v", err)
	}
	second := media.images[5:]
	if len(second) != 5 {
		t.Fatalf("page 2 images = %d, want 5 fresh cards", len(second))
	}
	noOverlap(t, first, second, "waifu page 2")
	args := client.argsLog["WaifuIm"]
	if len(args) < 2 || args[1].Page != 2 || args[1].Amount != 5 {
		t.Fatalf("provider page-2 args = %+v, want Page 2 Amount 5", args)
	}
}

func TestRandomProviderAllRepeatIsHonest(t *testing.T) {
	page1, bytes1 := cdnResults(t, "a", "b", "c", "d", "e")
	client := &fakeSearchClient{
		resultSeq:       [][]search.Result{page1, page1, page1},
		imageBytesByURL: bytes1,
	}
	media := &fakeMedia{}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)
	if _, err := runSearch(t, reg, media, "neko", "", pagerOpts); err != nil {
		t.Fatalf("first page: %v", err)
	}
	id := pagerButtons(t, sent[0])["Lagi"]
	if id == "" {
		t.Fatal("page 1 has no Lagi button")
	}
	before := len(media.images)
	err := runTap(t, reg, media, id)
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) || !strings.Contains(ue.Message, "gambar baru") {
		t.Fatalf("all-repeat err = %v, want the honest no-new-images hint", err)
	}
	if len(media.images) != before {
		t.Fatalf("all-repeat sent %d extra images", len(media.images)-before)
	}
}

// TestBooruPagerTapPassesPageAndAmount proves the shared pager really drives the
// remote page window: the tap reaches the provider with Page=2/Amount=5 and the
// next batch is different content, for every provider that has a page parameter.
func TestBooruPagerTapPassesPageAndAmount(t *testing.T) {
	for _, tc := range []struct{ name, cmd string }{
		{"Safebooru", "safebooru"},
		{"Danbooru", "danbooru"},
		{"Openverse", "openimg"},
		{"Pixiv", "pixiv_safe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page1, bytes1 := cdnResults(t, "a", "b", "c", "d", "e")
			page2, bytes2 := cdnResults(t, "f", "g", "h", "i", "j")
			client := &fakeSearchClient{
				resultSeq:       [][]search.Result{page1, page2},
				imageBytesByURL: mergeBytes(bytes1, bytes2),
			}
			media := &fakeMedia{}
			reg, deps := newSearchHarness(t, client, media)
			var sent []*waE2E.Message
			withPagerSender(deps, &sent, nil)
			if _, err := runSearch(t, reg, media, tc.cmd, "miku", pagerOpts); err != nil {
				t.Fatalf("page 1: %v", err)
			}
			first := append([][]byte(nil), media.images...)
			if len(first) != 5 || len(sent) != 1 {
				t.Fatalf("page 1 images/interactive = %d/%d, want 5/1", len(first), len(sent))
			}
			id := pagerButtons(t, sent[0])["Lagi"]
			if id == "" {
				t.Fatalf("%s page 1 has no Lagi button", tc.name)
			}
			if err := runTap(t, reg, media, id); err != nil {
				t.Fatalf("page 2 tap: %v", err)
			}
			calls := client.argsLog[tc.name]
			if len(calls) != 2 || calls[1].Page != 2 || calls[1].Amount != 5 {
				t.Fatalf("%s provider args = %+v, want two calls with Page 2 Amount 5", tc.name, calls)
			}
			second := media.images[5:]
			if len(second) != 5 {
				t.Fatalf("%s page 2 images = %d, want 5", tc.name, len(second))
			}
			noOverlap(t, first, second, tc.name+" page 2")
		})
	}
}

// TestPinvidPageIsRejected proves --page is never silently ignored for the
// video family: it is a typed no-work answer, and the provider is not called.
func TestPinvidPageIsRejected(t *testing.T) {
	client := &fakeSearchClient{pins: []search.Pin{{Link: "https://pin.it/x"}}}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)
	_, err := runSearch(t, reg, media, "pinvid", "kucing --page 2", pagerOpts)
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) || !strings.Contains(ue.Message, "halaman") {
		t.Fatalf("pinvid page err = %v, want a typed unsupported-page hint", err)
	}
	if client.called("PinterestVideos") || client.called("PinterestVideoDownload") {
		t.Fatal("pinvid reached the provider for an unsupported page")
	}
}

// TestPinstikStripsCommandFlags proves flags never leak into the Pinterest
// query of the single-pick sticker command (an AI planner can send them).
func TestPinstikStripsCommandFlags(t *testing.T) {
	urls := pinURLs(3)
	client := &fakeSearchClient{pinterest: urls, imageBytesByURL: pinBytes(t, urls)}
	media := &fakeMedia{}
	reg, _ := newSearchHarness(t, client, media)
	// The provider call happens before any local sticker encoding, so the query
	// is provable even when FFmpeg is unavailable in the test host.
	_, _ = runSearch(t, reg, media, "pinstik", "anime --geser 5 --page 2", pagerOpts)
	if client.lastPinterestQuery != "anime" {
		t.Fatalf("pinstik query = %q, want the flags stripped", client.lastPinterestQuery)
	}
}
