// download_extra_cmds.go — bounded parity for the remaining v1 downloader.js
// handlers: MediaFire (mediafire), Spotify (spotify), GitHub archive
// (gitclone), the YouTube format picker (ytdl) and the owner yt-dlp status
// card (ytdlpstatus). New-file scope only: the parent patch owns registration
// ordering/costs. Every network read goes through the package's SSRF-safe seams
// (public-URL validation, per-hop redirect re-validation, dial-time IP pin);
// payloads are read into a bounded RAM buffer (<=200 MB) and sent from it, and
// nothing is executed except a discrete, bounded `yt-dlp --version` when the
// owner asks for it.
package commands

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/document"
	"github.com/imlangley/rhinzero-go/internal/media/tts"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// maxSpotifyInfoBytes bounds the RhinAPI download.social JSON reply.
const maxSpotifyInfoBytes = 1 << 20

// extraFetchGet is the package default SSRF-safe GET seam; tests replace it
// with a fake so every case here stays offline.
var extraFetchGet func(ctx context.Context, rawURL string, maxBytes int64, acceptRe *regexp.Regexp) ([]byte, error) = httpGetBounded

// extraLookPath is the tool-presence seam for the owner status card; no
// network or install ever happens here.
var extraLookPath = exec.LookPath

var (
	extraHTMLRe  = regexp.MustCompile(`(?i)^text/html`)
	gitHubNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	gitBranchRe  = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)
	gitHubHost   = "github.com"
)

// youtubeHosts is the exact allow-list the picker forwards; nothing else is
// handed to yt-dlp (v1's URLs.formats for this handler).
var youtubeHosts = map[string]struct{}{
	"youtube.com": {}, "www.youtube.com": {}, "m.youtube.com": {},
	"music.youtube.com": {}, "youtube-nocookie.com": {}, "www.youtube-nocookie.com": {},
	"youtu.be": {}, "www.youtu.be": {},
}

// extraDownloader owns the fetch seam for the extra download commands.
type extraDownloader struct {
	deps *Deps
}

func newExtraDownloader(deps *Deps) *extraDownloader { return &extraDownloader{deps: deps} }

// RegisterExtraDownloadCommands registers mediafire, spotify, gitclone,
// ytdl and the owner ytdlpstatus card. The parent calls it after RegisterAll;
// it must not collide with any existing route (proven by the focused test).
func RegisterExtraDownloadCommands(reg *dispatch.Registry, deps *Deps) error {
	e := newExtraDownloader(deps)
	specs := []dispatch.RouteSpec{
		{Name: "mediafire", Aliases: []string{"mediafiredl"}, Category: "download", AllowReaction: true,
			Description: "unduh file dari MediaFire", Handler: e.mediaFireCmd()},
		{Name: "spotify", Aliases: []string{"spotdl", "spodl", "spdl"}, Category: "download", AllowReaction: true,
			Description: "unduh lagu dari Spotify", Handler: e.spotifyCmd()},
		{Name: "gitclone", Category: "download", AllowReaction: true,
			Description: "unduh arsip repo GitHub (zip)", Handler: e.gitCloneCmd()},
		{Name: "ytdl", Aliases: []string{"youtubedl", "youtubedownloader"}, Category: "download",
			Description: "pilih format unduhan YouTube", Handler: e.ytdlPickerCmd()},
		{Name: "ytdlpstatus", Aliases: []string{"ytdlpcek"}, Category: "download",
			Description: "status downloader yt-dlp (owner)", OwnerOnly: true,
			Handler: e.ytdlpStatusCmd()},
	}
	for _, spec := range specs {
		if err := reg.Register(spec); err != nil {
			return err
		}
	}
	return nil
}

// ── shared lifecycle + fetch seams ──────────────────────────────────────────

// extraReact emits one lifecycle reaction. A nil reply surface (bare test wire)
// is ignored; the value is best-effort like every other react in this package.
func extraReact(ctx context.Context, cc *dispatch.CommandContext, emoji string) {
	if cc == nil || cc.Reply == nil {
		return
	}
	_ = cc.Reply.React(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, emoji)
}

// extraReplyText fails if no delivery surface exists; absence is not success.
func extraReplyText(ctx context.Context, cc *dispatch.CommandContext, text string) error {
	if cc == nil || cc.Reply == nil {
		return errors.New("download: reply transport unavailable")
	}
	env := cc.Envelope
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, text)
}

// extraFetchBounded calls the SSRF-safe seam, re-asserts the byte cap, and
// scrubs any URL/key a transport error may echo (sanitizeFetchError keeps the
// innermost cause so errors.Is still matches). SafeFetch already reads cap+1
// and rejects; the cap check here is the same bound at the family boundary, so
// a stream that grew past the cap never reaches the send path as a truncation.
func extraFetchBounded(ctx context.Context, rawURL string, cap int64, acceptRe *regexp.Regexp) ([]byte, error) {
	data, err := extraFetchGet(ctx, rawURL, cap, acceptRe)
	if err != nil {
		err = sanitizeFetchError(err)
		if errors.Is(err, media.ErrPayloadTooLarge) {
			// ReadPayload already reports the exact or minimum size it knows.
			return nil, sizeReject(err)
		}
		return nil, err
	}
	if int64(len(data)) > cap {
		return nil, sizeReject(media.TooLarge(uint64(len(data)), cap))
	}
	return data, nil
}

// ── mediafire ──────────────────────────────────────────────────────────────

const mediaFireUsage = "mediafire <url> - kasih link MediaFire yang mau diunduh ya"

