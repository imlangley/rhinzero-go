// download_extra_cmds.go — bounded parity for the remaining v1 downloader.js
// handlers: MediaFire (.mediafire), Spotify (.spotify), GitHub archive
// (.gitclone), the YouTube format picker (.ytdl) and the owner yt-dlp status
// card (.ytdlpstatus). New-file scope only: the parent patch owns registration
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
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/document"
	"github.com/imlangley/rhinzero-go/internal/media/tts"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// maxSpotifyInfoBytes bounds the provider JSON reply.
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

// RegisterExtraDownloadCommands registers .mediafire, .spotify, .gitclone,
// .ytdl and the owner .ytdlpstatus card. The parent calls it after RegisterAll;
// it must not collide with any existing route (proven by the focused test).
func RegisterExtraDownloadCommands(reg *dispatch.Registry, deps *Deps) error {
	e := newExtraDownloader(deps)
	specs := []dispatch.RouteSpec{
		{Name: "mediafire", Aliases: []string{"mediafiredl"}, Category: "download", AllowReaction: true,
			Description: "Unduh file dari MediaFire", Handler: e.mediaFireCmd()},
		{Name: "spotify", Aliases: []string{"spotdl", "spodl", "spdl"}, Category: "download", AllowReaction: true,
			Description: "Unduh lagu dari Spotify", Handler: e.spotifyCmd()},
		{Name: "gitclone", Category: "download", AllowReaction: true,
			Description: "Unduh arsip repo GitHub (zip)", Handler: e.gitCloneCmd()},
		{Name: "ytdl", Aliases: []string{"youtubedl", "youtubedownloader"}, Category: "download",
			Description: "Pilih format unduhan YouTube", Handler: e.ytdlPickerCmd()},
		{Name: "ytdlpstatus", Aliases: []string{"ytdlpcek"}, Category: "download",
			Description: "Status downloader yt-dlp (owner)", OwnerOnly: true,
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

// ── .mediafire ──────────────────────────────────────────────────────────────

const mediaFireUsage = "`.mediafire <url>` - kasih link MediaFire yang mau diunduh ya"

func (e *extraDownloader) mediaFireCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		env := cc.Envelope
		raw := resolveDownloadURL(env.Args, quotedText(env))
		if raw == "" {
			return &dispatch.UsageError{Message: mediaFireUsage}
		}
		if e.deps.Media == nil {
			return &dispatch.UsageError{Message: downloaderUnavailableMessage}
		}
		if _, ok := e.deps.Media.(DocumentMessenger); !ok {
			return &dispatch.UsageError{Message: "adapter belum bisa kirim dokumen"}
		}
		if !urlHostIs(raw, "mediafire.com") || extraURLValid(raw) != nil {
			return &dispatch.UsageError{Message: "link MediaFire-nya ga valid atau ga aman"}
		}
		extraReact(ctx, cc, download.ReactPending)

		page, err := extraFetchBounded(ctx, raw, download.MediaFireMaxHTMLBytes, extraHTMLRe)
		if err != nil {
			return extraFail(ctx, cc, fmt.Errorf("mediafire: %w", err))
		}
		file, err := download.ParseMediaFireHTML(page)
		if err != nil {
			return extraFail(ctx, cc, fmt.Errorf("mediafire: %w", err))
		}
		if file.SizeBytes > media.MaxDownloadBytes {
			return extraFail(ctx, cc, fmt.Errorf("mediafire: %w", sizeReject(media.TooLarge(uint64(file.SizeBytes), media.MaxDownloadBytes))))
		}
		if extraURLValid(file.Link) != nil {
			return extraFail(ctx, cc, fmt.Errorf("mediafire: %w", download.ErrURLRejected))
		}
		// Bounded RAM fetch replaces v1's HEAD probe: the cap is enforced at
		// read time, so an oversized direct link fails before it is sent.
		release, err := media.AcquireDownloadRAM(ctx)
		if err != nil {
			return extraFail(ctx, cc, fmt.Errorf("mediafire: %w", err))
		}
		defer release()
		data, err := extraFetchBounded(ctx, file.Link, media.MaxDownloadBytes, nil)
		if err != nil {
			return extraFail(ctx, cc, fmt.Errorf("mediafire: %w", err))
		}
		if len(data) == 0 {
			return extraFail(ctx, cc, errors.New("mediafire: file kosong"))
		}
		name := document.SanitizeMeta(file.Title, "mediafire-file")
		if err := e.deps.sendDownloadDocumentData(ctx, env.ChatJID, env.MessageID, name, documentMime(file.Mime), "", data); err != nil {
			return extraFail(ctx, cc, fmt.Errorf("mediafire send: %w", err))
		}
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

// ── .spotify ────────────────────────────────────────────────────────────────

const spotifyUsage = "`.spotify <url>` - kasih link lagu Spotify yang mau diunduh ya"

// spotifyUnavailableHint is the regular-member copy when the provider
// credential is absent. It names the feature, never the env variable.
const spotifyUnavailableHint = "fitur Spotify belum aktif. hubungi owner buat mengaktifkannya."

// spotifyTrack mirrors the v1 provider payload (downloader.js:852): `data`
// carries downloadUrl, trackName, artists (array or string), albumName,
// albumImageUrl, albumReleaseDate, trackDuration (SECONDS), trackPopularity and
// trackUrl.
type spotifyTrack struct {
	DownloadURL      string          `json:"downloadUrl"`
	TrackName        string          `json:"trackName"`
	Artists          json.RawMessage `json:"artists"`
	AlbumName        string          `json:"albumName"`
	AlbumImageURL    string          `json:"albumImageUrl"`
	AlbumReleaseDate string          `json:"albumReleaseDate"`
	TrackDuration    float64         `json:"trackDuration"`
	TrackPopularity  json.RawMessage `json:"trackPopularity"`
	TrackURL         string          `json:"trackUrl"`
}

func (e *extraDownloader) spotifyCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		env := cc.Envelope
		raw := resolveDownloadURL(env.Args, quotedText(env))
		if raw == "" {
			return &dispatch.UsageError{Message: spotifyUsage}
		}
		base, key, ok := (&utilRegistry{deps: e.deps}).xterm()
		if !ok {
			return &dispatch.UsageError{Message: spotifyUnavailableHint}
		}
		if e.deps.Media == nil {
			return &dispatch.UsageError{Message: downloaderUnavailableMessage}
		}
		if !urlHostIs(raw, "spotify.com") || extraURLValid(raw) != nil {
			return &dispatch.UsageError{Message: "link Spotify-nya ga valid atau ga aman"}
		}
		extraReact(ctx, cc, download.ReactPending)

		api := base + "/api/downloader/spotify?url=" + url.QueryEscape(raw) + "&key=" + url.QueryEscape(key)
		body, err := extraFetchBounded(ctx, api, maxSpotifyInfoBytes, nil)
		if err != nil {
			return extraFail(ctx, cc, fmt.Errorf("spotify: %w", err))
		}
		var payload struct {
			Data *spotifyTrack `json:"data"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return extraFail(ctx, cc, fmt.Errorf("spotify: respons provider tidak valid: %w", err))
		}
		if payload.Data == nil || strings.TrimSpace(payload.Data.DownloadURL) == "" {
			return extraFail(ctx, cc, errors.New("spotify: provider tidak mengembalikan audio"))
		}
		if extraURLValid(payload.Data.DownloadURL) != nil {
			return extraFail(ctx, cc, fmt.Errorf("spotify: %w", download.ErrURLRejected))
		}
		// Bounded RAM fetch: 200 MB max for the file, with the full body kept
		// for the send. Only a 512-byte header is used for sniffing; a 200
		// JSON/HTML limiter body must never be shipped as audio/document.
		release, err := media.AcquireDownloadRAM(ctx)
		if err != nil {
			return extraFail(ctx, cc, fmt.Errorf("spotify: %w", err))
		}
		defer release()
		audio, err := extraFetchBounded(ctx, payload.Data.DownloadURL, media.MaxDownloadBytes, nil)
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
		info := formatSpotifyTrack(payload.Data)
		probe := head
		if len(audio) <= media.MaxInlineImageAudioBytes {
			// The full body is required: wa.ValidateInlineAudio is the exact
			// send-path parser (MPEG/WAV/OGG/MP4, including a moov box at the
			// end of a generic MP4). Only its success may reach the info card
			// and SendAudio; any error falls back to one document.
			if _, err := wa.ValidateInlineAudio(audio, false); err == nil {
				if err := extraReplyText(ctx, cc, info); err != nil {
					return extraFail(ctx, cc, fmt.Errorf("spotify info: %w", err))
				}
				if err := e.deps.Media.SendAudio(ctx, env.ChatJID, env.MessageID, audio, false); err != nil {
					return extraFail(ctx, cc, fmt.Errorf("spotify send: %w", err))
				}
				extraReact(ctx, cc, download.ReactSuccess)
				return nil
			}
			probe = audio
		}
		// Above the inline cap the capped parser is not proof of playability.
		// Document metadata comes from the known magic or a cautious URL
		// extension.
		mime := spotifyDocMime(payload.Data, probe)
		name := spotifyFileName(payload.Data, mime)
		if err := e.deps.sendDownloadDocumentData(ctx, env.ChatJID, env.MessageID, name, mime, info, audio); err != nil {
			return extraFail(ctx, cc, fmt.Errorf("spotify send: %w", err))
		}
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
func spotifyAudioMime(data []byte) string {
	switch {
	case len(data) >= 3 && string(data[:3]) == "ID3":
		return "audio/mpeg"
	case len(data) >= 2 && data[0] == 0xFF && data[1]&0xE0 == 0xE0:
		return "audio/mpeg"
	case len(data) >= 4 && string(data[:4]) == "OggS":
		return "audio/ogg"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WAVE":
		return "audio/wave"
	case len(data) >= 12 && string(data[4:8]) == "ftyp":
		return "audio/mp4"
	case len(data) >= 4 && string(data[:4]) == "fLaC":
		return "audio/flac"
	}
	if ct := http.DetectContentType(data); strings.HasPrefix(ct, "audio/") {
		return ct
	}
	return ""
}

// spotifyDocMime prefers sniffed container magic, then a known URL extension,
// then the generic document type. It never claims an unverified audio codec.
func spotifyDocMime(t *spotifyTrack, data []byte) string {
	if m := spotifyAudioMime(data); m != "" {
		return m
	}
	if m := spotifyURLMime(t.DownloadURL); m != "" {
		return m
	}
	return "application/octet-stream"
}

func spotifyURLMime(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	switch strings.ToLower(filepath.Ext(u.Path)) {
	case ".mp3":
		return "audio/mpeg"
	case ".m4a", ".mp4":
		return "audio/mp4"
	case ".ogg", ".opus":
		return "audio/ogg"
	case ".flac":
		return "audio/flac"
	case ".wav":
		return "audio/wave"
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
	case ".mp3", ".m4a", ".mp4", ".ogg", ".opus", ".flac", ".wav":
		return strings.TrimSuffix(name, filepath.Ext(name)), true
	}
	return name, false
}

// errNotAudio is the sentinel for a provider body that opens as neither a
// known audio container nor anything sendable as audio.
var errNotAudio = errors.New("spotify: respons provider bukan audio")

func formatSpotifyTrack(t *spotifyTrack) string {
	// v1 downloader.js:852 treats trackDuration as SECONDS and formats
	// minutes = floor((duration % 3600) / 60), seconds = duration % 60.
	duration := int64(t.TrackDuration)
	if duration < 0 {
		duration = 0
	}
	minutes := (duration % 3600) / 60
	seconds := duration % 60
	return fmt.Sprintf("*SPOTIFY*\ntrack: %s\nartists: %s\nalbum: %s\nreleased: %s\nduration: %d:%02d\npopularity: %s\nurl: %s",
		dash(t.TrackName), spotifyArtists(t.Artists), dash(t.AlbumName), dash(t.AlbumReleaseDate),
		minutes, seconds, dash(spotifyScalar(t.TrackPopularity)), dash(t.TrackURL))
}

func spotifyArtists(raw json.RawMessage) string {
	var list []string
	if json.Unmarshal(raw, &list) == nil && len(list) > 0 {
		return strings.Join(list, ", ")
	}
	if scalar := spotifyScalar(raw); scalar != "" {
		return scalar
	}
	return "-"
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

func dash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

// ── .gitclone ───────────────────────────────────────────────────────────────

const gitCloneUsage = "`.gitclone https://github.com/owner/repo` - kasih link repo GitHub ya"

func (e *extraDownloader) gitCloneCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		env := cc.Envelope
		raw := resolveDownloadURL(env.Args, quotedText(env))
		if raw == "" {
			return &dispatch.UsageError{Message: gitCloneUsage}
		}
		owner, repo, err := parseGitHubRepo(raw)
		if err != nil {
			return &dispatch.UsageError{Message: gitCloneUsage}
		}
		if e.deps.Media == nil {
			return &dispatch.UsageError{Message: downloaderUnavailableMessage}
		}
		if _, ok := e.deps.Media.(DocumentMessenger); !ok {
			return &dispatch.UsageError{Message: "adapter belum bisa kirim dokumen"}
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

// ── .ytdl picker ────────────────────────────────────────────────────────────

const ytdlUsage = "`.ytdl <url> [mp3|m4a|mp4|vn]` - kasih link YouTube + format ya"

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
		raw := resolveDownloadURL(env.Args, quotedText(env))
		if raw == "" {
			return &dispatch.UsageError{Message: ytdlUsage}
		}
		canonical, ok := parseYouTubeURL(raw)
		if !ok {
			// Never echo the raw string back: a credentialed/unexpected URL
			// must not be reflected into user-visible text.
			return &dispatch.UsageError{Message: "link YouTube-nya ga valid atau ga aman"}
		}
		mode := ytdlModeToken(env.Args)
		if mode == "" {
			return &dispatch.UsageError{Message: ytdlPickerText(canonical)}
		}
		plan, ok := planForYTDLMode(mode)
		if !ok {
			return &dispatch.UsageError{Message: ytdlPickerText(canonical)}
		}
		cc.Envelope.Args = []string{canonical, mode}
		return e.deps.runDownload(ctx, cc, e.deps.Queue, plan, usageForPlan(plan))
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

func ytdlPickerText(raw string) string {
	return "*YouTube Download*\nURL: " + raw + "\n\nPilih format:\n" +
		"`.ytdl " + raw + " mp3` - audio MP3 (dokumen)\n" +
		"`.ytdl " + raw + " m4a` - audio M4A\n" +
		"`.ytdl " + raw + " mp4` - video MP4\n" +
		"`.ytdl " + raw + " vn` - voice note"
}

// ── .ytdlpstatus (owner) ────────────────────────────────────────────────────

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
			return &dispatch.UsageError{Message: "yt-dlp belum terpasang di host ini"}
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
		lines := []string{"yt-dlp ready", "binary: " + binary}
		if version != "" {
			lines = append(lines, "version: "+version)
		}
		lines = append(lines,
			"ffmpeg: "+ffmpeg,
			fmt.Sprintf("limit: download %s (single file) / inline %s / buffer %s / dokumen %s",
				media.LimitLabel(planVideo.maxBytes), media.LimitLabel(maxInlineVideoBytes),
				media.LimitLabel(maxDownloadBytes), media.LimitLabel(maxDocumentBytes)),
			fmt.Sprintf("worker: %d", concurrency),
			"queue: "+queue,
		)
		return extraReplyText(ctx, cc, strings.Join(lines, "\n"))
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
