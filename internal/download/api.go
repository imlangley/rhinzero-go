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
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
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

// APIFetchFunc is the media outbound seam. Tests inject it; production uses
// the bounded public GET below without the service credential.
type APIFetchFunc func(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error)

// APIClient resolves download links through the injected RhinAPI gateway client
// and materializes only public media bytes itself. Fetch/LookupIP/HTTPClient are
// media-only seams; the service base/key live in RhinAPI and never reach media
// requests. It must not import commands.
type APIClient struct {
	RhinAPI  *rhinapi.Client
	Fetch    APIFetchFunc
	LookupIP func(context.Context, string) ([]net.IP, error)
	// HTTPClient is an optional offline transport seam for media fetches; nil
	// uses the bounded public client below.
	HTTPClient *http.Client
}

// APIItem is one materialized file. URL is never handed to WhatsApp: Path is
// a bounded local file whose bytes already passed the kind/MIME check. Format
// and Quality are the canonical service values when reported, never guessed
// from URL field names; Format is reported metadata, not byte proof, while
// MimeType and FileName are derived from the validated bytes.
type APIItem struct {
	Mode     MediaMode
	URL      string
	Path     string
	MimeType string
	FileName string
	Format   string
	Quality  string
}

type APIResult struct {
	Platform Platform
	Items    []APIItem
	Metadata MediaMetadata
	// Source is the gateway's actual provider (or canonical fields.source)
	// when reported, kept separate from the source URL.
	Source string
}

type apiRawItem struct {
	mode     MediaMode
	url      string
	format   string
	quality  string
	size     int64
	required string
}

type apiDownloadData struct {
	Title    string             `json:"title"`
	Duration any                `json:"duration"`
	Medias   []apiDownloadMedia `json:"medias"`
	Fields   map[string]any     `json:"fields"`
}

type apiDownloadMedia struct {
	Type    string `json:"type"`
	Quality string `json:"quality"`
	Format  string `json:"format"`
	URL     string `json:"url"`
	Size    any    `json:"size"`
}

// apiPlatformParam maps the bot's platform identity onto RhinAPI's
// download.social platform enum. Platforms without a service route stay out.
// MediaFire is intentionally not advertised here: its real payloads are
// arbitrary documents (pdf/zip/...), which this media-only adapter cannot
// stage or send; it needs a separate document resolver contract.
func apiPlatformParam(platform Platform) (string, bool) {
	switch platform {
	case PlatformYouTube:
		return "youtube", true
	case PlatformTikTok:
		return "tiktok", true
	case PlatformFacebook:
		return "facebook", true
	case PlatformInstagram:
		return "instagram", true
	case PlatformPinterest:
		return "pinterest", true
	case PlatformX:
		return "twitter", true
	case PlatformThreads:
		return "threads", true
	}
	return "", false
}

// APIPlatformSupported reports whether RhinAPI's download.social capability
// covers this platform.
func APIPlatformSupported(platform Platform) bool {
	_, ok := apiPlatformParam(platform)
	return ok
}

// Resolve fetches one canonical download.social result through RhinAPI and
// materializes the returned media. single selects one best item for the
// requested mode (video/audio requests); false keeps the full gallery/mixed
// list. requested also selects YouTube's mp4 vs mp3 format; other platforms do
// not send format.
func (c APIClient) Resolve(ctx context.Context, raw string, platform Platform, requested MediaMode, single bool, dir string) (APIResult, error) {
	svcPlatform, ok := apiPlatformParam(platform)
	if !ok {
		return APIResult{}, fmt.Errorf("%w: %s", ErrAPINoEndpoint, platform)
	}
	if err := ctx.Err(); err != nil {
		return APIResult{}, err
	}
	if c.RhinAPI == nil {
		return APIResult{}, fmt.Errorf("%w: %w", ErrAPINoEndpoint, rhinapi.ErrNotConfigured)
	}
	params := url.Values{"platform": {svcPlatform}, "url": {raw}}
	requiredFormat := ""
	if platform == PlatformYouTube {
		requiredFormat = "mp3"
		if requested == ModeVideo {
			requiredFormat = "mp4"
		}
		params.Set("format", requiredFormat)
	}
	var data apiDownloadData
	meta, err := c.RhinAPI.Get(ctx, "/v1/download/social", params, maxAPIJSONBytes, &data)
	if err != nil {
		return APIResult{}, apiResolveError(err)
	}
	rawItems, mediaMeta, source, err := parseAPIDownload(data, platform, meta.Provider)
	if err != nil {
		return APIResult{}, err
	}
	if requiredFormat != "" {
		for i := range rawItems {
			rawItems[i].required = requiredFormat
		}
	}
	rawItems = selectAPIPostItems(platform, rawItems, requested, requiredFormat, single)
	result, err := c.materialize(ctx, platform, rawItems, mediaMeta, dir)
	if err != nil {
		return APIResult{}, err
	}
	result.Source = source
	return result, nil
}