func mediaFireUsageForPrefix(prefix string) string {
	return strings.TrimSpace(uiCommand(prefix+"mediafire <url>") + " - kasih link MediaFire yang mau diunduh ya")
}

// extraDownloadData is the minimal canonical download.social data shape this
// file consumes; it deliberately does not import service packages/types.
type extraDownloadData struct {
	Title     string               `json:"title"`
	Thumbnail string               `json:"thumbnail"`
	Duration  string               `json:"duration"`
	Medias    []extraDownloadMedia `json:"medias"`
	Fields    map[string]any       `json:"fields"`
}

type extraDownloadMedia struct {
	Type   string `json:"type"`
	Format string `json:"format"`
	URL    string `json:"url"`
	Size   int64  `json:"size"`
}

// extraRealMetadata strips the service's empty-slot credit so it is never
// presented as an actual title, author or other upstream fact.
func extraRealMetadata(value string) string {
	value = strings.TrimSpace(value)
	if strings.EqualFold(value, "by rhinzu") || strings.EqualFold(value, "unknown") ||
		strings.EqualFold(value, "n/a") || strings.EqualFold(value, "no title") {
		return ""
	}
	return value
}

func extraFieldString(fields map[string]any, key string) string {
	value, ok := fields[key]
	if !ok {
		return ""
	}
	s, ok := value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func extraFieldScalar(fields map[string]any, key string) string {
	value, ok := fields[key]
	if !ok {
		return ""
	}
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return ""
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	case json.Number:
		return v.String()
	}
	return ""
}

func extraParseSeconds(raw string) (float64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	seconds, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 {
		return 0, false
	}
	return seconds, true
}

