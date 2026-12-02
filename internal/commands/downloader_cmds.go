// downloader_cmds.go — Milestone M5: yt-dlp / gallery-dl queue front-end
// (.ytdlp family, .ytmp3, .ytm4a, .play, .ytmp4, .playvn, .tiktok,
// .instagramdl, .facebookdl, .pinterestdl).
// Behavior mirrors v1 downloader.js: react ⏳ on accept, ✅ on success,
// ❌ + refund on failure so failed commands never burn user credits.
package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	mediaffmpeg "github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow/types"
)

// dlKind selects the runner + send shape for one download job.
type dlKind uint8

const (
	dlVideo    dlKind = iota // yt-dlp video, sent as video/mp4
	dlAudio                  // yt-dlp audio (m4a), sent as an audio message
	dlAudioDoc               // yt-dlp audio (mp3), sent as a document
	dlAudioVN                // yt-dlp audio (opus), sent as a voice note
	dlImage                  // gallery-dl stills
)

// downloadCookiesDir is the provider cookie directory the runners may read
// (v1 COOKIES_DIR = ROOT_DIR/.cookies; app.go wires the CookieCache over the
// same "." root). Only file existence is consulted — cookie contents are
// never read here.
const downloadCookiesDir = ".cookies"

// Byte caps for one downloaded file read into RAM.
//
// Why these numbers: WhatsApp caps audio/voice at 16 MB, images at 16 MB and
// video at 64 MB, while this process runs under a 150 MB hard budget
// (GOMEMLIMIT 120 MiB) and the send path holds the bytes plus an encrypted
// upload copy (~2× the file). A 16 MiB audio/MP3 document read therefore peaks
// around 32-40 MiB and a 32 MiB video around 65-80 MiB, both inside the
// budget; v1's --max-filesize of 150 MB cannot be materialized in RAM at all,
// so the runner is told the same tighter cap it will be checked against.
const (
	maxDownloadAudioBytes = 16 << 20 // WA audio + voice-note cap
	maxDownloadDocBytes   = 16 << 20 // WA document/audio cap for the MP3 export
	maxDownloadImageBytes = 16 << 20 // WA image cap
	maxDownloadVideoBytes = 32 << 20 // below WA's 64 MB video cap: RAM-bounded
)

// downloadPlan is the output shape one command must produce. It is resolved
// from the *actual* command word that fired (v1 sendYtDlpDownload's
// `options.cmd || cht.cmd` → ytDlpMode), never from the canonical route a
// typed alias happened to land on: `.playvn` is a voice note while `.ytmp4`
// is a video even though both share the same yt-dlp family.
type downloadPlan struct {
	kind     dlKind
	audioFmt string // yt-dlp --audio-format for audio kinds ( "" for video)
	maxBytes int64  // hard cap on the bytes this job may read into RAM
	mime     string // mime the send path should label the document with
}

var (
	planVideo = downloadPlan{
		kind: dlVideo, maxBytes: maxDownloadVideoBytes,
	}
	planAudioM4A = downloadPlan{
		kind: dlAudio, audioFmt: "m4a", maxBytes: maxDownloadAudioBytes,
	}
	planAudioMP3Doc = downloadPlan{
		kind: dlAudioDoc, audioFmt: "mp3", maxBytes: maxDownloadDocBytes,
		mime: "audio/mpeg",
	}
	planAudioVoice = downloadPlan{
		// A WhatsApp voice note is Opus in an OGG container. v1 sent the m4a
		// export with ptt=true, which is not codec-compatible; asking yt-dlp
		// for opus (an existing runner option) yields bytes the adapter's
		// audio/ogg; codecs=opus label actually describes.
		kind: dlAudioVN, audioFmt: "opus", maxBytes: maxDownloadAudioBytes,
	}
	planImage = downloadPlan{
		kind: dlImage, maxBytes: maxDownloadImageBytes,
	}
)

// planForCommand maps one command word onto its output plan, mirroring v1
// ytDlpMode(): ytmp4 → video, ytmp3 → MP3 document, ytm4a/play → m4a audio,
// playvn → voice note, and the audio-first platforms (soundcloud, bandcamp,
// mixcloud, youtube music) → m4a audio. Unknown words stay video, exactly
// like v1's fallback.
func planForCommand(cmd string) downloadPlan {
	switch strings.ToLower(strings.TrimSpace(cmd)) {
	case "ytmp3", "mp3":
		return planAudioMP3Doc
	case "ytm4a", "play", "audio", "m4a":
		return planAudioM4A
	case "playvn", "vn":
		return planAudioVoice
	case "soundcloud", "sc", "bandcamp", "bc", "mixcloud", "mc", "ytmusic", "ytm":
		return planAudioM4A
	default:
		return planVideo
	}
}

// DocumentMessenger is the optional document-send surface `.ytmp3` needs. It
// is declared here (not in the shared builtin surface) so the adapter can add
// it without widening every MediaMessenger fake; when the live adapter lacks
// it the MP3 command fails clearly instead of mis-sending audio bytes as a
// voice/audio note.
//
// Parent seam: waAdapter.SendDocument over wapkg.MediaKindDocument (already
// supported by wa.Sender.SendMedia with MediaSpec.FileName/MimeType/Caption).
type DocumentMessenger interface {
	SendDocument(ctx context.Context, chatJID, quotedID, fileName, mime string, data []byte) error
}

