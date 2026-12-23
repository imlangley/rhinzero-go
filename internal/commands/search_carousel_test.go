package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// carouselMedia adds the upload seam the carousel needs; it deliberately does
// NOT implement GalleryAlbumMessenger so tests cannot silently take the album.
type carouselMedia struct {
	*fakeMedia
	leaves     int
	leafCalls  int
	leafFailAt int
	videoErr   error
}

func (m *carouselMedia) PrepareMediaLeaf(_ context.Context, kind string, _ []byte) (*waE2E.Message, error) {
	if kind == "video" && m.videoErr != nil {
		return nil, m.videoErr
	}
	m.leafCalls++
	if m.leafFailAt > 0 && m.leafCalls == m.leafFailAt {
		return nil, errors.New("upload failed")
	}
	m.leaves++
	if kind == "video" {
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{URL: protoString2("https://cdn/card.mp4")}}, nil
	}
	return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{URL: protoString2("https://cdn/card.jpg")}}, nil
}

func protoString2(s string) *string { return &s }

func carouselCards(t *testing.T, msg *waE2E.Message) []*waE2E.InteractiveMessage {
	t.Helper()
	carousel := msg.GetInteractiveMessage().GetCarouselMessage()
	if carousel == nil {
		t.Fatal("interactive message carries no carousel")
	}
	if got := carousel.GetMessageVersion(); got != 1 {
		t.Fatalf("messageVersion = %d, want 1", got)
	}
	return carousel.GetCards()
}

func cardButtonNames(t *testing.T, card *waE2E.InteractiveMessage) map[string]string {
	t.Helper()
	out := make(map[string]string)
	for _, b := range card.GetNativeFlowMessage().GetButtons() {
		out[b.GetName()] = b.GetButtonParamsJSON()
	}
	return out
}

func TestSearchCarouselEnvReplacesAlbumAndPager(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	cc, err := runSearch(t, reg, media, "safebooru", "miku", pagerOpts)
	if err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if cc.MediaFailed() {
		t.Fatal("successful carousel marked media failed")
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel only", len(sent))
	}
	if media.leaves != 5 {
		t.Fatalf("prepared leaves = %d, want 5", media.leaves)
	}
	if len(media.images) != 0 || len(media.replies) != 0 {
		t.Fatalf("carousel mode also sent bubbles: images=%d replies=%v", len(media.images), media.replies)
	}
	cards := carouselCards(t, sent[0])
	if len(cards) != 5 {
		t.Fatalf("cards = %d, want 5", len(cards))
	}
	for i, card := range cards {
		if card.GetHeader().GetImageMessage() == nil || !card.GetHeader().GetHasMediaAttachment() {
			t.Fatalf("card %d missing image header", i)
		}
		if card.GetBody().GetText() == "" || card.GetFooter().GetText() != "miku" {
			t.Fatalf("card %d body/footer = %q/%q", i, card.GetBody().GetText(), card.GetFooter().GetText())
		}
	}
	if _, ok := cardButtonNames(t, cards[0])["quick_reply"]; ok {
		t.Fatal("Next quick reply must be on the last card only")
	}
	last := cardButtonNames(t, cards[len(cards)-1])
	if !strings.Contains(last["quick_reply"], ".safebooru miku --geser 5 --page 2") {
		t.Fatalf("Next id = %s", last["quick_reply"])
	}
	var quickReply struct {
		DisplayText string `json:"display_text"`
		ID          string `json:"id"`
	}
	if err := json.Unmarshal([]byte(last["quick_reply"]), &quickReply); err != nil {
		t.Fatalf("quick reply params: %v", err)
	}
	if quickReply.DisplayText != "Lagi" {
		t.Fatalf("carousel next label = %q, want the pager's Lagi", quickReply.DisplayText)
	}
	if !strings.Contains(last["cta_url"], "https://src") {
		t.Fatalf("Source cta = %s", last["cta_url"])
	}
}

// TestSearchCarouselFlagStrippedFromQuery proves --carousel never reaches the
// provider query: with no upload seam the batch falls back to the album but the
// caption still names the bare query.
func TestSearchCarouselFlagStrippedFromQuery(t *testing.T) {
	client := &fakeSearchClient{results: pagerResults(3), imageBytes: tinySearchPNG(t)}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "safebooru", "miku --carousel", pagerOpts); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if media.calls != 1 {
		t.Fatalf("album calls = %d, want the fallback album", media.calls)
	}
	first := media.specs[0].Caption
	if !strings.Contains(first, `hasil "miku"`) || strings.Contains(first, "--carousel") {
		t.Fatalf("fallback caption = %q, want the flag stripped", first)
	}
}

func TestSearchCarouselAlbumStaysDefault(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "album")
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "safebooru", "cats", pagerOpts); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if media.calls != 1 || len(media.images) != 0 {
		t.Fatalf("album calls/sequential = %d/%d, want 1/0", media.calls, len(media.images))
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the pager only", len(sent))
	}
	if sent[0].GetInteractiveMessage().GetCarouselMessage() != nil {
		t.Fatal("album mode sent a carousel")
	}
}

