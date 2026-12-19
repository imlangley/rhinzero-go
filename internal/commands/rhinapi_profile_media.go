// rhinapi_profile_media.go - profile media extraction and section-card
// carousel delivery for .cek<platform>/stalk results.
package commands

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

// rhinapiProfileMedia is one logical media card (profile photo, banner, rank
// emblem, achievement badge, ...). URLs are ordered fallbacks for the same
// image; every URL is already validated by rhinapiResearchPublicURL.
type rhinapiProfileMedia struct {
	Label string
	URLs  []string
}

// rhinapiProfileMediaURL reads a raw string URL field. The display helpers
// intentionally reject http(s) values, so media extraction reads the typed
// map directly and validates via rhinapiResearchPublicURL.
func rhinapiProfileMediaURL(fields map[string]any, key string) string {
	if fields == nil {
		return ""
	}
	value, _ := fields[key].(string)
	return strings.TrimSpace(value)
}

func rhinapiProfileMediaItems(profile rhinapiResearchProfile) []rhinapiProfileMedia {
	const maxItems = 10
	out := make([]rhinapiProfileMedia, 0, 4)
	seen := make(map[string]bool)
	add := func(label string, raw ...string) {
		if len(out) >= maxItems {
			return
		}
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
	for _, rank := range []struct{ key, label string }{
		{"rank", "peringkat"},
		{"highest_rank", "peringkat tertinggi"},
		{"season_rank", "peringkat musim"},
	} {
		m := rhinapiProfileMapField(fields, rank.key)
		if m == nil {
			continue
		}
		add("Ikon "+rank.label, rhinapiProfileMediaURL(m, "icon_url"))
		add("Lencana "+rank.label, rhinapiProfileMediaURL(m, "badge_url"))
	}
	for i, raw := range rhinapiProfileListField(fields, "achievements") {
		m, _ := raw.(map[string]any)
		if m == nil {
			continue
		}
		label := fmt.Sprintf("Pencapaian %d", i+1)
		if name := infoClean(rhinapiProfileStringField(m, "name")); name != "" {
			if strings.HasPrefix(strings.ToLower(name), "achievement:") {
				name = strings.TrimSpace(name[len("achievement:"):])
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

// rhinapiProfileBuildCards turns profile sections into carousel cards. A
// single section with more than one media item becomes a media carousel (the
// section text rides the first media card); any one-card result is left to the
// caller's complete text fallback because WhatsApp rejects a one-card carousel.
func rhinapiProfileBuildCards(target rhinapiStalkTarget, profile rhinapiResearchProfile) ([]rhinapiCard, []rhinapiProfileSection) {
	sections := rhinapiProfileNonEmptySections(target, profile)
	if len(sections) == 0 {
		return nil, nil
	}
	media := rhinapiProfileMediaItems(profile)
	if len(sections) == 1 && len(media) > 1 {
		if chunks := rhinapiProfileCardChunks(sections[0].Rows); len(chunks) <= 1 {
			body := ""
			if len(chunks) == 1 {
				body = chunks[0]
			}
			cards := make([]rhinapiCard, 0, min(len(media), rhinapiCardMaxCards))
			first := rhinapiCard{
				Title:     strings.ToUpper(strings.TrimSpace(sections[0].Title)),
				Body:      body,
				CTAURL:    sections[0].CTAURL,
				CTALabel:  sections[0].CTALabel,
				MediaURLs: append([]string(nil), media[0].URLs...),
			}
			cards = append(cards, first)
			for _, item := range media[1:] {
				if len(cards) >= rhinapiCardMaxCards {
					break
				}
				cards = append(cards, rhinapiCard{
					Title:     item.Label,
					MediaURLs: append([]string(nil), item.URLs...),
					mediaOnly: true,
				})
			}
			return cards, sections
		}
	}
	cards := make([]rhinapiCard, 0, len(sections)+1)
	for _, section := range sections {
		chunks := rhinapiProfileCardChunks(section.Rows)
		if len(chunks) == 0 {
			chunks = []string{""}
		}
		for i, chunk := range chunks {
			title := strings.ToUpper(strings.TrimSpace(section.Title))
			if len(chunks) > 1 {
				title = fmt.Sprintf("%s %d/%d", title, i+1, len(chunks))
			}
			card := rhinapiCard{Title: title, Body: chunk}
			if i == 0 {
				card.CTAURL = section.CTAURL
				card.CTALabel = section.CTALabel
			}
			cards = append(cards, card)
		}
	}
	if len(media) > 0 && len(cards) > 0 {
		cards[0].MediaURLs = append([]string(nil), media[0].URLs...)
		media = media[1:]
	}
	for _, item := range media {
		if len(cards) >= rhinapiCardMaxCards {
			break
		}
		cards = append(cards, rhinapiCard{
			Title:     item.Label,
			MediaURLs: append([]string(nil), item.URLs...),
			mediaOnly: true,
		})
	}
	return cards, sections
}

func rhinapiProfileCardChunks(rows []string) []string {
	const limit = rhinapiCardMaxBody
	var chunks []string
	var current []string
	curRunes := 0
	flush := func() {
		if len(current) == 0 {
			return
		}
		chunks = append(chunks, strings.Join(current, "\n"))
		current = nil
		curRunes = 0
	}
	add := func(row string) {
		rowRunes := utf8.RuneCountInString(row)
		if curRunes > 0 && curRunes+1+rowRunes > limit {
			flush()
		}
		if curRunes > 0 {
			curRunes++
		}
		current = append(current, row)
		curRunes += rowRunes
	}
	for _, row := range rows {
		row = strings.TrimSpace(row)
		if row == "" {
			continue
		}
		if utf8.RuneCountInString(row) <= limit {
			add(row)
			continue
		}
		for _, part := range rhinapiProfileSplitRow(row, limit) {
			if part = strings.TrimSpace(part); part != "" {
				add(part)
			}
		}
	}
	flush()
	return chunks
}

// rhinapiStalkSendCards sends the profile carousel. handled=false means nothing
// was sent and the complete text fallback is still safe; handled=true with err
// means the send is ambiguous and must never be replayed.
func rhinapiStalkSendCards(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, target rhinapiStalkTarget, cards []rhinapiCard) (bool, error) {
	return rhinapiSendCardCarousel(ctx, cc, deps, rhinapiProfileHeading(target), "", "", cards)
}

func rhinapiStalkSendComplete(ctx context.Context, cc *dispatch.CommandContext, text string) error {
	if cc == nil || cc.Reply == nil {
		return &dispatch.UsageError{Message: "pengirim pesan belum tersedia."}
	}
	cc.MarkNoRetry()
	if err := cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text); err != nil {
		return fmt.Errorf("stalk teks: %w", err)
	}
	cc.MarkEffect()
	return nil
}
