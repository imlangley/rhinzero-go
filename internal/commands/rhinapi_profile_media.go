// rhinapi_profile_media.go - profile media extraction and section-card
// carousel delivery for .cek<platform>/stalk results.
package commands

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
)

// rhinapiProfileMedia is one logical media card. URLs are ordered fallbacks.
type rhinapiProfileMedia struct {
	Label string
	URLs  []string
}

func rhinapiProfileMediaURL(fields map[string]any, key string) string {
	if fields == nil {
		return ""
	}
	value, _ := fields[key].(string)
	return strings.TrimSpace(value)
}

func rhinapiProfileMediaItems(profile rhinapiResearchProfile) []rhinapiProfileMedia {
	out := make([]rhinapiProfileMedia, 0, 4)
	seen := make(map[string]bool)
	add := func(label string, raw ...string) {
		urls := make([]string, 0, len(raw))
		for _, candidate := range raw {
			candidate = strings.TrimSpace(candidate)
			if candidate == "" || seen[candidate] {
				continue
			}
			safe, err := rhinapiResearchPublicURL(candidate)
			if err != nil || safe == "" {
				continue
			}
			seen[candidate] = true
			urls = append(urls, safe)
		}
		if len(urls) > 0 {
			out = append(out, rhinapiProfileMedia{Label: label, URLs: urls})
		}
	}
	add("Foto profil", rhinapiProfilePhotoCandidates(profile)...)
	fields := profile.Fields
	if fields == nil {
		return out
	}
	add("Banner", rhinapiProfileMediaURL(fields, "banner_url"))
	add("Thumbnail", rhinapiProfileMediaURL(fields, "thumbnail_url"))
	for _, rank := range []struct{ key, label string }{{"rank", "peringkat"}, {"highest_rank", "peringkat tertinggi"}, {"season_rank", "peringkat musim"}} {
		m := rhinapiProfileMapField(fields, rank.key)
		if m != nil {
			add("Ikon "+rank.label, rhinapiProfileMediaURL(m, "icon_url"))
			add("Lencana "+rank.label, rhinapiProfileMediaURL(m, "badge_url"))
		}
	}
	for i, raw := range rhinapiProfileListField(fields, "achievements") {
		m, _ := raw.(map[string]any)
		if m == nil {
			continue
		}
		label := fmt.Sprintf("Pencapaian %d", i+1)
		if name := infoClean(rhinapiProfileStringField(m, "name")); name != "" {
			const prefix = "achievement:"
			if len(name) >= len(prefix) && strings.EqualFold(name[:len(prefix)], prefix) {
				name = strings.TrimSpace(name[len(prefix):])
			}
			if name != "" {
				label = "Pencapaian: " + name
			}
		}
		add(label, rhinapiProfileMediaURL(m, "image_url"))
	}
	for i, raw := range rhinapiProfileListField(fields, "organizations") {
		m, _ := raw.(map[string]any)
		if m == nil {
			continue
		}
		label := fmt.Sprintf("Organisasi %d", i+1)
		for _, key := range []string{"name", "login", "username"} {
			if name := infoClean(rhinapiProfileStringField(m, key)); name != "" {
				label = "Organisasi: " + name
				break
			}
		}
		add(label, rhinapiProfileMediaURL(m, "avatar_url"))
	}
	return out
}

func rhinapiProfileTikTokVideoSections(profile rhinapiResearchProfile, sections []rhinapiProfileSection) []rhinapiProfileSection {
	videos := rhinapiProfileListField(profile.Fields, "recent_videos")
	if len(videos) == 0 {
		return sections
	}
	number := 0
	for _, raw := range videos {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		caption := rhinapiProfileStringField(m, "caption")
		link := rhinapiProfilePublicLink(m, "url")
		views := rhinapiProfileStringField(m, "views")
		if caption == "" && link == "" && views == "" {
			continue
		}
		var rows []string
		if caption != "" {
			rows = append(rows, uiQuote(caption))
		}
		if views != "" {
			rows = append(rows, uiFact("Tayangan", uiMetric(views)))
		}
		number++
		section := rhinapiProfileSection{Title: fmt.Sprintf("Video %d", number), Rows: rows}
		if link != "" {
			section.CTAURL, section.CTALabel = link, "Buka Video"
		}
		sections = append(sections, section)
	}
	return sections
}