func TestSearchCarouselSourceCTAOnlyForValidURL(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	results := []search.Result{
		{URL: "https://cdn/a.jpg", Source: ""},
		{URL: "https://cdn/b.jpg", Source: "notaurl"},
		{URL: "https://cdn/c.jpg", Source: "https://page/c"},
	}
	client := &fakeSearchClient{results: results, imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "safebooru", "x", pagerOpts); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	cards := carouselCards(t, sent[0])
	for i, want := range []bool{false, false, true} {
		_, got := cardButtonNames(t, cards[i])["cta_url"]
		if got != want {
			t.Fatalf("card %d cta = %v, want %v", i, got, want)
		}
	}
	if strings.Contains(cardButtonNames(t, cards[2])["cta_url"], "description") {
		t.Fatal("cta params must not carry a description")
	}
}

// TestSearchCarouselAlbumFlagForcesAlbumAndPager proves --album overrides an
// available carousel capability: the batch goes sequential (no album seam here)
// and the pager still rides its own bubble.
func TestSearchCarouselAlbumFlagForcesAlbumAndPager(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "safebooru", "cats --album", pagerOpts); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if media.leaves != 0 {
		t.Fatalf("carousel leaves prepared in album mode: %d", media.leaves)
	}
	if len(media.images) != 5 {
		t.Fatalf("sequential images = %d, want 5", len(media.images))
	}
	if len(sent) != 1 || sent[0].GetInteractiveMessage().GetCarouselMessage() != nil {
		t.Fatalf("interactive sends = %d, want the pager only", len(sent))
	}
	if len(media.replies) != 0 {
		t.Fatalf("replies = %v", media.replies)
	}
}

// TestSearchCarouselGlobalNumberingAndProviderBody pins the card contract:
// numbering continues across pages and the provider body line rides the card.
func TestSearchCarouselGlobalNumberingAndProviderBody(t *testing.T) {
	results := []search.Result{
		{URL: "https://cdn/a.jpg", Source: "https://src/a", Body: "by artist"},
		{URL: "https://cdn/b.jpg", Source: "https://src/b"},
	}
	client := &fakeSearchClient{imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	deps := &Deps{Media: media}
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)
	sc := &searchCmds{deps: deps, client: client}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: userJID, Command: "safebooru"}}

	cardsSent, _, handled, err := sc.sendBatchAsCarousel(context.Background(), cc, "Safebooru", "miku", results, 5, 0, false, "", nil)
	if err != nil || !handled {
		t.Fatalf("handled/err = %v/%v", handled, err)
	}
	if cardsSent != len(results) {
		t.Fatalf("cards = %d, want %d", cardsSent, len(results))
	}
	cards := carouselCards(t, sent[0])
	if got := cards[0].GetBody().GetText(); got != "Hasil 6\nby artist" {
		t.Fatalf("card 0 body = %q", got)
	}
	if got := cards[1].GetBody().GetText(); got != "Hasil 7" {
		t.Fatalf("card 1 body = %q", got)
	}
}

func TestSearchCarouselSendFailureIsFinal(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	client := &fakeSearchClient{results: pagerResults(3), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	boom := errors.New("interactive down")
	withPagerSender(deps, &sent, boom)

	cc, err := runSearch(t, reg, media, "safebooru", "miku", pagerOpts)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the send cause", err)
	}
	if !cc.MediaFailed() {
		t.Fatal("carousel send failure not marked")
	}
	if len(media.images) != 0 {
		t.Fatalf("ambiguous send was replayed sequentially: images=%d", len(media.images))
	}
}

// mixedGalleryExec writes one PNG and one MP4 so the mixed batch keeps a real
// video leaf. The MP4 must be a real ffmpeg fixture: classification prepares
// videos through the mediaffmpeg seam, so a header-only fake is treated as a
// document before any card is built.
type mixedGalleryExec struct{ video []byte }

func (f *mixedGalleryExec) Run(ctx context.Context, opts download.ExecOptions) (string, string, error) {
	if _, _, err := (&galleryAlbumExec{names: []string{"a.png"}}).Run(ctx, opts); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(filepath.Join(opts.Dir, "b.mp4"), f.video, 0o600); err != nil {
		return "", "", err
	}
	return "", "", nil
}

func TestGalleryCarouselAllImages(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	var sent []*waE2E.Message
	withPagerSender(d, &sent, nil)

	if err := d.sendGalleryDownload(context.Background(), &galleryAlbumExec{names: []string{"a.png", "b.png"}}, galleryAlbumChat, "", "https://example.com/p", t.TempDir(), download.GalleryDLOptions{}); err != nil {
		t.Fatalf("sendGalleryDownload: %v", err)
	}
	if len(media.replies) != 0 {
		t.Fatalf("separate metadata bubbles = %d, want the carousel only", len(media.replies))
	}
	if len(media.images) != 0 {
		t.Fatalf("sequential images = %d, want none", len(media.images))
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel", len(sent))
	}
	if body := sent[0].GetInteractiveMessage().GetBody().GetText(); !strings.Contains(body, "*Hasil Unduhan*") || !strings.Contains(body, "*Judul*: a.png") {
		t.Fatalf("carousel body = %q, want the metadata caption inside it", body)
	}
	cards := carouselCards(t, sent[0])
	if len(cards) != 2 {
		t.Fatalf("cards = %d, want 2", len(cards))
	}
	if got := cards[0].GetBody().GetText(); got != "Foto 1/2" {
		t.Fatalf("card body = %q, want the kind/position label", got)
	}
	if strings.Contains(cards[0].GetBody().GetText(), "a.png") {
		t.Fatal("card body leaked the raw filename")
	}
	if _, ok := cardButtonNames(t, cards[0])["cta_url"]; ok {
		t.Fatal("gallery cards must not carry a Source cta_url")
	}
}