func extraReportedSize(raw any) int64 {
	switch v := raw.(type) {
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return 0
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
			return n
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil && f > 0 && f < math.MaxInt64 && f == math.Trunc(f) {
			return int64(f)
		}
		if n, ok := download.ParseMediaFireSize(s); ok {
			return n
		}
	case float64:
		if v > 0 && v < math.MaxInt64 {
			return int64(v)
		}
	case json.Number:
		if n, err := v.Int64(); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

type mediaFireMeta struct {
	URL      string
	Title    string
	Ext      string
	Fallback bool
}

// mediaFireFallbackEligible permits the one RhinAPI fallback only for a
// pre-download page read/extraction failure. Cancellation, oversize, URL guard
// failures and later download/send failures stay on the original path.
func mediaFireFallbackEligible(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, download.ErrOutputTruncated) ||
		errors.Is(err, download.ErrMediaPartial) || errors.Is(err, download.ErrAlbumPartial) {
		return false
	}
	if errors.Is(err, download.ErrFileTooLarge) || errors.Is(err, media.ErrPayloadTooLarge) {
		return false
	}
	var size *media.SizeError
	if errors.As(err, &size) {
		return false
	}
	for _, blocked := range []error{
		download.ErrURLRejected, download.ErrMediaFireBadLink, download.ErrMediaFireTooLarge,
		tools.ErrPrivateAddress,
	} {
		if errors.Is(err, blocked) {
			return false
		}
	}
	return true
}

func (e *extraDownloader) mediaFirePrimaryMeta(ctx context.Context, raw string) (mediaFireMeta, error) {
	page, err := extraFetchBounded(ctx, raw, download.MediaFireMaxHTMLBytes, extraHTMLRe)
	if err != nil {
		return mediaFireMeta{}, err
	}
	file, err := download.ParseMediaFireHTML(page)
	if err != nil {
		return mediaFireMeta{}, err
	}
	if file.SizeBytes > media.MaxDownloadBytes {
		return mediaFireMeta{}, sizeReject(media.TooLarge(uint64(file.SizeBytes), media.MaxDownloadBytes))
	}
	if extraURLValid(file.Link) != nil {
		return mediaFireMeta{}, download.ErrURLRejected
	}
	return mediaFireMeta{URL: file.Link, Title: file.Title, Ext: file.Mime}, nil
}

func (e *extraDownloader) mediaFireFallbackMeta(ctx context.Context, raw string) (mediaFireMeta, error) {
	var data extraDownloadData
	if _, err := e.deps.RhinAPI.Get(ctx, "/v1/download/social", url.Values{
		"platform": {"mediafire"},
		"url":      {raw},
	}, maxSpotifyInfoBytes, &data); err != nil {
		return mediaFireMeta{}, err
	}
	var chosen *extraDownloadMedia
	for i := range data.Medias {
		if strings.TrimSpace(data.Medias[i].URL) != "" {
			chosen = &data.Medias[i]
			break
		}
	}
	if chosen == nil {
		return mediaFireMeta{}, errors.New("mediafire: provider tidak mengembalikan file")
	}
	link := strings.TrimSpace(chosen.URL)
	if extraURLValid(link) != nil {
		return mediaFireMeta{}, download.ErrURLRejected
	}
	size := chosen.Size
	if reported := extraReportedSize(data.Fields["filesize"]); reported > size {
		size = reported
	}
	if size > media.MaxDownloadBytes {
		return mediaFireMeta{}, sizeReject(media.TooLarge(uint64(size), media.MaxDownloadBytes))
	}
	title := extraRealMetadata(extraFieldString(data.Fields, "title"))
	if title == "" {
		title = extraRealMetadata(data.Title)
	}
	return mediaFireMeta{URL: link, Title: title, Fallback: true}, nil
}

func mediaFireZipMagic(data []byte) bool {
	return bytes.HasPrefix(data, []byte("PK\x03\x04")) ||
		bytes.HasPrefix(data, []byte("PK\x05\x06")) ||
		bytes.HasPrefix(data, []byte("PK\x07\x08"))
}

// mediaFireDocumentMime labels the fallback document from actual bytes only:
// PDF/ZIP magic or generic octet-stream. Service media type/format hints never
// turn an arbitrary document into fake video/audio.
func mediaFireDocumentMime(data []byte) string {
	if document.IsPDFBuffer(data) {
		return "application/pdf"
	}
	if mediaFireZipMagic(data) {
		return "application/zip"
	}
	return "application/octet-stream"
}

func mediaFireDocumentName(meta mediaFireMeta, mime string) string {
	name := extraRealMetadata(meta.Title)
	if name == "" {
		if u, err := url.Parse(meta.URL); err == nil {
			base := path.Base(u.Path)
			if base != "." && base != "/" && base != "" {
				if decoded, derr := url.PathUnescape(base); derr == nil {
					base = decoded
				}
				name = base
			}
		}
	}
	name = document.SanitizeMeta(name, "mediafire-file")
	ext := ""
	switch mime {
	case "application/pdf":
		ext = ".pdf"
	case "application/zip":
		ext = ".zip"
	}
	if ext != "" && !strings.EqualFold(filepath.Ext(name), ext) {
		if current := filepath.Ext(name); current != "" {
			name = strings.TrimSuffix(name, current)
		}
		name += ext
	}
	return name
}

func (e *extraDownloader) mediaFireCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		raw := resolveDownloadURL(env.Args, quotedText(env))
		if raw == "" {
			return &dispatch.UsageError{Message: mediaFireUsageForPrefix(prefix)}
		}
		if e.deps.Media == nil {
			return &dispatch.UsageError{Message: downloaderUnavailableMessage}
		}
		if _, ok := e.deps.Media.(DocumentMessenger); !ok {
			return &dispatch.UsageError{Message: "gua belum bisa kirim dokumennya nih"}
		}
		if !urlHostIs(raw, "mediafire.com") || extraURLValid(raw) != nil {
			return &dispatch.UsageError{Message: "link MediaFire-nya ga valid atau ga aman"}
		}
		extraReact(ctx, cc, download.ReactPending)

		meta, err := e.mediaFirePrimaryMeta(ctx, raw)
		if err != nil {
			if !mediaFireFallbackEligible(err) || e.deps.RhinAPI == nil {
				return extraFail(ctx, cc, fmt.Errorf("mediafire: %w", err))
			}
			fallbackMeta, fallbackErr := e.mediaFireFallbackMeta(ctx, raw)
			if fallbackErr != nil {
				return extraFail(ctx, cc, fmt.Errorf("mediafire: %w", errors.Join(err, fallbackErr)))
			}
			meta = fallbackMeta
		}
		// Bounded RAM fetch replaces v1's HEAD probe: the cap is enforced at
		// read time, so an oversized direct link fails before it is sent.
		release, err := media.AcquireDownloadRAM(ctx)
		if err != nil {
			return extraFail(ctx, cc, fmt.Errorf("mediafire: %w", err))
		}
		defer release()
		data, err := extraFetchBounded(ctx, meta.URL, media.MaxDownloadBytes, nil)
		if err != nil {
			return extraFail(ctx, cc, fmt.Errorf("mediafire: %w", err))
		}
		if len(data) == 0 {
			return extraFail(ctx, cc, errors.New("mediafire: file kosong"))
		}
		name := document.SanitizeMeta(meta.Title, "mediafire-file")
		mime := documentMime(meta.Ext)
		if meta.Fallback {
			mime = mediaFireDocumentMime(data)
			name = mediaFireDocumentName(meta, mime)
		}
		cc.MarkNoRetry()
		if err := e.deps.sendDownloadDocumentData(ctx, env.ChatJID, env.MessageID, name, mime, "", data); err != nil {
			return extraFail(ctx, cc, fmt.Errorf("mediafire send: %w", err))
		}
		cc.MarkEffect()
		extraReact(ctx, cc, download.ReactSuccess)
		return nil
	}
}

// extraFail marks the command media-failed, emits the terminal error reaction,
// and hands the wrapped cause back to the dispatcher (refund once). Callers
// never emit the success reaction on this path.
func extraFail(ctx context.Context, cc *dispatch.CommandContext, err error) error {
	cc.MarkMediaFailed()
	extraReact(ctx, cc, download.ReactError)
	return err
}

// ── spotify ────────────────────────────────────────────────────────────────

const spotifyUsage = "spotify <url> - kasih link lagu Spotify yang mau diunduh ya"

func spotifyUsageForPrefix(prefix string) string {
	return strings.TrimSpace(uiCommand(prefix+"spotify <url>") + " - kasih link lagu Spotify yang mau diunduh ya")
}

// spotifyUnavailableHint is the regular-member copy when the shared RhinAPI
// client is absent. It names the feature, never the env variable.
const spotifyUnavailableHint = "unduh lagu spotify-nya belum aktif nih, bilang owner ya buat ngaktifinnya"

// spotifyTrack is the local card/document view built from the canonical
// download.social data+fields. TrackDuration follows v1's seconds policy using
// the raw service track_duration when reported; DurationKnown distinguishes an
// absent duration from a real 0.
type spotifyTrack struct {
	DownloadURL        string          `json:"-"`
	TrackName          string          `json:"-"`
	Artists            json.RawMessage `json:"-"`
	AlbumName          string          `json:"-"`
	AlbumImageURL      string          `json:"-"`
	AlbumReleaseDate   string          `json:"-"`
	TrackDuration      float64         `json:"-"`
	TrackDurationKnown bool            `json:"-"`
	TrackPopularity    json.RawMessage `json:"-"`
	TrackURL           string          `json:"-"`
	Format             string          `json:"-"`
}

