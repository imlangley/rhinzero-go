// downloader_cmds.go — Milestone M5: yt-dlp / gallery-dl queue front-end
// (.ytdlp family, .ytmp3, .tiktok, .instagramdl, .facebookdl, .pinterestdl).
// Behavior mirrors v1 downloader.js: react ⏳ on accept, ✅ on success,
// ❌ + refund on failure so failed commands never burn user credits.
package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
)

// dlKind selects the runner + send shape for one download job.
type dlKind uint8

const (
	dlVideo   dlKind = iota
	dlAudio          // yt-dlp audio, sent as audio
	dlAudioVN        // yt-dlp audio, sent as a voice note (playvn)
	dlImage          // gallery-dl stills
)

func registerDownloaderCommands(reg *dispatch.Registry, deps *Deps) error {
	specs := []dispatch.RouteSpec{
		{Name: "ytdlp", Aliases: []string{
			"yt-dlp", "dl", "download", "unduh", "yt", "youtube",
			"ig", "fb", "x", "xdl", "twdl", "twitdl", "vimeo", "vm",
			"dailymotion", "dm", "twitch", "tw", "reddit", "rd",
			"soundcloud", "sc", "bandcamp", "mixcloud", "mc",
			"ytmusic", "ytm",
		}, Category: "download", Description: "Unduh media dari URL (yt-dlp)",
			Handler: deps.ytdlpCmd(dlVideo)},
		{Name: "ytmp3", Aliases: []string{"ytm4a", "play"},
			Category: "download", Description: "YouTube jadi audio",
			Handler: deps.ytdlpCmd(dlAudio)},
		{Name: "ytmp4", Aliases: []string{"playvn"},
			Category: "download", Description: "YouTube video / voice-note",
			Handler: deps.ytdlpCmd(dlAudioVN)},
		{Name: "tiktok", Aliases: []string{"tiktokdl", "tt", "ttdl", "tikdl", "ttdown"},
			Category: "download", Description: "TikTok video",
			Handler: deps.ytdlpCmd(dlVideo)},
		{Name: "facebookdl", Aliases: []string{"fbdl", "facebook"},
			Category: "download", Description: "Facebook video",
			Handler: deps.ytdlpCmd(dlVideo)},
		{Name: "instagramdl", Aliases: []string{"igdl", "instagram"},
			Category: "download", Description: "Instagram post/reels",
			Handler: deps.ytdlpCmd(dlVideo)},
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

// downloaderUnavailable refunds the caller with the offline hint.
func downloaderUnavailable(ctx context.Context, cc *dispatch.CommandContext) error {
	cc.MarkMediaFailed()
	_ = cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "downloader lagi offline 🙏 coba lagi nanti ya.")
	return nil
}

// ytdlpCmd builds the shared yt-dlp queue handler; kind selects audio/video.
func (d *Deps) ytdlpCmd(kind dlKind) dispatch.HandlerFunc {
	const usage = "🔗 `.yt <url>` — kasih link yang mau diunduh ya"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		return d.runDownload(ctx, cc, d.Queue, kind, usage)
	}
}

// galleryDLCmd drives the gallery-dl queue (pinterest and friends).
func (d *Deps) galleryDLCmd() dispatch.HandlerFunc {
	const usage = "🔗 `.pindl <url>` — kasih link Pinterest yang mau diunduh ya"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		return d.runDownload(ctx, cc, d.GalleryQueue, dlImage, usage)
	}
}

// runDownload is the shared queue front-end: validate URL → ⏳ → queue job
// → send media → ✅, or ❌ + refund on any failure. The handler blocks on a
// done channel drained from the queue worker, so credit commit happens after
// the media actually went out (v1 await semantics).
func (d *Deps) runDownload(ctx context.Context, cc *dispatch.CommandContext, q *download.Queue, kind dlKind, usage string) error {
	if q == nil || d.Media == nil {
		return downloaderUnavailable(ctx, cc)
	}
	env := cc.Envelope
	quoted := ""
	if env.Quoted != nil {
		quoted = env.Quoted.Text
	}
	url := resolveDownloadURL(env.Args, quoted)
	if url == "" {
		cc.MarkMediaFailed()
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
	}
	_ = cc.Reply.React(ctx, env.ChatJID, env.MessageID, download.ReactPending)

	done := make(chan error, 1)
	err := q.Submit(ctx, url, func(jobCtx context.Context) error {
		done <- d.downloadAndSend(jobCtx, env.ChatJID, env.MessageID, url, kind)
		return nil
	})
	if err != nil {
		_ = cc.Reply.React(ctx, env.ChatJID, env.MessageID, download.ReactError)
		cc.MarkMediaFailed()
		if errors.Is(err, download.ErrQueueFull) {
			_ = cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "antrian download penuh 😵 coba lagi beberapa menit lagi ya.")
			return nil
		}
		return fmt.Errorf("download: %w", err)
	}
	select {
	case <-ctx.Done():
		_ = cc.Reply.React(ctx, env.ChatJID, env.MessageID, download.ReactError)
		cc.MarkMediaFailed()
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

// downloadAndSend runs the right runner and sends the result to the chat.
func (d *Deps) downloadAndSend(ctx context.Context, chatJID, quotedID, url string, kind dlKind) error {
	dir, err := os.MkdirTemp(d.tempRoot(), "rhin-dl-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	switch kind {
	case dlImage:
		path, err := (download.GalleryDLRunner{}).Run(ctx, download.SystemExec{}, url, dir, download.GalleryDLOptions{})
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return d.Media.SendImage(ctx, chatJID, quotedID, "", data)
	case dlAudio, dlAudioVN:
		path, err := (download.YTDLPRunner{}).Run(ctx, download.SystemExec{}, url, dir, download.YTDLPOptions{Kind: "audio"})
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return d.Media.SendAudio(ctx, chatJID, quotedID, data, kind == dlAudioVN)
	default:
		path, err := (download.YTDLPRunner{}).Run(ctx, download.SystemExec{}, url, dir, download.YTDLPOptions{Kind: "video"})
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return d.Media.SendVideo(ctx, chatJID, quotedID, "", data)
	}
}

func (d *Deps) tempRoot() string {
	if d.TempDir != "" {
		return d.TempDir
	}
	return os.TempDir()
}