func TestGalleryMixedBatchSendsVideoCard(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	var sent []*waE2E.Message
	withPagerSender(d, &sent, nil)

	if err := d.sendGalleryDownload(context.Background(), &mixedGalleryExec{video: converterVideoBytes(t)}, galleryAlbumChat, "", "https://example.com/p", t.TempDir(), download.GalleryDLOptions{}); err != nil {
		t.Fatalf("sendGalleryDownload: %v", err)
	}
	if len(media.images) != 0 || len(media.videos) != 0 {
		t.Fatalf("mixed batch fell back sequentially: images=%d videos=%d", len(media.images), len(media.videos))
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel", len(sent))
	}
	cards := carouselCards(t, sent[0])
	if len(cards) != 2 {
		t.Fatalf("cards = %d, want 2", len(cards))
	}
	headers := map[string]string{}
	for _, card := range cards {
		switch {
		case card.GetHeader().GetImageMessage() != nil:
			headers[card.GetBody().GetText()] = "image"
		case card.GetHeader().GetVideoMessage() != nil:
			headers[card.GetBody().GetText()] = "video"
		default:
			t.Fatalf("card %q has no media header", card.GetBody().GetText())
		}
		if !card.GetHeader().GetHasMediaAttachment() {
			t.Fatalf("card %q lacks hasMediaAttachment", card.GetBody().GetText())
		}
	}
	if headers["Foto 1/2"] != "image" || headers["Video 2/2"] != "video" {
		t.Fatalf("card headers = %v, want image on Foto 1/2 + video on Video 2/2", headers)
	}
}

// TestGalleryCarouselPlatformLabels pins the single-bubble card contract across
// platform constants: kind/position labels, titled footer, no filename, and no
// fabricated quote without a trusted dispatch envelope.
func TestGalleryCarouselPlatformLabels(t *testing.T) {
	dir := t.TempDir()
	pngPath := filepath.Join(dir, "a.png")
	if err := os.WriteFile(pngPath, tinySearchPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}
	mp4Path := filepath.Join(dir, "b.mp4")
	if err := os.WriteFile(mp4Path, converterVideoBytes(t), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		platform download.Platform
		footer   string
	}{
		{download.PlatformYouTube, "YouTube"},
		{download.PlatformTikTok, "TikTok"},
		{download.PlatformFacebook, "Facebook"},
		{download.PlatformSoundCloud, "SoundCloud"},
		{download.PlatformBandcamp, "Bandcamp"},
		{download.PlatformMixcloud, "Mixcloud"},
		{download.PlatformInstagram, "Instagram"},
		{download.PlatformX, "X"},
		{download.PlatformReddit, "Reddit"},
		{download.PlatformPinterest, "Pinterest"},
		{download.PlatformSpotify, "Spotify"},
		{download.PlatformMediaFire, "MediaFire"},
		{download.PlatformGitHub, "GitHub"},
		{download.PlatformRednote, "RedNote"},
		{download.PlatformUnknown, "Hasil Unduhan"},
	} {
		t.Run(string(tc.platform), func(t *testing.T) {
			media := &carouselMedia{fakeMedia: &fakeMedia{}}
			d := &Deps{Media: media, TempDir: t.TempDir()}
			var sent []*waE2E.Message
			withPagerSender(d, &sent, nil)

			items, err := d.classifyDownloadFiles(context.Background(), []string{pngPath, mp4Path})
			if err != nil {
				t.Fatalf("classify: %v", err)
			}
			defer releaseDownloadItems(items)
			handled, err := d.sendGalleryItemsAsCarousel(context.Background(), galleryAlbumChat, "cmd-1", items, "Judul\nUploader", tc.platform)
			if err != nil || !handled {
				t.Fatalf("handled/err = %v/%v", handled, err)
			}
			if len(media.replies) != 0 {
				t.Fatalf("separate bubbles = %d, want the carousel only", len(media.replies))
			}
			if len(sent) != 1 {
				t.Fatalf("interactive sends = %d, want 1", len(sent))
			}
			outer := sent[0].GetInteractiveMessage()
			if got := outer.GetBody().GetText(); got != "Judul\nUploader" {
				t.Fatalf("outer body = %q, want the metadata caption", got)
			}
			if outer.GetContextInfo() != nil {
				t.Fatal("bare caller must not fabricate a quote")
			}
			cards := carouselCards(t, sent[0])
			for i, want := range []string{"Foto 1/2", "Video 2/2"} {
				got := cards[i].GetBody().GetText()
				if got != want {
					t.Fatalf("card %d body = %q, want %q", i, got, want)
				}
				if strings.Contains(got, filepath.Base(pngPath)) || strings.Contains(got, filepath.Base(mp4Path)) {
					t.Fatalf("card %d body leaked a filename", i)
				}
				if got := cards[i].GetFooter().GetText(); got != tc.footer {
					t.Fatalf("card %d footer = %q, want %q", i, got, tc.footer)
				}
			}
		})
	}
}