// GalleryAlbumMessenger is the optional multi-item album capability. The live
// waAdapter does not implement it yet, so gallery fanout stays sequential until
// a trusted adapter opts in. Once SendAlbum reports a parent or any child was
// sent, the caller must return its partial failure instead of resending items.
type GalleryAlbumMessenger interface {
	SendAlbum(ctx context.Context, to types.JID, sources []wa.AlbumSource) (wa.AlbumResult, error)
}

// Captioned document/audio surfaces carry the metadata card in the same send
// where the transport supports it. AudioMessage has no caption field, so its
// captioned path emits the card as one text stanza before the audio.
type CaptionedDocumentMessenger interface {
	SendDocumentCaption(ctx context.Context, chatJID, quotedID, fileName, mime, caption string, data []byte) error
}

type CaptionedAudioMessenger interface {
	SendAudioCaption(ctx context.Context, chatJID, quotedID, caption string, audio []byte, ptt bool) error
}

type captionTextMessenger interface {
	ReplyText(ctx context.Context, chatJID, quotedID, quotedSender, text string) error
}

var (
	// Once any stanza went out, a retry would duplicate acknowledged media.
	errAlbumPartial = download.ErrAlbumPartial
	errMediaPartial = download.ErrMediaPartial

	// Production uses v1's 3 attempts / 1s / 2s seam; tests inject a bounded
	// no-sleep config so hermetic cases never wait.
	downloadRetry = download.DefaultRetryConfig()
)

// downloadAPIResolver is the command-side seam; download.APIClient owns the
// real endpoint/client and never imports commands (no cycle).
type downloadAPIResolver interface {
	Resolve(ctx context.Context, raw string, platform download.Platform, requested download.MediaMode, dir string) (download.APIResult, error)
}

var newDownloadAPI = func(baseURL, key string) downloadAPIResolver {
	return &download.APIClient{BaseURL: baseURL, Key: key}
}

// downloadExec builds the process runner every job uses. It is a package
// variable only so tests can substitute a fake ExecRunner; production always
// gets download.SystemExec.
var downloadExec = func() download.ExecRunner { return download.SystemExec{} }

var downloadTarget = download.ResolveTarget

// downloadRunner returns the per-instance runner when wired, else the
// package-default builder. Production leaves the field nil.
func (d *Deps) downloadRunner() download.ExecRunner {
	if d != nil && d.DownloadExec != nil {
		return d.DownloadExec
	}
	return downloadExec()
}

// resolveDownloadTarget plans one URL through the per-instance resolver seam
// when wired, else the package default. Public-URL/shortlink guards are owned
// by the seams themselves, never loosened here.
func (d *Deps) resolveDownloadTarget(ctx context.Context, raw string) (download.Target, error) {
	if d != nil && d.ResolveDownloadTarget != nil {
		return d.ResolveDownloadTarget(ctx, raw)
	}
	return downloadTarget(ctx, raw)
}

