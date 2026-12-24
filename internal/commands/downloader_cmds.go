// downloader_cmds.go — Milestone M5: yt-dlp / gallery-dl queue front-end
// (.ytdlp family, .ytmp3, .ytm4a, .play, .ytmp4, .playvn, .tiktok,
// .instagramdl, .facebookdl, .pinterestdl).
// Behavior mirrors v1 downloader.js: react ⏳ on accept, ✅ on success,
// ❌ + refund on failure so failed commands never burn user credits.
package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/media"
	mediaffmpeg "github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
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

// Approved download routing policy (operator 2026-12-06, revised 2026-12-07,
// unified inline cap 2026-12-14): image, PNG, audio and video ship inline at or
// below the shared 100 MB inline cap (inclusive); anything larger ships as the
// original document. A single-file CLI job may stage up to the document ceiling
// and stream that file to the adapter; bulk (gallery) and API lanes stay at the
// buffered 200 MB cap. A confirmed hvcC configuration defect, or a codec/pixel
// format WhatsApp cannot take inline, is re-encoded to H.264 (the only shape
// that played on the tested device); everything else is copied/remuxed or has
// only its audio repaired. PNG is never re-encoded.
const (
	// maxSendImageBytes is the JPEG target after compression: recompression
	// holds the decoded image plus the encoded result, so a still above this is
	// compressed toward it or shipped as the original document, never rejected.
	maxSendImageBytes = 16 << 20

	maxDownloadBytes = media.MaxDownloadBytes // buffered RAM fetch/send cap (200 MB)
	// maxDocumentBytes is the largest file one document send may carry; above
	// the inline cap it goes through the streaming adapter, never a RAM copy.
	maxDocumentBytes = media.MaxDocumentBytes

	// The inline/document boundary is the shared media constant the adapter and
	// wa validation enforce, so classification can never route an item the send
	// path then rejects for size.
	maxInlineVideoBytes   = media.MaxInlineVideoBytes          // inline video cap
	maxInlineImageBytes   = media.MaxInlineImageAudioBytes     // inline image cap
	maxInlineAudioBytes   = media.MaxInlineImageAudioBytes     // inline audio cap
	maxImageCompressBytes = mediaffmpeg.MaxNormalizeInputBytes // compression input safety (64 MiB)
	// Inline image guards mirror wa's send validation so an invalid or huge
	// still becomes a document here instead of failing inside the upload.
	maxInlineImageDimension = 8192
	maxInlineImagePixels    = media.MaxInlineImagePixels
)

// prepareDownloadVideoFile is the mediaffmpeg file-to-file seam: copy, remux a
// wrong container, repair malformed audio, or re-encode a confirmed hvcC defect
// or an inline-unsupported codec to H.264. Normal videos are never re-encoded.
// Tests can fake the decision.
var prepareDownloadVideoFile = mediaffmpeg.PrepareDownloadVideoFile

// compressDownloadImage is the bounded-compression seam for JPEG (and converted
// WebP/GIF) stills above the inline cap. CompressImageToFit always re-encodes to
// JPEG, so the caller relabels the result image/jpeg. PNG never reaches this
// seam (operator 2026-12-06). A variable so a focused test can avoid a real
// multi-megabyte FFmpeg run.
var compressDownloadImage = mediaffmpeg.CompressImageToFit

// downloadPlan is the output shape one command must produce. It is resolved
// from the *actual* command word that fired (v1 sendYtDlpDownload's
// `options.cmd || cht.cmd` → ytDlpMode), never from the canonical route a
// typed alias happened to land on: `playvn` is a voice note while `ytmp4`
// is a video even though both share the same yt-dlp family.
type downloadPlan struct {
	kind     dlKind
	audioFmt string // yt-dlp --audio-format for audio kinds ( "" for video)
	maxBytes int64  // per-file staging cap handed to the runner (single file: document ceiling)
	mime     string // mime the send path should label the document with
}

