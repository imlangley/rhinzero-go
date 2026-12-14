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

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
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

// TestHTTPPostFormBlocksPrivateTarget: the provider key rides the query string,
// so an arbitrary/private host must be refused before any request is built.
func TestHTTPPostFormBlocksPrivateTarget(t *testing.T) {
	form := &formBody{Fields: []formField{{Name: "file", FileName: "f.bin", Data: []byte("x")}}}
	if _, err := httpPostForm(context.Background(), "http://127.0.0.1:9/upload?key=SECRET", form); err == nil {
		t.Fatal("httpPostForm to loopback must be blocked")
	}
	if _, err := httpPostForm(context.Background(), "http://10.1.2.3/upload?key=SECRET", form); err == nil {
		t.Fatal("httpPostForm to RFC1918 must be blocked")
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
func TestUploadExtUsesActualBytes(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 32)...)
	if ext, mime := uploadExt(png); ext != "png" || mime != "image/png" {
		t.Errorf("uploadExt(png) = (%q,%q)", ext, mime)
	}
	// A claimed MIME the bytes do not support must not produce a real ext.
	if ext, _ := uploadExt([]byte("<html>")); ext != "" {
		t.Errorf("uploadExt(html) ext = %q, want empty (falls back to bin)", ext)
	}
}

func TestBoundedUploadNameCaps(t *testing.T) {
	if got := boundedUploadName("file", "png"); got != "file.png" {
		t.Errorf("boundedUploadName = %q", got)
	}
	long := strings.Repeat("A", 500)
	if got := boundedUploadName(long, "mp4"); len(got) > 64 {
		t.Errorf("boundedUploadName len = %d, want <= 64", len(got))
	}
	if got := boundedUploadName("", "bin"); got != "file.bin" {
		t.Errorf("empty hint = %q, want file.bin", got)
	}
}

// TestUploadFilenamesMatchV1: catbox/tmpfiles send "<unix-ms>.<ext>"; the
// Termai CDN sends "file.<ext>" (v1 uploaders).
func TestUploadFilenamesMatchV1(t *testing.T) {
	check := func(provider, wantPrefix string, exact bool) {
		u, _, msgr := newTestUtilDeps(t)
		var seen string
		u.ud.fetchPostForm = func(_ context.Context, _ string, f *formBody) ([]byte, error) {
			for _, fld := range f.Fields {
				if fld.FileName != "" {
					seen = fld.FileName
				}
			}
			switch provider {
			case "catbox":
				return []byte("https://catbox.moe/x.png"), nil
			case "tmpfiles":
				return []byte(`{"data":{"url":"https://tmpfiles.org/1/x.png"}}`), nil
			default:
				return []byte(`{"path":"https://c.termai.cc/f/x.png"}`), nil
			}
		}
		if provider == "termaicdn" {
			u.deps.Env = &config.Env{TermauCDNKey: "k"}
		}
		env := ingest.Envelope{ChatJID: "c", Command: provider, Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}}
		cc := &dispatch.CommandContext{Envelope: env, Reply: msgr}
		if err := u.uploadCmd(provider)(context.Background(), cc); err != nil {
			t.Fatalf("%s: %v", provider, err)
		}
		if exact {
			if seen != wantPrefix {
				t.Errorf("%s filename = %q, want %q", provider, seen, wantPrefix)
			}
			return
		}
		if !strings.HasSuffix(seen, wantPrefix) {
			t.Errorf("%s filename = %q, want suffix %q", provider, seen, wantPrefix)
		}
	}
	check("termaicdn", "file.png", true)
	check("catbox", ".png", false)
	check("tmpfiles", ".png", false)
}

// ── multipart body cap + cross-host 307/308 refusal ─────────────────────────

