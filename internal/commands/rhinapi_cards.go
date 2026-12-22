// rhinapi_cards.go - swipeable text-card carousel delivery for structured
// RhinAPI results (stalk sections, news articles, radio stations).
package commands

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"strings"
	"unicode/utf8"

	"github.com/disintegration/imaging"
	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/vision"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

const (
	rhinapiCardMaxCards = 10
	rhinapiCardMaxBody  = resultCardMaxRunes
	rhinapiCardMaxLines = resultCardMaxLines
	rhinapiCardMaxTitle = 60
	rhinapiCardMaxIntro = 900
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
	Buttons   []interactive.QuickReply

	image             *waE2E.ImageMessage
	mediaOnly         bool
	generatedHeader   bool
	suppressBodyTitle bool
	profileFit        bool
}

// rhinapiSendCardCarousel sends cards as one native carousel. Every card gets
// a media header: real media when available, otherwise a generated thin themed
// banner (the device rejects text-only carousel cards). WhatsApp carousels need
// 2..10 cards, so shorter results keep the caller's complete text fallback.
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
	if intro != "" && utf8.RuneCountInString(intro) > rhinapiCardMaxIntro {
		return false, nil
	}
	prepared := make([]rhinapiCard, len(cards))
	for i, card := range cards {
		card.Title = strings.TrimSpace(card.Title)
		card.Body = strings.TrimSpace(card.Body)
		if card.Title == "" || utf8.RuneCountInString(card.Body) > rhinapiCardMaxBody ||
			strings.Count(card.Body, "\n")+1 > rhinapiCardMaxLines {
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

	// Real media is best-effort; cards that still have no media get a generated
	// thin banner because the device client rejects text-only carousel cards.
	// Media-only cards are dropped when their real media cannot be prepared.
	var prep menuHeaderPreparer
	if deps.Media != nil {
		prep, _ = deps.Media.(menuHeaderPreparer)
	}
	if prep != nil {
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
				if prepared[i].profileFit {
					body, err = rhinapiProfileFitJPEG(body)
					if err != nil {
						continue
					}
				}
				leaf, err := prep.PrepareMediaLeaf(mediaCtx, "image", body)
				if err != nil || leaf == nil || leaf.GetImageMessage() == nil {
					continue
				}
				prepared[i].image = leaf.GetImageMessage()
				break
			}
		}
		for i := range prepared {
			if prepared[i].mediaOnly || prepared[i].image != nil {
				continue
			}
			if err := ctx.Err(); err != nil {
				return false, err
			}
			brand := deps.botDisplayName()
			header, err := rhinapiCardHeaderJPEG(heading, prepared[i].Title, brand)
			if err != nil {
				return false, nil
			}
			leaf, err := prep.PrepareMediaLeaf(mediaCtx, "image", header)
			if err != nil || leaf == nil || leaf.GetImageMessage() == nil {
				return false, nil
			}
			prepared[i].image = leaf.GetImageMessage()
			prepared[i].generatedHeader = true
		}
	}

	built := make([]interactive.CarouselCard, 0, len(prepared))
	for _, card := range prepared {
		if card.mediaOnly && card.image == nil {
			continue
		}
		if card.image == nil {
			// No prepared media header means the client would show this carousel
			// card as unsupported; use the caller's complete text fallback instead.
			return false, nil
		}
		title := clampRunes(card.Title, rhinapiCardMaxTitle)
		out := interactive.CarouselCard{
			Title:     title,
			Body:      card.Body,
			ImageLeaf: card.image,
			Buttons:   append([]interactive.QuickReply(nil), card.Buttons...),
			CTAURL:    card.CTAURL,
			CTALabel:  card.CTALabel,
		}
		switch {
		case card.suppressBodyTitle:
			out.Body = card.Body
		case card.generatedHeader:
			out.Body = card.Body
			if out.Body == "" {
				out.Body = "*" + title + "*"
			}
		case card.Body == "":
			out.Body = "*" + title + "*"
		default:
			out.Body = "*" + title + "*\n" + card.Body
		}
		built = append(built, out)
	}
	if len(built) < 2 {
		return false, nil
	}

	outerBody := intro
	if utf8.RuneCountInString(outerBody) > rhinapiCardMaxIntro {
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

const rhinapiProfileFitWidth = 1000
const rhinapiProfileFitHeight = 750

func rhinapiProfileFitJPEG(data []byte) ([]byte, error) {
	img, _, err := mediaimage.DecodeBounded(bytes.NewReader(data), vision.MaxImageBytes, vision.MaxImageDimension)
	if err != nil {
		return nil, fmt.Errorf("decode profile image: %w", err)
	}
	fit := imaging.Fit(img, rhinapiProfileFitWidth, rhinapiProfileFitHeight, imaging.Lanczos)
	canvas := image.NewRGBA(image.Rect(0, 0, rhinapiProfileFitWidth, rhinapiProfileFitHeight))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{C: color.NRGBA{R: 18, G: 24, B: 38, A: 255}}, image.Point{}, draw.Src)
	offset := image.Pt((rhinapiProfileFitWidth-fit.Bounds().Dx())/2, (rhinapiProfileFitHeight-fit.Bounds().Dy())/2)
	draw.Draw(canvas, image.Rectangle{Min: offset, Max: offset.Add(fit.Bounds().Size())}, fit, fit.Bounds().Min, draw.Src)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, canvas, &jpeg.Options{Quality: 90}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// rhinapiCardCarousel sends cards when supported; caller owns a no-replay fallback.
func rhinapiCardCarousel(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, heading, intro string, cards []rhinapiCard) (bool, error) {
	if deps == nil || deps.InteractiveSender == nil {
		return false, nil
	}
	return rhinapiSendCardCarousel(ctx, cc, deps, heading, intro, "", cards)
}