func TestCarouselQuotePreservesGroupSenderAndDropsInheritedMentions(t *testing.T) {
	env := ingest.Envelope{
		MessageID: "carousel-inbound", ChatJID: "120363000000001@g.us", IsGroup: true,
		SenderJID: "628111111111@s.whatsapp.net", SenderAddress: "30168034869324@lid",
		Raw: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(".pin kucing"),
			ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"628222222222@s.whatsapp.net"}},
		}},
	}
	ctx := dispatch.WithReplyEnvelope(context.Background(), env)
	ci := carouselQuoteContextInfo(ctx, env.ChatJID, env.MessageID)
	if ci == nil || ci.GetStanzaID() != env.MessageID || ci.GetParticipant() != env.SenderAddress {
		t.Fatalf("carousel quote identity = %+v, want original group message", ci)
	}
	if len(ci.GetMentionedJID()) != 0 || ci.GetQuotedMessage().GetExtendedTextMessage().GetContextInfo() != nil {
		t.Fatal("carousel quote inherited inbound mentions")
	}
	if ci.GetQuotedMessage().GetExtendedTextMessage().GetText() != ".pin kucing" || env.Raw.GetExtendedTextMessage().GetContextInfo() == nil {
		t.Fatal("carousel quote lost content or mutated inbound")
	}
}

// dispatchGalleryQuote runs one bounded test command through the REAL
// dispatch.Dispatcher so guards.go installs the reply envelope, then returns the
// outer carousel ContextInfo the gallery send produced. quotedIDArg and
// chatArg let a case pass a mismatched id/chat on purpose.
func dispatchGalleryQuote(t *testing.T, msgID, envChat, quotedIDArg, chatArg string) *waE2E.ContextInfo {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "quote.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.GetOrCreateProfile(context.Background(), userJID, "fixture"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := db.AddCredits(context.Background(), userJID, 100); err != nil {
		t.Fatalf("credits: %v", err)
	}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	deps := &Deps{Media: media, TempDir: t.TempDir()}
	var sent []*waE2E.Message
	deps.InteractiveSender = interactiveSenderFunc(func(ctx context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		dispatch.RecordEffect(ctx)
		return nil
	})

	gdir := t.TempDir()
	pngPath := filepath.Join(gdir, "a.png")
	if err := os.WriteFile(pngPath, tinySearchPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := []string{pngPath, pngPath}

	reg := dispatch.NewRegistry()
	var handlerErr, returnErr error
	if err := reg.Register(dispatch.RouteSpec{
		Name: "galleryquote",
		Handler: func(ctx context.Context, cc *dispatch.CommandContext) error {
			items, err := deps.classifyDownloadFiles(ctx, paths)
			if err != nil {
				handlerErr = err
				returnErr = err
				return err
			}
			defer releaseDownloadItems(items)
			handled, err := deps.sendGalleryItemsAsCarousel(ctx, chatArg, quotedIDArg, items, "caption", download.PlatformInstagram)
			handlerErr = err
			if err != nil || !handled {
				returnErr = fmt.Errorf("gallery carousel not handled: handled=%v err=%v", handled, err)
				return returnErr
			}
			return nil
		},
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	d := &dispatch.Dispatcher{
		Router:  reg.Freeze(),
		Credits: credits.NewService(db),
		DB:      db,
		Deduper: ingest.NewDeduper(0, 0, 0),
		Reply:   media,
		Owner:   func(string, string) bool { return false },
		Logger:  slog.New(slog.DiscardHandler),
	}
	env := ingest.Envelope{
		MessageID: msgID, ChatJID: envChat, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Command: "galleryquote",
		Prefix: ".", Raw: &waE2E.Message{Conversation: proto.String("the command leaf")},
	}
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK (handlerErr=%v returnErr=%v sent=%d replies=%q)",
			got, handlerErr, returnErr, len(sent), media.replies)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want 1", len(sent))
	}
	return sent[0].GetInteractiveMessage().GetContextInfo()
}

// TestGalleryCarouselQuoteFromTrustedEnvelope proves the single merged bubble
// quotes the real command leaf (id + participant + raw leaf) when the public
// Dispatcher installed the envelope, and refuses a wrong id or wrong chat.
func TestGalleryCarouselQuoteFromTrustedEnvelope(t *testing.T) {
	ci := dispatchGalleryQuote(t, "cmd-quote-1", userJID, "cmd-quote-1", userJID)
	if ci == nil {
		t.Fatal("trusted command leaf produced no quote")
	}
	if ci.GetStanzaID() != "cmd-quote-1" || ci.GetParticipant() != userJID {
		t.Fatalf("quote key = %q/%q", ci.GetStanzaID(), ci.GetParticipant())
	}
	if got := ci.GetQuotedMessage().GetConversation(); got != "the command leaf" {
		t.Fatalf("quoted leaf = %q, want the raw command leaf", got)
	}
	if ci := dispatchGalleryQuote(t, "cmd-quote-2", userJID, "some-other-id", userJID); ci != nil {
		t.Fatalf("mismatched id fabricated a quote: %+v", ci)
	}
	if ci := dispatchGalleryQuote(t, "cmd-quote-3", userJID, "cmd-quote-3", "628999999999@s.whatsapp.net"); ci != nil {
		t.Fatalf("wrong chat fabricated a quote: %+v", ci)
	}
}