// TestHTTPPostFormBodyCap: a body over maxUploadBody is refused before any
// request is built (no request is issued; the private-target check runs first
// only over the loopback literal). Uses a public literal host so the SSRF
// pre-check passes and the body cap is what rejects.
func TestHTTPPostFormBodyCap(t *testing.T) {
	big := &formBody{Fields: []formField{
		{Name: "file", FileName: "f.bin", Data: make([]byte, maxUploadBody+1024)},
	}}
	_, err := httpPostForm(context.Background(), "http://93.184.216.34/upload", big)
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversize body err = %v, want exceeds", err)
	}
	var size *media.SizeError
	if !errors.As(err, &size) || size.Cap != maxUploadBody || size.Size <= uint64(len(big.Fields[0].Data)) {
		t.Fatalf("missing encoded body size: %v", err)
	}
}

// roundTripperFunc adapts a func to http.RoundTripper (test-only).
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestUploadPostNeverFollowsForeignRedirect drives a real POST through the
// upload redirect policy over a fake RoundTripper (no dial, no DNS): the
// provider answers 302 to another public origin. The keyed request must be
// refused before the transport is asked to reach the foreign host, and the
// error must not echo the URL/key.
func TestUploadPostNeverFollowsForeignRedirect(t *testing.T) {
	var hosts []string
	rt := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Host)
		if r.URL.Host == "c.termai.cc" {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"https://evil.example.com/api/upload?key=SECRET"}},
				Body:       http.NoBody,
				Request:    r,
			}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
	})
	c := &http.Client{Transport: rt, CheckRedirect: uploadRedirectPolicy}
	req, _ := http.NewRequest(http.MethodPost, "https://c.termai.cc/api/upload?key=SECRET", strings.NewReader("payload"))
	// Mirror the production composition: httpPostForm wraps the Do error in
	// sanitizeFetchError before returning it.
	_, doErr := c.Do(req)
	if doErr == nil {
		t.Fatal("foreign-origin redirect must fail")
	}
	err := sanitizeFetchError(doErr)
	if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "key=") {
		t.Fatalf("error leaked the key: %q", err.Error())
	}
	for _, h := range hosts {
		if h == "evil.example.com" {
			t.Fatalf("keyed request reached the foreign host; hosts=%v", hosts)
		}
	}
}

// TestSanitizeFetchErrorHidesKey: a *url.Error echoes the full URL (query key);
// the sanitizer must return the cause only, keeping errors.Is(sentinel).
func TestSanitizeFetchErrorHidesKey(t *testing.T) {
	wrapped := &url.Error{Op: "Post", URL: "http://c.termai.cc/api/upload?key=SECRET", Err: tools.ErrPrivateAddress}
	got := sanitizeFetchError(wrapped)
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
	if !isUsageErr(err, "emoji ga support") {
		t.Fatalf("media_formats-only body err = %v, want usage 'emoji ga support'", err)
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

// TestTermaiCDNUsesOwnKeyWithoutXTerm: v1 getTermaiCdnKey reads only
// TERMAI_CDN_KEY; uploading must not require XTERM_API_KEY.
func TestTermaiCDNUsesOwnKeyWithoutXTerm(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.deps.Env = &config.Env{TermauCDNKey: "cdn-key"} // XTermAPIKey deliberately empty
	var gotKey string
	u.ud.fetchPostForm = func(_ context.Context, url string, _ *formBody) ([]byte, error) {
		if i := strings.Index(url, "key="); i >= 0 {
			gotKey = url[i+len("key="):]
		}
		return []byte(`{"path":"https://c.termai.cc/f/x.png"}`), nil
	}
	env := ingest.Envelope{ChatJID: "c", Command: "tourl", Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}}
	cc := &dispatch.CommandContext{Envelope: env, Reply: msgr}
	if err := u.uploadCmd("termaicdn")(context.Background(), cc); err != nil {
		t.Fatalf("termaicdn: %v", err)
	}
	if gotKey != "cdn-key" {
		t.Fatalf("cdn key = %q, want cdn-key (XTerm must not gate it)", gotKey)
	}
	if got := msgr.replies[len(msgr.replies)-1]; got != "https://c.termai.cc/f/x.png" {
		t.Fatalf("reply = %q", got)
	}
}

// TestLyricsParsesStatusDataEnvelope: v1 search.js:813 + services/lyrics.js
// read the {status, data:{...}} envelope; root-level fields must NOT render.
func TestLyricsParsesStatusDataEnvelope(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.deps.Env = &config.Env{XTermAPIKey: "k"}
	u.ud.fetchGet = func(_ context.Context, url string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		if !strings.Contains(url, "/api/search/lyrics?query=") {
			t.Fatalf("lyrics url = %q", url)
		}
		return []byte(`{"status":true,"data":{"track_name":"Lagu","artist_name":"Artis","track_length":125,"lyrics":"la la"}}`), nil
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "lyrics", RawArgs: "Lagu Artis"}, Reply: msgr}
	if err := u.lyricsCmd()(context.Background(), cc); err != nil {
		t.Fatalf("lyrics: %v", err)
	}
	out := msgr.replies[len(msgr.replies)-1]
	if !strings.Contains(out, "Lagu") || !strings.Contains(out, "2:05") || !strings.Contains(out, "la la") {
		t.Fatalf("lyrics output = %q", out)
	}
}

