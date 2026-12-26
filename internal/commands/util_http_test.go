// util_http_test.go — offline tests for the utility HTTP/provider correctness
// fixes: the default fetch seams' SSRF/bound behavior, the byte-level media
// validation, the upload filename/ext derivation, and the v1 alias contract.
// No network: the SSRF cases use literal private addresses so the resolver is
// never consulted.
package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// ── registration / alias contract (v1 source) ──────────────────────────────

// TestUtilRouteAliasesMatchV1 pins the alias repair: v1 has no `.mix`, `.tts`
// belongs to the separate voice family (so .gtts keeps no tts alias), and
// .tourl carries the upload/cdn aliases from tools.js:305.
func TestUtilRouteAliasesMatchV1(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := registerUtilCommands(reg, &Deps{}); err != nil {
		t.Fatalf("register: %v", err)
	}
	router := reg.Freeze()
	for _, want := range []string{"gtts", "emojimix", "tourl", "catbox", "tmpfile", "ssweb", "lyrics", "getviewonce", "upload", "cdn", "tmpfiles", "rvo", "rvome"} {
		if _, ok := router.Lookup(want); !ok {
			t.Errorf("alias/command %q not registered", want)
		}
	}
	for _, banned := range []string{"tts", "mix", "ss"} {
		if _, ok := router.Lookup(banned); ok {
			t.Errorf("%q must NOT be registered (v1: voice family / absent)", banned)
		}
	}
}

// ── SSRF guard on the default GET seam ─────────────────────────────────────

func TestHTTPGetBoundedBlocksPrivateTargets(t *testing.T) {
	cases := []string{
		"http://127.0.0.1:8080/x",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/",
		"http://localhost/x",
		"file:///etc/passwd",
	}
	for _, u := range cases {
		if _, err := httpGetBounded(context.Background(), u, 1<<20, nil); err == nil {
			t.Errorf("httpGetBounded(%q) = nil error, want blocked", u)
		}
	}
}

// ── byte-level media validation ────────────────────────────────────────────

func TestIsAudioBytes(t *testing.T) {
	good := [][]byte{
		[]byte("ID3\x03\x00\x00\x00\x00"),      // MP3 with ID3 tag
		{0xFF, 0xFB, 0x90, 0x00},               // raw MPEG frame sync
		[]byte("OggS\x00\x02\x00\x00"),         // Ogg
		[]byte("RIFF\x00\x00\x00\x00WAVEfmt "), // WAV
	}
	for _, g := range good {
		if !isAudioBytes(g) {
			t.Errorf("isAudioBytes(%q) = false, want true", g)
		}
	}
	bad := [][]byte{nil, []byte("<html>error</html>"), []byte(`{"error":true}`), []byte("\x89PNG\r\n\x1a\n")}
	for _, b := range bad {
		if isAudioBytes(b) {
			t.Errorf("isAudioBytes(%q) = true, want false", b)
		}
	}
}

// ── upload extension + filename derivation ──────────────────────────────────
// Removed with the legacy multipart uploader: RhinAPI tools.tourl receives raw
// bytes and derives the stored filename itself.

// ── multipart body cap + cross-host 307/308 refusal ─────────────────────────

// TestSanitizeFetchErrorHidesKey: a *url.Error echoes the full URL (query key);
// the sanitizer must return the cause only, keeping errors.Is(sentinel).
func TestSanitizeFetchErrorHidesKey(t *testing.T) {
	wrapped := &url.Error{Op: "Post", URL: "http://provider.example/api/upload?key=SECRET", Err: tools.ErrPrivateAddress}
	got := tools.SanitizeURLError(wrapped)
	if strings.Contains(got.Error(), "SECRET") || strings.Contains(got.Error(), "?key=") {
		t.Fatalf("sanitized error leaked the URL/key: %q", got.Error())
	}
	if !errors.Is(got, tools.ErrPrivateAddress) {
		t.Fatalf("errors.Is lost the cause: %v", got)
	}
}

// ── v1 provider-contract proofs (handler level, offline seams) ─────────────

