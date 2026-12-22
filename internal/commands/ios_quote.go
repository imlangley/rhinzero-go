package commands

// ios_quote.go is the shared local .qc/.iqc renderer. It replaces the old
// placeholder bubble and the Xterm API call with one in-process Canvas-style
// draw, so both commands produce the same square iOS sticker.

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	ffmpeg "github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/media/quote"
	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// localNameSource is the optional live-WhatsApp surface behind Deps.Media. It
// resolves one exact participant's display name from local device state only
// (whatsmeow contact push names and its verified LID/PN pairing); it never
// queries the network and never equates LID and PN digits. "" = unknown.
type localNameSource interface {
	LocalDisplayName(ctx context.Context, jid string) string
}

// iosQuoteSticker renders and sends one local iOS quote sticker. The caller
// owns the lease; this function only reports work/no-work and real failures.
// Empty text is allowed only when the inbound replies to a message: that
// message becomes the bubble content (sender = quoted speaker), not an inner
// quote. Text + reply keeps the replied message as the quote block.
func (d *Deps) iosQuoteSticker(ctx context.Context, cc *dispatch.CommandContext, text, timestamp string) error {
	env := cc.Envelope
	if d.Media == nil {
		return &dispatch.UsageError{Message: "butuh koneksi WhatsApp yang aktif dulu nih"}
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	in, err := d.iosQuoteInput(ctx, env, text, timestamp)
	if err != nil {
		return err
	}
	// A resolver read may observe cancellation mid-build; never render or send
	// after that.
	if err := ctx.Err(); err != nil {
		return err
	}
	img, err := quote.RenderImage(in)
	if err != nil {
		cc.MarkMediaFailed()
		return fmt.Errorf("qc render: %w", err)
	}
	webp, _, err := ffmpeg.ConvertImageToSticker(ctx, img, d.stickerMetadata())
	if err != nil {
		cc.MarkMediaFailed()
		return fmt.Errorf("qc sticker: %w", err)
	}
	if err := d.Media.SendSticker(ctx, env.ChatJID, env.MessageID, webp); err != nil {
		return mediaSendFailed(cc, "qc send", err)
	}
	return nil
}

// iosQuoteInput builds the exact render input. It is separate so tests prove
// the command-to-render names/text instead of only counting sent stickers.
func (d *Deps) iosQuoteInput(ctx context.Context, env ingest.Envelope, text, timestamp string) (quote.Input, error) {
	in := quote.Input{Group: env.IsGroup, Timestamp: timestamp}
	text = strings.TrimSpace(text)
	if text == "" {
		if env.Quoted == nil {
			return quote.Input{}, &dispatch.UsageError{Message: iqcReplyUsage(env)}
		}
		content := mention.Passive(strings.TrimSpace(env.Quoted.Text), ingest.MentionedJIDsOf(env.Quoted.RawQuoted))
		if content == "" {
			content = strings.TrimSpace(ingest.DescribeQuotedSpecialContent(env.Quoted.RawQuoted))
		}
		if content == "" {
			return quote.Input{}, &dispatch.UsageError{Message: iqcReplyUsage(env)}
		}
		in.Text = truncateRunes(content, maxMediaToolText)
		in.SenderName = d.iosQuoteName(ctx, env)
		return in, nil
	}
	if len([]rune(text)) > maxMediaToolText {
		return quote.Input{}, &dispatch.UsageError{Message: "teksnya kepanjangan, maks " + strconv.Itoa(maxMediaToolText) + " karakter"}
	}
	in.Text = mention.Passive(text, env.MentionedJIDs)
	in.SenderName = quoteDisplayName(env.SenderJID, env.PushName)
	if env.Quoted != nil {
		qText := mention.Passive(env.Quoted.Text, ingest.MentionedJIDsOf(env.Quoted.RawQuoted))
		if strings.TrimSpace(qText) == "" {
			qText = ingest.DescribeQuotedSpecialContent(env.Quoted.RawQuoted)
		}
		q := &quote.Quote{Text: qText}
		q.SenderName = d.iosQuoteName(ctx, env)
		in.Quote = q
	}
	return in, nil
}

func iqcReplyUsage(env ingest.Envelope) string {
	cmd := strings.TrimSpace(env.Command)
	if cmd == "" {
		cmd = "iqc"
	}
	return iqcUsageFor(menuPrefix(env.Prefix), cmd)
}

// truncateRunes bounds reply-sourced text without rejecting it; the quoted
// message is not user input, so a cut is preferable to a usage error.
func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// The sticker omits an unknown name instead of drawing a placeholder.
func quoteDisplayName(jid, raw string) string {
	name := strings.TrimSpace(raw)
	if mention.Label(jid, name) != name {
		return ""
	}
	return name
}

// iosQuoteName resolves the quoted speaker's own display name from trusted
// local state. It tries at most two stanza-proved candidates (the paired phone
// form, then the raw participant): the current push name when that candidate
// is the sender, then the stored profile, then the live adapter's local
// contact/LID store. It never shows a phone/LID userpart and never derives one
// namespace from the other's digits: an unknown name stays empty and the quote
// block omits the name row.
func (d *Deps) iosQuoteName(ctx context.Context, env ingest.Envelope) string {
	if env.Quoted == nil {
		return ""
	}
	candidates := make([]string, 0, 2)
	add := func(raw string) {
		jid := credits.CanonicalUserJID(raw)
		if jid == "" {
			return
		}
		for _, seen := range candidates {
			if seen == jid {
				return
			}
		}
		candidates = append(candidates, jid)
	}
	add(env.QuotedParticipantAlt)
	add(env.Quoted.Participant)

	for _, who := range candidates {
		if ctx.Err() != nil {
			return ""
		}
		if sameQuoteUser(who, env.SenderJID) || sameQuoteUser(who, env.SenderLID) {
			if name := quoteDisplayName(who, env.PushName); name != "" {
				return name
			}
		}
		if d.DB != nil {
			if p, err := d.DB.GetProfile(ctx, who); err == nil && p != nil {
				if name := quoteDisplayName(who, p.PushName); name != "" {
					return name
				}
			}
		}
		if src, ok := d.Media.(localNameSource); ok {
			if name := quoteDisplayName(who, src.LocalDisplayName(ctx, who)); name != "" {
				return name
			}
		}
	}
	return ""
}

// sameQuoteUser compares two personal JIDs in their canonical namespaces; an
// empty side never matches.
func sameQuoteUser(a, b string) bool {
	ca := credits.CanonicalUserJID(a)
	return ca != "" && ca == credits.CanonicalUserJID(b)
}