func registerDownloaderCommands(reg *dispatch.Registry, deps *Deps) error {
	specs := []dispatch.RouteSpec{
		{Name: "ytdlp", Aliases: []string{
			"yt-dlp", "dl", "download", "unduh", "yt", "youtube",
			"ig", "fb", "x", "xdl", "twdl", "twitdl", "vimeo", "vm",
			"dailymotion", "dm", "twitch", "tw", "reddit", "rd",
			"soundcloud", "sc", "bandcamp", "mixcloud", "mc",
			"ytmusic", "ytm",
		}, Category: "download", AllowReaction: true, Description: "Unduh media dari URL (yt-dlp)",
			Handler: deps.ytdlpCmd()},
		// One canonical command per output shape so the plan always follows the
		// word the user actually typed (v1: ytDlpMode(cht.cmd)).
		{Name: "ytmp4", Category: "download", Description: "YouTube jadi video MP4",
			Handler: deps.ytdlpCmd()},
		{Name: "ytmp3", Category: "download", Description: "YouTube jadi MP3 (dokumen)",
			Handler: deps.ytdlpCmd()},
		{Name: "ytm4a", Aliases: []string{"play"},
			Category: "download", AllowReaction: true, Description: "YouTube jadi audio M4A",
			Handler: deps.ytdlpCmd()},
		{Name: "playvn", Category: "download", Description: "YouTube jadi voice note",
			Handler: deps.ytdlpCmd()},
		{Name: "tiktok", Aliases: []string{"tiktokdl", "tt", "ttdl", "tikdl", "ttdown"},
			Category: "download", AllowReaction: true, Description: "TikTok video",
			Handler: deps.ytdlpCmd()},
		{Name: "facebookdl", Aliases: []string{"fbdl", "facebook"},
			Category: "download", AllowReaction: true, Description: "Facebook video",
			Handler: deps.ytdlpCmd()},
		{Name: "instagramdl", Aliases: []string{"igdl", "instagram"},
			Category: "download", AllowReaction: true, Description: "Instagram post/reels",
			Handler: deps.ytdlpCmd()},
		{Name: "pinterestdl", Aliases: []string{"pindl", "pinsearch"},
			Category: "download", AllowReaction: true, Description: "Pinterest media (gallery-dl)",
			Handler: deps.galleryDLCmd()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// resolveDownloadURL picks the URL from args or the quoted message text
// (v1: quoted-link forwards work). Empty means reply with the usage hint.
func resolveDownloadURL(args []string, quotedText string) string {
	if len(args) > 0 {
		if urls := ingest.ExtractURLs(strings.Join(args, " ")); len(urls) > 0 {
			return urls[0]
		}
		if u := strings.TrimSpace(args[0]); u != "" {
			return u
		}
	}
	if urls := ingest.ExtractURLs(quotedText); len(urls) > 0 {
		return urls[0]
	}
	return ""
}

// downloaderUnavailableMessage is the v1 offline hint shown when the queue or
// media adapter is not wired (download tests / degraded boots).
const downloaderUnavailableMessage = "downloader lagi offline, coba lagi nanti ya."

// ytdlpCmd builds the shared yt-dlp queue handler. The output shape is chosen
// per dispatch from the envelope's own command word, so aliases keep their v1
// meaning (see planForCommand), with v1's inline mode token (`.yt <url> audio`)
// taking precedence exactly like ytDlpMode(cmd) after v1's mode mapping.
func (d *Deps) ytdlpCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		word := downloadCommandWord(cc.Envelope)
		plan := planForCommand(word)
		return d.runDownload(ctx, cc, d.Queue, plan, usageForCommand(cc.Envelope.Command, plan))
	}
}

// downloadCommandWord resolves the effective output command for one frame:
// v1's inline mode token (`.yt <link> audio|m4a|mp3|vn|video|mp4|song|music`)
// wins over the typed command — but only on the generic download family, where
// v1 consulted the token; the dedicated shape commands (ytmp4/ytmp3/playvn…)
// keep their own meaning. The URL itself is never consumed as a mode token.
func downloadCommandWord(env ingest.Envelope) string {
	base := strings.ToLower(strings.TrimSpace(env.Command))
	switch base {
	case "ytdlp", "yt-dlp", "dl", "download", "unduh", "yt", "youtube":
	default:
		return env.Command
	}
	for _, arg := range env.Args {
		switch strings.ToLower(strings.TrimSpace(arg)) {
		case "audio", "m4a", "song", "music":
			return "ytm4a"
		case "mp3":
			return "ytmp3"
		case "vn":
			return "playvn"
		case "video", "mp4":
			return "ytmp4"
		}
	}
	return env.Command
}

// galleryDLCmd drives the gallery-dl queue (pinterest and friends).
func (d *Deps) galleryDLCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		return d.runDownload(ctx, cc, d.GalleryQueue, planImage, usageForCommand(cc.Envelope.Command, planImage))
	}
}

// downloaderTypedUsage lists the platform triggers whose hint names the word
// the user typed (v1 usageMap). Generic family aliases stay on the shape hint.
var downloaderTypedUsage = map[string]struct{}{
	"yt": {}, "youtube": {},
	"tt": {}, "tiktok": {}, "tiktokdl": {}, "ttdl": {}, "tikdl": {}, "ttdown": {},
	"ig": {}, "instagram": {}, "instagramdl": {}, "igdl": {},
	"fb": {}, "facebook": {}, "facebookdl": {}, "fbdl": {},
	"x": {}, "xdl": {}, "twdl": {}, "twitdl": {},
	"vm": {}, "vimeo": {},
	"dm": {}, "dailymotion": {},
	"tw": {}, "twitch": {},
	"rd": {}, "reddit": {},
	"sc": {}, "soundcloud": {},
	"bandcamp": {},
	"mc":       {}, "mixcloud": {},
	"ytm": {}, "ytmusic": {},
	"pinterestdl": {}, "pindl": {}, "pinsearch": {},
}

// usageForCommand prefers the typed trigger over the output shape, so `.tt` or
// `.ig` never answer with the generic `.yt` hint. Unknown aliases keep the
// shape hint.
func usageForCommand(cmd string, plan downloadPlan) string {
	cmd = strings.ToLower(strings.TrimSpace(cmd))
	if _, ok := downloaderTypedUsage[cmd]; ok {
		return fmt.Sprintf(" `.%s <url>` - kasih link yang mau diunduh ya", cmd)
	}
	return usageForPlan(plan)
}

// usageForPlan is the per-shape usage hint (v1 showUsage per command).
func usageForPlan(plan downloadPlan) string {
	switch plan.kind {
	case dlAudioVN:
		return " `.playvn <url>` - kasih link yang mau dijadikan voice note ya"
	case dlAudioDoc, dlAudio:
		return " `.ytmp3 <url>` / `.play <url>` - kasih link yang mau diunduh ya"
	case dlImage:
		return " `.pindl <url>` - kasih link Pinterest yang mau diunduh ya"
	default:
		return " `.yt <url>` - kasih link yang mau diunduh ya"
	}
}

// DownloadPriorityFor is v1's opt-in private lane: only a non-group frame
// takes priority, and only when YTDLP_PRIVATE_PRIORITY=1. Gallery-dl never
// calls it.
func DownloadPriorityFor(env *config.Env, frame ingest.Envelope) download.Priority {
	return download.PriorityFor(env != nil && env.YTDLPPriority, frame.IsGroup)
}

