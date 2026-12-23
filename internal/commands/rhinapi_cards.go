// rhinapi_cards.go - swipeable text-card carousel delivery for structured
// RhinAPI results (stalk sections, news articles, radio stations).
package commands

import (
	"bytes"
	"context"
	"fmt"
	"image"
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
	"google.golang.org/protobuf/proto"
)

const (
	rhinapiCardMaxCards = 10
	rhinapiCardMaxBody  = resultCardMaxRunes
	rhinapiCardMaxLines = 10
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
	MoreCTAs  []interactive.CTA
	MediaURLs []string
	Buttons   []interactive.QuickReply

	image             *waE2E.ImageMessage
	mediaLabel        string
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
	if cc == nil || deps == nil || len(cards) == 0 {
		return false, nil
	}
	if len(cards) > rhinapiCardMaxCards || (len(cards) > 1 && deps.InteractiveSender == nil) {
		return false, nil
	}
	// A one-card result is delivered as one native media message below.
	if len(cards) == 1 {
		return rhinapiSendSingleCard(ctx, cc, deps, heading, cards[0])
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

	// Real media is best-effort. Media-only cards require a prepared real image;
	// other cards receive a generated title panel when no image is available.
	var prep menuHeaderPreparer
	if deps.Media != nil {
		prep, _ = deps.Media.(menuHeaderPreparer)
	}
	if prep != nil {
		mediaCtx := ai.WithArtifactBatch(ctx)
		for i := range prepared {
			if len(prepared[i].MediaURLs) == 0 {
				if prepared[i].mediaOnly {
					return false, nil
				}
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
			panelTitle := prepared[i].Title
			if prepared[i].suppressBodyTitle {
				// The body opens with this card's own title already.
				panelTitle = heading
			}
			header, titleDrawn, err := rhinapiCardPanelJPEG(heading, panelTitle, []string{brand}, prepared[i].Body)
			if err != nil {
				return false, nil
			}
			leaf, err := prep.PrepareMediaLeaf(mediaCtx, "image", header)
			if err != nil || leaf == nil || leaf.GetImageMessage() == nil {
				return false, nil
			}
			prepared[i].image = leaf.GetImageMessage()
			prepared[i].generatedHeader = titleDrawn
		}
	}

	built := make([]interactive.CarouselCard, 0, len(prepared))
	if len(prepared) > rhinapiCardMaxCards {
		return false, nil
	}
	for _, card := range prepared {
		if card.image == nil {
			// No prepared image means no carousel send; fallback remains safe.
			return false, nil
		}
		title := clampRunes(card.Title, rhinapiCardMaxTitle)
		out := interactive.CarouselCard{
			Title:     title,
			Body:      card.Body,
			ImageLeaf: card.image,
			Buttons:   append([]interactive.QuickReply(nil), card.Buttons...),
			CTAURL:    card.CTAURL,
			MoreCTAs:  card.MoreCTAs,
			CTALabel:  card.CTALabel,
		}
		switch {
		case card.suppressBodyTitle:
			out.Body = card.Body
		case card.generatedHeader:
			// The panel already shows the title; never repeat it below.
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

func rhinapiSendSingleCard(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, heading string, card rhinapiCard) (bool, error) {
	if cc == nil || deps == nil || deps.InteractiveSender == nil || len(card.MediaURLs) == 0 {
		return false, nil
	}
	var ctas []interactive.CTA
	if card.CTAURL != "" {
		safe, err := rhinapiResearchPublicURL(card.CTAURL)
		if err != nil || safe == "" || strings.TrimSpace(card.CTALabel) == "" {
			return false, nil
		}
		ctas = append(ctas, interactive.CTA{Text: card.CTALabel, URL: safe})
	}
	prep, ok := deps.Media.(menuHeaderPreparer)
	if !ok {
		return false, nil
	}
	var image *waE2E.ImageMessage
	for _, raw := range card.MediaURLs {
		safe, err := rhinapiResearchPublicURL(raw)
		if err != nil || safe == "" {
			continue
		}
		body, err := httpGetBoundedVia(ctx, deps.ProviderHTTPClient, deps.ProviderLookup, safe, maxSendImageBytes, nil)
		if err != nil || validateImageBytes(body) != nil {
			continue
		}
		if card.profileFit {
			body, err = rhinapiProfileFitJPEG(body)
			if err != nil {
				continue
			}
		}
		leaf, err := prep.PrepareMediaLeaf(ai.WithArtifactBatch(ctx), "image", body)
		if err == nil && leaf != nil && leaf.GetImageMessage() != nil {
			image = leaf.GetImageMessage()
			break
		}
	}
	if image == nil {
		return false, nil
	}
	msg, err := interactive.BuildNativeFlowActions(clampRunes(heading, rhinapiCardMaxTitle), card.Body, "", card.Buttons, ctas)
	if err != nil {
		return false, nil
	}
	inner := msg.GetInteractiveMessage()
	if inner == nil {
		return false, nil
	}
	header := card.Title
	if card.suppressBodyTitle {
		header = heading
	}
	inner.Header = &waE2E.InteractiveMessage_Header{
		Title:              proto.String(clampRunes(header, rhinapiCardMaxTitle)),
		HasMediaAttachment: proto.Bool(true),
		Media:              &waE2E.InteractiveMessage_Header_ImageMessage{ImageMessage: image},
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	cc.MarkNoRetry()
	if err := deps.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg); err != nil {
		return true, fmt.Errorf("kartu hasil: %w", err)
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
	fill := imaging.Fill(img, rhinapiProfileFitWidth, rhinapiProfileFitHeight, imaging.Center, imaging.Lanczos)
	background := imaging.Blur(fill, 24)
	background = imaging.AdjustBrightness(background, -30)
	fitWidth, fitHeight := img.Bounds().Dx(), img.Bounds().Dy()
	if fitWidth > fitHeight {
		fitHeight = max(1, fitHeight*rhinapiProfileFitWidth/fitWidth)
		fitWidth = rhinapiProfileFitWidth
	} else {
		fitWidth = max(1, fitWidth*rhinapiProfileFitHeight/fitHeight)
		fitHeight = rhinapiProfileFitHeight
	}
	fit := imaging.Resize(img, fitWidth, fitHeight, imaging.Lanczos)
	canvas := image.NewRGBA(image.Rect(0, 0, rhinapiProfileFitWidth, rhinapiProfileFitHeight))
	draw.Draw(canvas, canvas.Bounds(), background, image.Point{}, draw.Src)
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