func spotifyCanonicalAudio(data extraDownloadData) (extraDownloadMedia, bool) {
	for _, item := range data.Medias {
		if strings.TrimSpace(item.URL) == "" {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(item.Type))
		if kind == "audio" || strings.HasPrefix(kind, "audio/") {
			return item, true
		}
	}
	for _, item := range data.Medias {
		if strings.TrimSpace(item.URL) != "" && strings.TrimSpace(item.Type) == "" {
			return item, true
		}
	}
	return extraDownloadMedia{}, false
}

func spotifyTrackFromCanonical(data extraDownloadData, chosen extraDownloadMedia) spotifyTrack {
	fields := data.Fields
	title := extraRealMetadata(extraFieldString(fields, "title"))
	if title == "" {
		title = extraRealMetadata(data.Title)
	}
	author := extraRealMetadata(extraFieldString(fields, "author"))
	var artists json.RawMessage
	if author != "" {
		if raw, err := json.Marshal(author); err == nil {
			artists = raw
		}
	}
	popularity := extraRealMetadata(extraFieldScalar(fields, "track_popularity"))
	var popularityRaw json.RawMessage
	if popularity != "" {
		if raw, err := json.Marshal(popularity); err == nil {
			popularityRaw = raw
		}
	}
	duration, durationKnown := extraParseSeconds(extraFieldScalar(fields, "track_duration"))
	if !durationKnown {
		duration, durationKnown = extraParseSeconds(data.Duration)
	}
	thumbnail := strings.TrimSpace(data.Thumbnail)
	if thumbnail == "" {
		thumbnail = extraFieldString(fields, "thumbnail")
	}
	return spotifyTrack{
		DownloadURL:        strings.TrimSpace(chosen.URL),
		TrackName:          title,
		Artists:            artists,
		AlbumName:          extraRealMetadata(extraFieldString(fields, "album_name")),
		AlbumImageURL:      thumbnail,
		AlbumReleaseDate:   extraRealMetadata(extraFieldString(fields, "album_release_date")),
		TrackDuration:      duration,
		TrackDurationKnown: durationKnown,
		TrackPopularity:    popularityRaw,
		TrackURL:           extraRealMetadata(extraFieldString(fields, "track_url")),
		Format:             strings.ToLower(strings.TrimPrefix(strings.TrimSpace(chosen.Format), ".")),
	}
}

func (e *extraDownloader) spotifyCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		raw := resolveDownloadURL(env.Args, quotedText(env))
		if raw == "" {
			return &dispatch.UsageError{Message: spotifyUsageForPrefix(prefix)}
		}
		if e.deps.RhinAPI == nil {
			return &dispatch.UsageError{Message: spotifyUnavailableHint}
		}
		if e.deps.Media == nil {
			return &dispatch.UsageError{Message: downloaderUnavailableMessage}
		}
		if !strings.Contains(raw, "://") {
			return &dispatch.UsageError{Message: uiCommand(prefix+"spotify") + " butuh link lagu Spotify, bukan kata kunci; contoh " + uiCommand(prefix+"spotify https://open.spotify.com/track/...")}
		}
		if !urlHostIs(raw, "spotify.com") || extraURLValid(raw) != nil {
			return &dispatch.UsageError{Message: "link Spotify-nya ga valid atau ga aman"}
		}
		extraReact(ctx, cc, download.ReactPending)

		var data extraDownloadData
		if _, err := e.deps.RhinAPI.Get(ctx, "/v1/download/social", url.Values{
			"platform": {"spotify"},
			"url":      {raw},
		}, maxSpotifyInfoBytes, &data); err != nil {
			return extraFail(ctx, cc, fmt.Errorf("spotify: %w", err))
		}
		chosen, ok := spotifyCanonicalAudio(data)
		if !ok {
			return extraFail(ctx, cc, errors.New("spotify: provider tidak mengembalikan audio"))
		}
		if extraURLValid(chosen.URL) != nil {
			return extraFail(ctx, cc, fmt.Errorf("spotify: %w", download.ErrURLRejected))
		}
		track := spotifyTrackFromCanonical(data, chosen)
		// Bounded RAM fetch: 200 MB max for the file, with the full body kept
		// for the send. Only a 512-byte header is used for sniffing; a 200
		// JSON/HTML limiter body must never be shipped as audio/document.
		release, err := media.AcquireDownloadRAM(ctx)
		if err != nil {
			return extraFail(ctx, cc, fmt.Errorf("spotify: %w", err))
		}
		defer release()
		audio, err := extraFetchBounded(ctx, track.DownloadURL, media.MaxDownloadBytes, nil)
		if err != nil {
			return extraFail(ctx, cc, fmt.Errorf("spotify: %w", err))
		}
		if len(audio) == 0 {
			return extraFail(ctx, cc, fmt.Errorf("spotify: %w", errNotAudio))
		}
		head := audio
		if len(head) > 512 {
			head = head[:512]
		}
		if spotifyBodyIsText(head) {
			return extraFail(ctx, cc, fmt.Errorf("spotify: %w", errNotAudio))
		}
		info := formatSpotifyTrack(&track)
		probe := head
		if len(audio) <= media.MaxInlineImageAudioBytes {
			// The full body is required: wa.ValidateInlineAudio is the exact
			// send-path parser (MPEG/WAV/OGG/MP4, including a moov box at the
			// end of a generic MP4). Only its success may reach the info card
			// and SendAudio; any error falls back to one document.
			if _, err := wa.ValidateInlineAudio(audio, false); err == nil {
				cc.MarkNoRetry()
				if err := extraReplyText(ctx, cc, info); err != nil {
					return extraFail(ctx, cc, fmt.Errorf("spotify info: %w", err))
				}
				cc.MarkEffect()
				if err := e.deps.Media.SendAudio(ctx, env.ChatJID, env.MessageID, audio, false); err != nil {
					return extraFail(ctx, cc, fmt.Errorf("spotify send: %w", err))
				}
				cc.MarkEffect()
				extraReact(ctx, cc, download.ReactSuccess)
				return nil
			}
			probe = audio
		}
		// Above the inline cap the capped parser is not proof of playability.
		// Document metadata comes from the known magic, canonical format or a
		// cautious URL extension.
		mime := spotifyDocMime(&track, probe)
		name := spotifyFileName(&track, mime)
		cc.MarkNoRetry()
		if err := e.deps.sendDownloadDocumentData(ctx, env.ChatJID, env.MessageID, name, mime, info, audio); err != nil {
			return extraFail(ctx, cc, fmt.Errorf("spotify send: %w", err))
		}
		cc.MarkEffect()
		extraReact(ctx, cc, download.ReactSuccess)
		return nil
	}
}