// DownloadQueueFullMessage renders the v1 full-queue hint for the selected
// queue. Counts come from the rejection error, not a later racy Status call.
func DownloadQueueFullMessage(q *download.Queue, err error) string {
	var full *download.QueueFullError
	if errors.As(err, &full) && q != nil {
		if q.Name() == "gallery-dl" {
			return fmt.Sprintf("gallery-dl sedang penuh (%d/%d). Coba lagi beberapa menit.", full.Queued, full.Max)
		}
		return fmt.Sprintf("Download lagi penuh (%d/%d). Coba lagi beberapa menit.", full.Queued, full.Max)
	}
	return "antrian download penuh, coba lagi beberapa menit lagi ya."
}

// runDownload is the shared queue front-end: validate URL → ⏳ → queue job
// → send media → ✅, or ❌ + refund on any failure. The handler blocks on a
// done channel drained from the queue worker, so credit commit happens after
// the media actually went out (v1 await semantics). The submitted context is
// the handler's own, so a canceled dispatch cancels the queued/running job
// instead of letting it send into a dead chat.
//
// No-input / no-adapter / queue-full are UsageError paths: the dispatcher
// refunds in FULL once, sends the single hint, and skips the usage counter —
// the handler never replies or marks media failed on those paths.
func (d *Deps) runDownload(ctx context.Context, cc *dispatch.CommandContext, q *download.Queue, plan downloadPlan, usage string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if q == nil || d.Media == nil {
		return &dispatch.UsageError{Message: downloaderUnavailableMessage}
	}
	env := cc.Envelope
	quoted := ""
	if env.Quoted != nil {
		quoted = env.Quoted.Text
	}
	url := resolveDownloadURL(env.Args, quoted)
	if url == "" {
		return &dispatch.UsageError{Message: usage}
	}
	if err := download.ValidatePublicURL(url); err != nil {
		return &dispatch.UsageError{Message: "URL download tidak valid atau tidak aman."}
	}
	if plan.kind == dlAudioDoc {
		if _, ok := d.Media.(DocumentMessenger); !ok {
			return &dispatch.UsageError{Message: "Adapter belum bisa kirim dokumen."}
		}
	}
	extraReact(ctx, cc, download.ReactPending)

	priority := download.PriorityNormal
	if q.Name() == "yt-dlp" {
		priority = DownloadPriorityFor(d.Env, env)
	}
	done := make(chan error, 1)
	err := q.SubmitPriority(ctx, url, priority, func(jobCtx context.Context) (err error) {
		defer func() {
			if recover() != nil {
				err = fmt.Errorf("%w: job panicked", download.ErrSubprocessFailed)
			}
			done <- err
		}()
		return d.downloadAndSend(jobCtx, env.ChatJID, env.MessageID, url, plan)
	})
	if err != nil {
		extraReact(ctx, cc, download.ReactError)
		if errors.Is(err, download.ErrQueueFull) {
			return &dispatch.UsageError{Message: DownloadQueueFullMessage(q, err)}
		}
		return fmt.Errorf("download: %w", err)
	}
	// Cancellation reaches the job, but finalization must wait for its send
	// and temp cleanup. The completed result wins even if ctx was canceled.
	if err := <-done; err != nil {
		extraReact(ctx, cc, download.ReactError)
		cc.MarkMediaFailed()
		return fmt.Errorf("download: %w", err)
	}
	extraReact(ctx, cc, download.ReactSuccess)
	return nil
}