// apiResolveError keeps the typed download failure, the *rhinapi.Error and any
// sanitized transport/context cause reachable through errors.Is/As.
func apiResolveError(err error) error {
	if errors.Is(err, rhinapi.ErrNotConfigured) {
		return fmt.Errorf("%w: %w", ErrAPINoEndpoint, err)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("download: API fetch: %w", err)
	}
	var apiErr *rhinapi.Error
	if errors.As(err, &apiErr) {
		switch {
		case apiErr.Code == "rate_limited" || apiErr.Status == http.StatusTooManyRequests:
			return fmt.Errorf("%w: %w", ErrRateLimited, err)
		case apiErr.Code == "transport_error" || apiErr.Code == "redirect_blocked" ||
			apiErr.Code == "upstream_unavailable" || apiErr.Code == "internal_error" ||
			(apiErr.Code == "http_error" && apiErr.Status >= 500):
			return fmt.Errorf("%w: %w", ErrAPITransient, err)
		default:
			return fmt.Errorf("%w: %w", ErrAPIBadResponse, err)
		}
	}
	return fmt.Errorf("download: API fetch: %w", err)
}

func parseAPIDownload(data apiDownloadData, platform Platform, provider string) ([]apiRawItem, MediaMetadata, string, error) {
	fields := data.Fields
	if fields == nil {
		fields = map[string]any{}
	}
	rawItems := make([]apiRawItem, 0, len(data.Medias))
	for _, m := range data.Medias {
		u := strings.TrimSpace(m.URL)
		if u == "" {
			continue
		}
		rawItems = append(rawItems, apiRawItem{
			mode:    apiMediaMode(m.Type),
			url:     u,
			format:  apiNormalizeFormat(m.Format),
			quality: strings.TrimSpace(m.Quality),
			size:    apiItemSize(m.Size),
		})
	}
	if len(rawItems) == 0 {
		return nil, MediaMetadata{}, "", fmt.Errorf("%w: %s media missing", ErrAPINoMedia, platform)
	}

	title := apiRealText(data.Title)
	if title == "" {
		title = apiRealText(metaText(fields, "title"))
	}
	uploader := apiRealText(metaText(fields, "author"))
	if uploader == "" {
		uploader = apiRealText(metaText(fields, "uploader"))
	}
	duration := apiNumber(data.Duration)
	if duration <= 0 {
		duration = metaNumber(fields, "duration", "trackDuration")
	}
	views, likes := apiStatistics(fields["statistics"])
	if views <= 0 {
		views = metaInt(fields, "view_count", "viewCount", "views")
	}
	if likes <= 0 {
		likes = metaInt(fields, "like_count", "likeCount", "likes")
	}
	source := strings.TrimSpace(provider)
	if source == "" {
		source = metaText(fields, "source")
	}
	meta := MediaMetadata{
		Title:      title,
		Uploader:   uploader,
		Channel:    apiRealText(metaText(fields, "channel")),
		Duration:   duration,
		ViewCount:  views,
		LikeCount:  likes,
		UploadDate: metaText(fields, "upload_date", "uploadDate", "date", "timestamp"),
		Format:     metaText(fields, "format"),
		FileSize:   metaInt(fields, "filesize", "file_size", "sizeBytes", "size"),
	}
	return rawItems, meta, source, nil
}

// apiRealText rejects the service's empty-slot credit so it is never presented
// as an actual upstream title or author.
func apiRealText(value string) string {
	value = strings.TrimSpace(value)
	if strings.EqualFold(value, "by rhinzu") || strings.EqualFold(value, "unknown") ||
		strings.EqualFold(value, "n/a") || strings.EqualFold(value, "no title") {
		return ""
	}
	return value
}