// spotifyBodyIsText rejects an HTML/JSON/text body so it is never shipped as a
// document. tts.IsAudio covers the common audio magic; an unknown binary audio
// container (FLAC, for example) is not textual and stays a document candidate.
func spotifyBodyIsText(head []byte) bool {
	if tts.IsAudio(head) {
		return false
	}
	ct := http.DetectContentType(head)
	if strings.HasPrefix(ct, "text/") {
		return true
	}
	switch ct {
	case "application/json", "application/xml", "application/javascript":
		return true
	}
	trimmed := bytes.TrimSpace(head)
	return len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[')
}

// spotifyAudioMime names a known audio container from magic/sniff for document
// metadata only; it is never proof that wa.ValidateInlineAudio would accept it.
// The MPEG frame-sync lead is claimed narrowly: tts.IsMP3 (ID3 or strict
// Layer III) for MP3, a 12-bit ADTS sync for AAC, and nothing for Layer I/II
// or reserved-version sync, so sniffing can never relabel those as MP3.
func spotifyAudioMime(data []byte) string {
	switch {
	case tts.IsMP3(data):
		return "audio/mpeg"
	case spotifyIsAACADTS(data):
		return "audio/aac"
	case len(data) >= 4 && string(data[:4]) == "OggS":
		return "audio/ogg"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WAVE":
		return "audio/wave"
	case len(data) >= 12 && string(data[4:8]) == "ftyp":
		return "audio/mp4"
	case len(data) >= 4 && string(data[:4]) == "fLaC":
		return "audio/flac"
	}
	if spotifyIsMPEGFrameSync(data) {
		return ""
	}
	if ct := http.DetectContentType(data); strings.HasPrefix(ct, "audio/") {
		return ct
	}
	return ""
}

// spotifyIsAACADTS reports an ADTS AAC frame sync: the 12-bit sync lead with
// the layer bits zero, which share the 0xFF sync byte with MPEG audio.
func spotifyIsAACADTS(data []byte) bool {
	return len(data) >= 2 && data[0] == 0xFF && data[1]&0xF0 == 0xF0 && (data[1]>>1)&0x03 == 0x00
}

// spotifyIsMPEGFrameSync reports the 11-bit MPEG audio frame sync lead.
func spotifyIsMPEGFrameSync(data []byte) bool {
	return len(data) >= 2 && data[0] == 0xFF && data[1]&0xE0 == 0xE0
}

// spotifyDocMime prefers actual bytes (strict MP3/AAC/container magic), then
// the canonical reported format only when it agrees with the bytes — a
// canonical mp3 claim over AAC/Layer II/unknown bytes never produces a fake
// .mp3 document — then a known URL extension under the same check, then the
// generic document type. Actual ADTS/Layer I/II magic keeps its real
// audio/aac (or octet-stream for Layer I/II) label.
func spotifyDocMime(t *spotifyTrack, data []byte) string {
	if m := spotifyAudioMime(data); m != "" {
		return m
	}
	if !spotifyIsMPEGFrameSync(data) {
		if m := spotifyFormatMimeCompat(t.Format, data); m != "" {
			return m
		}
		if m := spotifyURLMimeCompat(t.DownloadURL, data); m != "" {
			return m
		}
	}
	return "application/octet-stream"
}

// spotifyFormatMimeCompat returns a canonical-format MIME only when the bytes
// do not contradict it: MP3 claims require strict Layer III bytes, AAC claims
// require ADTS bytes, and any other claimed audio format requires the bytes
// to sniff as that same container.
func spotifyFormatMimeCompat(format string, data []byte) string {
	m := spotifyFormatMime(format)
	if m == "" {
		return ""
	}
	if sniffed := spotifyAudioMime(data); sniffed != "" {
		return sniffed
	}
	switch m {
	case "audio/mpeg":
		return "" // strict MP3 bytes were already checked above
	case "audio/aac":
		return "" // an unverified AAC claim is not ADTS evidence
	}
	if !spotifyIsMPEGFrameSync(data) {
		return m
	}
	return ""
}

// spotifyURLMimeCompat is spotifyFormatMimeCompat for the media URL extension.
func spotifyURLMimeCompat(raw string, data []byte) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return spotifyFormatMimeCompat(strings.TrimPrefix(filepath.Ext(u.Path), "."), data)
}