// TestGalleryCarouselSendFailureNoReplay pins the ambiguous-send invariant on
// the shared prepared path: the send error keeps its cause and is marked
// album-partial, and nothing is replayed sequentially or as a caption bubble.
func TestGalleryCarouselSendFailureNoReplay(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	var sent []*waE2E.Message
	marker := errors.New("interactive down")
	withPagerSender(d, &sent, marker)

	err := d.sendGalleryDownload(context.Background(), &galleryAlbumExec{names: []string{"a.png", "b.png"}}, galleryAlbumChat, "", "https://example.com/p", t.TempDir(), download.GalleryDLOptions{})
	if !errors.Is(err, marker) {
		t.Fatalf("err = %v, want the send cause", err)
	}
	if !errors.Is(err, errAlbumPartial) {
		t.Fatalf("err = %v, want the album-partial marker", err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want exactly the ambiguous attempt", len(sent))
	}
	if len(media.images) != 0 || len(media.videos) != 0 {
		t.Fatalf("ambiguous send replayed sequentially: images=%d videos=%d", len(media.images), len(media.videos))
	}
	if len(media.replies) != 0 {
		t.Fatalf("metadata bubble sent after the carousel attempt: %v", media.replies)
	}
}

// TestGalleryVideoLeafPrepareFailureFallsBack proves a failed video upload is
// pre-send: the already prepared image leaf is not a stanza, so the mixed batch
// falls back whole with the caption on item one and no carousel replay.
func TestGalleryVideoLeafPrepareFailureFallsBack(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	media := &carouselMedia{fakeMedia: &fakeMedia{}, videoErr: errors.New("video upload down")}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	var sent []*waE2E.Message
	withPagerSender(d, &sent, nil)

	if err := d.sendGalleryDownload(context.Background(), &mixedGalleryExec{video: converterVideoBytes(t)}, galleryAlbumChat, "", "https://example.com/p", t.TempDir(), download.GalleryDLOptions{}); err != nil {
		t.Fatalf("sendGalleryDownload: %v", err)
	}
	if len(sent) != 0 {
		t.Fatalf("interactive sends = %d, want the fallback path only", len(sent))
	}
	if media.leaves != 1 {
		t.Fatalf("prepared leaves = %d, want only the image leaf", media.leaves)
	}
	if len(media.images) != 1 || len(media.videos) != 1 {
		t.Fatalf("sequential sends = %d images/%d videos, want one each", len(media.images), len(media.videos))
	}
	if len(media.imageCaptions) != 1 || media.imageCaptions[0] == "" {
		t.Fatalf("image captions = %q, want the metadata caption once", media.imageCaptions)
	}
	if len(media.replies) != 0 {
		t.Fatalf("metadata bubbles = %v, want the caption on item one only", media.replies)
	}
}

// TestGalleryOverTenSlidesKeepsExistingPath pins the v1 2-10 card bound: a
// larger batch falls back whole instead of building cards a device may reject.
func TestGalleryOverTenSlidesKeepsExistingPath(t *testing.T) {
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	var sent []*waE2E.Message
	withPagerSender(d, &sent, nil)

	items := make([]downloadItem, 11)
	for i := range items {
		items[i] = downloadItem{kind: wa.MediaKindImage, data: []byte{1}}
	}
	handled, err := d.sendGalleryItemsAsCarousel(context.Background(), galleryAlbumChat, "", items, "caption", download.Platform("test"))
	if handled || err != nil {
		t.Fatalf("handled/err = %v/%v, want false/nil", handled, err)
	}
	if len(sent) != 0 || media.leaves != 0 {
		t.Fatalf("11 slides sent carousel: sends=%d leaves=%d", len(sent), media.leaves)
	}
}

func TestGalleryAlbumEnvSkipsCarousel(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "album")
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	var sent []*waE2E.Message
	withPagerSender(d, &sent, nil)

	if err := d.sendGalleryDownload(context.Background(), &galleryAlbumExec{names: []string{"a.png", "b.png"}}, galleryAlbumChat, "", "https://example.com/p", t.TempDir(), download.GalleryDLOptions{}); err != nil {
		t.Fatalf("sendGalleryDownload: %v", err)
	}
	if len(sent) != 0 || media.leaves != 0 {
		t.Fatalf("album mode sent carousel: sends=%d leaves=%d", len(sent), media.leaves)
	}
	if len(media.images) != 2 {
		t.Fatalf("sequential images = %d, want 2", len(media.images))
	}
}

// carouselNextIDOf decodes the quick-reply id on the last card.
func carouselNextIDOf(t *testing.T, cards []*waE2E.InteractiveMessage) string {
	t.Helper()
	raw := cardButtonNames(t, cards[len(cards)-1])["quick_reply"]
	if raw == "" {
		t.Fatal("last card carries no Next quick reply")
	}
	var params struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(raw), &params); err != nil {
		t.Fatalf("quick reply params: %v", err)
	}
	return params.ID
}