// downloadAndSend runs the right runner and sends the result to the chat in
// the shape the plan asks for. A context that is already canceled (handler gave
// up, or the queue shut down while this job waited) returns immediately instead
// of starting a subprocess or sending into a dead chat.
func (d *Deps) downloadAndSend(ctx context.Context, chatJID, quotedID, url string, plan downloadPlan) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("download: %w", err)
	}
	// Every output shape needs an approved platform; audio must not bypass
	// resolver validation and hand an arbitrary hostname to a subprocess.
	target, err := d.resolveDownloadTarget(ctx, url)
	if err != nil {
		return err
	}
	if target.Plan.Status != download.StatusSupported || target.Plan.Primary == download.ResolverNone {
		return fmt.Errorf("%w: %s", download.ErrNoResolver, target.Plan.Status)
	}
	route, url := target.Plan, target.URL
	platform := route.Platform
	if route.Primary == download.ResolverGalleryDL {
		// v1 parity: a video-shaped command may deliver images when a
		// photo-like URL makes gallery-dl the primary resolver.
		plan = planImage
	}
	dir, err := os.MkdirTemp(d.tempRoot(), "rhin-dl-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	// One deadline for the whole resolver chain (local resolvers + API): a
	// single slow attempt keeps its own subprocess timeout, but stacked
	// retries and fallbacks cannot run past it.
	ctx, cancel := download.WithChainBudget(ctx)
	defer cancel()

	exec := d.downloadRunner()
	maxFileMB := int((plan.maxBytes + (1 << 20) - 1) >> 20)
	var cookieFile, galleryCookieFile, proxy, galleryBinary string
	if d.Env != nil {
		cookieFile, galleryCookieFile, proxy = d.Env.YTDLPCookies, d.Env.GalleryDLCookies, d.Env.DownloaderProxy
		galleryBinary = d.Env.GalleryDLBinary
	}
	ytOpts := download.YTDLPOptions{
		Kind: ytdlpKind(plan), AudioFmt: plan.audioFmt,
		CookiesDir: downloadCookiesDir, CookieFile: cookieFile,
		ProxyURL: proxy, MaxFileMB: maxFileMB,
	}
	galleryOpts := download.GalleryDLOptions{
		Binary: galleryBinary, CookiesDir: downloadCookiesDir, CookieFile: galleryCookieFile,
		ProxyURL: proxy, MaxFileMB: maxFileMB,
	}

	var causes []error
	runYT := func(useProxy bool) error {
		opts := ytOpts
		if !useProxy {
			opts.ProxyURL = ""
		}
		path, runErr := (download.YTDLPRunner{}).Run(ctx, exec, url, dir, opts)
		if runErr != nil {
			return runErr
		}
		return d.sendYtResult(ctx, chatJID, quotedID, path, plan, platform)
	}
	runGallery := func(useProxy bool) error {
		opts := galleryOpts
		if !useProxy {
			opts.ProxyURL = ""
		}
		return d.sendGalleryDownloadWithCaption(ctx, exec, chatJID, quotedID, url, dir, platform, opts)
	}

	if plan.kind == dlImage {
		err = download.RunStage(ctx, downloadRetry, proxy, func(ctx context.Context, _ int, useProxy bool) error { return runGallery(useProxy) })
		if err == nil {
			return nil
		}
		causes = append(causes, fmt.Errorf("download: gallery: %w", err))
		if !resolverAlternativeAllowed(err) {
			return errors.Join(causes...)
		}
		if route.Fallback == download.ResolverYTDLP {
			fallback := planVideo
			err = download.RunStage(ctx, downloadRetry, proxy, func(ctx context.Context, _ int, useProxy bool) error {
				opts := ytOpts
				opts.Kind = "video"
				opts.AudioFmt = ""
				opts.MaxFileMB = maxDownloadVideoBytes >> 20
				if !useProxy {
					opts.ProxyURL = ""
				}
				path, runErr := (download.YTDLPRunner{}).Run(ctx, exec, url, dir, opts)
				if runErr != nil {
					return runErr
				}
				return d.sendYtResult(ctx, chatJID, quotedID, path, fallback, platform)
			})
			if err == nil {
				return nil
			}
			causes = append(causes, fmt.Errorf("download: yt-dlp fallback: %w", err))
			if !resolverFallbackAllowed(err) {
				return errors.Join(causes...)
			}
		}
		if !resolverFallbackAllowed(err) {
			return errors.Join(causes...)
		}
		return d.tryAPIDownload(ctx, chatJID, quotedID, url, dir, platform, plan, causes)
	}

	err = download.RunStage(ctx, downloadRetry, proxy, func(ctx context.Context, _ int, useProxy bool) error { return runYT(useProxy) })
	if err == nil {
		return nil
	}
	causes = append(causes, fmt.Errorf("download: yt-dlp: %w", err))
	if !resolverAlternativeAllowed(err) {
		return errors.Join(causes...)
	}
	if route.Fallback == download.ResolverGalleryDL {
		err = download.RunStage(ctx, downloadRetry, proxy, func(ctx context.Context, _ int, useProxy bool) error {
			opts := galleryOpts
			opts.MaxFileMB = maxDownloadVideoBytes >> 20
			if !useProxy {
				opts.ProxyURL = ""
			}
			return d.sendGalleryDownloadWithCaption(ctx, exec, chatJID, quotedID, url, dir, platform, opts)
		})
		if err == nil {
			return nil
		}
		causes = append(causes, fmt.Errorf("download: gallery fallback: %w", err))
		if !resolverFallbackAllowed(err) {
			return errors.Join(causes...)
		}
	}
	if !resolverFallbackAllowed(err) {
		return errors.Join(causes...)
	}
	return d.tryAPIDownload(ctx, chatJID, quotedID, url, dir, platform, plan, causes)
}

// tryAPIDownload is the final stage only after both local resolvers failed on
// a retryable/transient cause. Permanent errors and partial sends return from
// downloadAndSend before reaching here.
func (d *Deps) tryAPIDownload(ctx context.Context, chatJID, quotedID, raw, dir string, platform download.Platform, plan downloadPlan, causes []error) error {
	if !download.APIPlatformSupported(platform) {
		return errors.Join(causes...)
	}
	base, key, ok := (&utilRegistry{deps: d}).xterm()
	if !ok {
		causes = append(causes, fmt.Errorf("download: API: %w", download.ErrAPINoEndpoint))
		return errors.Join(causes...)
	}
	api := newDownloadAPI(base, key)
	var result download.APIResult
	// API resolution/materialization is the final local stage: same bounded
	// attempts, no sends until a complete typed result exists. 429/no-media/
	// bad-response stay fail-fast via IsRetryableError.
	err := download.RunAttempts(ctx, downloadRetry, "", func(ctx context.Context, _ int, _ bool) error {
		var resolveErr error
		result, resolveErr = api.Resolve(ctx, raw, platform, apiRequestedMode(plan), dir)
		return resolveErr
	})
	if err != nil {
		causes = append(causes, fmt.Errorf("download: API: %w", err))
		return errors.Join(causes...)
	}
	if err := d.sendAPIResult(ctx, chatJID, quotedID, result, plan, platform); err != nil {
		causes = append(causes, fmt.Errorf("download: API send: %w", err))
		return errors.Join(causes...)
	}
	return nil
}