// TestEmojiMixUsesTopLevelResultURLAsSticker: v1 maker.js:881/886 requests
// png_transparent and reads results[].url, then renders a STICKER (never
// SendVideo). A media_formats-only body must be treated as "emoji ga support".
func TestEmojiMixReadsResultURLNotMediaFormats(t *testing.T) {
	u, media, msgr := newTestUtilDeps(t)
	u.deps.Env = &config.Env{TenorAPIKey: "k"}
	var gotURL string
	u.ud.fetchGet = func(_ context.Context, url string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		switch {
		case strings.Contains(url, "tenor.googleapis.com"):
			if !strings.Contains(url, "media_filter=png_transparent") {
				t.Errorf("tenor request missing png_transparent: %q", url)
			}
			return []byte(`{"results":[{"url":"https://media.tenor.com/x.png"}]}`), nil
		default:
			gotURL = url
			return tinyPNG(t), nil
		}
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "emojimix", RawArgs: "a+b"}, Reply: msgr}
	if err := u.emojiMixCmd()(context.Background(), cc); err != nil {
		t.Fatalf("emojimix: %v", err)
	}
	if gotURL != "https://media.tenor.com/x.png" {
		t.Fatalf("fetched %q, want the results[].url", gotURL)
	}
	if len(media.stickers) != 1 {
		t.Fatalf("stickers=%d videos=%d, want 1 sticker / 0 video", len(media.stickers), len(media.videos))
	}
	if len(media.videos) != 0 {
		t.Fatal("emojimix must not send video (v1 renders a sticker)")
	}
}

// TestEmojiMixMediaFormatsOnlyIsUnsupported: the old media_formats shape must
// not be accepted as a result (v1 has no such field).
func TestEmojiMixMediaFormatsOnlyIsUnsupported(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.deps.Env = &config.Env{TenorAPIKey: "k"}
	u.ud.fetchGet = func(_ context.Context, url string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		return []byte(`{"results":[{"media_formats":{"png_transparent":{"url":"https://x/y.png"}}}]}`), nil
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "emojimix", RawArgs: "a+b"}, Reply: msgr}
	err := u.emojiMixCmd()(context.Background(), cc)
	if !isUsageErr(err, "kombinasi emoji") {
		t.Fatalf("media_formats-only body err = %v, want usage 'kombinasi emoji'", err)
	}
}

// TestGttsSendsVoiceNoteFalse: v1 tts.js:138 sends a normal audio file
// (mimetype audio/mpeg), not a PTT/voice note.
func TestGttsSendsNormalAudioNotPtt(t *testing.T) {
	u, media, msgr := newTestUtilDeps(t)
	u.ud.fetchGetUA = func(context.Context, string, string, int64) ([]byte, error) {
		return gttsMP3Fixture(), nil
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "gtts", RawArgs: "id|halo"}, Reply: msgr}
	if err := u.ttsCmd()(context.Background(), cc); err != nil {
		t.Fatalf("gtts: %v", err)
	}
	if len(media.audios) != 1 || media.ptts != 0 {
		t.Fatalf("audios=%d ptts=%d, want 1 audio / 0 ptt", len(media.audios), media.ptts)
	}
}

// TestTourlUsesRhinAPI: one raw POST goes to RhinAPI tools.tourl.
func TestTourlUsesRhinAPI(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	var gotPath, gotQuery string
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		return rhinAPIJSONResponse(r, http.StatusOK,
			`{"data":{"url":"https://93.184.216.34/f/x.png","filename":"x.png","size":3},"meta":{"request_id":"req","provider":"tmpfiles"}}`), nil
	}))
	env := ingest.Envelope{ChatJID: "c", Command: "tourl", Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}}
	cc := &dispatch.CommandContext{Envelope: env, Reply: msgr}
	if err := u.uploadCmd("tourl")(context.Background(), cc); err != nil {
		t.Fatalf("tourl: %v", err)
	}
	if gotPath != "/v1/tools/tourl" || gotQuery != "" {
		t.Fatalf("upload request path=%q query=%q, want /v1/tools/tourl without key query", gotPath, gotQuery)
	}
	if len(msgr.sent) != 1 || len(msgr.replies) != 0 {
		t.Fatal("expected one native upload result")
	}
	assertResultCTA(t, msgr.sent[0], "Buka Media", "https://93.184.216.34/f/x.png")
	out := nativeBody(t, msgr.sent[0])
	if strings.Contains(strings.ToLower(out), "tmpfiles") || strings.Contains(strings.ToLower(out), "provider") {
		t.Fatalf("reply = %q, want URL without provider attribution", out)
	}
}