func spotifyFormatMime(format string) string {
	switch strings.ToLower(strings.TrimPrefix(strings.TrimSpace(format), ".")) {
	case "mp3":
		return "audio/mpeg"
	case "m4a", "mp4":
		return "audio/mp4"
	case "ogg", "opus":
		return "audio/ogg"
	case "flac":
		return "audio/flac"
	case "wav":
		return "audio/wave"
	case "aac":
		return "audio/aac"
	}
	return ""
}

// spotifyFileName names the original audio from the provider URL stem when it
// carries a known audio extension, else from the track title, always using the
// real container extension (an Ogg body is never labelled .mp3).
func spotifyFileName(t *spotifyTrack, mime string) string {
	ext := spotifyAudioExt(mime)
	if u, err := url.Parse(t.DownloadURL); err == nil {
		base := filepath.Base(u.Path)
		if base != "." && base != "/" {
			if stem, ok := spotifyAudioStem(base); ok {
				return document.SanitizeMeta(stem, "spotify") + ext
			}
		}
	}
	name := document.SanitizeMeta(t.TrackName, "spotify")
	if stem, ok := spotifyAudioStem(name); ok {
		name = stem
	}
	return name + ext
}

func spotifyAudioExt(mime string) string {
	switch mime {
	case "audio/mpeg":
		return ".mp3"
	case "audio/ogg":
		return ".ogg"
	case "audio/flac":
		return ".flac"
	case "audio/wave", "audio/wav":
		return ".wav"
	case "audio/mp4":
		return ".m4a"
	case "audio/aac":
		return ".aac"
	default:
		if sub := strings.TrimPrefix(mime, "audio/"); sub != mime && sub != "" {
			return "." + sub
		}
		return ".bin"
	}
}

// spotifyAudioStem strips one known audio extension so the real container
// extension can be appended exactly once.
func spotifyAudioStem(name string) (string, bool) {
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".mp3", ".m4a", ".mp4", ".ogg", ".opus", ".flac", ".wav", ".aac":
		return strings.TrimSuffix(name, filepath.Ext(name)), true
	}
	return name, false
}

// errNotAudio is the sentinel for a provider body that opens as neither a
// known audio container nor anything sendable as audio.
var errNotAudio = errors.New("spotify: respons provider bukan audio")

func formatSpotifyTrack(t *spotifyTrack) string {
	// Missing optional fields are omitted instead of printed as "-".
	rows := []string{}
	if v := strings.TrimSpace(t.TrackName); v != "" {
		rows = append(rows, uiFact("lagu", v))
	}
	if v := spotifyArtists(t.Artists); v != "" {
		rows = append(rows, uiFact("penyanyi", v))
	}
	if v := strings.TrimSpace(t.AlbumName); v != "" {
		rows = append(rows, uiFact("album", v))
	}
	if v := strings.TrimSpace(t.AlbumReleaseDate); v != "" {
		rows = append(rows, uiFact("rilis", v))
	}
	if t.TrackDurationKnown {
		seconds := int64(t.TrackDuration)
		if seconds < 0 {
			seconds = 0
		}
		rows = append(rows, uiFact("durasi", fmt.Sprintf("%d:%02d", (seconds%3600)/60, seconds%60)))
	}
	if v := strings.TrimSpace(spotifyScalar(t.TrackPopularity)); v != "" {
		rows = append(rows, uiFact("popularitas", v))
	}
	if v := strings.TrimSpace(t.TrackURL); v != "" {
		rows = append(rows, uiFact("link", v))
	}
	return uiCard("SPOTIFY", rows...)
}

func spotifyArtists(raw json.RawMessage) string {
	var list []string
	if json.Unmarshal(raw, &list) == nil && len(list) > 0 {
		return strings.Join(list, ", ")
	}
	return spotifyScalar(raw)
}

