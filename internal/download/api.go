package download

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media"
)

// Typed API-stage failures. Bad/no-media/rejected bytes are permanent for the
// local retry loop (v1 types.js:105-144): they never turn into three provider
// hits or an API-after-partial-send replay.
var (
	ErrAPIBadResponse   = errors.New("download: API response rejected")
	ErrAPINoMedia       = errors.New("download: API returned no media")
	ErrAPIMediaRejected = errors.New("download: API media rejected")
	ErrAPINoEndpoint    = errors.New("download: no API endpoint for platform")
	// ErrAPITransient is a transport/timeout/5xx provider failure. Explicit
	// 429 stays ErrRateLimited and is fail-fast like v1 types.js:110-120.
	ErrAPITransient = errors.New("download: API transient failure")
)

const (
	maxAPIJSONBytes  = 1 << 20
	maxAPIMediaItems = 10
	apiFetchTimeout  = 60 * time.Second
)

// APIFetchFunc is the single outbound seam for JSON and media bytes. Tests
// inject it; production uses bounded public GET below.
type APIFetchFunc func(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error)

// APIClient carries the resolved XTerm/Termai base+key explicitly. It must not
// import commands; the command layer owns config/env resolution.
type APIClient struct {
	BaseURL  string
	Key      string
	Fetch    APIFetchFunc
	LookupIP func(context.Context, string) ([]net.IP, error)
	// HTTPClient is an optional offline transport seam for fetchBytes; nil
	// uses the bounded public client below.
	HTTPClient *http.Client
}

// APIItem is one materialized file. URL is never handed to WhatsApp: Path is
// a bounded local file whose bytes already passed the kind/MIME check.
type APIItem struct {
	Mode     MediaMode
	URL      string
	Path     string
	MimeType string
	FileName string
}

type APIResult struct {
	Platform Platform
	Items    []APIItem
	Metadata MediaMetadata
}

type apiRawItem struct {
	mode     MediaMode
	url      string
	fileName string
	mimeType string
}

// APIPlatformSupported reports whether v1 has a Termai downloader endpoint for
// this platform. YouTube/SoundCloud/Reddit/X do NOT share one: only YouTube has
// /api/downloader/youtube.
func APIPlatformSupported(platform Platform) bool {
	switch platform {
	case PlatformYouTube, PlatformTikTok, PlatformFacebook, PlatformInstagram, PlatformPinterest:
		return true
	}
	return false
}

// Resolve parses one exact v1 endpoint envelope and materializes every item
// into dir. requested picks YouTube's mp4 vs mp3 shape; other platforms ignore
// it and use the provider's returned kind.
func (c APIClient) Resolve(ctx context.Context, raw string, platform Platform, requested MediaMode, dir string) (APIResult, error) {
	if !APIPlatformSupported(platform) {
		return APIResult{}, fmt.Errorf("%w: %s", ErrAPINoEndpoint, platform)
	}
	if err := ctx.Err(); err != nil {
		return APIResult{}, err
	}
	var path string
	params := url.Values{"url": {raw}}
	switch platform {
	case PlatformYouTube:
		path = "/api/downloader/youtube"
		kind := "mp4"
		if requested != ModeVideo {
			kind = "mp3"
		}
		params.Set("type", kind)
	case PlatformTikTok:
		path = "/api/downloader/tiktok"
	case PlatformFacebook:
		path = "/api/downloader/facebook"
	case PlatformInstagram:
		path = "/api/downloader/instagram"
	case PlatformPinterest:
		path = "/api/downloader/pinterest"
	}
	endpoint, err := c.endpoint(path, params)
	if err != nil {
		return APIResult{}, err
	}
	fetch := c.Fetch
	if fetch == nil {
		fetch = c.fetchBytes
	}
	body, err := fetch(ctx, endpoint, maxAPIJSONBytes)
	if err != nil {
		return APIResult{}, fmt.Errorf("download: API fetch: %w", err)
	}
	if int64(len(body)) > maxAPIJSONBytes {
		return APIResult{}, fmt.Errorf("%w: response too large", ErrAPIBadResponse)
	}
	data, message, err := decodeAPIEnvelope(body)
	if err != nil {
		return APIResult{}, err
	}
	if data == nil {
		return APIResult{}, fmt.Errorf("%w: %s", ErrAPINoMedia, apiFailureMessage(message, "API tidak mengembalikan media"))
	}

	rawItems, meta, err := parseAPIPlatform(platform, data, requested)
	if err != nil {
		return APIResult{}, err
	}
	return c.materialize(ctx, platform, rawItems, meta, dir)
}