// TestLyricsParsesStatusDataEnvelope: the .lyrics command now reads the
// canonical RhinAPI GET /v1/search/lyrics envelope through the injected client.
func TestLyricsParsesStatusDataEnvelope(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.ud.fetchGet = func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
		t.Error("a direct lyrics fetch must not be called")
		return nil, errors.New("direct fetch")
	}
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v1/search/lyrics" || r.URL.Query().Get("q") != "Lagu Artis" {
			t.Errorf("lyrics request = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"title":"Lagu","artist":"Artis","text":"la la","fields":{"track_length":125}},"meta":{"request_id":"req-lyrics"}}`), nil
	}))
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "lyrics", RawArgs: "Lagu Artis"}, Reply: msgr}
	if err := u.lyricsCmd()(context.Background(), cc); err != nil {
		t.Fatalf("lyrics: %v", err)
	}
	out := msgr.replies[len(msgr.replies)-1]
	if !strings.Contains(out, "Lagu") || !strings.Contains(out, "2:05") || !strings.Contains(out, "la la") {
		t.Fatalf("lyrics output = %q", out)
	}
}

// TestLyricsFlatBodyRejected: a flat body (old wrong shape) must not render and
// must preserve the client's bad-envelope error instead of becoming NotFound.
func TestLyricsFlatBodyRejected(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusOK, `{"status":true,"track_name":"Lagu","lyrics":"la la"}`), nil
	}))
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "lyrics", RawArgs: "x"}, Reply: msgr}
	err := u.lyricsCmd()(context.Background(), cc)
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "invalid_response" {
		t.Fatalf("flat lyrics body err = %v, want preserved invalid_response *rhinapi.Error", err)
	}
	var ue *dispatch.UsageError
	if errors.As(err, &ue) {
		t.Fatalf("flat lyrics body masked as UsageError: %v", err)
	}
	if len(msgr.replies) != 0 {
		t.Fatalf("flat lyrics body rendered replies: %v", msgr.replies)
	}
}

// isUsageErr reports whether err is a *dispatch.UsageError whose Message
// contains want.
func isUsageErr(err error, want string) bool {
	var ue *dispatch.UsageError
	return errors.As(err, &ue) && strings.Contains(ue.Message, want)
}

// tinyPNG encodes a real 8x8 PNG so DecodeBounded/ConvertToSticker accept it.
func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// TestEmojiMixRejectsJSONImage: a provider returning JSON/HTML instead of an
// image must be rejected (no JSON handed to the sticker encoder).
func TestEmojiMixRejectsJSONImage(t *testing.T) {
	u, media, msgr := newTestUtilDeps(t)
	u.deps.Env = &config.Env{TenorAPIKey: "k"}
	u.ud.fetchGet = func(_ context.Context, url string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		if strings.Contains(url, "tenor.googleapis.com") {
			return []byte(`{"results":[{"url":"https://media.tenor.com/x.png"}]}`), nil
		}
		return []byte(`{"error":"not an image"}`), nil // the media URL lies
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "emojimix", RawArgs: "a+b"}, Reply: msgr}
	if err := u.emojiMixCmd()(context.Background(), cc); err == nil {
		t.Fatal("JSON body must not be accepted as an image")
	}
	if len(media.stickers) != 0 {
		t.Fatalf("no sticker should be sent, got %d", len(media.stickers))
	}
}

// TestGttsRejectsNonAudio: a provider error page (HTML/JSON) must never be
// sent as audio.
func TestGttsRejectsNonAudio(t *testing.T) {
	u, media, msgr := newTestUtilDeps(t)
	u.ud.fetchGetUA = func(context.Context, string, string, int64) ([]byte, error) {
		return []byte("<html>rate limited</html>"), nil
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "gtts", RawArgs: "id|halo"}, Reply: msgr}
	if err := u.ttsCmd()(context.Background(), cc); err == nil {
		t.Fatal("non-audio body must not be sent as audio")
	}
	if len(media.audios) != 0 {
		t.Fatalf("no audio should be sent, got %d", len(media.audios))
	}
}

// TestGttsChunkBoundaryExcludesJoiningSpace pins v1 gtts.js:199: the check is
// currentPart.length + part.length < 200, without the inserted space.
func TestGttsMP3PayloadAcceptsFixture(t *testing.T) {
	body := gttsMP3Fixture()
	payload, family, ok := gttsMP3Payload(body)
	if !ok || family != "mp3" || !bytes.Equal(payload, gttsMPEGFrame()) {
		t.Fatalf("fixture=%x payload=%x family=%q ok=%v", body, payload, family, ok)
	}
}

func TestGttsChunkBoundaryExcludesJoiningSpace(t *testing.T) {
	joined := gttsChunks(strings.Repeat("a", 150)+" "+strings.Repeat("b", 49), gttsMaxChars)
	if len(joined) != 1 || ai.UTF16Len(joined[0]) != 200 {
		t.Fatalf("sum 199 joined chunks=%d lengths=%v, want 1 chunk of 200 units", len(joined), chunkLengths(joined))
	}
	split := gttsChunks(strings.Repeat("a", 150)+" "+strings.Repeat("b", 50), gttsMaxChars)
	if len(split) != 2 || ai.UTF16Len(split[0]) != 150 || ai.UTF16Len(split[1]) != 50 {
		t.Fatalf("sum 200 chunks=%d lengths=%v, want 150/50", len(split), chunkLengths(split))
	}
}