func spotifyScalar(raw json.RawMessage) string {
	raw = []byte(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

// ── gitclone ───────────────────────────────────────────────────────────────

const gitCloneUsage = "gitclone https://github.com/owner/repo - kasih link repo GitHub ya"

func gitCloneUsageForPrefix(prefix string) string {
	return strings.TrimSpace(uiCommand(prefix+"gitclone https://github.com/owner/repo") + " - kasih link repo GitHub ya")
}

func (e *extraDownloader) gitCloneCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		raw := resolveDownloadURL(env.Args, quotedText(env))
		if raw == "" {
			return &dispatch.UsageError{Message: gitCloneUsageForPrefix(prefix)}
		}
		owner, repo, err := parseGitHubRepo(raw)
		if err != nil {
			return &dispatch.UsageError{Message: gitCloneUsageForPrefix(prefix)}
		}
		if e.deps.Media == nil {
			return &dispatch.UsageError{Message: downloaderUnavailableMessage}
		}
		if _, ok := e.deps.Media.(DocumentMessenger); !ok {
			return &dispatch.UsageError{Message: "gua belum bisa kirim dokumennya nih"}
		}
		extraReact(ctx, cc, download.ReactPending)

		info, err := extraFetchBounded(ctx, "https://api.github.com/repos/"+owner+"/"+repo, maxSpotifyInfoBytes, nil)
		if err != nil {
			return extraFail(ctx, cc, fmt.Errorf("gitclone: %w", err))
		}
		var meta struct {
			DefaultBranch string `json:"default_branch"`
		}
		if err := json.Unmarshal(info, &meta); err != nil {
			return extraFail(ctx, cc, fmt.Errorf("gitclone: respons GitHub tidak valid: %w", err))
		}
		branch := strings.TrimSpace(meta.DefaultBranch)
		if !validGitBranch(branch) {
			return extraFail(ctx, cc, errors.New("gitclone: default branch repository tidak ditemukan"))
		}
		archiveURL := "https://codeload.github.com/" + owner + "/" + repo + "/zip/refs/heads/" + url.PathEscape(branch)
		release, err := media.AcquireDownloadRAM(ctx)
		if err != nil {
			return extraFail(ctx, cc, fmt.Errorf("gitclone: %w", err))
		}
		defer release()
		archive, err := extraFetchBounded(ctx, archiveURL, media.MaxDownloadBytes, nil)
		if err != nil {
			return extraFail(ctx, cc, fmt.Errorf("gitclone: %w", err))
		}
		if !validZipArchive(archive) {
			return extraFail(ctx, cc, errors.New("gitclone: respons bukan arsip zip utuh"))
		}
		// The bounded RAM archive is validated, never extracted locally.
		if err := e.deps.sendDownloadDocumentData(ctx, env.ChatJID, env.MessageID, repo+".zip", "application/zip", "", archive); err != nil {
			return extraFail(ctx, cc, fmt.Errorf("gitclone send: %w", err))
		}
		extraReact(ctx, cc, download.ReactSuccess)
		return nil
	}
}

// parseGitHubRepo is the strict trust boundary: github.com only, exactly two
// path segments (owner/repo, optional trailing ".git"), no credentials, port,
// query, fragment or extra path (traversal). v1 only ever uses the first two
// segments, so `.../owner/repo/tree/x` is rejected rather than silently
// truncated.
func parseGitHubRepo(raw string) (owner, repo string, err error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", "", errors.New("gitclone: invalid url")
	}
	if s := strings.ToLower(u.Scheme); s != "http" && s != "https" {
		return "", "", errors.New("gitclone: unsupported scheme")
	}
	if !strings.EqualFold(u.Host, gitHubHost) {
		return "", "", errors.New("gitclone: not github")
	}
	if u.User != nil || u.Port() != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", "", errors.New("gitclone: credentials/port/query not allowed")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 2 {
		return "", "", errors.New("gitclone: expected owner/repo")
	}
	owner = parts[0]
	repo = strings.TrimSuffix(parts[1], ".git")
	if !gitHubNameRe.MatchString(owner) || !gitHubNameRe.MatchString(repo) ||
		owner == "." || owner == ".." || repo == "." || repo == ".." {
		return "", "", errors.New("gitclone: invalid name")
	}
	return owner, repo, nil
}

func validGitBranch(branch string) bool {
	if branch == "" || len(branch) > 200 || strings.Contains(branch, "..") {
		return false
	}
	return gitBranchRe.MatchString(branch)
}

// validZipArchive parses the zip central directory with archive/zip. Nothing
// is decompressed or extracted: a 4-byte "PK\x03\x04" header followed by
// garbage is not a valid archive and is rejected; a real archive — including
// an empty one — passes.
func validZipArchive(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return false
	}
	_ = zr // central directory validated; entries deliberately not read
	return true
}

// ── ytdl picker ────────────────────────────────────────────────────────────

const ytdlUsage = "ytdl <url> [mp3|m4a|mp4|vn] - kasih link YouTube + format ya"

func ytdlUsageForPrefix(prefix string) string {
	return strings.TrimSpace(uiCommand(prefix+"ytdl <url> [mp3|m4a|mp4|vn]") + " - kasih link YouTube + format ya")
}

// ytdlPickerCmd is the text-first port of v1's interactive picker: the bare
// URL replies with explicit follow-up commands (UsageError: no work yet, so the
// dispatcher refunds and sends exactly one hint), and a typed format routes
// through the existing queue front-end once — never by re-entering a handler,
// so the typed trigger is charged exactly once. Only an exact YouTube host with
// no credentials/port is ever accepted or echoed.
func (e *extraDownloader) ytdlPickerCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		raw := resolveDownloadURL(env.Args, quotedText(env))
		if raw == "" {
			return &dispatch.UsageError{Message: ytdlUsageForPrefix(prefix)}
		}
		canonical, ok := parseYouTubeURL(raw)
		if !ok {
			// Never echo the raw string back: a credentialed/unexpected URL
			// must not be reflected into user-visible text.
			return &dispatch.UsageError{Message: "link YouTube-nya ga valid atau ga aman"}
		}
		mode := ytdlModeToken(env.Args)
		if mode == "" {
			return &dispatch.UsageError{Message: ytdlPickerText(canonical, prefix)}
		}
		plan, ok := planForYTDLMode(mode)
		if !ok {
			return &dispatch.UsageError{Message: ytdlPickerText(canonical, prefix)}
		}
		cc.Envelope.Args = []string{canonical, mode}
		return e.deps.runDownload(ctx, cc, e.deps.Queue, plan, usageForPlan(plan, prefix))
	}
}

// parseYouTubeURL accepts only an exact YouTube-family host with no embedded
// credentials and no explicit port, and returns the cleaned URL to echo/route.
func parseYouTubeURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", false
	}
	if s := strings.ToLower(u.Scheme); s != "http" && s != "https" {
		return "", false
	}
	if u.User != nil || u.Port() != "" {
		return "", false
	}
	if _, ok := youtubeHosts[strings.ToLower(u.Hostname())]; !ok {
		return "", false
	}
	return u.String(), true
}