func apiMediaMode(kind string) MediaMode {
	lower := strings.ToLower(strings.TrimSpace(kind))
	switch {
	case lower == "video" || strings.HasPrefix(lower, "video/"):
		return ModeVideo
	case lower == "audio" || strings.HasPrefix(lower, "audio/"):
		return ModeAudio
	case lower == "image" || strings.HasPrefix(lower, "image/"):
		return ModeImage
	}
	return ModeUnknown
}

func apiNormalizeFormat(format string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(format), "."))
}

func apiNumber(value any) float64 {
	switch v := value.(type) {
	case float64:
		if v > 0 {
			return v
		}
	case json.Number:
		if f, err := v.Float64(); err == nil && f > 0 {
			return f
		}
	case string:
		s := strings.TrimSpace(v)
		if f, err := strconv.ParseFloat(s, 64); err == nil && f > 0 {
			return f
		}
		if seconds, ok := apiClockSeconds(s); ok {
			return seconds
		}
	}
	return 0
}

// apiClockSeconds parses provider duration strings such as "3:33" or
// "1:02:03" into seconds for the canonical metadata shape.
func apiClockSeconds(value string) (float64, bool) {
	parts := strings.Split(strings.TrimSpace(value), ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, false
	}
	var total float64
	for _, part := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || n < 0 {
			return 0, false
		}
		total = total*60 + float64(n)
	}
	if total <= 0 {
		return 0, false
	}
	return total, true
}

func apiStatistics(value any) (views, likes int64) {
	add := func(key string, n int64) {
		key = strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(strings.TrimSpace(key)))
		switch key {
		case "playcount", "viewcount", "views":
			if n > views {
				views = n
			}
		case "diggcount", "likecount", "likes":
			if n > likes {
				likes = n
			}
		}
	}
	parse := func(key, raw string) {
		if n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil {
			add(key, n)
		}
	}
	switch stats := value.(type) {
	case string:
		for _, part := range strings.Split(stats, ",") {
			if key, raw, ok := strings.Cut(part, "="); ok {
				parse(key, raw)
			}
		}
	case map[string]any:
		for key, raw := range stats {
			switch v := raw.(type) {
			case float64:
				add(key, int64(v))
			case json.Number:
				if n, err := v.Int64(); err == nil {
					add(key, n)
				}
			case string:
				parse(key, v)
			}
		}
	}
	return views, likes
}

// apiDirectClient keeps API media traffic off any ambient HTTP proxy.
// Downloader proxy configuration is for yt-dlp/gallery-dl, not an implicit
// media route.
var apiDirectClient = &http.Client{
	Timeout: apiFetchTimeout,
	Transport: func() *http.Transport {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		return transport
	}(),
}

// openAPIGet is the shared production media GET: public-URL validation per hop,
// 60s timeout like v1 apiMediaMaterialize.js:4, and status-to-error
// classification. The caller owns resp.Body. It never attaches the service
// bearer credential.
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
	mode := rawItem.mode
	if mode == ModeUnknown {
		mode = apiDetectMode(data)
	}
	if mode == ModeUnknown || !apiKindMatches(mode, data) {
		return APIItem{}, 0, fmt.Errorf("%w: %s bytes rejected", ErrAPIMediaRejected, rawItem.mode)
	}
	ext, mime := apiMediaType(data, mode, rawItem.format)
	if rawItem.format != "" && !apiFormatMatches(rawItem.format, ext, mime) {
		return APIItem{}, 0, fmt.Errorf("%w: declared %s bytes mismatch", ErrAPIMediaRejected, rawItem.format)
	}
	if rawItem.required != "" && !apiRequestedFormatMatches(rawItem.required, ext, mime) {
		return APIItem{}, 0, fmt.Errorf("%w: requested %s bytes mismatch", ErrAPIMediaRejected, rawItem.required)
	}
	name := fmt.Sprintf("api-%s-%02d%s", platform, index, ext)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		_ = os.Remove(path)
		return APIItem{}, 0, fmt.Errorf("download: API write: %w", err)
	}
	return APIItem{
		Mode: mode, URL: urlString, Path: path, MimeType: mime, FileName: name,
		Format: rawItem.format, Quality: rawItem.quality,
	}, int64(len(data)), nil
}

// apiByteCap is the shared download budget for every API media kind: one
// bounded RAM fetch up to the 200 MB per-file cap.
func apiByteCap(MediaMode) int64 { return int64(media.MaxDownloadBytes) }

func apiIsWebP(data []byte) bool {
	return len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP"
}