// TestGttsHardSplitAstralEmoji keeps surrogate pairs intact and every hard
// split piece strictly below 200 UTF-16 units.
func TestGttsHardSplitAstralEmoji(t *testing.T) {
	text := strings.Repeat("😀", 210)
	chunks := gttsChunks(text, gttsMaxChars)
	if len(chunks) < 3 {
		t.Fatalf("chunks=%d, want >=3", len(chunks))
	}
	total := 0
	for i, c := range chunks {
		if ai.UTF16Len(c) >= gttsMaxChars {
			t.Fatalf("chunk %d has %d units, want <200", i, ai.UTF16Len(c))
		}
		emoji := strings.Count(c, "😀")
		if emoji*2 != ai.UTF16Len(c) {
			t.Fatalf("chunk %d split a surrogate pair: emoji=%d units=%d", i, emoji, ai.UTF16Len(c))
		}
		total += emoji
	}
	if total != 210 {
		t.Fatalf("emoji total=%d, want 210", total)
	}
}

func chunkLengths(chunks []string) []int {
	out := make([]int, len(chunks))
	for i, c := range chunks {
		out[i] = ai.UTF16Len(c)
	}
	return out
}

func TestGttsRotatesUserAgentPerChunk(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	var uas []string
	u.ud.fetchGetUA = func(_ context.Context, _, ua string, _ int64) ([]byte, error) {
		uas = append(uas, ua)
		return gttsMP3Fixture(), nil
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "gtts", RawArgs: "id|" + strings.Repeat("kata ", 50)}, Reply: msgr}
	if err := u.ttsCmd()(context.Background(), cc); err != nil {
		t.Fatalf("gtts: %v", err)
	}
	if len(uas) != 2 || uas[0] == "" || uas[0] == uas[1] {
		t.Fatalf("user agents=%q, want two distinct non-empty values", uas)
	}
}

func TestGttsInputCapBeforeAnyRequest(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	hits := 0
	u.ud.fetchGetUA = func(context.Context, string, string, int64) ([]byte, error) {
		hits++
		return gttsMP3Fixture(), nil
	}
	text := strings.Repeat("a", gttsMaxInputUnits+1)
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "gtts", RawArgs: "id|" + text}, Reply: msgr}
	if !isUsageErr(u.ttsCmd()(context.Background(), cc), "kepanjangan") {
		t.Fatal("over-cap text must be a UsageError")
	}
	if hits != 0 {
		t.Fatalf("provider calls=%d, want 0", hits)
	}
}

func TestGttsStripsValidID3TagFromLaterChunk(t *testing.T) {
	u, media, msgr := newTestUtilDeps(t)
	calls := 0
	u.ud.fetchGetUA = func(context.Context, string, string, int64) ([]byte, error) {
		calls++
		if calls == 1 {
			return gttsMPEGFrame(), nil
		}
		return gttsMP3Fixture(), nil
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "gtts", RawArgs: "id|" + strings.Repeat("kata ", 50)}, Reply: msgr}
	if err := u.ttsCmd()(context.Background(), cc); err != nil {
		t.Fatalf("gtts: %v", err)
	}
	if len(media.audios) != 1 {
		t.Fatalf("audios=%d, want 1", len(media.audios))
	}
	if bytes.Contains(media.audios[0], []byte("ID3")) || len(media.audios[0]) != 2*len(gttsMPEGFrame()) {
		t.Fatalf("audio=%q, want concatenated MP3 frames without ID3", media.audios[0])
	}
}

func TestGttsRejectsInvalidID3AndMixedFamily(t *testing.T) {
	for _, tc := range []struct {
		name  string
		parts [][]byte
	}{
		{"invalid-id3-size", [][]byte{append([]byte("ID3\x03\x00\x00\x00\x00\x00\x64"), gttsMPEGFrame()...)}},
		{"mixed-family", [][]byte{gttsMP3Fixture(), []byte("OggS\x00\x02\x00\x00")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, media, msgr := newTestUtilDeps(t)
			call := 0
			u.ud.fetchGetUA = func(context.Context, string, string, int64) ([]byte, error) {
				body := tc.parts[0]
				if call < len(tc.parts) {
					body = tc.parts[call]
				}
				call++
				return body, nil
			}
			cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "gtts", RawArgs: "id|" + strings.Repeat("kata ", 50)}, Reply: msgr}
			if err := u.ttsCmd()(context.Background(), cc); err == nil {
				t.Fatal("invalid audio must fail")
			}
			if len(media.audios) != 0 {
				t.Fatalf("no audio should be sent, got %d", len(media.audios))
			}
		})
	}
}

