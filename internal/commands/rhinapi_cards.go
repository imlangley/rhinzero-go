// rhinapi_cards.go - swipeable text-card carousel delivery for structured
// RhinAPI results (stalk sections, news articles, radio stations).
package commands

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

const (
	rhinapiCardMaxCards = 10
	rhinapiCardMaxBody  = 900
	rhinapiCardMaxTitle = 60
)

// rhinapiCard is one swipeable carousel card. CTAURL/CTALabel render as a
// native link button instead of printing the URL in Body; MediaURLs are
// optional image candidates tried in order before the card is built.
type rhinapiCard struct {
	Title     string
	Body      string
	CTAURL    string
	CTALabel  string
	MediaURLs []string

	image     *waE2E.ImageMessage
	mediaOnly bool
}

// rhinapiSendCardCarousel sends cards as one native carousel. WhatsApp carousels
// need 2..10 cards (a one-card carousel is the unsupported message the TikTok
// device test hit), so shorter results keep the caller's complete text fallback.
// handled=false means nothing was sent and the fallback is safe; handled=true
// with err means the send was attempted and must not replay.
func rhinapiSendCardCarousel(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, heading, intro, footer string, cards []rhinapiCard) (bool, error) {
	if cc == nil || deps == nil || deps.InteractiveSender == nil || len(cards) == 0 || len(cards) > rhinapiCardMaxCards {
		return false, nil
	}
	// WhatsApp carousel needs 2..10 cards. A one-card carousel is unsupported
	// on the device client; callers keep the complete text fallback.
	if len(cards) < 2 {
		return false, nil
	}
	if strings.TrimSpace(heading) == "" {
		heading = "Hasil"
	}
	intro = strings.TrimSpace(intro)
	if intro != "" && utf8.RuneCountInString(intro) > rhinapiCardMaxBody {
		return false, nil
	}
	prepared := make([]rhinapiCard, len(cards))
	for i, card := range cards {
		card.Title = strings.TrimSpace(card.Title)
		card.Body = strings.TrimSpace(card.Body)
		if card.Title == "" || utf8.RuneCountInString(card.Body) > rhinapiCardMaxBody {
			return false, nil
		}
		if card.CTAURL != "" {
			safe, err := rhinapiResearchPublicURL(card.CTAURL)
			if err != nil || safe == "" {
				return false, nil
			}
			card.CTAURL = safe
			card.CTALabel = strings.TrimSpace(card.CTALabel)
			if card.CTALabel == "" {
				card.CTALabel = "Buka tautan"
			}
		}
		prepared[i] = card
	}

	if err := ctx.Err(); err != nil {
		return false, err
	}

	// Media is best-effort: a failed fetch/upload leaves section cards text-only
	// instead of losing the whole result; media-only cards are dropped.
	if deps.Media != nil {
		if prep, ok := deps.Media.(menuHeaderPreparer); ok {
			mediaCtx := ai.WithArtifactBatch(ctx)
			for i := range prepared {
				if len(prepared[i].MediaURLs) == 0 {
					continue
				}
				if err := ctx.Err(); err != nil {
					return false, err
				}
				for _, rawURL := range prepared[i].MediaURLs {
					mediaURL, err := rhinapiResearchPublicURL(rawURL)
					if err != nil || mediaURL == "" {
						continue
					}
					body, err := httpGetBoundedVia(mediaCtx, deps.ProviderHTTPClient, deps.ProviderLookup, mediaURL, maxSendImageBytes, nil)
					if err != nil || validateImageBytes(body) != nil {
						continue
					}
					leaf, err := prep.PrepareMediaLeaf(mediaCtx, "image", body)
					if err != nil || leaf == nil || leaf.GetImageMessage() == nil {
						continue
					}
					prepared[i].image = leaf.GetImageMessage()
					break
				}
			}
		}
	}

	built := make([]interactive.CarouselCard, 0, len(prepared))
	for _, card := range prepared {
		if card.mediaOnly && card.image == nil {
			continue
		}
		title := clampRunes(card.Title, rhinapiCardMaxTitle)
		out := interactive.CarouselCard{
			Title:    title,
			Body:     card.Body,
			CTAURL:   card.CTAURL,
			CTALabel: card.CTALabel,
		}
		if card.image != nil {
			out.ImageLeaf = card.image
			if card.Body == "" {
				out.Body = "*" + title + "*"
			} else {
				out.Body = "*" + title + "*\n" + card.Body
			}
		}
		built = append(built, out)
	}
	if len(built) < 2 {
		return false, nil
	}

	outerBody := intro
	hint := "Geser kartu untuk melihat tiap bagian."
	if len(built) == 1 {
		hint = "Detail lengkap ada di kartu."
	}
	if outerBody != "" {
		outerBody += "\n\n" + hint
	} else {
		outerBody = hint
	}
	if utf8.RuneCountInString(outerBody) > rhinapiCardMaxBody {
		return false, nil
	}
	msg, err := interactive.BuildCarousel(clampRunes(heading, rhinapiCardMaxTitle), outerBody, footer, built)
	if err != nil {
		return false, nil
	}
	if ci := carouselQuoteContextInfo(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID); ci != nil {
		if err := interactive.SetInteractiveContextInfo(msg, ci); err != nil {
			return false, nil
		}
	}
	cc.MarkNoRetry()
	if err := deps.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg); err != nil {
		return true, fmt.Errorf("kartu carousel: %w", err)
	}
	cc.MarkEffect()
	return true, nil
}

// rhinapiCardCarousel sends cards when the interactive sender exists. It is the
// one-line bridge for callers that keep their existing complete text/picker
// fallback.
func rhinapiCardCarousel(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, heading, intro string, cards []rhinapiCard) (bool, error) {
	if deps == nil || deps.InteractiveSender == nil {
		return false, nil
	}
	return rhinapiSendCardCarousel(ctx, cc, deps, heading, intro, "", cards)
}