var (
	// A single-file CLI job may stage one document-sized file: the queue bounds
	// how many jobs run, the shared payload admission is taken before staging,
	// and the runner postflight deletes an over-cap output. The send path
	// streams the file, so RAM stays at the buffered cap.
	planVideo = downloadPlan{
		kind: dlVideo, maxBytes: maxDocumentBytes,
	}
	planAudioM4A = downloadPlan{
		kind: dlAudio, audioFmt: "m4a", maxBytes: maxDocumentBytes,
	}
	planAudioMP3Doc = downloadPlan{
		kind: dlAudioDoc, audioFmt: "mp3", maxBytes: maxDocumentBytes,
		mime: "audio/mpeg",
	}
	planAudioVoice = downloadPlan{
		// A WhatsApp voice note is Opus in an OGG container. v1 sent the m4a
		// export with ptt=true, which is not codec-compatible; asking yt-dlp
		// for opus (an existing runner option) yields bytes the adapter's
		// audio/ogg; codecs=opus label actually describes.
		kind: dlAudioVN, audioFmt: "opus", maxBytes: maxDocumentBytes,
	}
	// Gallery-dl is the bulk lane: its per-file cap stays at the buffered size so
	// a batch can never stage several document-sized files at once.
	planImage = downloadPlan{
		kind: dlImage, maxBytes: maxDownloadBytes,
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

// DocumentMessenger is the optional document-send surface `ytmp3` needs. It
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

// DocumentReaderMessenger is the optional streaming document surface for a file
// above the inline cap. src is the caller's open file and size its stat size;
// the adapter must stream it (whatsmeow's UploadReader stages to a temp file)
// instead of reading it whole.
type DocumentReaderMessenger interface {
	SendDocumentReader(ctx context.Context, chatJID, quotedID, fileName, mime, caption string, src io.Reader, size int64) error
}

// GalleryAlbumMessenger is the optional multi-item album capability. Once
// SendAlbum attempts the parent (SendAttempted), the caller must return its
// partial failure instead of resending items, even with an empty ParentID.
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
)

// downloadAPIResolver is the command-side seam; download.APIClient owns the
// real canonical gateway adapter and never imports commands (no cycle).
type downloadAPIResolver interface {
	Resolve(ctx context.Context, raw string, platform download.Platform, requested download.MediaMode, single bool, dir string) (download.APIResult, error)
}

// newDownloadAPI wraps the one shared RhinAPI client built at boot; it never
// fabricates a client from env/config per request.
var newDownloadAPI = func(client *rhinapi.Client) downloadAPIResolver {
	return &download.APIClient{RhinAPI: client}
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
	if deps != nil {
		deps.downloadModeCache()
	}
	specs := []dispatch.RouteSpec{
		{Name: "ytdlp", Aliases: []string{
			"yt-dlp", "dl", "download", "unduh", "yt", "youtube",
			"ig", "fb", "x", "xdl", "twdl", "twitdl", "reddit", "rd",
			"soundcloud", "sc", "bandcamp", "mixcloud", "mc",
			"ytmusic", "ytm",
		}, Category: "download", AllowReaction: true, Description: "Unduh media dari tautan",
			PriceAs: customDownloadCommand, Handler: deps.anyLinkCmd()},
		// One canonical command per output shape so the plan always follows the
		// word the user actually typed (v1: ytDlpMode(cht.cmd)).
		{Name: "ytmp4", Category: "download", Description: "Unduh video YouTube",
			Handler: deps.ytdlpCmd()},
		{Name: "ytmp3", Category: "download", Description: "Unduh audio YouTube sebagai MP3",
			Handler: deps.ytdlpCmd()},
		{Name: "ytm4a", Aliases: []string{"play"},
			Category: "download", AllowReaction: true, Description: "Unduh audio YouTube sebagai M4A",
			Handler: deps.ytdlpCmd()},
		{Name: "playvn", Category: "download", Description: "Kirim audio YouTube sebagai pesan suara",
			Handler: deps.ytdlpCmd()},
		{Name: "tiktok", Aliases: []string{"tiktokdl", "tt", "ttdl", "tikdl", "ttdown"},
			Category: "download", AllowReaction: true, Description: "Unduh video atau foto TikTok",
			Handler: deps.ytdlpCmd()},
		{Name: "facebookdl", Aliases: []string{"fbdl", "facebook"},
			Category: "download", AllowReaction: true, Description: "Unduh video Facebook",
			Handler: deps.ytdlpCmd()},
		{Name: "instagramdl", Aliases: []string{"igdl", "instagram"},
			Category: "download", AllowReaction: true, Description: "Unduh postingan atau reels Instagram",
			Handler: deps.ytdlpCmd()},
		{Name: "pinterestdl", Aliases: []string{"pindl", "pinsearch"},
			Category: "download", AllowReaction: true, Description: "Unduh media Pinterest",
			Handler: deps.galleryDLCmd()},
		{Name: "threadsdl", Aliases: []string{"threaddl"},
			Category: "download", AllowReaction: true, Description: "Unduh media Threads",
			Handler: deps.ytdlpCmd()},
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
const downloaderUnavailableMessage = "fitur unduhnya lagi offline nih, coba lagi bentar ya."

// ytdlpCmd builds the shared yt-dlp queue handler. The output shape is chosen
// per dispatch from the envelope's own command word, so aliases keep their v1
// meaning (see planForCommand), with v1's inline mode token (`yt <url> audio`)
// taking precedence exactly like ytDlpMode(cmd) after v1's mode mapping.
func (d *Deps) ytdlpCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		word := downloadCommandWord(cc.Envelope)
		plan := planForCommand(word)
		return d.runDownload(ctx, cc, d.Queue, plan, usageForCommand(cc.Envelope.Command, plan, menuPrefix(cc.Envelope.Prefix)))
	}
}

// customDownloadCommand names the command that owns a link yt-dlp cannot take;
// empty for every other link.
func customDownloadCommand(rawArgs string) string {
	switch download.PlanForURL(resolveDownloadURL(strings.Fields(rawArgs), "")).Platform {
	case download.PlatformSpotify:
		return "spotify"
	case download.PlatformMediaFire:
		return "mediafire"
	case download.PlatformGitHub:
		return "gitclone"
	}
	return ""
}

// anyLinkCmd is the generic download command: every supported platform works,
// including the ones with their own command.
func (d *Deps) anyLinkCmd() dispatch.HandlerFunc {
	generic := d.ytdlpCmd()
	extra := newExtraDownloader(d)
	custom := map[string]dispatch.HandlerFunc{
		"spotify": extra.spotifyCmd(), "mediafire": extra.mediaFireCmd(), "gitclone": extra.gitCloneCmd(),
	}
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if h := custom[customDownloadCommand(resolveDownloadURL(cc.Envelope.Args, quotedText(cc.Envelope)))]; h != nil {
			return h(ctx, cc)
		}
		return generic(ctx, cc)
	}
}

// downloadCommandWord resolves the effective output command for one frame:
// v1's inline mode token (`yt <link> audio|m4a|mp3|vn|video|mp4|song|music`)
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
		return d.runDownload(ctx, cc, d.GalleryQueue, planImage, usageForCommand(cc.Envelope.Command, planImage, menuPrefix(cc.Envelope.Prefix)))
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
	"rd": {}, "reddit": {},
	"sc": {}, "soundcloud": {},
	"bandcamp": {},
	"mc":       {}, "mixcloud": {},
	"ytm": {}, "ytmusic": {},
	"pinterestdl": {}, "pindl": {}, "pinsearch": {},
	"threadsdl": {}, "threaddl": {},
}

// usageForCommand prefers the typed trigger over the output shape, so `tt` or
// `ig` never answer with the generic `yt` hint. Unknown aliases keep the
// shape hint.
func usageForCommand(cmd string, plan downloadPlan, prefixes ...string) string {
	prefix := "."
	if len(prefixes) > 0 {
		prefix = menuPrefix(prefixes[0])
	}
	cmd = strings.ToLower(strings.TrimSpace(cmd))
	if _, ok := downloaderTypedUsage[cmd]; ok {
		return commandUsage("Unduh media dari tautan.", prefix+cmd+" <tautan>")
	}
	return usageForPlan(plan, prefix)
}

// usageForPlan is the per-shape usage hint (v1 showUsage per command).
func usageForPlan(plan downloadPlan, prefixes ...string) string {
	prefix := "."
	if len(prefixes) > 0 {
		prefix = menuPrefix(prefixes[0])
	}
	switch plan.kind {
	case dlAudioVN:
		return commandUsage("Kirim audio YouTube sebagai pesan suara.", prefix+"playvn <tautan YouTube>")
	case dlAudioDoc, dlAudio:
		return commandUsage("Unduh audio YouTube.", prefix+"ytmp3 <tautan YouTube>", prefix+"play <tautan YouTube>")
	case dlImage:
		return commandUsage("Unduh media Pinterest.", prefix+"pindl <tautan Pinterest>")
	default:
		return commandUsage("Unduh video YouTube.", prefix+"yt <tautan YouTube>")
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
	if errors.As(err, &full) {
		return fmt.Sprintf("antrean unduhan lagi penuh nih (%d/%d). coba lagi beberapa menit ya.", full.Queued, full.Max)
	}
	return "antrean unduhan lagi penuh, coba lagi beberapa menit ya."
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
		return &dispatch.UsageError{Message: "tautan unduhannya ga valid atau ga aman nih."}
	}
	if (env.Command == "threadsdl" || env.Command == "threaddl") && download.PlanForURL(url).Platform != download.PlatformThreads {
		return &dispatch.UsageError{Message: "kasih tautan Threads dari threads.net atau threads.com ya."}
	}
	if plan.kind == dlAudioDoc {
		if _, doc := d.Media.(DocumentMessenger); !doc {
			return &dispatch.UsageError{Message: "gua belum bisa kirim dokumennya nih."}
		}
	}
	// Refuse before the queue, the reaction and any network work.
	if err := download.CheckLink(url); err != nil {
		return downloadLinkUsage(err)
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
		if usage := downloadLinkUsage(err); usage != nil {
			return usage
		}
		if errors.Is(err, rhinapi.ErrNotConfigured) && download.PlanForURL(url).Platform == download.PlatformThreads {
			return &dispatch.UsageError{Message: "fitur unduh Threads belum nyala nih, bilang owner ya."}
		}
		cc.MarkMediaFailed()
		return fmt.Errorf("download: %w", err)
	}
	extraReact(ctx, cc, download.ReactSuccess)
	return nil
}