func apiRequestedMode(plan downloadPlan) download.MediaMode {
	if plan.kind == dlVideo || plan.kind == dlImage {
		return download.ModeVideo
	}
	return download.ModeAudio
}

// sendAPIResult delivers materialized API files. The first item carries the
// metadata caption; later items stay caption-free, matching gallery parity.
func (d *Deps) sendAPIResult(ctx context.Context, chatJID, quotedID string, result download.APIResult, plan downloadPlan, platform download.Platform) error {
	var galleryPaths, audioPaths []string
	for _, item := range result.Items {
		switch item.Mode {
		case download.ModeImage, download.ModeVideo:
			galleryPaths = append(galleryPaths, item.Path)
		case download.ModeAudio:
			audioPaths = append(audioPaths, item.Path)
		default:
			return fmt.Errorf("%w: unsupported API item", download.ErrAPIMediaRejected)
		}
	}
	meta := result.Metadata
	meta.Platform = platform
	if len(galleryPaths) > 0 {
		if err := d.sendPreparedGallery(ctx, chatJID, quotedID, galleryPaths, nil, meta, platform); err != nil {
			return err
		}
	}
	for i, path := range audioPaths {
		withCaption := i == 0 && len(galleryPaths) == 0
		if err := d.sendAPIAudio(ctx, chatJID, quotedID, path, plan, platform, withCaption, meta); err != nil {
			return err
		}
	}
	return nil
}

func (d *Deps) sendAPIAudio(ctx context.Context, chatJID, quotedID, path string, plan downloadPlan, platform download.Platform, withCaption bool, meta download.MediaMetadata) error {
	limit := plan.maxBytes
	if plan.kind == dlVideo || plan.kind == dlImage {
		limit = maxDownloadAudioBytes // TikTok audio extra after the main media
	}
	data, err := readMediaFile(path, limit)
	if err != nil {
		return err
	}
	name := filepath.Base(path)
	caption := ""
	if withCaption {
		caption = buildDownloadCaption(meta, platform, int64(len(data)), name)
	}
	if plan.kind == dlAudioDoc {
		doc, ok := d.Media.(DocumentMessenger)
		if !ok {
			return errors.New("downloader: adapter belum bisa kirim dokumen (butuh SendDocument untuk .ytmp3)")
		}
		if captioned, ok := d.Media.(CaptionedDocumentMessenger); ok && caption != "" {
			return captioned.SendDocumentCaption(ctx, chatJID, quotedID, name, "audio/mpeg", caption, data)
		}
		if err := d.sendCaptionText(ctx, chatJID, quotedID, caption); err != nil {
			return err
		}
		return doc.SendDocument(ctx, chatJID, quotedID, name, "audio/mpeg", data)
	}
	if captioned, ok := d.Media.(CaptionedAudioMessenger); ok {
		return captioned.SendAudioCaption(ctx, chatJID, quotedID, caption, data, plan.kind == dlAudioVN)
	}
	if err := d.sendCaptionText(ctx, chatJID, quotedID, caption); err != nil {
		return err
	}
	return d.Media.SendAudio(ctx, chatJID, quotedID, data, plan.kind == dlAudioVN)
}

// sendYtResult reads one finished file, attaches a bounded metadata caption,
// and marks the media failed only on an actual send/validation failure.
func (d *Deps) sendYtResult(ctx context.Context, chatJID, quotedID, path string, plan downloadPlan, platform download.Platform) error {
	data, err := readMediaFile(path, plan.maxBytes)
	if err != nil {
		return err
	}
	// One yt-dlp process wrote both the media and its .info.json sidecar.
	// Bad or oversized metadata is ignored; the verified bytes still ship.
	meta, metaErr := download.ReadMediaMetadata(path)
	if metaErr != nil {
		meta = download.MediaMetadata{}
	}
	meta.Platform, meta.FileName = platform, filepath.Base(path)
	if meta.FileSize <= 0 {
		meta.FileSize = int64(len(data))
	}
	caption := buildDownloadCaption(meta, platform, int64(len(data)), filepath.Base(path))
	switch plan.kind {
	case dlAudioDoc:
		doc, ok := d.Media.(DocumentMessenger)
		if !ok {
			return errors.New("downloader: adapter belum bisa kirim dokumen (butuh SendDocument untuk .ytmp3)")
		}
		if captioned, ok := d.Media.(CaptionedDocumentMessenger); ok && caption != "" {
			return captioned.SendDocumentCaption(ctx, chatJID, quotedID, filepath.Base(path), plan.mime, caption, data)
		}
		if err := d.sendCaptionText(ctx, chatJID, quotedID, caption); err != nil {
			return err
		}
		return doc.SendDocument(ctx, chatJID, quotedID, filepath.Base(path), plan.mime, data)
	case dlAudio, dlAudioVN:
		if captioned, ok := d.Media.(CaptionedAudioMessenger); ok && caption != "" {
			return captioned.SendAudioCaption(ctx, chatJID, quotedID, caption, data, plan.kind == dlAudioVN)
		}
		if err := d.sendCaptionText(ctx, chatJID, quotedID, caption); err != nil {
			return err
		}
		return d.Media.SendAudio(ctx, chatJID, quotedID, data, plan.kind == dlAudioVN)
	default:
		return d.Media.SendVideo(ctx, chatJID, quotedID, caption, data)
	}
}