func rhinapiProfileBuildCards(target rhinapiStalkTarget, profile rhinapiResearchProfile) ([]rhinapiCard, []rhinapiProfileSection) {
	sections := rhinapiProfileNonEmptySections(target, profile)
	if len(sections) == 0 {
		return nil, nil
	}
	media := rhinapiProfileMediaItems(profile)
	cards := make([]rhinapiCard, 0, len(sections)+len(media))
	take := func(match func(string) bool) (rhinapiProfileMedia, bool) {
		for i, item := range media {
			if match(item.Label) {
				media = slices.Delete(slices.Clone(media), i, i+1)
				return item, true
			}
		}
		return rhinapiProfileMedia{}, false
	}
	for _, section := range sections {
		for i, chunk := range rhinapiProfileCardChunks(section.Rows) {
			title := strings.TrimSpace(section.Title)
			if i > 0 {
				title += " Lanjutan"
			}
			if i > 1 {
				title = fmt.Sprintf("%s %d", title, i)
			}
			card := rhinapiCard{Title: title, Body: chunk}
			if i == 0 {
				card.CTAURL, card.CTALabel = section.CTAURL, section.CTALabel
				// A photo belongs only on the card it illustrates.
				var item rhinapiProfileMedia
				var ok bool
				switch section.Title {
				case "Ringkasan":
					item, ok = take(func(label string) bool { return label == "Foto profil" })
				case "Peringkat":
					item, ok = take(func(label string) bool { return strings.HasSuffix(label, " peringkat") })
				}
				if ok {
					card.MediaURLs, card.mediaLabel, card.profileFit = slices.Clone(item.URLs), item.Label, true
				}
			}
			cards = append(cards, card)
		}
	}
	// Extra pictures fill the remaining slots; they never push facts out of the carousel.
	for _, item := range media {
		if len(cards) >= rhinapiCardMaxCards {
			break
		}
		cards = append(cards, rhinapiCard{Title: item.Label, MediaURLs: slices.Clone(item.URLs), mediaLabel: item.Label, mediaOnly: true, profileFit: true})
	}
	return cards, sections
}

func rhinapiProfileCardChunks(rows []string) []string {
	return resultCardChunksMax(strings.Join(rows, "\n"), rhinapiCardMaxLines)
}

func rhinapiProfileValidCTA(raw, label string) (interactive.CTA, bool) {
	safe, err := rhinapiResearchPublicURL(raw)
	if err != nil || safe == "" {
		return interactive.CTA{}, false
	}
	label = strings.TrimSpace(label)
	if label == "" {
		label = "Buka tautan"
	}
	return interactive.CTA{Text: label, URL: safe}, true
}