// TestSearchCarouselSkipsFailedCandidate proves one broken candidate no longer
// aborts the batch: the rest still forms the carousel, card numbers keep the
// original indexes and Next rides the last delivered card.
func TestSearchCarouselSkipsFailedCandidate(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	boom := errors.New("download failed")
	results := []search.Result{
		{URL: "https://cdn/a.jpg", Source: "https://src/a"},
		{URL: "https://cdn/b.jpg", Source: "https://src/b"},
		{URL: "https://cdn/c.jpg", Source: "https://src/c"},
	}
	client := &fakeSearchClient{
		results:       results,
		imageBytes:    tinySearchPNG(t),
		imageErrByURL: map[string]error{"https://cdn/b.jpg": boom},
	}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	cc, err := runSearch(t, reg, media, "safebooru", "miku --geser 3", pagerOpts)
	if err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if cc.MediaFailed() {
		t.Fatal("partial carousel wrongly marked media failed")
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel only", len(sent))
	}
	cards := carouselCards(t, sent[0])
	if len(cards) != 2 {
		t.Fatalf("cards = %d, want 2 (one candidate skipped)", len(cards))
	}
	if got := cards[0].GetBody().GetText(); got != "Hasil 1" {
		t.Fatalf("card 0 body = %q", got)
	}
	if got := cards[1].GetBody().GetText(); got != "Hasil 3" {
		t.Fatalf("card 1 body = %q, want the original index", got)
	}
	if got := sent[0].GetInteractiveMessage().GetBody().GetText(); !strings.Contains(got, "(1-3)") {
		t.Fatalf("header body = %q, want the planned range", got)
	}
	if _, ok := cardButtonNames(t, cards[0])["quick_reply"]; ok {
		t.Fatal("Next must stay on the last successful card only")
	}
	if got := carouselNextIDOf(t, cards); got != ".safebooru miku --geser 3 --page 2" {
		t.Fatalf("Next id = %q", got)
	}
}

// TestSearchCarouselAllCandidatesFailed proves the carousel reports handled=false
// with the cause when nothing could be uploaded, so the caller keeps the album.
func TestSearchCarouselAllCandidatesFailed(t *testing.T) {
	boom := errors.New("download failed")
	client := &fakeSearchClient{
		imageBytes:    tinySearchPNG(t),
		imageErrByURL: map[string]error{"https://cdn/a.jpg": boom, "https://cdn/b.jpg": boom},
	}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	deps := &Deps{Media: media}
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)
	sc := &searchCmds{deps: deps, client: client}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: userJID, Command: "safebooru"}}

	_, _, handled, err := sc.sendBatchAsCarousel(context.Background(), cc, "Safebooru", "miku", []search.Result{
		{URL: "https://cdn/a.jpg"}, {URL: "https://cdn/b.jpg"},
	}, 0, 0, false, "next", nil)
	if handled || err == nil {
		t.Fatalf("handled/err = %v/%v, want false + cause", handled, err)
	}
	if len(sent) != 0 {
		t.Fatalf("interactive sends = %d, want none", len(sent))
	}
}

func TestSearchCarouselSingleResultReturnsFallback(t *testing.T) {
	results := []search.Result{{URL: "https://cdn/only.jpg", Source: "https://src/only"}}
	client := &fakeSearchClient{imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	deps := &Deps{Media: media}
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)
	sc := &searchCmds{deps: deps, client: client}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: userJID, Command: "safebooru"}}

	cards, consumed, handled, err := sc.sendBatchAsCarousel(context.Background(), cc, "Safebooru", "miku", results, 0, 0, false, "next", nil)
	if handled || err != nil {
		t.Fatalf("handled/err = %v/%v, want false/nil", handled, err)
	}
	if cards != 0 || consumed != 1 {
		t.Fatalf("cards/consumed = %d/%d, want 0/1", cards, consumed)
	}
	if len(sent) != 0 {
		t.Fatalf("interactive sends = %d, want none for a one-card carousel", len(sent))
	}
}

func TestSearchCarouselOneUsableCandidateReturnsFallback(t *testing.T) {
	boom := errors.New("download failed")
	results := []search.Result{
		{URL: "https://cdn/a.jpg", Source: "https://src/a"},
		{URL: "https://cdn/b.jpg", Source: "https://src/b"},
	}
	client := &fakeSearchClient{
		imageBytes:    tinySearchPNG(t),
		imageErrByURL: map[string]error{results[0].URL: boom},
	}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	deps := &Deps{Media: media}
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)
	sc := &searchCmds{deps: deps, client: client}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: userJID, Command: "safebooru"}}

	cards, consumed, handled, err := sc.sendBatchAsCarousel(context.Background(), cc, "Safebooru", "miku", results, 0, 0, false, "next", nil)
	if handled {
		t.Fatal("one usable candidate must not be sent as a one-card carousel")
	}
	if cards != 0 || consumed != len(results) {
		t.Fatalf("cards/consumed = %d/%d, want 0/%d", cards, consumed, len(results))
	}
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the first preparation failure", err)
	}
	if len(sent) != 0 {
		t.Fatalf("interactive sends = %d, want none", len(sent))
	}
}

func TestSearchCarouselSmallBatchFallsBackToSequential(t *testing.T) {
	cases := []struct {
		name      string
		results   []search.Result
		failFirst bool
		wantImage int
	}{
		{name: "single result", results: pagerResults(1), wantImage: 1},
		{name: "one usable candidate", results: pagerResults(2), failFirst: true, wantImage: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
			client := &fakeSearchClient{results: tc.results, imageBytes: tinySearchPNG(t)}
			if tc.failFirst {
				client.imageErrByURL = map[string]error{tc.results[0].URL: errors.New("download failed")}
			}
			media := &carouselMedia{fakeMedia: &fakeMedia{}}
			reg, deps := newSearchHarness(t, client, media)
			var sent []*waE2E.Message
			withPagerSender(deps, &sent, nil)

			if _, err := runSearch(t, reg, media, "safebooru", "miku", pagerOpts); err != nil {
				t.Fatalf("safebooru: %v", err)
			}
			if len(sent) != 0 {
				t.Fatalf("interactive sends = %d, want no one-card carousel", len(sent))
			}
			if len(media.images) != tc.wantImage {
				t.Fatalf("sequential images = %d, want %d", len(media.images), tc.wantImage)
			}
		})
	}
}