// apiIsMP3Frame recognizes a valid MPEG audio frame header (Layer I/II/III)
// and rejects AAC ADTS sync words such as FF F1/F9 whose layer bits are 0.
func apiIsMP3Frame(data []byte) bool {
	if len(data) < 2 || data[0] != 0xFF || data[1]&0xE0 != 0xE0 {
		return false
	}
	if (data[1]>>3)&0x03 == 0x01 { // reserved MPEG version
		return false
	}
	return (data[1]>>1)&0x03 != 0 // reserved layer / AAC ADTS
}

// apiIsAACADTS recognizes an ADTS AAC sync word (layer bits must be 0).
func apiIsAACADTS(data []byte) bool {
	return len(data) >= 2 && data[0] == 0xFF && data[1]&0xF6 == 0xF0
}

func apiDetectMode(data []byte) MediaMode {
	if len(data) == 0 {
		return ModeUnknown
	}
	sniff := http.DetectContentType(data[:min(len(data), 512)])
	switch {
	case strings.HasPrefix(sniff, "image/") || apiIsWebP(data):
		return ModeImage
	case bytes.HasPrefix(data, []byte("ID3")) || bytes.HasPrefix(data, []byte("OggS")) ||
		bytes.HasPrefix(data, []byte("fLaC")) || apiIsMP3Frame(data) || apiIsAACADTS(data) ||
		strings.HasPrefix(sniff, "audio/"):
		return ModeAudio
	case hasMP4Brand(data):
		// Brand wins over Go's generic ftyp/video sniff: M4A is audio, not video.
		brand := string(data[8:12])
		if brand == "M4A " || brand == "M4B " {
			return ModeAudio
		}
		return ModeVideo
	case strings.HasPrefix(sniff, "video/"):
		return ModeVideo
	}
	return ModeUnknown
}

// apiMediaType derives the staging extension/MIME from the actual bytes first;
// the canonical reported format is only a fallback when bytes do not identify a
// container. This never relabels Ogg/M4A audio as MP3 or GIF/WebP as JPEG.
func apiMediaType(data []byte, mode MediaMode, format string) (string, string) {
	sniff := http.DetectContentType(data[:min(len(data), 512)])
	f := apiNormalizeFormat(format)
	switch mode {
	case ModeImage:
		if apiIsWebP(data) {
			return ".webp", "image/webp"
		}
		switch sniff {
		case "image/png":
			return ".png", "image/png"
		case "image/gif":
			return ".gif", "image/gif"
		case "image/webp":
			return ".webp", "image/webp"
		case "image/jpeg":
			return ".jpg", "image/jpeg"
		}
		if strings.HasPrefix(sniff, "image/") {
			sub := strings.TrimPrefix(strings.SplitN(sniff, ";", 2)[0], "image/")
			if sub != "" {
				return "." + sub, "image/" + sub
			}
		}
		if ext, mime := apiFormatType(f); strings.HasPrefix(mime, "image/") {
			return ext, mime
		}
		return ".jpg", "image/jpeg"
	case ModeAudio:
		switch {
		case bytes.HasPrefix(data, []byte("ID3")) || apiIsMP3Frame(data):
			return ".mp3", "audio/mpeg"
		case apiIsAACADTS(data):
			return ".aac", "audio/aac"
		case bytes.HasPrefix(data, []byte("OggS")):
			if f == "opus" {
				return ".opus", "audio/ogg"
			}
			return ".ogg", "audio/ogg"
		case bytes.HasPrefix(data, []byte("fLaC")) || strings.HasPrefix(sniff, "audio/flac"):
			return ".flac", "audio/flac"
		case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WAVE":
			return ".wav", "audio/wav"
		case hasMP4Brand(data) || strings.HasPrefix(sniff, "audio/mp4"):
			return ".m4a", "audio/mp4"
		case strings.HasPrefix(sniff, "audio/"):
			sub := strings.TrimPrefix(strings.SplitN(sniff, ";", 2)[0], "audio/")
			if sub == "wave" || sub == "x-wav" {
				return ".wav", "audio/wav"
			}
			if sub != "" && sub != "mpeg" {
				return "." + sub, "audio/" + sub
			}
		}
		if ext, mime := apiFormatType(f); strings.HasPrefix(mime, "audio/") {
			return ext, mime
		}
		return ".bin", "application/octet-stream"
	default:
		switch sniff {
		case "video/webm":
			return ".webm", "video/webm"
		case "video/quicktime":
			return ".mov", "video/quicktime"
		case "video/mp4":
			return ".mp4", "video/mp4"
		}
		if strings.HasPrefix(sniff, "video/") {
			sub := strings.TrimPrefix(strings.SplitN(sniff, ";", 2)[0], "video/")
			if sub != "" {
				return "." + sub, "video/" + sub
			}
		}
		if hasMP4Brand(data) {
			return ".mp4", "video/mp4"
		}
		if ext, mime := apiFormatType(f); strings.HasPrefix(mime, "video/") {
			return ext, mime
		}
		return ".mp4", "video/mp4"
	}
}