// ytdlModeToken finds the first non-URL argument that names a format.
func ytdlModeToken(args []string) string {
	for _, arg := range args {
		lower := strings.ToLower(strings.TrimSpace(arg))
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
			continue
		}
		switch lower {
		case "mp3", "m4a", "audio", "song", "music", "vn", "mp4", "video":
			return lower
		}
	}
	return ""
}

func planForYTDLMode(mode string) (downloadPlan, bool) {
	switch mode {
	case "mp3":
		return planForCommand("ytmp3"), true
	case "m4a", "audio", "song", "music":
		return planForCommand("ytm4a"), true
	case "vn":
		return planForCommand("playvn"), true
	case "mp4", "video":
		return planForCommand("ytmp4"), true
	}
	return downloadPlan{}, false
}

func ytdlPickerText(raw string, prefixes ...string) string {
	prefix := "."
	if len(prefixes) > 0 {
		prefix = menuPrefix(prefixes[0])
	}
	return uiJoin(
		uiCard("YOUTUBE DOWNLOAD", uiFact("url", raw)),
		"pilih formatnya ya:",
		uiSteps(
			uiCommand(prefix+"ytdl "+raw+" mp3")+" - audio MP3 (dokumen)",
			uiCommand(prefix+"ytdl "+raw+" m4a")+" - audio M4A",
			uiCommand(prefix+"ytdl "+raw+" mp4")+" - video MP4",
			uiCommand(prefix+"ytdl "+raw+" vn")+" - voice note",
		),
	)
}

// ── ytdlpstatus (owner) ────────────────────────────────────────────────────

// ytdlpStatusCmd reports the real local state: binary via LookPath, worker/queue
// load from the live Queue, and a discrete bounded `--version` only when asked.
// A missing ffmpeg is reported as "missing" (never a false "system"), and a
// failed/canceled version probe fails the command instead of faking "ready".
// No network and no install.
func (e *extraDownloader) ytdlpStatusCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err // no LookPath, no subprocess on a dead context
		}
		env := cc.Envelope
		binary, lookErr := extraLookPath(download.YTDLPBinary)
		if lookErr != nil || binary == "" {
			return &dispatch.UsageError{Message: "alat unduhnya belum ada di sini nih"}
		}
		version := ""
		if len(env.Args) > 0 && strings.EqualFold(strings.TrimSpace(env.Args[0]), "version") {
			out, _, err := downloadExec().Run(ctx, download.ExecOptions{
				Binary: binary, Args: []string{"--version"}, Timeout: 5000, OutputCap: 4096,
			})
			if err != nil {
				return fmt.Errorf("ytdlpstatus: versi yt-dlp: %w", err)
			}
			version = firstLine(out)
			if version == "" {
				return errors.New("ytdlpstatus: versi yt-dlp kosong")
			}
		}
		ffmpeg := "missing"
		if p, err := extraLookPath("ffmpeg"); err == nil && p != "" {
			ffmpeg = p
		}
		concurrency := download.DefaultConcurrency
		if e.deps.Env != nil && e.deps.Env.YTDLPConcurrency > 0 {
			concurrency = e.deps.Env.YTDLPConcurrency
		}
		queue := "belum tersambung"
		if e.deps.Queue != nil {
			st := e.deps.Queue.Status()
			queue = fmt.Sprintf("%d antri / maks %d (%d aktif)", st.Queued, st.Max, st.Active)
		}
		lines := []string{uiFact("yt-dlp", "siap"), uiFact("program", binary)}
		if version != "" {
			lines = append(lines, uiFact("versi", version))
		}
		lines = append(lines,
			uiFact("ffmpeg", ffmpeg),
			uiFact("batas", fmt.Sprintf("unduh %s (satu file) / kirim langsung %s / buffer %s / dokumen %s",
				media.LimitLabel(planVideo.maxBytes), media.LimitLabel(maxInlineVideoBytes),
				media.LimitLabel(maxDownloadBytes), media.LimitLabel(maxDocumentBytes))),
			uiFact("worker", fmt.Sprint(concurrency)),
			uiFact("antrean", queue),
		)
		return extraReplyText(ctx, cc, uiCard("status unduhan", lines...))
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// ── shared helpers ──────────────────────────────────────────────────────────

// extraURLValid is the cheap trust-boundary pre-check (no DNS); SafeFetch
// re-validates and pins every resolved address at fetch time. Embedded
// credentials and an explicit port are refused here too, since the queue's
// lighter validator only looks at scheme/host.
func extraURLValid(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.Port() != "" {
		return download.ErrURLRejected
	}
	if err := download.ValidatePublicURL(raw); err != nil {
		return download.ErrURLRejected
	}
	return nil
}

func urlHostIs(raw string, hosts ...string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, want := range hosts {
		if host == want || strings.HasSuffix(host, "."+want) {
			return true
		}
	}
	return false
}

func quotedText(env ingest.Envelope) string {
	if env.Quoted != nil {
		return env.Quoted.Text
	}
	return ""
}

func documentMime(ext string) string {
	switch strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ext), ".")) {
	case "zip":
		return "application/zip"
	case "pdf":
		return "application/pdf"
	case "mp3":
		return "audio/mpeg"
	case "mp4":
		return "video/mp4"
	case "jpg", "jpeg":
		return "image/jpeg"
	case "png":
		return "image/png"
	case "txt":
		return "text/plain"
	default:
		return "application/octet-stream"
	}
}