// rhinapiProfileDetails preserves every section row and all returned media as
// cached detail choices. Media URLs stay named CTAs, never body text.
func rhinapiProfileDetails(cards []rhinapiCard, sections []rhinapiProfileSection) []RhinAPIChoice {
	choices := make([]RhinAPIChoice, 0, len(sections)+len(cards))
	byTitle := make(map[string]int, len(sections))
	seenLinks := make([]map[string]bool, 0, len(sections))
	for _, section := range sections {
		detail := &RhinAPIDetail{Body: uiCard(section.Title, section.Rows...)}
		if cta, ok := rhinapiProfileValidCTA(section.CTAURL, section.CTALabel); ok {
			detail.CTAs = append(detail.CTAs, cta)
		}
		byTitle[strings.ToLower(strings.TrimSpace(section.Title))] = len(choices)
		seenLinks = append(seenLinks, map[string]bool{})
		for _, cta := range detail.CTAs {
			seenLinks[len(seenLinks)-1][cta.URL] = true
		}
		choices = append(choices, RhinAPIChoice{Title: strings.TrimSpace(section.Title), Detail: detail})
	}
	mediaSeen := make(map[string]int)
	for _, card := range cards {
		if len(card.MediaURLs) == 0 {
			continue
		}
		label := strings.TrimSpace(card.mediaLabel)
		if label == "" {
			label = strings.TrimSpace(card.Title)
		}
		if label == "" {
			label = "Media"
		}
		target := -1
		if !card.mediaOnly {
			base := strings.TrimSpace(card.Title)
			if i := strings.LastIndex(base, " "); i > 0 && strings.Contains(base[i+1:], "/") {
				base = strings.TrimSpace(base[:i])
			}
			if idx, ok := byTitle[strings.ToLower(base)]; ok {
				target = idx
			}
		}
		if target < 0 {
			mediaSeen[label]++
			if mediaSeen[label] > 1 {
				label = fmt.Sprintf("%s %d", label, mediaSeen[label])
			}
			detail := &RhinAPIDetail{Body: uiCard(label)}
			seenLinks = append(seenLinks, map[string]bool{})
			choices = append(choices, RhinAPIChoice{Title: label, Detail: detail})
			target = len(choices) - 1
		}
		for _, raw := range card.MediaURLs {
			cta, ok := rhinapiProfileValidCTA(raw, label)
			if !ok || seenLinks[target][cta.URL] {
				continue
			}
			seenLinks[target][cta.URL] = true
			choices[target].Detail.CTAs = append(choices[target].Detail.CTAs, cta)
		}
	}
	return choices
}

func (d *Deps) rhinapiProfileCardImage(ctx context.Context, card rhinapiCard) []byte {
	if d == nil || ctx.Err() != nil {
		return nil
	}
	for _, raw := range card.MediaURLs {
		safe, err := rhinapiResearchPublicURL(raw)
		if err != nil || safe == "" {
			continue
		}
		body, err := httpGetBoundedVia(ctx, d.ProviderHTTPClient, d.ProviderLookup, safe, maxSendImageBytes, nil)
		if err != nil || validateImageBytes(body) != nil {
			continue
		}
		if card.profileFit {
			body, err = rhinapiProfileFitJPEG(body)
			if err != nil {
				continue
			}
		}
		return body
	}
	return nil
}

func (d *Deps) rhinapiProfileDeliverSingle(ctx context.Context, cc *dispatch.CommandContext, heading string, card rhinapiCard) (bool, error) {
	if d == nil || cc == nil {
		return false, nil
	}
	var links []interactive.CTA
	if card.CTAURL != "" {
		cta, ok := rhinapiProfileValidCTA(card.CTAURL, card.CTALabel)
		if !ok {
			return false, nil
		}
		links = append(links, cta)
	}
	image := d.rhinapiProfileCardImage(ctx, card)
	caption := uiCard(heading, card.Body)
	if len(links) > 0 && d.InteractiveSender != nil {
		return true, d.replyPreview(ctx, cc, heading, caption, image, links)
	}
	if len(image) > 0 && d.Media != nil {
		return true, d.replyPreview(ctx, cc, heading, caption, image, nil)
	}
	return false, nil
}

func rhinapiStalkSendCards(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, target rhinapiStalkTarget, cards []rhinapiCard) (bool, error) {
	return rhinapiSendCardCarousel(ctx, cc, deps, rhinapiProfileHeading(target), "", "", cards)
}

func rhinapiStalkSendComplete(ctx context.Context, cc *dispatch.CommandContext, text string) error {
	if cc == nil || cc.Reply == nil {
		return &dispatch.UsageError{Message: "pengirim pesannya belum siap nih, coba lagi bentar ya."}
	}
	cc.MarkNoRetry()
	if err := cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text); err != nil {
		return fmt.Errorf("stalk teks: %w", err)
	}
	cc.MarkEffect()
	return nil
}