// downloadLinkUsage words a link that can never be downloaded; nil means the
// failure is something else.
func downloadLinkUsage(err error) error {
	switch {
	case errors.Is(err, download.ErrLive):
		return &dispatch.UsageError{Message: "itu tautan live, ga bisa gua unduh. kirim tautan video atau foto yang udah diposting ya."}
	case errors.Is(err, download.ErrDeadLink):
		return &dispatch.UsageError{Message: "tautannya udah mati atau postingannya udah dihapus. salin ulang dari aplikasinya ya."}
	case errors.Is(err, download.ErrNotPost):
		return &dispatch.UsageError{Message: "itu bukan tautan satu postingan, kayaknya profil, beranda, atau daftar putar. buka video atau fotonya dulu, terus salin tautannya ya."}
	case errors.Is(err, download.ErrNoResolver):
		return &dispatch.UsageError{Message: "tautan ini belum bisa gua unduh nih. coba tautan media dari platform lain ya."}
	case errors.Is(err, download.ErrURLRejected):
		return &dispatch.UsageError{Message: "tautan unduhannya ga valid atau ga aman nih."}
	}
	return nil
}

// downloadAndSend resolves one URL through the bounded engine, cancels the
// download chain, then sends the winner exactly once with the original job
// context. A canceled job never starts a subprocess or a send.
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
	if target.URL != url { // an expanded share link shows what it really is
		if err := download.CheckExpanded(target.URL); err != nil {
			return err
		}
	}
	route, url := target.Plan, target.URL
	platform := route.Platform
	if route.Primary == download.ResolverGalleryDL {
		// v1 parity: a video-shaped command may deliver images when a
		// photo-like URL makes gallery-dl the primary resolver.
		plan = planImage
	}
	// One admission order, one slot: the chain deadline starts BEFORE any wait,
	// and a job allowed above the buffered cap takes the shared payload slot
	// before staging. Nested API/RAM acquisitions that carry this ctx are
	// reentrant, so the dispatcher holding it first (or this job holding it)
	// can never deadlock. The grant is released only after the temp file is
	// gone (RemoveAll below runs first).
	chainCtx, cancelChain := download.WithChainBudget(ctx)
	defer cancelChain()
	resolveCtx := chainCtx
	// The pre-send admission wait is bounded by the same chain deadline, so no
	// slot is ever waited for outside it.
	ramCtx := chainCtx
	if plan.maxBytes > maxDownloadBytes {
		admitted, release, aerr := media.AcquirePayload(chainCtx)
		if aerr != nil {
			return aerr
		}
		defer release()
		resolveCtx, ramCtx = admitted, admitted
	}
	dir, err := os.MkdirTemp(d.tempRoot(), "rhin-dl-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	engine := d.newDownloadEngine(dir, url, quotedID, route, plan, platform)
	res, err := engine.resolve(resolveCtx)
	if err != nil {
		return downloaderFailureNote(withDownloadSizeHint(err, plan.maxBytes))
	}

	// Result references are attached at the ACTUAL content send (after
	// classification), so their kind follows what was really delivered
	// (video-vs-document, audio-vs-document) and a caption bubble never carries
	// one. See sendDownloadResolution.

	// One download payload may occupy RAM at a time: whatsmeow keeps the
	// plaintext and the ciphertext copy during upload, so a batch payload must
	// never overlap a concurrent one. A large job already holds the slot through
	// ramCtx (reentrant no-op); a small job takes it here for the classify/send.
	// The send itself runs on the job ctx: the download chain deadline must
	// never ride along with the upload.
	release, err := media.AcquireDownloadRAM(ramCtx)
	if err != nil {
		engine.dropPendingCache()
		return err
	}
	defer release()

	start := time.Now()
	err = d.sendDownloadResolution(ctx, chatJID, quotedID, res, url)
	if err != nil {
		engine.dropPendingCache()
	} else {
		engine.commitPendingCache()
	}
	d.logDownloadSend(ctx, quotedID, res, platform, err, start)
	return err
}

// sendDownloadResolution is the single send point. Once a result exists, a
// send failure is final: no resolver/API fallback can replay acknowledged or
// ambiguous media.
func (d *Deps) sendDownloadResolution(ctx context.Context, chatJID, quotedID string, res downloadResolution, source string) error {
	ref := downloadRefSource{title: strings.TrimSpace(res.meta.Title), source: source}
	switch {
	case res.apiResult != nil:
		return d.sendAPIResult(ctx, chatJID, quotedID, *res.apiResult, res.plan, res.platform, ref)
	case res.ytPath != "":
		return d.sendYtResult(ctx, chatJID, quotedID, res.ytPath, res.plan, res.platform, ref)
	case len(res.galleryPaths) > 0:
		return d.sendPreparedGallery(ctx, chatJID, quotedID, res.galleryPaths, res.galleryRunErr, res.meta, res.platform, source)
	default:
		return errors.New("download: resolver returned no media")
	}
}

// downloadRefSource carries the human summary and the real source page for a
// result reference. The source is the metadata/post page, never an exact media
// file URL, and is retained only when the resolver actually exposed one.
type downloadRefSource struct {
	title  string
	source string
}

// summary returns the preferred metadata title, else the real delivered file
// name, so a real filename is never dropped just because metadata was empty.
func (r downloadRefSource) summary(fileName, path string) string {
	if s := strings.TrimSpace(r.title); s != "" {
		return s
	}
	if s := strings.TrimSpace(fileName); s != "" {
		return s
	}
	return filepath.Base(path)
}

