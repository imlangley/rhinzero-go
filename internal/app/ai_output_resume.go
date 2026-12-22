package app

// ai_output_resume.go wires the bounded AI output choice state to the real
// runtime: semantic choices continue the conversation as the user's next
// message; download choices dispatch the fixed downloader route through the
// guarded nested seam. The click is always the admitted ai_choice frame, so no
// fabricated WhatsApp id or cross-chat replay is possible.

import (
	"context"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

func (a *App) wireAIOutputResume(outputs *commands.AIOutputs, deps *commands.Deps, dispatcher *dispatch.Dispatcher) {
	outputs.SetResume(func(ctx context.Context, cc *dispatch.CommandContext, kind, label, query string) error {
		env := cc.Envelope
		if dispatcher == nil || dispatcher.Reply == nil {
			return &dispatch.UsageError{Message: "pengirim pesan belum siap, coba lagi nanti."}
		}
		execute := func(command, args string) error {
			// The caller propagates res.Err and emits its own truthful failure
			// line, so hide only the child's duplicate generic bubble.
			res := dispatcher.ExecuteNested(dispatch.SuppressFailureFeedback(ctx), dispatch.NestedInvocation{Command: command, RawArgs: args}, time.Now())
			if res.Err != nil {
				return res.Err
			}
			// The child dispatcher already sent any guard/usage feedback.
			if res.Usage || res.Result != dispatch.ResultOK {
				return &dispatch.UsageError{}
			}
			if !res.EffectDone {
				return &dispatch.UsageError{Message: "aksi belum menghasilkan kiriman; coba ulang dengan perintahnya."}
			}
			return nil
		}
		if source, found := strings.CutPrefix(kind, "image_source:"); found {
			switch source {
			case "pinterest", "pinterestvideo", "googleimage", "openimg", "safebooru", "danbooru", "pixiv_safe", "pixiv_nsfw", "waifu", "neko":
			default:
				return &dispatch.UsageError{Message: "source gambarnya ga dikenal."}
			}
			if strings.TrimSpace(query) == "" || strings.Contains(strings.ToLower(query), "--confirm") {
				return &dispatch.UsageError{Message: "query gambarnya ga valid; kirim subjek gambarnya lagi ya."}
			}
			if env.IsGroup && aiNSFWQueryIntent(source, query) {
				// NSFW is private-only in code: a group picker tap never reaches
				// the consent step or the provider.
				return &dispatch.UsageError{Message: "Pencarian NSFW cuma bisa di private chat, bukan di grup."}
			}
			if aiNSFWQueryIntent(source, query) {
				if deps == nil || deps.Confirms == nil {
					return &dispatch.UsageError{Message: "Konfirmasi pencarian NSFW belum tersedia, coba lagi nanti."}
				}
				// The picker tap is not consent. Store the confirmed invocation
				// (count preserved) and let the user-owned Ya/Batal decide; the
				// nested dispatch re-checks owner/admin/provider on that click.
				confirmed := dispatch.NestedInvocation{
					Command: source,
					RawArgs: strings.TrimSpace("--confirm " + strings.TrimSpace(query)),
				}
				confirmed.Args = strings.Fields(confirmed.RawArgs)
				if err := deps.Confirms.Offer(ctx, dispatcher.Reply, env, aiNSFWSearchPrompt(source),
					"pencarian NSFW jalan setelah lu tap.", "Ya, cari",
					commands.ConfirmPayload{Kind: "image_search", Inv: confirmed}); err != nil {
					return err
				}
				// The warning is this frame's delivered effect; the provider run
				// happens only on the user's later click.
				dispatch.RecordEffect(ctx)
				return nil
			}
			return execute(source, query)
		}
		if platform, found := strings.CutPrefix(kind, "download_platform:"); found {
			switch platform {
			case "youtube", "tiktok", "instagram", "facebook", "x", "reddit", "soundcloud", "bandcamp", "mixcloud", "ytmusic", "spotify", "mediafire", "pinterest":
			default:
				return &dispatch.UsageError{Message: "platform download-nya ga dikenal."}
			}
			if err := outputs.RememberDownloadPlatform(env, platform); err != nil {
				return err
			}
			dispatch.MarkNoRetry(ctx)
			if err := dispatcher.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "oke, kirim link "+platform+"-nya sekarang"); err != nil {
				outputs.ConsumePlatformDownload(env)
				return err
			}
			dispatch.RecordEffect(ctx)
			return nil
		}
		switch kind {
		case "download_mp4", "download_mp3":
			command := "ytmp4"
			if kind == "download_mp3" {
				command = "ytmp3"
			}
			if strings.TrimSpace(query) == "" {
				return &dispatch.UsageError{Message: "link aslinya ga ketemu, kirim ulang link-nya ya."}
			}
			return execute(command, query)
		case "cancel":
			if err := dispatcher.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "oke, batal."); err != nil {
				return err
			}
			dispatch.RecordEffect(ctx)
			return nil
		}
		// Semantic button/list choice: continue as the user's next message.
		if deps == nil || deps.AI == nil {
			return &dispatch.UsageError{Message: "AI lagi offline nih, coba lagi nanti ya"}
		}
		text := strings.TrimSpace(label)
		text = ai.SanitizeInputText(text, 1000)
		if text == "" || len([]rune(text)) > 1000 {
			return &dispatch.UsageError{Message: "pilihan AI-nya ga kebaca, coba ulang ya."}
		}
		// ai_continue itself owns the text-AI lease; reuse the real rhin
		// handler for context, accounting and terminal delivery without nesting
		// a second dispatcher (which would charge again and forbid its actions).
		route, ok := a.Router.Lookup("rhin")
		if !ok || route.Spec.Handler == nil {
			return &dispatch.UsageError{Message: "AI belum siap."}
		}
		cc.Envelope.RawArgs = text
		defer func() { cc.Envelope = env }()
		return route.Spec.Handler(ctx, cc)
	})
}