// endpoint mirrors v1 xtermUrl(path, params): resolve against api.xterm.url,
// encode once with url.Values, then add key (helpers/Events/downloader.js:81-87).
func (c APIClient) endpoint(path string, params url.Values) (string, error) {
	base, err := url.Parse(strings.TrimSpace(c.BaseURL))
	if err != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") {
		return "", fmt.Errorf("%w: invalid API base", ErrAPIBadResponse)
	}
	ref, err := url.Parse(path)
	if err != nil {
		return "", fmt.Errorf("%w: invalid API path", ErrAPIBadResponse)
	}
	u := base.ResolveReference(ref)
	q := u.Query()
	for key, values := range params {
		for _, value := range values {
			q.Add(key, value)
		}
	}
	q.Set("key", c.Key)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// apiDirectClient keeps Termai traffic off any ambient HTTP proxy. Downloader
// proxy configuration is for yt-dlp/gallery-dl, not an implicit API route.
var apiDirectClient = &http.Client{
	Timeout: apiFetchTimeout,
	Transport: func() *http.Transport {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		return transport
	}(),
}

// openAPIGet is the shared production GET: public-URL validation per hop, 60s
// timeout like v1 apiMediaMaterialize.js:4, and status-to-error classification.
// The caller owns resp.Body.
func (c APIClient) openAPIGet(ctx context.Context, rawURL string) (*http.Response, error) {
	cleaned, err := validateHopURL(ctx, rawURL, c.LookupIP)
	if err != nil {
		return nil, err
	}
	client := c.HTTPClient
	if client == nil {
		client = apiDirectClient
	}
	clientCopy := *client
	if clientCopy.Timeout <= 0 {
		clientCopy.Timeout = apiFetchTimeout
	}
	// Pin the dial to the validated public IP: validateHopURL above resolves
	// the host, but net/http would resolve it again at connect time.
	clientCopy.Transport = pinnedTransport(client.Transport, c.LookupIP)
	clientCopy.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > maxShortlinkHops {
			return fmt.Errorf("%w: redirect limit", ErrURLRejected)
		}
		_, err := validateHopURL(req.Context(), req.URL.String(), c.LookupIP)
		return err
	}
	client = &clientCopy
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cleaned.String(), nil)
	if err != nil {
		return nil, errors.New("download: API request invalid")
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; rhinzero-go)")
	resp, err := client.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("%w: %w", ctxErr, context.Cause(ctx))
		}
		return nil, fmt.Errorf("%w: transport: %w", ErrAPITransient, sanitizeAPIError(err))
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: HTTP %d", ErrRateLimited, resp.StatusCode)
	}
	if resp.StatusCode >= 500 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: HTTP %d", ErrAPITransient, resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: HTTP %d", ErrAPIBadResponse, resp.StatusCode)
	}
	return resp, nil
}

// fetchBytes is the bounded in-memory GET for the JSON envelope and injected
// APIFetchFunc tests. It delegates the preallocation/content-length/truncation
// policy to the shared media.ReadPayload and maps its typed failures onto the
// API-stage causes; fetchMediaBytes shares the same policy for media bodies.
func (c APIClient) fetchBytes(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		return nil, fmt.Errorf("%w: non-positive cap", ErrAPIMediaRejected)
	}
	resp, err := c.openAPIGet(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := media.ReadPayload(ctx, resp.Body, resp.ContentLength, maxBytes)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("%w: %w", ctxErr, context.Cause(ctx))
		}
		if errors.Is(err, media.ErrPayloadTooLarge) {
			// Keep the typed size error (exact or minimum) inside the API cause.
			return nil, fmt.Errorf("%w: %w", ErrFileTooLarge, err)
		}
		return nil, fmt.Errorf("%w: read: %w", ErrAPITransient, sanitizeAPIError(err))
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("%w: empty response", ErrAPIBadResponse)
	}
	return data, nil
}