// downloadRef builds one bounded reference whose kind matches the ACTUAL content
// send (not the requested plan).
func downloadRef(kind, summary, source string) *dispatch.ResultRef {
	if strings.TrimSpace(summary) == "" {
		return nil
	}
	return &dispatch.ResultRef{Kind: kind, ItemOrdinal: 1, Summary: summary, SourceURL: source}
}

// withDownloadRef attaches exactly one reference to a content send. Callers pass
// nil for an ancillary send (a caption), so only real content is anchored.
func withDownloadRef(ctx context.Context, ref *dispatch.ResultRef) context.Context {
	if ref == nil || strings.TrimSpace(ref.Summary) == "" {
		return ctx
	}
	return dispatch.ResultRefsContext(ctx, []dispatch.ResultRef{*ref})
}

func apiRequestedMode(plan downloadPlan) download.MediaMode {
	if plan.kind == dlVideo || plan.kind == dlImage {
		return download.ModeVideo
	}
	return download.ModeAudio
}

// sendAPIResult delivers materialized API files. The first item carries the
// metadata caption; later items stay caption-free, matching gallery parity.
func (d *Deps) sendAPIResult(ctx context.Context, chatJID, quotedID string, result download.APIResult, plan downloadPlan, platform download.Platform, ref downloadRefSource) error {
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
		if err := d.sendPreparedGallery(ctx, chatJID, quotedID, galleryPaths, nil, meta, platform, ref.source); err != nil {
			return err
		}
	}
	for i, path := range audioPaths {
		withCaption := i == 0 && len(galleryPaths) == 0
		audioRef := downloadRefSource{title: meta.Title, source: ref.source}
		if err := d.sendAPIAudio(ctx, chatJID, quotedID, path, plan, platform, withCaption, meta, audioRef); err != nil {
			return err
		}
	}
	return nil
}

func (d *Deps) sendAPIAudio(ctx context.Context, chatJID, quotedID, path string, plan downloadPlan, platform download.Platform, withCaption bool, meta download.MediaMetadata, ref downloadRefSource) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	name := filepath.Base(path)
	caption := ""
	if withCaption {
		caption = buildDownloadCaption(meta, platform, info.Size(), name)
	}
	if plan.kind == dlVideo || plan.kind == dlImage {
		plan = planAudioM4A // TikTok audio extra after the main media
	}
	return d.sendDownloadAudio(ctx, chatJID, quotedID, path, plan, caption, ref)
}

// downloadItem is one classified finished file: inline RAM media bytes or a
// document/video still backed by a local path until send. Classification never
// uploads.
type downloadItem struct {
	kind     wa.MediaKind
	data     []byte
	path     string
	mime     string
	fileName string
	cleanup  func()
}

func (it downloadItem) release() {
	if it.cleanup != nil {
		it.cleanup()
	}
}

// sendYtResult attaches the bounded metadata caption to one finished yt-dlp
// file and routes it by the approved policy: audio inline/document, everything
// else image/video/document after a local suitability decision.
func (d *Deps) sendYtResult(ctx context.Context, chatJID, quotedID, path string, plan downloadPlan, platform download.Platform, ref downloadRefSource) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	// One yt-dlp process wrote both the media and its .info.json sidecar.
	// Bad or oversized metadata is ignored; the verified file still ships.
	meta, metaErr := download.ReadMediaMetadata(path)
	if metaErr != nil {
		meta = download.MediaMetadata{}
	}
	name := filepath.Base(path)
	meta.Platform, meta.FileName = platform, name
	if meta.FileSize <= 0 {
		meta.FileSize = info.Size()
	}
	caption := buildDownloadCaption(meta, platform, info.Size(), name)
	if strings.TrimSpace(ref.title) == "" {
		ref.title = strings.TrimSpace(meta.Title)
	}
	switch plan.kind {
	case dlAudioDoc, dlAudio, dlAudioVN:
		return d.sendDownloadAudio(ctx, chatJID, quotedID, path, plan, caption, ref)
	default:
		return d.sendDownloadMediaFile(ctx, chatJID, quotedID, path, caption, ref)
	}
}

// sendDownloadMediaFile classifies one finished image/video file and sends it,
// attaching the reference to whatever was actually delivered (inline image/video
// or a document fallback).
func (d *Deps) sendDownloadMediaFile(ctx context.Context, chatJID, quotedID, path, caption string, ref downloadRefSource) error {
	item, err := d.classifyDownloadFile(ctx, path)
	if err != nil {
		return err
	}
	defer item.release()
	return d.sendDownloadItem(ctx, chatJID, quotedID, item, caption, downloadItemRef(item, ref))
}

// downloadItemRef derives the reference from the CLASSIFIED item so the kind is
// the real send (a video downgraded to a document is "document").
func downloadItemRef(item downloadItem, ref downloadRefSource) *dispatch.ResultRef {
	kind := "image"
	switch item.kind {
	case wa.MediaKindVideo:
		kind = "video"
	case wa.MediaKindDocument:
		kind = "document"
	}
	return downloadRef(kind, ref.summary(item.fileName, item.path), ref.source)
}

// classifyDownloadFile decides one local image/video file: inline media when
// supported and within cap, otherwise the original document. Only an actual
// local bounded regular downloaded file reaches this point.
func (d *Deps) classifyDownloadFile(ctx context.Context, path string) (downloadItem, error) {
	info, err := os.Stat(path)
	if err != nil {
		return downloadItem{}, err
	}
	if !info.Mode().IsRegular() {
		return downloadItem{}, errors.New("download: output is not a regular file")
	}
	if info.Size() == 0 {
		return downloadItem{}, errors.New("download: output file is empty")
	}
	if info.Size() > maxDocumentBytes {
		return downloadItem{}, sizeReject(media.TooLarge(uint64(info.Size()), maxDocumentBytes))
	}
	name := filepath.Base(path)
	head, err := readFileHead(path, 512)
	if err != nil {
		return downloadItem{}, err
	}
	mime := http.DetectContentType(head)
	if isVideoFile(name, head, mime) {
		return d.classifyDownloadVideo(ctx, path, name, videoMime(name, mime), info.Size())
	}
	if strings.HasPrefix(mime, "image/") {
		return d.classifyDownloadImage(ctx, path, name, mime, info.Size())
	}
	return downloadItem{kind: wa.MediaKindDocument, path: path, mime: mime, fileName: name}, nil
}

// isVideoFile recognizes a video by sniffed type, MP4 brand or a container
// extension the Go sniffer does not know (Matroska, WebM, TS).
func isVideoFile(name string, head []byte, mime string) bool {
	if strings.HasPrefix(mime, "video/") {
		return true
	}
	if len(head) >= 12 && string(head[4:8]) == "ftyp" {
		return true
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp4", ".m4v", ".mov", ".webm", ".mkv", ".ts", ".flv", ".avi", ".wmv", ".3gp":
		return true
	}
	return false
}