func TestGttsCanceledContextNotMasked(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.ud.fetchGetUA = func(ctx context.Context, _ string, _ string, _ int64) ([]byte, error) {
		return nil, fmt.Errorf("fetch: %w", ctx.Err())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "gtts", RawArgs: "id|halo"}, Reply: msgr}
	if err := u.ttsCmd()(ctx, cc); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want errors.Is context.Canceled", err)
	}
}

// recMedia records the target chat of every media send (embedded fakeMedia
// keeps the byte sinks) so a relay target can be asserted.
type recMedia struct {
	fakeMedia
	lastChat string
}

func (r *recMedia) SendImage(_ context.Context, chatJID, _, _ string, img []byte) error {
	r.lastChat = chatJID
	r.images = append(r.images, img)
	return nil
}

// TestViewOnceSendsOnlyToInvokingChat: v1 rvo relays into the invoking chat
// only; a quote from another chat must not be replayed to that other chat.
func TestViewOnceSendsOnlyToInvokingChat(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	rec := &recMedia{}
	u.deps.Media = rec
	inner := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/png")}}
	quoted := &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: inner}}
	const invoking = "1111@g.us"
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{
		ChatJID: invoking, MessageID: "m", Command: "rvo",
		Quoted: &ingest.QuotedMessage{StanzaID: "q", Participant: "9999@s.whatsapp.net", Media: ingest.MediaInfo{Kind: ingest.MediaImage}, RawQuoted: quoted},
	}, Reply: msgr}
	if err := u.viewOnceCmd()(context.Background(), cc); err != nil {
		t.Fatalf("rvo: %v", err)
	}
	if len(rec.images) != 1 {
		t.Fatalf("rvo images = %d, want 1", len(rec.images))
	}
	if rec.lastChat != invoking {
		t.Fatalf("rvo sent to %q, want the invoking chat %q", rec.lastChat, invoking)
	}
}

// ── dial-time IP pin (delegated to tools.NewPublicHTTPClient) ──────────────

// ── context propagation ─────────────────────────────────────────────────────

// TestHTTPGetBoundedHonorsCanceledContext: a canceled ctx short-circuits before
// any request is built (no network).
func TestHTTPGetBoundedHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := httpGetBounded(ctx, "http://93.184.216.34/x", 1<<20, nil); err == nil {
		t.Fatal("canceled ctx must fail fast")
	}
}

// TestHTTPGetBoundedPropagatesContextCause: a canceled ctx must surface the
// context cause (errors.Is), not a generic string. SafeFetch wraps ctx.Err()
// with %w; this seam must not replace it.
func TestHTTPGetBoundedPropagatesContextCause(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := httpGetBounded(ctx, "http://93.184.216.34/x", 1<<20, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want errors.Is context.Canceled", err)
	}
}

// TestLyricsCanceledContextNotMaskedAsNotFound: a canceled fetch is a real
// cancellation, not a "no lyrics found" usage miss; the ctx cause must survive.
func TestLyricsCanceledContextNotMaskedAsNotFound(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, r.Context().Err()
	}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "lyrics", RawArgs: "x"}, Reply: msgr}
	err := u.lyricsCmd()(ctx, cc)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want errors.Is context.Canceled (not a usage miss)", err)
	}
	var ue *dispatch.UsageError
	if errors.As(err, &ue) {
		t.Fatalf("canceled lyrics masked as UsageError: %v", err)
	}
	if len(msgr.replies) != 0 {
		t.Fatalf("canceled lyrics rendered replies: %v", msgr.replies)
	}
}

// TestUploadProviderErrorWrapped: a RhinAPI transport failure from the POST is
// returned wrapped (%w) so the dispatcher keeps the typed cause/OutcomeUnknown.
func TestUploadProviderErrorWrapped(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	boom := errors.New("dial refused")
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, boom
	}))
	env := ingest.Envelope{ChatJID: "c", Command: "catbox", Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}}
	cc := &dispatch.CommandContext{Envelope: env, Reply: msgr}
	err := u.uploadCmd("catbox")(context.Background(), cc)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want errors.Is the provider cause", err)
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || !apiErr.OutcomeUnknown {
		t.Fatalf("err = %v, want preserved *rhinapi.Error with OutcomeUnknown", err)
	}
}