// TestLyricsFlatBodyRejected: a flat body (old wrong shape) must not render.
func TestLyricsFlatBodyRejected(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.deps.Env = &config.Env{XTermAPIKey: "k"}
	u.ud.fetchGet = func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
		return []byte(`{"status":true,"track_name":"Lagu","lyrics":"la la"}`), nil
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "lyrics", RawArgs: "x"}, Reply: msgr}
	err := u.lyricsCmd()(context.Background(), cc)
	if !isUsageErr(err, "ga nemu liriknya") {
		t.Fatalf("flat lyrics body err = %v, want usage not-found", err)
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
	if len(joined) != 1 || utf16Length(joined[0]) != 200 {
		t.Fatalf("sum 199 joined chunks=%d lengths=%v, want 1 chunk of 200 units", len(joined), chunkLengths(joined))
	}
	split := gttsChunks(strings.Repeat("a", 150)+" "+strings.Repeat("b", 50), gttsMaxChars)
	if len(split) != 2 || utf16Length(split[0]) != 150 || utf16Length(split[1]) != 50 {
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
		if utf16Length(c) >= gttsMaxChars {
			t.Fatalf("chunk %d has %d units, want <200", i, utf16Length(c))
		}
		emoji := strings.Count(c, "😀")
		if emoji*2 != utf16Length(c) {
			t.Fatalf("chunk %d split a surrogate pair: emoji=%d units=%d", i, emoji, utf16Length(c))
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
		out[i] = utf16Length(c)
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
	if !isUsageErr(u.ttsCmd()(context.Background(), cc), "teks terlalu panjang") {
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

// TestUploadRedirectPolicySameOrigin checks the keyed-POST redirect policy:
// any origin change (scheme or host) is refused; a same-origin hop is allowed
// and re-validated through the SSRF guard (public literal, no live DNS).
func TestUploadRedirectPolicySameOrigin(t *testing.T) {
	c := uploadClient()
	hop := func(fromRaw, toRaw string) error {
		from, _ := url.Parse(fromRaw)
		to, _ := url.Parse(toRaw)
		prev, _ := http.NewRequest(http.MethodPost, from.String(), nil)
		next, _ := http.NewRequest(http.MethodPost, to.String(), nil)
		next.Response = &http.Response{StatusCode: http.StatusFound} // 302: body dropped, URL (key) kept
		return c.CheckRedirect(next, []*http.Request{prev})
	}

	refused := []struct{ name, from, to string }{
		{"cross-host", "https://c.termai.cc/u?key=SECRET", "https://evil.example.com/u?key=SECRET"},
		{"scheme-downgrade", "https://c.termai.cc/u?key=SECRET", "http://c.termai.cc/u?key=SECRET"},
		{"cross-port", "https://c.termai.cc/u?key=SECRET", "https://c.termai.cc:8443/u?key=SECRET"},
	}
	for _, tc := range refused {
		if err := hop(tc.from, tc.to); err == nil {
			t.Errorf("%s: redirect allowed, want refused", tc.name)
		} else if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "key=") {
			t.Errorf("%s: refusal leaked the key: %q", tc.name, err.Error())
		}
	}

	// Same origin (public literal IP): allowed by this policy; the SSRF guard
	// re-validates the literal without touching DNS.
	if err := hop("http://93.184.216.34/u?key=SECRET", "http://93.184.216.34/v?key=SECRET"); err != nil {
		t.Fatalf("same-origin redirect err = %v, want nil", err)
	}
}

// ── dial-time IP pin (delegated to tools.NewPublicHTTPClient) ──────────────

// TestUploadClientDialPinsPrivate: the upload client now gets its transport
// from the shared factory, so its dial-time pin is the factory's. A literal
// private address must be refused before any connect (no DNS consulted).
func TestUploadClientDialPinsPrivate(t *testing.T) {
	tr, ok := uploadClient().Transport.(*http.Transport)
	if !ok {
		t.Fatalf("upload transport = %T, want *http.Transport", uploadClient().Transport)
	}
	dial := tr.DialContext
	if dial == nil {
		t.Fatal("upload transport has no dial-time pin")
	}
	for _, addr := range []string{"127.0.0.1:80", "169.254.169.254:80", "10.0.0.5:443", "[::1]:80"} {
		if _, err := dial(context.Background(), "tcp", addr); err == nil {
			t.Errorf("dial(%q) = nil err, want blocked", addr)
		}
	}
}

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

// TestHTTPPostFormHonorsCanceledContext: the multipart POST path must likewise
// fail fast on a canceled/timed-out caller ctx (timer cancel), before building
// or sending any request.
func TestHTTPPostFormHonorsCanceledContext(t *testing.T) {
	form := &formBody{Fields: []formField{{Name: "file", FileName: "f.bin", Data: []byte("x")}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := httpPostForm(ctx, "http://93.184.216.34/upload", form); err == nil {
		t.Fatal("canceled ctx must fail fast before upload")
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

// TestHTTPPostFormPropagatesContextCause: same contract on the POST seam.
func TestHTTPPostFormPropagatesContextCause(t *testing.T) {
	form := &formBody{Fields: []formField{{Name: "file", FileName: "f.bin", Data: []byte("x")}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := httpPostForm(ctx, "http://93.184.216.34/upload", form)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want errors.Is context.Canceled", err)
	}
}

// TestLyricsCanceledContextNotMaskedAsNotFound: a canceled fetch is a real
// cancellation, not a "no lyrics found" usage miss; the ctx cause must survive.
func TestLyricsCanceledContextNotMaskedAsNotFound(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.deps.Env = &config.Env{XTermAPIKey: "k"}
	u.ud.fetchGet = func(ctx context.Context, _ string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "lyrics", RawArgs: "x"}, Reply: msgr}
	err := u.lyricsCmd()(ctx, cc)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want errors.Is context.Canceled (not a usage miss)", err)
	}
}

// TestUploadProviderErrorWrapped: a provider fetch failure from the POST seam
// is returned wrapped (%w) so the dispatcher keeps the cause, never a bare err.
func TestUploadProviderErrorWrapped(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	boom := errors.New("dial refused")
	u.ud.fetchPostForm = func(context.Context, string, *formBody) ([]byte, error) {
		return nil, boom
	}
	env := ingest.Envelope{ChatJID: "c", Command: "catbox", Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}}
	cc := &dispatch.CommandContext{Envelope: env, Reply: msgr}
	err := u.uploadCmd("catbox")(context.Background(), cc)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want errors.Is the provider cause", err)
	}
}