// videoMime keeps a detected video type, else names the container so a document
// fallback is not mislabeled as MP4.
func videoMime(name, detected string) string {
	if strings.HasPrefix(detected, "video/") {
		return detected
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mkv":
		return "video/x-matroska"
	case ".webm":
		return "video/webm"
	case ".mov":
		return "video/quicktime"
	default:
		return "video/mp4"
	}
}

// classifyDownloadVideo asks the mediaffmpeg seam for a copy/remux/audio-repair
// or H.264 re-encode preparation. inline=false (an unrepairable source or an
// oversized result) means the original file ships as a document.
func (d *Deps) classifyDownloadVideo(ctx context.Context, path, name, mime string, size int64) (downloadItem, error) {
	if !strings.HasPrefix(mime, "video/") {
		mime = "video/mp4"
	}
	doc := downloadItem{kind: wa.MediaKindDocument, path: path, mime: mime, fileName: name}
	if size > maxInlineVideoBytes {
		return doc, nil
	}
	dir, err := os.MkdirTemp(d.tempRoot(), "rhin-dl-video-")
	if err != nil {
		return downloadItem{}, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	inline, prepared, err := prepareDownloadVideoFile(ctx, path, filepath.Join(dir, "prepared.mp4"))
	if err != nil {
		cleanup()
		return downloadItem{}, fmt.Errorf("download: prepare video: %w", err)
	}
	if d.Logger != nil {
		// Diagnostic only: no URL, media bytes or chat identifiers. A false
		// passthrough means a remux, audio repair or H.264 re-encode ran.
		d.Logger.InfoContext(ctx, "download_video_prepare",
			"inline", inline, "passthrough", inline && prepared == path, "source_bytes", size)
	}
	if !inline || prepared == "" {
		cleanup()
		return doc, nil
	}
	pinfo, err := os.Stat(prepared)
	if err != nil {
		cleanup()
		return downloadItem{}, err
	}
	if pinfo.Size() > maxInlineVideoBytes {
		cleanup()
		return doc, nil
	}
	return downloadItem{kind: wa.MediaKindVideo, path: prepared, mime: "video/mp4", fileName: name, cleanup: cleanup}, nil
}

// classifyDownloadImage keeps a JPEG/PNG inline after the existing WebP/GIF
// conversion and bounded compression. A failed or oversized preparation, an
// unreadable still, or a file above the compression safety cap ships the
// original document instead of failing inside the upload.
//
// Every item stays path-backed so a gallery batch never retains all images in
// RAM: an untouched JPEG/PNG keeps its original file, a converted/compressed
// still is staged to a temp file, and the send path reads one item into RAM
// just-in-time. This bounds live memory when the batch also carries a 200 MB
// document (10 inline images + doc + ciphertext would otherwise exceed 512 MiB).
func (d *Deps) classifyDownloadImage(ctx context.Context, path, name, mime string, size int64) (downloadItem, error) {
	doc := downloadItem{kind: wa.MediaKindDocument, path: path, mime: mime, fileName: name}
	if size > maxInlineImageBytes {
		return doc, nil
	}
	// An untouched JPEG/PNG within the inline cap ships from its original file
	// and is not read here (its byte count is the stat size). PNG is never
	// re-encoded, so an over-cap PNG ships as the original document (operator
	// 2026-12-06: transparency preserved).
	if mime == "image/png" {
		if err := validateInlineImageFile(path); err != nil {
			return doc, nil
		}
		return downloadItem{kind: wa.MediaKindImage, path: path, mime: mime, fileName: name}, nil
	}
	if mime == "image/jpeg" && size <= maxSendImageBytes {
		if err := validateInlineImageFile(path); err != nil {
			return doc, nil
		}
		return downloadItem{kind: wa.MediaKindImage, path: path, mime: mime, fileName: name}, nil
	}
	// WebP/GIF conversion or an over-target JPEG compression: read the bounded
	// source, transform, then stage the result to a temp file. A JPEG still
	// within the unified inline cap but above the compression safety cap ships
	// unchanged rather than as a document.
	if size > maxImageCompressBytes {
		if mime == "image/jpeg" {
			if err := validateInlineImageFile(path); err != nil {
				return doc, nil
			}
			return downloadItem{kind: wa.MediaKindImage, path: path, mime: mime, fileName: name}, nil
		}
		return doc, nil
	}
	data, err := readMediaFile(path, maxImageCompressBytes)
	if err != nil {
		return downloadItem{}, err
	}
	if mime != "image/jpeg" && mime != "image/png" {
		converted, cerr := mediaffmpeg.Convert(ctx, data, mediaffmpeg.FormatJPEG)
		if cerr != nil {
			if ctx.Err() != nil {
				return downloadItem{}, ctx.Err()
			}
			return doc, nil
		}
		data, mime = converted, "image/jpeg"
	}
	if int64(len(data)) > maxSendImageBytes {
		compressed, cerr := compressDownloadImage(ctx, data, maxSendImageBytes)
		if cerr != nil || int64(len(compressed)) > maxSendImageBytes {
			if ctx.Err() != nil {
				return downloadItem{}, ctx.Err()
			}
			return doc, nil
		}
		data, mime = compressed, "image/jpeg" // CompressImageToFit always encodes JPEG
	}
	if err := validInlineImage(data); err != nil {
		return doc, nil
	}
	staged, cleanup, werr := d.stageInlineImage(data)
	if werr != nil {
		return downloadItem{}, werr
	}
	return downloadItem{kind: wa.MediaKindImage, path: staged, mime: mime, fileName: name, cleanup: cleanup}, nil
}

// stageInlineImage writes a converted or compressed still to a temp file so the
// classified item stays path-backed; the send path reads it back into RAM
// just-in-time. The returned cleanup removes the file when the item is released.
func (d *Deps) stageInlineImage(data []byte) (string, func(), error) {
	f, err := os.CreateTemp(d.tempRoot(), "rhin-dl-img-*.jpg")
	if err != nil {
		return "", nil, err
	}
	path := f.Name()
	cleanup := func() { _ = os.Remove(path) }
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		cleanup()
		return "", nil, err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", nil, err
	}
	return path, cleanup, nil
}

// validInlineImage mirrors wa's send-time image guard so a decode or dimension
// failure becomes a document before the upload starts.
func validInlineImage(data []byte) error {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return err
	}
	return validateInlineImageConfig(cfg)
}

// validateInlineImageFile runs the same guard on an untouched image by decoding
// only its header, so classification never loads the whole file into RAM.
func validateInlineImageFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return err
	}
	return validateInlineImageConfig(cfg)
}

