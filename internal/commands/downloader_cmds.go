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
	"os"
	"path/filepath"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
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
	audioFmt string // yt-dlp --audio-format for audio kinds ("" for video)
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

// downloadExec builds the process runner every job uses. It is a package
// variable only so tests can substitute a fake ExecRunner; production always
// gets download.SystemExec.
var downloadExec = func() download.ExecRunner { return download.SystemExec{} }

func registerDownloaderCommands(reg *dispatch.Registry, deps *Deps) error {
	specs := []dispatch.RouteSpec{
		{Name: "ytdlp", Aliases: []string{
			"yt-dlp", "dl", "download", "unduh", "yt", "youtube",
			"ig", "fb", "x", "xdl", "twdl", "twitdl", "vimeo", "vm",
			"dailymotion", "dm", "twitch", "tw", "reddit", "rd",
			"soundcloud", "sc", "bandcamp", "mixcloud", "mc",
			"ytmusic", "ytm",
		}, Category: "download", Description: "Unduh media dari URL (yt-dlp)",
			Handler: deps.ytdlpCmd()},
		// One canonical command per output shape so the plan always follows the
		// word the user actually typed (v1: ytDlpMode(cht.cmd)).
		{Name: "ytmp4", Category: "download", Description: "YouTube jadi video MP4",
			Handler: deps.ytdlpCmd()},
		{Name: "ytmp3", Category: "download", Description: "YouTube jadi MP3 (dokumen)",
			Handler: deps.ytdlpCmd()},
		{Name: "ytm4a", Aliases: []string{"play"},
			Category: "download", Description: "YouTube jadi audio M4A",
			Handler: deps.ytdlpCmd()},
		{Name: "playvn", Category: "download", Description: "YouTube jadi voice note",
			Handler: deps.ytdlpCmd()},
		{Name: "tiktok", Aliases: []string{"tiktokdl", "tt", "ttdl", "tikdl", "ttdown"},
			Category: "download", Description: "TikTok video",
			Handler: deps.ytdlpCmd()},
		{Name: "facebookdl", Aliases: []string{"fbdl", "facebook"},
			Category: "download", Description: "Facebook video",
			Handler: deps.ytdlpCmd()},
		{Name: "instagramdl", Aliases: []string{"igdl", "instagram"},
			Category: "download", Description: "Instagram post/reels",
			Handler: deps.ytdlpCmd()},
		{Name: "pinterestdl", Aliases: []string{"pindl", "pinsearch"},
			Category: "download", Description: "Pinterest media (gallery-dl)",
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
		if u := strings.TrimSpace(args[0]); u != "" {
			return u
		}
	}
	for _, field := range strings.Fields(quotedText) {
		lower := strings.ToLower(field)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
			return field
		}
	}
	return ""
}

// downloaderUnavailableMessage is the v1 offline hint shown when the queue or
// media adapter is not wired (download tests / degraded boots).
const downloaderUnavailableMessage = "downloader lagi offline 🙏 coba lagi nanti ya."

// ytdlpCmd builds the shared yt-dlp queue handler. The output shape is chosen
// per dispatch from the envelope's own command word, so aliases keep their v1
// meaning (see planForCommand), with v1's inline mode token (`.yt <url> audio`)
// taking precedence exactly like ytDlpMode(cmd) after v1's mode mapping.
func (d *Deps) ytdlpCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		plan := planForCommand(downloadCommandWord(cc.Envelope))
		return d.runDownload(ctx, cc, d.Queue, plan, usageForPlan(plan))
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
		return d.runDownload(ctx, cc, d.GalleryQueue, planImage, usageForPlan(planImage))
	}
}

// usageForPlan is the per-shape usage hint (v1 showUsage per command).
func usageForPlan(plan downloadPlan) string {
	switch plan.kind {
	case dlAudioVN:
		return "🔗 `.playvn <url>` — kasih link yang mau dijadikan voice note ya"
	case dlAudioDoc, dlAudio:
		return "🔗 `.ytmp3 <url>` / `.play <url>` — kasih link yang mau diunduh ya"
	case dlImage:
		return "🔗 `.pindl <url>` — kasih link Pinterest yang mau diunduh ya"
	default:
		return "🔗 `.yt <url>` — kasih link yang mau diunduh ya"
	}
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
	_ = cc.Reply.React(ctx, env.ChatJID, env.MessageID, download.ReactPending)

	done := make(chan error, 1)
	err := q.Submit(ctx, url, func(jobCtx context.Context) error {
		done <- d.downloadAndSend(jobCtx, env.ChatJID, env.MessageID, url, plan)
		return nil
	})
	if err != nil {
		_ = cc.Reply.React(ctx, env.ChatJID, env.MessageID, download.ReactError)
		if errors.Is(err, download.ErrQueueFull) {
			return &dispatch.UsageError{Message: "antrian download penuh 😵 coba lagi beberapa menit lagi ya."}
		}
		return fmt.Errorf("download: %w", err)
	}
	select {
	case <-ctx.Done():
		// The submitted ctx IS the handler ctx, so the queue cancels the job
		// and joins it (Close) — returning here cannot leave the job still
		// sending media (no double-media after the handler returns).
		return ctx.Err()
	case err := <-done:
		if err != nil {
			_ = cc.Reply.React(ctx, env.ChatJID, env.MessageID, download.ReactError)
			cc.MarkMediaFailed()
			return fmt.Errorf("download: %w", err)
		}
		_ = cc.Reply.React(ctx, env.ChatJID, env.MessageID, download.ReactSuccess)
	}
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
	dir, err := os.MkdirTemp(d.tempRoot(), "rhin-dl-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	exec := downloadExec()
	maxFileMB := int((plan.maxBytes + (1 << 20) - 1) >> 20)

	var path string
	switch plan.kind {
	case dlImage:
		path, err = (download.GalleryDLRunner{}).Run(ctx, exec, url, dir, download.GalleryDLOptions{
			CookiesDir: downloadCookiesDir,
			MaxFileMB:  maxFileMB,
		})
	default:
		path, err = (download.YTDLPRunner{}).Run(ctx, exec, url, dir, download.YTDLPOptions{
			Kind:       ytdlpKind(plan),
			AudioFmt:   plan.audioFmt,
			CookiesDir: downloadCookiesDir,
			MaxFileMB:  maxFileMB,
		})
	}
	if err != nil {
		return err
	}

	data, err := readMediaFile(path, plan.maxBytes)
	if err != nil {
		return err
	}

	switch plan.kind {
	case dlImage:
		return d.Media.SendImage(ctx, chatJID, quotedID, "", data)
	case dlAudioDoc:
		doc, ok := d.Media.(DocumentMessenger)
		if !ok {
			return errors.New("downloader: adapter belum bisa kirim dokumen (butuh SendDocument untuk .ytmp3)")
		}
		return doc.SendDocument(ctx, chatJID, quotedID, filepath.Base(path), plan.mime, data)
	case dlAudio, dlAudioVN:
		return d.Media.SendAudio(ctx, chatJID, quotedID, data, plan.kind == dlAudioVN)
	default:
		return d.Media.SendVideo(ctx, chatJID, quotedID, "", data)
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
	if info, statErr := f.Stat(); statErr == nil && info.Size() > limit {
		return nil, fmt.Errorf("%w: %d bytes exceeds the %d byte cap", download.ErrFileTooLarge, info.Size(), limit)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: file grew past the %d byte cap", download.ErrFileTooLarge, limit)
	}
	return data, nil
}

func (d *Deps) tempRoot() string {
	if d.TempDir != "" {
		return d.TempDir
	}
	return os.TempDir()
}
