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
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// iosQuoteSticker renders and sends one local iOS quote sticker. The caller
// owns the lease; this function only reports work/no-work and real failures.
func (d *Deps) iosQuoteSticker(ctx context.Context, cc *dispatch.CommandContext, text, timestamp string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return &dispatch.UsageError{Message: iqcUsage}
	}
	if len([]rune(text)) > maxMediaToolText {
		return &dispatch.UsageError{Message: "teksnya kepanjangan, maks" + strconv.Itoa(maxMediaToolText) + " karakter"}
	}
	if d.Media == nil {
		return &dispatch.UsageError{Message: "adapter media belum siap, butuh koneksi WA aktif"}
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	env := cc.Envelope
	in := quote.Input{Text: text, SenderName: env.PushName, Group: env.IsGroup, Timestamp: timestamp}
	if env.Quoted != nil {
		q := &quote.Quote{Text: env.Quoted.Text}
		if strings.TrimSpace(q.Text) == "" {
			q.Text = ingest.DescribeQuotedSpecialContent(env.Quoted.RawQuoted)
		}
		q.SenderName = d.iosQuoteName(ctx, env)
		in.Quote = q
	}

	pngBytes, err := quote.Render(in)
	if err != nil {
		cc.MarkMediaFailed()
		return fmt.Errorf("qc render: %w", err)
	}
	webp, _, err := ffmpeg.ConvertToSticker(ctx, pngBytes, false, d.stickerMetadata())
	if err != nil {
		cc.MarkMediaFailed()
		return fmt.Errorf("qc sticker: %w", err)
	}
	if err := d.Media.SendSticker(ctx, env.ChatJID, env.MessageID, webp); err != nil {
		return mediaSendFailed(cc, "qc send", err)
	}
	return nil
}

// iosQuoteName resolves a display name for the quoted speaker. It never shows
// a phone/LID userpart: an unknown name stays empty and the quote block simply
// omits the name row.
func (d *Deps) iosQuoteName(ctx context.Context, env ingest.Envelope) string {
	who := env.Quoted.Participant
	if env.QuotedParticipantAlt != "" {
		who = env.QuotedParticipantAlt
	}
	if who == "" {
		return ""
	}
	if credits.CanonicalUserJID(who) == credits.CanonicalUserJID(env.SenderJID) {
		return strings.TrimSpace(env.PushName)
	}
	if d.DB == nil {
		return ""
	}
	p, err := d.DB.GetProfile(ctx, credits.CanonicalUserJID(who))
	if err != nil || p == nil {
		return ""
	}
	return strings.TrimSpace(p.PushName)
}