// TestSearchCarouselPrefetchKeepsIndexOrder proves concurrent prefetch does not
// reorder cards: failed candidates at indexes 1 and 3 are skipped and the three
// survivors keep their original Result numbers.
func TestSearchCarouselPrefetchKeepsIndexOrder(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	boom := errors.New("download failed")
	results := []search.Result{
		{URL: "https://cdn/0.jpg"}, {URL: "https://cdn/1.jpg"}, {URL: "https://cdn/2.jpg"},
		{URL: "https://cdn/3.jpg"}, {URL: "https://cdn/4.jpg"},
	}
	client := &fakeSearchClient{
		results:    results,
		imageBytes: tinySearchPNG(t),
		imageErrByURL: map[string]error{
			"https://cdn/1.jpg": boom,
			"https://cdn/3.jpg": boom,
		},
	}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "safebooru", "miku --geser 5", pagerOpts); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	cards := carouselCards(t, sent[0])
	if len(cards) != 3 {
		t.Fatalf("cards = %d, want 3 (two candidates skipped)", len(cards))
	}
	for i, want := range []string{"Hasil 1", "Hasil 3", "Hasil 5"} {
		if got := cards[i].GetBody().GetText(); got != want {
			t.Fatalf("card %d body = %q, want %q", i, got, want)
		}
	}
	if client.imageCalls != len(results) {
		t.Fatalf("image fetches = %d, want one per candidate (%d)", client.imageCalls, len(results))
	}
}

// TestSendImageBatchAlbumFallbackReusesPrefetch proves the pre-send album
// failure path reuses the prefetched stills: the sequential fallback must not
// download any candidate a second time.
func TestSendImageBatchAlbumFallbackReusesPrefetch(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "album")
	client := &fakeSearchClient{results: pagerResults(3), imageBytes: tinySearchPNG(t)}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}, err: errors.New("album ditolak")}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "safebooru", "miku --album --geser 3", pagerOpts); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if media.calls != 1 {
		t.Fatalf("album calls = %d, want 1", media.calls)
	}
	if len(media.images) != 3 {
		t.Fatalf("sequential images = %d, want 3", len(media.images))
	}
	if client.imageCalls != 3 {
		t.Fatalf("image fetches = %d, want 3 (album sources re-downloaded?)", client.imageCalls)
	}
}

func TestSearchCarouselPinPagination(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	urls := make([]string, 8)
	for i := range urls {
		urls[i] = "https://i.pinimg.com/x.jpg"
	}
	client := &fakeSearchClient{pinterest: urls, imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "pin", "kucing --geser 2 --page 2", pagerOpts); err != nil {
		t.Fatalf("pin: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel only", len(sent))
	}
	cards := carouselCards(t, sent[0])
	if got := cards[0].GetBody().GetText(); got != "Hasil 3" {
		t.Fatalf("card 0 body = %q, want the page offset", got)
	}
	if got := carouselNextIDOf(t, cards); got != ".pin kucing --geser 2 --page 3" {
		t.Fatalf("Next id = %q", got)
	}
}

func TestSearchCarouselDanbooruNextKeepsNSFWFlags(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	owner := func(_ *ingest.Envelope, cc *dispatch.CommandContext) { cc.IsOwner = true }
	if _, err := runSearch(t, reg, media, "danbooru", "miku --nsfw --confirm", pagerOpts, owner); err != nil {
		t.Fatalf("danbooru: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel only", len(sent))
	}
	if got := carouselNextIDOf(t, carouselCards(t, sent[0])); !strings.Contains(got, "--nsfw --confirm") {
		t.Fatalf("Next id = %q, want the NSFW flags preserved", got)
	}
}

func TestSearchCarouselPixivNSFWNextKeepsConfirm(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	client := &fakeSearchClient{pixivResults: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runConfirmedSearch(t, reg, media, "pixiv_nsfw", "miku --confirm", pagerOpts); err != nil {
		t.Fatalf("pixiv_nsfw: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel only", len(sent))
	}
	got := carouselNextIDOf(t, carouselCards(t, sent[0]))
	if !strings.Contains(got, "--confirm") || strings.Contains(got, "--nsfw") {
		t.Fatalf("Next id = %q, want only --confirm", got)
	}
}

func TestSearchCarouselWaifuNextKeepsNSFWFlags(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "waifu", "waifu --nsfw --confirm", pagerOpts); err != nil {
		t.Fatalf("waifu: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel only", len(sent))
	}
	if got := carouselNextIDOf(t, carouselCards(t, sent[0])); !strings.Contains(got, "--nsfw --confirm") {
		t.Fatalf("Next id = %q, want the NSFW flags preserved", got)
	}
}

func TestSearchCarouselNekoSendsCarousel(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "neko", "", pagerOpts); err != nil {
		t.Fatalf("neko: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want the carousel only", len(sent))
	}
	if got := carouselNextIDOf(t, carouselCards(t, sent[0])); got != ".neko --geser 5 --page 2" {
		t.Fatalf("Next id = %q", got)
	}
}