func validateInlineImageConfig(cfg image.Config) error {
	if cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > maxInlineImageDimension || cfg.Height > maxInlineImageDimension {
		return errors.New("download: image dimensions out of range")
	}
	if cfg.Width*cfg.Height > maxInlineImagePixels {
		return errors.New("download: image pixel count out of range")
	}
	return nil
}

// sendDownloadAudio sends supported audio inline up to the shared inline cap and
// the original document above it. .ytmp3 is always a document. The reference kind
// follows the actual send (audio vs document), and a caption stanza never carries
// it.
func (d *Deps) sendDownloadAudio(ctx context.Context, chatJID, quotedID, path string, plan downloadPlan, caption string, ref downloadRefSource) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	name := filepath.Base(path)
	summary := ref.summary(name, path)
	if plan.kind == dlAudioDoc {
		return d.sendDownloadDocumentFile(ctx, chatJID, quotedID, path, name, plan.mime, caption, downloadRef("document", summary, ref.source))
	}
	if info.Size() > maxInlineAudioBytes {
		return d.sendDownloadDocumentFile(ctx, chatJID, quotedID, path, name, audioMime(name), caption, downloadRef("document", summary, ref.source))
	}
	data, err := readMediaFile(path, maxInlineAudioBytes)
	if err != nil {
		return err
	}
	if _, err := wa.ValidateInlineAudio(data, plan.kind == dlAudioVN); err != nil {
		return d.sendDownloadDocumentFile(ctx, chatJID, quotedID, path, name, audioMime(name), caption, downloadRef("document", summary, ref.source))
	}
	audioRef := downloadRef("audio", summary, ref.source)
	if captioned, ok := d.Media.(CaptionedAudioMessenger); ok {
		return captioned.SendAudioCaption(withDownloadRef(ctx, audioRef), chatJID, quotedID, caption, data, plan.kind == dlAudioVN)
	}
	if audioRef != nil {
		// Caption is metadata, not the content result: send it WITHOUT the ref,
		// then the audio (the real content send) carries the reference.
		if strings.TrimSpace(caption) != "" {
			if err := d.sendCaptionText(dispatch.WithoutResultRefs(ctx), chatJID, quotedID, caption); err != nil {
				return err
			}
		}
		return d.Media.SendAudio(withDownloadRef(ctx, audioRef), chatJID, quotedID, data, plan.kind == dlAudioVN)
	}
	if captioned, ok := d.Media.(CaptionedAudioMessenger); ok {
		return captioned.SendAudioCaption(ctx, chatJID, quotedID, caption, data, plan.kind == dlAudioVN)
	}
	if err := d.sendCaptionText(ctx, chatJID, quotedID, caption); err != nil {
		return err
	}
	return d.Media.SendAudio(ctx, chatJID, quotedID, data, plan.kind == dlAudioVN)
}

// sendDownloadDocumentFile delivers one local document. Above the inline cap it
// streams from its path through the optional DocumentReaderMessenger, so a
// document-sized file never needs a RAM copy; without that surface a file up to
// the buffered cap is read whole (old mocks stay valid) and anything above it
// fails closed with the real size and limit. Only an irregular, empty, or
// over-ceiling file fails before any send.
func (d *Deps) sendDownloadDocumentFile(ctx context.Context, chatJID, quotedID, path, fileName, mime, caption string, ref *dispatch.ResultRef) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return errors.New("download: document output is not a non-empty regular file")
	}
	if info.Size() > maxDocumentBytes {
		return sizeReject(media.TooLarge(uint64(info.Size()), maxDocumentBytes))
	}
	if strings.TrimSpace(fileName) == "" {
		fileName = filepath.Base(path)
	}
	if sender, ok := d.Media.(DocumentReaderMessenger); ok && info.Size() > media.MaxInlineBytes {
		return d.sendDownloadDocumentReader(ctx, chatJID, quotedID, path, fileName, mime, caption, info.Size(), sender, ref)
	}
	if info.Size() > maxDownloadBytes {
		return sizeReject(media.TooLarge(uint64(info.Size()), maxDownloadBytes))
	}
	data, err := readMediaFile(path, maxDownloadBytes)
	if err != nil {
		return err
	}
	return d.sendDownloadDocumentDataRef(ctx, chatJID, quotedID, fileName, mime, caption, data, ref)
}

// sendDownloadDocumentReader streams one local document from its file instead of
// reading it into RAM. The file stays open only for the send; the adapter gets
// the stat size so it can bound the upload.
func (d *Deps) sendDownloadDocumentReader(ctx context.Context, chatJID, quotedID, path, fileName, mime, caption string, size int64, sender DocumentReaderMessenger, ref *dispatch.ResultRef) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if mime == "" {
		mime = "application/octet-stream"
	}
	return sender.SendDocumentReader(withDownloadRef(ctx, ref), chatJID, quotedID, fileName, mime, caption, f, size)
}

// sendDownloadDocumentData is the shared extra-lane entry with no result
// reference.
func (d *Deps) sendDownloadDocumentData(ctx context.Context, chatJID, quotedID, fileName, mime, caption string, data []byte) error {
	return d.sendDownloadDocumentDataRef(ctx, chatJID, quotedID, fileName, mime, caption, data, nil)
}

