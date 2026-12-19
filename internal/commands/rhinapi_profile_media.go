// rhinapi_profile_media.go - profile media extraction + existing carousel
// delivery for .cek<platform>/stalk results.
package commands

import (
	"context"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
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

// rhinapiStalkSendCarousel presents profile media through the existing native
// interactive carousel. It returns handled=false only when nothing was sent and
// the caller may safely fall back; handled=true with err means the send was
// attempted (ambiguous) and must not be replayed.
func rhinapiStalkSendCarousel(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, target rhinapiStalkTarget, summary string, items []rhinapiProfileMedia) (bool, error) {
	if len(items) == 0 || deps == nil || deps.Media == nil || deps.InteractiveSender == nil {
		return false, nil
	}
	prep, ok := deps.Media.(menuHeaderPreparer)
	if !ok {
		return false, nil
	}
	ctx = ai.WithArtifactBatch(ctx)
	cards := make([]interactive.CarouselCard, 0, len(items))
	for _, item := range items {
		if len(cards) >= 10 {
			break
		}
		if err := ctx.Err(); err != nil {
			return false, nil
		}
		for _, mediaURL := range item.URLs {
			body, err := httpGetBoundedVia(ctx, deps.ProviderHTTPClient, deps.ProviderLookup, mediaURL, maxSendImageBytes, nil)
			if err != nil || validateImageBytes(body) != nil {
				continue
			}
			leaf, err := prep.PrepareMediaLeaf(ctx, "image", body)
			if err != nil || leaf == nil || leaf.GetImageMessage() == nil {
				continue
			}
			cards = append(cards, interactive.CarouselCard{
				ImageLeaf: leaf.GetImageMessage(),
				Body:      item.Label,
			})
			break
		}
	}
	if len(cards) == 0 {
		return false, nil
	}
	msg, err := interactive.BuildCarousel(rhinapiProfileHeading(target), summary, "", cards)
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
		return true, fmt.Errorf("stalk carousel: %w", err)
	}
	cc.MarkEffect()
	return true, nil
}