func apiFormatType(format string) (string, string) {
	switch format {
	case "mp4", "m4v":
		return "." + format, "video/mp4"
	case "webm":
		return ".webm", "video/webm"
	case "mov":
		return ".mov", "video/quicktime"
	case "mkv":
		return ".mkv", "video/x-matroska"
	case "mp3":
		return ".mp3", "audio/mpeg"
	case "aac":
		return ".aac", "audio/aac"
	case "m4a":
		return ".m4a", "audio/mp4"
	case "ogg":
		return ".ogg", "audio/ogg"
	case "opus":
		return ".opus", "audio/ogg"
	case "flac":
		return ".flac", "audio/flac"
	case "wav":
		return ".wav", "audio/wav"
	case "jpg", "jpeg":
		return ".jpg", "image/jpeg"
	case "png":
		return ".png", "image/png"
	case "gif":
		return ".gif", "image/gif"
	case "webp":
		return ".webp", "image/webp"
	}
	return "", ""
}

// apiFormatMatches compares a reported canonical format with the bytes-derived
// staging type. Unknown reported formats are left alone (bytes still validated).
func apiFormatMatches(format, ext, mime string) bool {
	switch format {
	case "jpg", "jpeg":
		return ext == ".jpg" && mime == "image/jpeg"
	case "png":
		return ext == ".png" && mime == "image/png"
	case "gif":
		return ext == ".gif" && mime == "image/gif"
	case "webp":
		return ext == ".webp" && mime == "image/webp"
	case "mp4":
		return (ext == ".mp4" && mime == "video/mp4") || (ext == ".m4a" && mime == "audio/mp4")
	case "m4v":
		return (ext == ".mp4" || ext == ".m4v") && mime == "video/mp4"
	case "webm":
		return ext == ".webm" && mime == "video/webm"
	case "mov":
		return ext == ".mov" && mime == "video/quicktime"
	case "mkv":
		return ext == ".mkv"
	case "mp3":
		return ext == ".mp3" && mime == "audio/mpeg"
	case "aac":
		return ext == ".aac" && mime == "audio/aac"
	case "m4a":
		return ext == ".m4a" && mime == "audio/mp4"
	case "ogg", "opus":
		return mime == "audio/ogg" && (ext == ".ogg" || ext == ".opus")
	case "flac":
		return ext == ".flac" && mime == "audio/flac"
	case "wav":
		return ext == ".wav" && (mime == "audio/wav" || mime == "audio/wave")
	}
	return true
}

// apiRequestedFormatMatches enforces an explicit YouTube mp3/mp4 request on
// actual bytes, so a provider metadata hint or mismatched body cannot be
// staged under the requested format.
func apiRequestedFormatMatches(format, ext, mime string) bool {
	switch format {
	case "mp3":
		return ext == ".mp3" && mime == "audio/mpeg"
	case "mp4":
		return ext == ".mp4" && mime == "video/mp4"
	}
	return true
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
			strings.HasPrefix(sniff, "image/gif") || strings.HasPrefix(sniff, "image/webp") || apiIsWebP(data)
	case ModeAudio:
		if bytes.HasPrefix(data, []byte("ID3")) || bytes.HasPrefix(data, []byte("OggS")) ||
			bytes.HasPrefix(data, []byte("fLaC")) || apiIsMP3Frame(data) || apiIsAACADTS(data) ||
			hasMP4Brand(data) {
			return true
		}
		return strings.HasPrefix(sniff, "audio/") && !strings.Contains(sniff, "html") &&
			!strings.HasPrefix(sniff, "audio/mpeg")
	default:
		return strings.HasPrefix(sniff, "video/") || hasMP4Brand(data)
	}
}

func hasMP4Brand(data []byte) bool {
	return len(data) >= 12 && string(data[4:8]) == "ftyp"
}