// sendDownloadDocumentDataRef delivers one bounded RAM document and anchors the
// reference only on the document stanza, never on a separate caption stanza. A
// captioned transport carries the metadata card on the same stanza, so the ref
// rides that single content send.
func (d *Deps) sendDownloadDocumentDataRef(ctx context.Context, chatJID, quotedID, fileName, mime, caption string, data []byte, ref *dispatch.ResultRef) error {
	if len(data) == 0 {
		return errors.New("download: document payload is empty")
	}
	if int64(len(data)) > maxDownloadBytes {
		return sizeReject(media.TooLarge(uint64(len(data)), maxDownloadBytes))
	}
	if strings.TrimSpace(fileName) == "" {
		fileName = "download"
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	if captioned, ok := d.Media.(CaptionedDocumentMessenger); ok && caption != "" {
		return captioned.SendDocumentCaption(withDownloadRef(ctx, ref), chatJID, quotedID, fileName, mime, caption, data)
	}
	doc, ok := d.Media.(DocumentMessenger)
	if !ok {
		return errors.New("downloader: adapter belum bisa kirim dokumen (butuh SendDocument)")
	}
	if caption != "" {
		if err := d.sendCaptionText(dispatch.WithoutResultRefs(ctx), chatJID, quotedID, caption); err != nil {
			return err
		}
	}
	return doc.SendDocument(withDownloadRef(ctx, ref), chatJID, quotedID, fileName, mime, data)
}

// sendDownloadItem sends one classified item exactly once. ref (when non-nil)
// rides only the actual content send.
func (d *Deps) sendDownloadItem(ctx context.Context, chatJID, quotedID string, item downloadItem, caption string, ref *dispatch.ResultRef) error {
	switch item.kind {
	case wa.MediaKindDocument:
		return d.sendDownloadDocumentFile(ctx, chatJID, quotedID, item.path, item.fileName, item.mime, caption, ref)
	case wa.MediaKindImage:
		data, err := downloadItemImageData(item)
		if err != nil {
			return err
		}
		return d.Media.SendImage(withDownloadRef(ctx, ref), chatJID, quotedID, caption, data)
	case wa.MediaKindVideo:
		data, err := downloadItemVideoData(item)
		if err != nil {
			return err
		}
		return d.Media.SendVideo(withDownloadRef(ctx, ref), chatJID, quotedID, caption, data)
	default:
		return fmt.Errorf("download: unsupported media kind %q", item.kind)
	}
}

// downloadItemImageData reads one classified image's bytes into RAM just-in-time
// (≤ the inline image cap) so a gallery batch holds at most one item's pixels
// while it sends; an in-RAM payload (a search result built before
// classification) is reused.
func downloadItemImageData(item downloadItem) ([]byte, error) {
	if len(item.data) > 0 {
		return item.data, nil
	}
	return readMediaFile(item.path, maxInlineImageBytes)
}

// downloadItemVideoData returns one inline video's bytes. A prepared video is
// read from its bounded temp file at send time (≤100 MB) so a gallery batch does
// not hold every video at once; an already-classified RAM payload is reused.
func downloadItemVideoData(item downloadItem) ([]byte, error) {
	if len(item.data) > 0 {
		return item.data, nil
	}
	return readMediaFile(item.path, maxInlineVideoBytes)
}

// audioMime labels an audio document by its original file extension.
func audioMime(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".m4a", ".mp4":
		return "audio/mp4"
	case ".ogg", ".opus":
		return "audio/ogg"
	case ".flac":
		return "audio/flac"
	case ".wav":
		return "audio/wav"
	default:
		return "audio/mpeg"
	}
}

