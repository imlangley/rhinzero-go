// group_status_cmds.go - `.upswgc` / `.swgroup` / `.swgc`: publish a status
// (story) to the invoking group from args text, quoted text, a default greeting
// or a quoted/attached image/video/sticker/audio. NEW file; the parent owns
// registration order.
//
// The commands-side contract (GroupStatusSpec, GroupStatusSender, the shared
// groupStatusSender probe, ErrBroadcastRetryable and the "unavailable"/"media"
// hint strings) is DECLARED ONCE in broadcast_cmds.go. This file only consumes
// it - it must never redeclare any of them.
//
// v1 gate (helpers/Events/group.js:1395-1403): GroupOnly + AdminOnly, WITHOUT
// BotAdminRequired. Text status is a plain ExtendedTextMessage inside the V2
// wrapper (group.js:1416-1452); a safe quoted source preview may ride on it.
//
// The success reply is intentionally a plain acknowledgement. The pinned
// whatsmeow classifies this stanza generically (no is_group_status), so no
// render is guaranteed and none is claimed.
package commands

import (
	"context"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// groupStatusSentMsg is the acknowledgement for a published group status. It
// promises nothing about how (or whether) WhatsApp renders it.
const groupStatusSentMsg = "Pesan status grup dikirim. Cek tampilannya di WhatsApp."

// RegisterGroupStatusCommands registers .upswgc (+ .swgroup/.swgc aliases). The
// parent calls it after RegisterAll; the routes follow the v1 gate exactly.
func RegisterGroupStatusCommands(reg *dispatch.Registry, deps *Deps) error {
	specs := []dispatch.RouteSpec{
		{Name: "upswgc", Aliases: []string{"swgroup", "swgc"},
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Kirim status/story ke grup (teks/media)",
			Handler:     deps.groupStatusCmd()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// statusMediaKind maps an ingested media kind onto the shared spec's media kind
// string, or ok=false when this family does not accept the kind (v1 swgc accepts
// image/video/sticker/audio only - never document/text).
func statusMediaKind(kind ingest.MediaKind) (string, bool) {
	switch kind {
	case ingest.MediaImage:
		return "image", true
	case ingest.MediaVideo, ingest.MediaGif:
		return "video", true
	case ingest.MediaSticker, ingest.MediaAnimatedSticker:
		return "sticker", true
	case ingest.MediaAudio, ingest.MediaVoiceNote:
		return "audio", true
	default:
		return "", false
	}
}

// groupStatusCmd publishes one group status. Text comes from args, quoted text
// or the v1 default greeting; media is resolved through the shared probe BEFORE
// downloading, then downloaded once and handed to the same transport.
//
// Media selection mirrors the live adapter EXACTLY (adapter.go downloadMedia):
// when the quote carries media it WINS over anything attached, so the kind, the
// replay refusal and the downloaded bytes all describe the SAME source. A real
// download/send failure marks the media failure so the dispatcher applies the
// media refund ratio; no-work and missing capability stay UsageError.
func (d *Deps) groupStatusCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		env := cc.Envelope
		if !env.IsGroup || !strings.HasSuffix(env.ChatJID, "@g.us") {
			return &dispatch.UsageError{Message: "command ini cuma buat di grup"}
		}
		// Quote-first selection, identical to adapter.downloadMedia: the quoted
		// media wins whenever it carries any, else the attached leaf. The kind,
		// the replay refusal and the downloaded bytes therefore all describe the
		// SAME source.
		quotedMedia := env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone
		var kind ingest.MediaKind
		if quotedMedia {
			kind = env.Quoted.Media.Kind
		} else {
			kind = env.Media.Kind
		}
		mediaKind := ""
		if kind != ingest.MediaNone {
			var ok bool
			mediaKind, ok = statusMediaKind(kind)
			if !ok {
				return &dispatch.UsageError{Message: "kirim atau reply media (foto/video/stiker/audio) buat status grup"}
			}
		}
		// Refuse view-once/ephemeral BEFORE any download/publish. The SELECTED
		// source decides: a quote is judged by its own raw (the invoking
		// command's IsViewOnce/EphemeralExpiration describe THIS message, not the
		// quote), an attached leaf by the normalized flags plus its raw. A
		// nil/malformed raw selection fails closed rather than fabricating
		// provenance: the shared helper treats nil raw as a clean kind-only
		// frame, so the precondition is enforced here.
		selectedRaw := env.Raw
		if quotedMedia {
			selectedRaw = env.Quoted.RawQuoted
		}
		if (mediaKind != "" || quotedMedia) && selectedRaw == nil {
			return &dispatch.UsageError{Message: broadcastReplayBlocked}
		}
		if quotedMedia {
			if err := broadcastQuoteHasReplayProvenance(env.Quoted); err != nil {
				return err
			}
		} else if mediaKind != "" {
			if err := broadcastRejectReplay(env, env.Raw); err != nil {
				return err
			}
		}
		caption := strings.TrimSpace(env.RawArgs)
		captionJIDs := env.MentionedJIDs
		if quotedMedia && caption == "" {
			caption = strings.TrimSpace(env.Quoted.Text)
			captionJIDs = ingest.MentionedJIDsOf(env.Quoted.RawQuoted)
		}
		if mediaKind == "" {
			text := strings.TrimSpace(env.RawArgs)
			textJIDs := env.MentionedJIDs
			if text == "" && env.Quoted != nil {
				text = strings.TrimSpace(env.Quoted.Text)
				textJIDs = ingest.MentionedJIDsOf(env.Quoted.RawQuoted)
			}
			if text == "" {
				// A status has no mention surface and the greeting is a display
				// string: an unsafe push name becomes the neutral label.
				text = "Haii semua!! yang buat sw ini adalah " + mention.Label(env.SenderJID, env.PushName)
				textJIDs = nil
			}
			caption = text
			captionJIDs = textJIDs
			// A quoted text source is only reusable when its whole chain is
			// clean; the same guard also gates preview extraction below.
			if env.Quoted != nil && env.Quoted.RawQuoted != nil {
				if err := broadcastQuoteHasReplayProvenance(env.Quoted); err != nil {
					return err
				}
			}
		}
		// A status has no mention surface: a copied @number stays passive text.
		// The caption SOURCE's own mention metadata is used for detection (a
		// short/opaque "@abc" is invisible without it); no JID is transferred.
		caption = mention.Passive(caption, captionJIDs)
		// Everything below may touch the network; answer every configuration
		// gap first.
		sender, ok := groupStatusSender(d)
		if !ok {
			return &dispatch.UsageError{Message: broadcastSWGCUnavailable}
		}
		if mediaKind != "" && d.DownloadMedia == nil {
			return &dispatch.UsageError{Message: broadcastMediaUnavail}
		}
		if cc.Reply == nil {
			return &dispatch.UsageError{Message: "status grup belum siap - balasan belum terpasang"}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var data []byte
		var mime string
		var declared uint32
		if mediaKind != "" {
			var err error
			data, mime, err = d.DownloadMedia(ctx, env)
			if err != nil {
				cc.MarkMediaFailed()
				return fmt.Errorf("status grup media: %w", err)
			}
			if len(data) == 0 {
				return &dispatch.UsageError{Message: broadcastMediaUnavail}
			}
			// Same guard as `.broadcast mode swgc`: the ACTUAL payload decides,
			// with the SELECTED source's declared length as the video fallback.
			declared = env.Media.Seconds
			if quotedMedia {
				declared = env.Quoted.Media.Seconds
			}
			if err := groupStatusMediaGuard(mediaKind, data, declared); err != nil {
				return err
			}
		}
		var preview *GroupStatusPreview
		if mediaKind == "" {
			preview = groupStatusSourcePreview(env.Quoted, caption)
		}
		spec := GroupStatusSpec{
			MediaKind:       mediaKind,
			Media:           data,
			MimeType:        mime,
			Caption:         caption,
			DurationSeconds: declared,
			Preview:         preview,
		}
		if err := sender.SendGroupStatus(ctx, env.ChatJID, spec); err != nil {
			// Real send/upload failure keeps the cause and emits no success
			// acknowledgement. Only a media publish has a media cost to refund.
			if mediaKind != "" {
				cc.MarkMediaFailed()
			}
			return fmt.Errorf("status grup: %w", err)
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, groupStatusSentMsg)
	}
}