func (d *Deps) sendCaptionText(ctx context.Context, chatJID, quotedID, caption string) error {
	if caption == "" {
		return nil
	}
	sender, ok := d.Media.(captionTextMessenger)
	if !ok {
		return errors.New("download: adapter cannot send metadata caption")
	}
	if err := sender.ReplyText(ctx, chatJID, quotedID, "", caption); err != nil {
		return fmt.Errorf("download: metadata caption: %w", err)
	}
	return nil
}

// resolverFallbackAllowed only fans out on typed transient/no-media/challenge
// causes. Permanent private/unsupported/oversized/rate-limit failures and any
// acknowledged send keep their original cause (v1 types.js:105-144).
func resolverFallbackAllowed(err error) bool {
	return download.IsRetryableError(err)
}

// resolverAlternativeAllowed lets the configured local alternative run when the
// selected resolver alone reports ErrUnsupportedURL (v1 resolverChain.js:297-315).
// Permanent causes joined with it stay fatal; the API gate keeps the old predicate.
func resolverAlternativeAllowed(err error) bool {
	if resolverFallbackAllowed(err) {
		return true
	}
	if !errors.Is(err, download.ErrUnsupportedURL) {
		return false
	}
	for _, permanent := range []error{
		context.Canceled, context.DeadlineExceeded,
		download.ErrURLRejected, download.ErrUnavailable, download.ErrFileTooLarge,
		download.ErrRateLimited, download.ErrDependencyMissing,
		download.ErrOutputTruncated, errAlbumPartial, errMediaPartial,
	} {
		if errors.Is(err, permanent) {
			return false
		}
	}
	return true
}

// Fan out gallery items sequentially by default. A trusted album capability
// replaces the fanout for multi-item results only; single items never become an
// album. A hard per-item cap keeps any one file out of RAM at a time: album
// sources hand off one uploaded leaf before the next file is read.
//
// Pre-send album failures may fall back to sequential sends because no stanza
// went out. After a parent or child ACK, the partial result is returned as-is —
// resending would duplicate delivered media.
func (d *Deps) sendGalleryDownload(ctx context.Context, runner download.ExecRunner, chatJID, quotedID, url, dir string, opts download.GalleryDLOptions) error {
	return d.sendGalleryDownloadWithCaption(ctx, runner, chatJID, quotedID, url, dir, download.PlatformUnknown, opts)
}

// sendGalleryDownloadWithCaption puts the metadata card on the first item
// only: album sources carry it in the first prepared leaf, sequential sends
// carry it on item one. Later items stay caption-free.
func (d *Deps) sendGalleryDownloadWithCaption(ctx context.Context, runner download.ExecRunner, chatJID, quotedID, url, dir string, platform download.Platform, opts download.GalleryDLOptions) error {
	paths, runErr := (download.GalleryDLRunner{}).RunAll(ctx, runner, url, dir, opts)
	if len(paths) == 0 {
		if runErr == nil {
			return fmt.Errorf("download: no gallery media found")
		}
		return runErr
	}
	meta, _ := download.ReadGalleryMetadata(dir)
	return d.sendPreparedGallery(ctx, chatJID, quotedID, paths, runErr, meta, platform)
}