// TestSearchCarouselNSFWWithoutConfirmBuildsNothing pins the gate order: an
// unconfirmed NSFW request is refused before any card is prepared.
func TestSearchCarouselNSFWWithoutConfirmBuildsNothing(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	owner := func(_ *ingest.Envelope, cc *dispatch.CommandContext) { cc.IsOwner = true }
	_, err := runSearch(t, reg, media, "danbooru", "miku --nsfw", pagerOpts, owner)
	var ue *dispatch.UsageError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %v, want UsageError", err)
	}
	if len(sent) != 0 || media.leaves != 0 {
		t.Fatalf("unconfirmed NSFW sent carousel: sends=%d leaves=%d", len(sent), media.leaves)
	}
}

func TestSearchCarouselAlbumFlagOnPinKeepsAlbumAndPager(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	urls := make([]string, 8)
	for i := range urls {
		urls[i] = "https://i.pinimg.com/x.jpg"
	}
	client := &fakeSearchClient{pinterest: urls, imageBytes: tinySearchPNG(t)}
	media := &recordingGalleryAlbum{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "pin", "kucing --geser 2 --page 2 --album", pagerOpts); err != nil {
		t.Fatalf("pin: %v", err)
	}
	if media.calls != 1 || len(media.specs) != 2 {
		t.Fatalf("album calls/sources = %d/%d, want 1/2", media.calls, len(media.specs))
	}
	if len(sent) != 1 || sent[0].GetInteractiveMessage().GetCarouselMessage() != nil {
		t.Fatalf("interactive sends = %d, want the pager only", len(sent))
	}
	if got := pagerButtons(t, sent[0])["Lagi"]; got != ".pin kucing --geser 2 --page 3" {
		t.Fatalf("Lagi id = %q", got)
	}
}

func batchStyleManager(t *testing.T, mode string) *config.Manager {
	t.Helper()
	return config.NewManager(filepath.Join(t.TempDir(), "config.json"), &config.FileConfig{
		Cfg: config.RuntimeCfg{BatchStyle: mode},
	})
}

// TestSearchBatchStyleSavedChoiceOverridesEnv pins the precedence on the search
// path: a saved choice beats the legacy env in both directions.
func TestSearchBatchStyleSavedChoiceOverridesEnv(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "album")
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	deps.Config = batchStyleManager(t, "carousel")
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "safebooru", "miku", pagerOpts); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if media.leaves != 5 || len(sent) != 1 || sent[0].GetInteractiveMessage().GetCarouselMessage() == nil {
		t.Fatalf("saved carousel lost: leaves=%d sends=%d", media.leaves, len(sent))
	}
}

func TestSearchBatchStyleSavedAlbumOverridesEnvCarousel(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	deps.Config = batchStyleManager(t, "album")
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "safebooru", "miku", pagerOpts); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if media.leaves != 0 || len(media.images) != 5 {
		t.Fatalf("saved album lost: leaves=%d images=%d", media.leaves, len(media.images))
	}
	if len(sent) != 1 || sent[0].GetInteractiveMessage().GetCarouselMessage() != nil {
		t.Fatalf("interactive sends = %d, want the pager only", len(sent))
	}
}

func TestSearchBatchStyleAlbumFlagBeatsSavedCarousel(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "")
	client := &fakeSearchClient{results: pagerResults(5), imageBytes: tinySearchPNG(t)}
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	reg, deps := newSearchHarness(t, client, media)
	deps.Config = batchStyleManager(t, "carousel")
	var sent []*waE2E.Message
	withPagerSender(deps, &sent, nil)

	if _, err := runSearch(t, reg, media, "safebooru", "miku --album", pagerOpts); err != nil {
		t.Fatalf("safebooru: %v", err)
	}
	if media.leaves != 0 || len(media.images) != 5 {
		t.Fatalf("--album did not override saved carousel: leaves=%d images=%d", media.leaves, len(media.images))
	}
}

func TestGalleryBatchStyleSavedAlbumSkipsCarousel(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "carousel")
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir(), Config: batchStyleManager(t, "album")}
	var sent []*waE2E.Message
	withPagerSender(d, &sent, nil)

	if err := d.sendGalleryDownload(context.Background(), &galleryAlbumExec{names: []string{"a.png", "b.png"}}, galleryAlbumChat, "", "https://example.com/p", t.TempDir(), download.GalleryDLOptions{}); err != nil {
		t.Fatalf("sendGalleryDownload: %v", err)
	}
	if len(sent) != 0 || len(media.images) != 2 {
		t.Fatalf("saved album lost: sends=%d images=%d", len(sent), len(media.images))
	}
}

func TestGalleryBatchStyleSavedCarouselOverridesEnvAlbum(t *testing.T) {
	t.Setenv("RHINZERO_BATCH_STYLE", "album")
	media := &carouselMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir(), Config: batchStyleManager(t, "carousel")}
	var sent []*waE2E.Message
	withPagerSender(d, &sent, nil)

	if err := d.sendGalleryDownload(context.Background(), &galleryAlbumExec{names: []string{"a.png", "b.png"}}, galleryAlbumChat, "", "https://example.com/p", t.TempDir(), download.GalleryDLOptions{}); err != nil {
		t.Fatalf("sendGalleryDownload: %v", err)
	}
	if len(sent) != 1 || len(media.images) != 0 {
		t.Fatalf("saved carousel lost: sends=%d images=%d", len(sent), len(media.images))
	}
}