// fetchMediaBytes is the bounded in-memory GET for one API media item. It
// delegates the preallocation/content-length/truncation policy to the shared
// media.ReadPayload and maps its typed failures onto the API-stage causes.
func (c APIClient) fetchMediaBytes(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		return nil, fmt.Errorf("%w: non-positive cap", ErrAPIMediaRejected)
	}
	resp, err := c.openAPIGet(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := media.ReadPayload(ctx, resp.Body, resp.ContentLength, maxBytes)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		switch {
		case errors.Is(err, media.ErrPayloadTooLarge):
			// Keep the typed size error (exact or minimum) instead of %s.
			return nil, fmt.Errorf("%w: %w", ErrFileTooLarge, err)
		case errors.Is(err, io.ErrUnexpectedEOF):
			return nil, fmt.Errorf("download: API read: %w", err)
		default:
			return nil, fmt.Errorf("%w: read: %w", ErrAPITransient, sanitizeAPIError(err))
		}
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("%w: empty response", ErrAPIBadResponse)
	}
	return data, nil
}

func sanitizeAPIError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func decodeAPIEnvelope(body []byte) (any, string, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var env map[string]any
	if err := dec.Decode(&env); err != nil {
		return nil, "", fmt.Errorf("%w: invalid JSON: %v", ErrAPIBadResponse, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, "", fmt.Errorf("%w: trailing JSON", ErrAPIBadResponse)
	}
	data := env["data"]
	if data == nil {
		return nil, apiFailureMessage(apiText(env, "msg", "message"), ""), nil
	}
	if s, ok := data.(string); ok && strings.TrimSpace(s) == "" {
		return nil, apiFailureMessage(apiText(env, "msg", "message"), ""), nil
	}
	return data, apiText(env, "msg", "message"), nil
}

func apiFailureMessage(msg, fallback string) string {
	if s := strings.TrimSpace(msg); s != "" {
		return s
	}
	return fallback
}

func parseAPIPlatform(platform Platform, data any, requested MediaMode) ([]apiRawItem, MediaMetadata, error) {
	switch platform {
	case PlatformYouTube:
		return parseYouTubeAPI(data, requested)
	case PlatformTikTok:
		return parseTikTokAPI(data)
	case PlatformFacebook:
		return parseFacebookAPI(data)
	case PlatformInstagram:
		return parseInstagramAPI(data)
	case PlatformPinterest:
		return parsePinterestAPI(data)
	}
	return nil, MediaMetadata{}, fmt.Errorf("%w: %s", ErrAPINoEndpoint, platform)
}

func parseYouTubeAPI(data any, requested MediaMode) ([]apiRawItem, MediaMetadata, error) {
	m := asMap(data)
	u := apiText(m, "dlink", "downloadUrl", "download_url", "url")
	if u == "" {
		return nil, MediaMetadata{}, fmt.Errorf("%w: YouTube URL missing", ErrAPINoMedia)
	}
	mode, ext := ModeVideo, ".mp4"
	if requested != ModeVideo {
		mode, ext = ModeAudio, ".mp3"
	}
	items := []apiRawItem{{mode: mode, url: u, fileName: "youtube" + ext, mimeType: apiMime(mode)}}
	return items, metadataFromObject(m), nil
}

func parseTikTokAPI(data any) ([]apiRawItem, MediaMetadata, error) {
	m := asMap(data)
	values := asValues(m["media"])
	kind := strings.ToLower(apiText(m, "type"))
	var items []apiRawItem
	if kind == "image" {
		for i, value := range values {
			u := apiText(value, "url", "downloadUrl", "download_url", "hd", "sd")
			if u == "" {
				u = scalarText(value)
			}
			if u == "" {
				continue
			}
			items = append(items, apiRawItem{
				mode: ModeImage, url: u,
				fileName: fmt.Sprintf("tiktok-%02d.jpg", i+1), mimeType: "image/jpeg",
			})
		}
	} else {
		u := apiText(m["video"], "url", "downloadUrl", "download_url")
		if u == "" {
			u = apiText(m, "downloadUrl", "download_url", "play")
		}
		if u == "" && len(values) > 1 {
			u = apiText(values[1], "url", "download_url")
		}
		if u == "" && len(values) > 0 {
			u = apiText(values[0], "url", "download_url")
		}
		if u == "" && len(values) > 1 {
			u = scalarText(values[1])
		}
		if u == "" && len(values) > 0 {
			u = scalarText(values[0])
		}
		if u != "" {
			items = append(items, apiRawItem{mode: ModeVideo, url: u, fileName: "tiktok.mp4", mimeType: "video/mp4"})
		}
	}
	if audio := apiText(m["audio"], "url", "downloadUrl", "download_url"); audio != "" {
		items = append(items, apiRawItem{mode: ModeAudio, url: audio, fileName: "tiktok-audio.mp3", mimeType: "audio/mpeg"})
	} else if music := apiText(m["music"], "url", "playUrl", "play_url"); music != "" {
		items = append(items, apiRawItem{mode: ModeAudio, url: music, fileName: "tiktok-audio.mp3", mimeType: "audio/mpeg"})
	} else if audio := scalarText(m["audio"]); audio != "" {
		items = append(items, apiRawItem{mode: ModeAudio, url: audio, fileName: "tiktok-audio.mp3", mimeType: "audio/mpeg"})
	} else if music := scalarText(m["music"]); music != "" {
		items = append(items, apiRawItem{mode: ModeAudio, url: music, fileName: "tiktok-audio.mp3", mimeType: "audio/mpeg"})
	}
	if len(items) == 0 {
		return nil, MediaMetadata{}, fmt.Errorf("%w: TikTok media missing", ErrAPINoMedia)
	}
	meta := metadataFromObject(m)
	meta.Uploader = apiText(m["author"], "nickname", "username")
	meta.LikeCount = metaInt(asMap(m["stats"]), "diggCount", "likeCount", "likes")
	meta.ViewCount = metaInt(asMap(m["stats"]), "playCount", "views")
	return items, meta, nil
}

func parseFacebookAPI(data any) ([]apiRawItem, MediaMetadata, error) {
	m := asMap(data)
	urls := asMap(m["urls"])
	u := apiText(urls, "hd", "sd")
	if u == "" {
		u = apiText(m, "hd", "sd", "downloadUrl", "download_url", "url")
	}
	if u == "" {
		return nil, MediaMetadata{}, fmt.Errorf("%w: Facebook URL missing", ErrAPINoMedia)
	}
	items := []apiRawItem{{mode: ModeVideo, url: u, fileName: "facebook.mp4", mimeType: "video/mp4"}}
	meta := metadataFromObject(m)
	return items, meta, nil
}

func parseInstagramAPI(data any) ([]apiRawItem, MediaMetadata, error) {
	m := asMap(data)
	content := m["content"]
	if content == nil {
		content = m["media"]
	}
	values := asValues(content)
	var items []apiRawItem
	for i, value := range values {
		u := apiText(value, "url", "downloadUrl", "download_url", "hd", "sd")
		if u == "" {
			u = scalarText(value)
		}
		if u == "" {
			continue
		}
		vm := asMap(value)
		isVideo := strings.Contains(strings.ToLower(apiText(vm, "type", "kind")), "video") || mediaURLIsVideo(u)
		mode, ext, mime := ModeImage, ".jpg", "image/jpeg"
		if isVideo {
			mode, ext, mime = ModeVideo, ".mp4", "video/mp4"
		}
		items = append(items, apiRawItem{mode: mode, url: u, fileName: fmt.Sprintf("instagram-%02d%s", i+1, ext), mimeType: mime})
	}
	if len(items) == 0 {
		return nil, MediaMetadata{}, fmt.Errorf("%w: Instagram media missing", ErrAPINoMedia)
	}
	meta := metadataFromObject(m)
	meta.Uploader = apiText(m, "accountName")
	meta.LikeCount = metaInt(m, "likes")
	return items, meta, nil
}

func parsePinterestAPI(data any) ([]apiRawItem, MediaMetadata, error) {
	m := asMap(data)
	values := asValues(m["videos"])
	for _, value := range values {
		u := apiText(value, "url")
		if u == "" {
			u = scalarText(value)
		}
		if u != "" {
			items := []apiRawItem{{mode: ModeVideo, url: u, fileName: "pinterest.mp4", mimeType: "video/mp4"}}
			return items, metadataFromObject(m), nil
		}
	}
	return nil, MediaMetadata{}, fmt.Errorf("%w: Pinterest video missing", ErrAPINoMedia)
}

func mediaURLIsVideo(raw string) bool {
	lower := strings.ToLower(raw)
	if i := strings.IndexAny(lower, "?#"); i >= 0 {
		lower = lower[:i]
	}
	return strings.HasSuffix(lower, ".mp4") || strings.HasSuffix(lower, ".mov") || strings.HasSuffix(lower, ".webm")
}

// maxAPIBatchBytes bounds the total staging bytes of one API materialize, so a
// provider returning several near-cap items cannot fill the temp disk.
const maxAPIBatchBytes = 400 << 20

func (c APIClient) materialize(ctx context.Context, platform Platform, rawItems []apiRawItem, meta MediaMetadata, dir string) (APIResult, error) {
	seen := make(map[string]struct{})
	var items []APIItem
	var total int64
	for _, rawItem := range rawItems {
		if len(items) >= maxAPIMediaItems {
			break
		}
		cleaned, err := validateHopURL(ctx, rawItem.url, c.LookupIP)
		if err != nil {
			continue
		}
		urlString := cleaned.String()
		if _, dup := seen[urlString]; dup {
			continue
		}
		seen[urlString] = struct{}{}
		item, size, err := c.materializeOne(ctx, platform, rawItem, urlString, len(items)+1, dir, maxAPIBatchBytes-total)
		if err != nil {
			return APIResult{}, err
		}
		total += size
		items = append(items, item)
	}
	if len(items) == 0 {
		return APIResult{}, fmt.Errorf("%w: no public API media", ErrAPINoMedia)
	}
	meta.Platform = platform
	if meta.FileSize <= 0 {
		meta.FileSize = total
	}
	return APIResult{Platform: platform, Items: items, Metadata: meta}, nil
}

// materializeOne fetches one API media item into bounded RAM, validates its
// kind, and writes it to its staging file. It holds the shared RAM admission for
// exactly that fetch+write, so a batch keeps at most one item's bytes in RAM and
// never overlaps a concurrent upload. A staging file is intentionally produced:
// the shared gallery/FFmpeg path is file-based, and the final WhatsApp upload
// reads the file back into RAM. Returns the item and its byte count.
func (c APIClient) materializeOne(ctx context.Context, platform Platform, rawItem apiRawItem, urlString string, index int, dir string, limit int64) (APIItem, int64, error) {
	release, err := media.AcquireDownloadRAM(ctx)
	if err != nil {
		return APIItem{}, 0, err
	}
	defer release()

	cap := min(apiByteCap(rawItem.mode), limit)
	if cap <= 0 {
		return APIItem{}, 0, fmt.Errorf("%w: batch byte cap reached", ErrAPIMediaRejected)
	}
	var data []byte
	if c.Fetch != nil {
		data, err = c.Fetch(ctx, urlString, cap)
		if err != nil {
			return APIItem{}, 0, fmt.Errorf("%w: media: %w", ErrAPIMediaRejected, err)
		}
		if len(data) == 0 || int64(len(data)) > cap {
			return APIItem{}, 0, fmt.Errorf("%w: %s bytes rejected", ErrAPIMediaRejected, rawItem.mode)
		}
	} else {
		data, err = c.fetchMediaBytes(ctx, urlString, cap)
		if err != nil {
			return APIItem{}, 0, fmt.Errorf("%w: media: %w", ErrAPIMediaRejected, err)
		}
	}
	if !apiKindMatches(rawItem.mode, data) {
		return APIItem{}, 0, fmt.Errorf("%w: %s bytes rejected", ErrAPIMediaRejected, rawItem.mode)
	}
	name := fmt.Sprintf("api-%s-%02d%s", platform, index, apiExtension(data, rawItem.mode))
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		_ = os.Remove(path)
		return APIItem{}, 0, fmt.Errorf("download: API write: %w", err)
	}
	return APIItem{
		Mode: rawItem.mode, URL: urlString, Path: path,
		MimeType: apiMime(rawItem.mode), FileName: name,
	}, int64(len(data)), nil
}