// readFileHead reads at most limit bytes for MIME sniffing without loading the
// whole file.
func readFileHead(path string, limit int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	head := make([]byte, limit)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return head[:n], nil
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

// sendPreparedGallery shares the delivery fanout between local gallery-dl files
// and materialized API files. Every file is classified BEFORE any stanza: one
// document item makes the whole batch sequential (a native album/carousel only
// carries image/video leaves), and the preparation runs once so a
// carousel→album fallback never re-probes or re-prepares a file.
//
// runErr is non-nil when a local resolver delivered a partial set; once those
// files were acknowledged the error is marked partial so no retry or API stage
// can duplicate the send.
func (d *Deps) sendPreparedGallery(ctx context.Context, chatJID, quotedID string, paths []string, runErr error, meta download.MediaMetadata, platform download.Platform, source string) error {
	if len(paths) == 0 {
		if runErr != nil {
			return runErr
		}
		return fmt.Errorf("download: no gallery media found")
	}
	items, err := d.classifyDownloadFiles(ctx, paths)
	if err != nil {
		return err
	}
	defer releaseDownloadItems(items)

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

	// One bounded reference per delivered item: stable ordinal (the order the
	// user receives) and the requested public source page. Only acknowledged
	// content sends persist them; a caption bubble never carries a result ref.
	refs := downloadGalleryRefs(items, source, meta.Title)

	if hasDocumentItem(items) {
		return d.sendGalleryItemsSequential(ctx, chatJID, quotedID, items, caption, runErr, refs)
	}

	// Carousel (default for multi-item galleries) needs the upload seam and 2-10
	// image/video slides. The metadata caption is the carousel's own outer body,
	// so the batch stays one bubble; a pre-send failure falls through to the
	// existing album/sequential path.
	if len(items) > 1 && !d.batchAlbumRequested("") {
		handled, cerr := d.sendGalleryItemsAsCarousel(dispatch.ResultRefsContext(ctx, refs), chatJID, quotedID, items, caption, platform)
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

	if len(items) > 1 {
		if album, ok := d.Media.(GalleryAlbumMessenger); ok {
			if to, err := types.ParseJID(chatJID); err == nil {
				sources := make([]wa.AlbumSource, len(items))
				for i, item := range items {
					target := item
					itemCaption := ""
					if i == 0 {
						itemCaption = caption
					}
					sources[i] = func(ctx context.Context) (wa.MediaSpec, error) {
						return d.galleryItemMediaSpec(ctx, target, itemCaption)
					}
				}
				result, albumErr := album.SendAlbum(dispatch.ResultRefsContext(ctx, refs), to, sources)
				if albumErr == nil {
					if runErr != nil {
						return errors.Join(errMediaPartial, runErr)
					}
					return nil
				}
				switch {
				case !result.SendAttempted && result.ParentID == "" && result.Sent == 0:
					// Pre-send failure: no album stanza exists, so sequential is safe.
				case runErr != nil:
					return errors.Join(errAlbumPartial, fmt.Errorf("download: gallery album: %w", albumErr), runErr)
				default:
					return errors.Join(errAlbumPartial, fmt.Errorf("download: gallery album: %w", albumErr))
				}
			}
		}
	}
	return d.sendGalleryItemsSequential(ctx, chatJID, quotedID, items, caption, runErr, refs)
}

// downloadGalleryRefs builds one bounded reference per delivered gallery item,
// keeping the ordinal the user received and the item's real kind. The summary is
// the shared metadata title when present, else the real per-item file name; the
// ordinal distinguishes each item. The source is the metadata/post page (shared),
// never an exact media-file URL.
func downloadGalleryRefs(items []downloadItem, source, title string) []dispatch.ResultRef {
	refs := make([]dispatch.ResultRef, 0, len(items))
	for i, item := range items {
		kind := "image"
		switch item.kind {
		case wa.MediaKindVideo:
			kind = "video"
		case wa.MediaKindDocument:
			kind = "document"
		}
		summary := strings.TrimSpace(title)
		if summary == "" {
			summary = strings.TrimSpace(item.fileName)
		}
		if summary == "" {
			summary = filepath.Base(item.path)
		}
		if summary == "" {
			summary = fmt.Sprintf("item %d", i+1)
		}
		refs = append(refs, dispatch.ResultRef{
			Kind: kind, ItemOrdinal: i + 1, Summary: summary, SourceURL: source,
		})
	}
	return refs
}

// classifyDownloadFiles classifies a batch once; the caller owns cleanup.
func (d *Deps) classifyDownloadFiles(ctx context.Context, paths []string) ([]downloadItem, error) {
	items := make([]downloadItem, 0, len(paths))
	for _, path := range paths {
		item, err := d.classifyDownloadFile(ctx, path)
		if err != nil {
			releaseDownloadItems(items)
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

func hasDocumentItem(items []downloadItem) bool {
	for _, item := range items {
		if item.kind == wa.MediaKindDocument {
			return true
		}
	}
	return false
}

func releaseDownloadItems(items []downloadItem) {
	for _, item := range items {
		item.release()
	}
}

// sendGalleryItemsSequential sends media and document items in order; only the
// first item carries the metadata caption. A failure after the first ACK is
// marked partial and never retried.
func (d *Deps) sendGalleryItemsSequential(ctx context.Context, chatJID, quotedID string, items []downloadItem, caption string, runErr error, refs []dispatch.ResultRef) error {
	sent := false
	for i, item := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		itemCaption := ""
		if i == 0 {
			itemCaption = caption
		}
		// Each item is its own acknowledged send: attach exactly its own stable
		// ordinal reference, never the whole batch and never a caption-only send.
		var ref *dispatch.ResultRef
		if i < len(refs) {
			ref = &refs[i]
		}
		if err := d.sendDownloadItem(ctx, chatJID, quotedID, item, itemCaption, ref); err != nil {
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

// galleryItemMediaSpec prepares one album leaf from a classified item: its bytes
// are read into RAM just-in-time (≤ the inline image/video cap) at leaf build
// time so the album send never streams from disk.
func (d *Deps) galleryItemMediaSpec(ctx context.Context, item downloadItem, caption string) (wa.MediaSpec, error) {
	switch item.kind {
	case wa.MediaKindImage:
		data, err := downloadItemImageData(item)
		if err != nil {
			return wa.MediaSpec{}, err
		}
		return wa.MediaSpec{Kind: wa.MediaKindImage, Data: data, MimeType: item.mime, Caption: caption}, nil
	case wa.MediaKindVideo:
		data, err := downloadItemVideoData(item)
		if err != nil {
			return wa.MediaSpec{}, err
		}
		return wa.MediaSpec{Kind: wa.MediaKindVideo, Data: data, MimeType: "video/mp4", Caption: caption}, nil
	default:
		return wa.MediaSpec{}, errors.New("download: document cannot join an image/video album")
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

// readMediaFile reads one downloaded file with a hard byte cap. The regular-file
// size is checked first, the buffer is allocated to that exact size, and one
// extra byte is probed afterwards so a file that grew while reading is never
// silently truncated: a file already at the cap is an over-cap lower bound
// (download.ErrFileTooLarge), while one still under the cap only changed
// concurrently and returns a plain change error.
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
	size := info.Size()
	if size > limit {
		return nil, sizeReject(media.TooLarge(uint64(size), limit))
	}
	if size == 0 {
		return nil, errors.New("download: output file is empty")
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(f, data); err != nil {
		return nil, err
	}
	var extra [1]byte
	switch n, err := f.Read(extra[:]); {
	case n > 0:
		return nil, grewWhileReading(size, limit)
	case err != nil && !errors.Is(err, io.EOF):
		return nil, err
	}
	return data, nil
}

// grewWhileReading classifies a file that produced one byte past its stat size:
// at the cap that byte proves the real size is at least limit+1 (an over-cap
// lower bound), while a file still under the cap only changed concurrently.
func grewWhileReading(size, limit int64) error {
	if size >= limit {
		return sizeReject(media.AtLeast(uint64(limit)+1, limit))
	}
	return errors.New("download: output changed while reading")
}

// sizeReject keeps download.ErrFileTooLarge for the cause classifiers while the
// wrapped media size error carries the real numbers to the user (the dispatcher
// renders its Hint automatically).
func sizeReject(err error) error {
	return fmt.Errorf("%w: %w", download.ErrFileTooLarge, err)
}

// downloaderFailureNote routes resolver/API/transport failures through the same
// persona note layer as the other commands: the user sees only the bot's casual
// voice while typed causes stay wrapped for errors.Is/As and logs. A typed size
// error (or the uncounted-size hint note) keeps the dispatcher's numeric hint
// precedence untouched, and cancellation is never reworded.
func downloaderFailureNote(err error) error {
	if err == nil {
		return nil
	}
	var size *media.SizeError
	if errors.As(err, &size) {
		return err
	}
	var note *dispatch.FailureNote
	if errors.As(err, &note) {
		return err
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	switch {
	case errors.Is(err, download.ErrRateLimited):
		return &dispatch.FailureNote{Note: personaBusyNote, Err: err, ExplainNoop: true}
	case errors.Is(err, download.ErrUnavailable):
		return &dispatch.FailureNote{Note: "medianya ga bisa gua unduh nih, kayaknya udah ilang/private. coba tautan lain ya.", Err: err, ExplainNoop: true}
	case errors.Is(err, download.ErrUnsupportedURL):
		return &dispatch.FailureNote{Note: "tautannya ga kebaca nih, coba tautan lain ya.", Err: err, ExplainNoop: true}
	case errors.Is(err, download.ErrAccessChallenge):
		return &dispatch.FailureNote{Note: "situsnya minta verifikasi login nih, coba lagi nanti ya.", Err: err, ExplainNoop: true}
	case errors.Is(err, download.ErrDependencyMissing):
		return &dispatch.FailureNote{Note: "modul unduhnya belum terpasang nih, laporin owner ya.", Err: err, ExplainNoop: true}
	}
	return personaProviderOutageNote(err)
}

// personaProviderOutageNote wraps an unclassified failure in the shared
// persona outage line (same layer as .rhin and providerFailureNote).
func personaProviderOutageNote(err error) error {
	return &dispatch.FailureNote{Note: personaOutageNote, Err: err, ExplainNoop: true}
}

// withDownloadSizeHint handles a resolver size failure (yt-dlp/gallery-dl refuse
// before any bytes reach this lane) that carries no byte count of its own. The
// The downloader does not report the actual size, so the note says that explicitly and names
// the numeric limit; it never invents a size or parses stderr. A failure that
// already carries a typed size (exact or minimum) is returned unchanged.
func withDownloadSizeHint(err error, limit int64) error {
	if err == nil || limit <= 0 || !errors.Is(err, download.ErrFileTooLarge) {
		return err
	}
	var size *media.SizeError
	if errors.As(err, &size) {
		return err
	}
	return &dispatch.FailureNote{
		Note: "unduhannya terlalu besar. coba pilih kualitas yang lebih rendah atau video yang lebih pendek ya.",
		Err:  err,
	}
}

func (d *Deps) tempRoot() string {
	if d.TempDir != "" {
		return d.TempDir
	}
	return os.TempDir()
}