// sendPreparedGallery shares the album/sequential fanout between local
// gallery-dl files and materialized API files. runErr is non-nil when a local
// resolver delivered a partial set; once those files were acknowledged the
// error is marked partial so no retry or API stage can duplicate the send.
func (d *Deps) sendPreparedGallery(ctx context.Context, chatJID, quotedID string, paths []string, runErr error, meta download.MediaMetadata, platform download.Platform) error {
	if len(paths) == 0 {
		if runErr != nil {
			return runErr
		}
		return fmt.Errorf("download: no gallery media found")
	}
	meta.Platform = platform
	if meta.FileName == "" {
		meta.FileName = filepath.Base(paths[0])
	}
	var total int64
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil {
			total += info.Size()
		}
	}
	if meta.FileSize <= 0 {
		meta.FileSize = total
	}
	caption := buildDownloadCaption(meta, platform, total, filepath.Base(paths[0]))

	// Carousel (default for multi-item galleries) needs the upload seam and 2-10
	// image/video slides. The metadata caption is the carousel's own outer body,
	// so the batch stays one bubble; a pre-send failure falls through to the
	// existing album/sequential path.
	if len(paths) > 1 && !d.batchAlbumRequested("") {
		handled, cerr := d.sendGalleryAsCarousel(ctx, chatJID, quotedID, paths, caption, platform)
		if handled {
			if cerr != nil {
				if runErr != nil {
					return errors.Join(errAlbumPartial, cerr, runErr)
				}
				return errors.Join(errAlbumPartial, cerr)
			}
			if runErr != nil {
				return errors.Join(errMediaPartial, runErr)
			}
			return nil
		}
	}

	if len(paths) > 1 {
		if album, ok := d.Media.(GalleryAlbumMessenger); ok {
			if to, err := types.ParseJID(chatJID); err == nil {
				sources := make([]wa.AlbumSource, len(paths))
				for i, path := range paths {
					target := path
					itemCaption := ""
					if i == 0 {
						itemCaption = caption
					}
					sources[i] = func(ctx context.Context) (wa.MediaSpec, error) {
						return d.galleryItemSpec(ctx, target, itemCaption)
					}
				}
				result, albumErr := album.SendAlbum(ctx, to, sources)
				if albumErr == nil {
					if runErr != nil {
						return errors.Join(errMediaPartial, runErr)
					}
					return nil
				}
				switch {
				case result.ParentID == "" && result.Sent == 0:
					// Pre-send failure: no album stanza exists, so sequential is safe.
				case runErr != nil:
					return errors.Join(errAlbumPartial, fmt.Errorf("download: gallery album: %w", albumErr), runErr)
				default:
					return errors.Join(errAlbumPartial, fmt.Errorf("download: gallery album: %w", albumErr))
				}
			}
		}
	}
	sent := false
	for i, path := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		itemCaption := ""
		if i == 0 {
			itemCaption = caption
		}
		spec, err := d.galleryItemSpec(ctx, path, itemCaption)
		if err != nil {
			if sent {
				return errors.Join(errMediaPartial, err)
			}
			return err
		}
		switch spec.Kind {
		case wa.MediaKindImage:
			err = d.Media.SendImage(ctx, chatJID, quotedID, spec.Caption, spec.Data)
		case wa.MediaKindVideo:
			err = d.Media.SendVideo(ctx, chatJID, quotedID, spec.Caption, spec.Data)
		default:
			return fmt.Errorf("download: gallery item is not image or video")
		}
		if err != nil {
			if sent {
				return errors.Join(errMediaPartial, err)
			}
			return err
		}
		sent = true
	}
	if runErr != nil {
		return errors.Join(errMediaPartial, runErr)
	}
	return nil
}

// galleryItemSpec reads and verifies one finished gallery file. WebP/GIF are
// converted to JPEG because an imageMessage carrying them may ACK without
// rendering; a conversion failure stays explicit instead of sending raw bytes.
func (d *Deps) galleryItemSpec(ctx context.Context, path, caption string) (wa.MediaSpec, error) {
	data, err := readMediaFile(path, maxDownloadVideoBytes)
	if err != nil {
		return wa.MediaSpec{}, err
	}
	mime := http.DetectContentType(data[:min(len(data), 512)])
	isMP4 := len(data) >= 12 && string(data[4:8]) == "ftyp"
	if isMP4 || strings.HasPrefix(mime, "video/") {
		data, err = mediaffmpeg.NormalizeVideoForWhatsApp(ctx, data)
		if err != nil {
			return wa.MediaSpec{}, fmt.Errorf("download: normalize gallery video: %w", err)
		}
		return wa.MediaSpec{Kind: wa.MediaKindVideo, Data: data, MimeType: "video/mp4", Caption: caption}, nil
	}
	switch {
	case strings.HasPrefix(mime, "image/"):
		if len(data) > maxDownloadImageBytes {
			return wa.MediaSpec{}, download.ErrFileTooLarge
		}
		if mime != "image/jpeg" && mime != "image/png" {
			data, err = mediaffmpeg.Convert(ctx, data, mediaffmpeg.FormatJPEG)
			if err != nil {
				return wa.MediaSpec{}, err
			}
			if len(data) > maxDownloadImageBytes {
				return wa.MediaSpec{}, download.ErrFileTooLarge
			}
			mime = "image/jpeg"
		}
		return wa.MediaSpec{Kind: wa.MediaKindImage, Data: data, MimeType: mime, Caption: caption}, nil
	default:
		return wa.MediaSpec{}, fmt.Errorf("download: gallery item is not image or video")
	}
}

// ytdlpKind maps a plan onto the runner's Kind switch.
func ytdlpKind(plan downloadPlan) string {
	switch plan.kind {
	case dlAudio, dlAudioDoc, dlAudioVN:
		return "audio"
	default:
		return "video"
	}
}

// readMediaFile reads one downloaded file with a hard byte cap: the size is
// checked before the read and the read itself is bounded, so an oversized or
// growing file fails clearly with download.ErrFileTooLarge instead of being
// silently truncated or blowing the process memory budget.
func readMediaFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("download: output is not a regular file")
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%w: %d bytes exceeds the %d byte cap", download.ErrFileTooLarge, info.Size(), limit)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: file grew past the %d byte cap", download.ErrFileTooLarge, limit)
	}
	if len(data) == 0 {
		return nil, errors.New("download: output file is empty")
	}
	return data, nil
}

func (d *Deps) tempRoot() string {
	if d.TempDir != "" {
		return d.TempDir
	}
	return os.TempDir()
}