// apiByteCap is the shared download budget for every API media kind: one
// bounded RAM fetch up to the 200 MB per-file cap.
func apiByteCap(MediaMode) int64 { return int64(media.MaxDownloadBytes) }

func apiMime(mode MediaMode) string {
	switch mode {
	case ModeImage:
		return "image/jpeg"
	case ModeAudio:
		return "audio/mpeg"
	default:
		return "video/mp4"
	}
}

func apiExtension(data []byte, mode MediaMode) string {
	if mode == ModeImage && http.DetectContentType(data[:min(len(data), 512)]) == "image/png" {
		return ".png"
	}
	switch mode {
	case ModeImage:
		return ".jpg"
	case ModeAudio:
		return ".mp3"
	default:
		return ".mp4"
	}
}

// apiKindMatches rejects an HTML/JSON limiter payload before it reaches the
// send path (v1 apiMediaMaterialize.js:17-35 materializes and validates bytes).
func apiKindMatches(mode MediaMode, data []byte) bool {
	if len(data) == 0 {
		return false
	}
	sniff := http.DetectContentType(data[:min(len(data), 512)])
	switch mode {
	case ModeImage:
		return strings.HasPrefix(sniff, "image/jpeg") || strings.HasPrefix(sniff, "image/png") ||
			strings.HasPrefix(sniff, "image/gif") || strings.HasPrefix(sniff, "image/webp")
	case ModeAudio:
		return bytes.HasPrefix(data, []byte("ID3")) || bytes.HasPrefix(data, []byte("OggS")) ||
			bytes.HasPrefix(data, []byte("fLaC")) || hasMP4Brand(data) ||
			(strings.HasPrefix(sniff, "audio/") && !strings.Contains(sniff, "html"))
	default:
		return strings.HasPrefix(sniff, "video/") || hasMP4Brand(data)
	}
}

func hasMP4Brand(data []byte) bool {
	return len(data) >= 12 && string(data[4:8]) == "ftyp"
}

func asMap(value any) map[string]any {
	if m, ok := value.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// asValues mirrors Object.values with sorted object keys: Go maps are random,
// and v1 relied on insertion order. Sorted order keeps tests deterministic.
func asValues(value any) []any {
	switch v := value.(type) {
	case []any:
		return v
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		out := make([]any, 0, len(keys))
		for _, key := range keys {
			out = append(out, v[key])
		}
		return out
	}
	return nil
}

func apiText(value any, keys ...string) string {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case json.Number:
		return v.String()
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	case []any:
		for _, item := range v {
			if s := apiText(item, keys...); s != "" {
				return s
			}
		}
	case map[string]any:
		for _, key := range keys {
			if nested, ok := v[key]; ok {
				if s := apiText(nested, keys...); s != "" {
					return s
				}
			}
		}
	}
	return ""
}

func scalarText(value any) string {
	return apiText(value, "url", "downloadUrl", "download_url")
}
