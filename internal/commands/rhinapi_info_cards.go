package commands

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
)

// rhinapiInfoCarouselCards builds only payloads representable by the native
// carousel. Callers must use the article picker for overflow or one result.
func rhinapiInfoCarouselCards(spec rhinapiInfoSpec, data rhinapiInfoData, flags map[string]string) (title, intro string, cards []rhinapiCard, ok bool) {
	switch spec.name {
	case "berita":
		return infoNewsCarouselCards(data)
	case "radio":
		return infoRadioCarouselCards(data)
	}
	if !infoGenericCardEligible(spec, data) {
		return "", "", nil, false
	}
	title, sections := rhinapiInfoSections(spec, data, flags)
	cards, ok = infoGenericCarouselCards(spec.name, title, sections)
	if !ok {
		return "", "", nil, false
	}
	return title, "", cards, true
}

func infoGenericCardEligible(spec rhinapiInfoSpec, data rhinapiInfoData) bool {
	switch spec.name {
	case "berita", "radio", "shalat":
		return false
	case "quran":
		return !strings.EqualFold(infoClean(data.Mode), "daily")
	}
	return true
}

func infoGenericCarouselCards(specName, title string, sections []string) ([]rhinapiCard, bool) {
	fallbackTitles := []string{}
	if specName == "cuaca" {
		fallbackTitles = []string{"Lokasi", "Prakiraan"}
	}
	var cards []rhinapiCard
	for si, section := range sections {
		section = strings.TrimSpace(section)
		if section == "" {
			continue
		}
		heading, body := "", section
		if si < len(fallbackTitles) {
			heading = fallbackTitles[si]
		} else {
			heading, body = infoCardHeading(section)
			if heading == "" {
				heading = title
			}
		}
		chunks := []string{""}
		if strings.TrimSpace(body) != "" {
			chunks = resultCardChunksMax(body, rhinapiCardMaxLines)
		}
		for i, chunk := range chunks {
			cardTitle := heading
			if i > 0 {
				cardTitle = heading + " Lanjutan"
			}
			cards = append(cards, rhinapiCard{Title: cardTitle, Body: chunk})
			if len(cards) > rhinapiCardMaxCards {
				return nil, false
			}
		}
	}
	if len(cards) < 2 {
		return nil, false
	}
	return cards, true
}

func infoCardHeading(section string) (string, string) {
	lines := strings.Split(section, "\n")
	first := strings.TrimSpace(lines[0])
	rest := strings.TrimSpace(strings.Join(lines[1:], "\n"))
	if len(first) > 2 && strings.HasPrefix(first, "*") && strings.HasSuffix(first, "*") {
		if heading := strings.TrimSpace(strings.Trim(first, "*")); heading != "" && utf8.RuneCountInString(heading) <= rhinapiCardMaxTitle {
			return heading, strings.TrimSpace(rest)
		}
	}
	if strings.HasPrefix(first, "- ") {
		fact := strings.TrimSpace(strings.TrimPrefix(first, "- "))
		if label, value, ok := resultCardSplitFact(fact); ok && utf8.RuneCountInString(label) <= rhinapiCardMaxTitle {
			return label, strings.TrimSpace(strings.Join(append([]string{value}, lines[1:]...), "\n"))
		}
		if fact != "" && utf8.RuneCountInString(fact) <= rhinapiCardMaxTitle {
			return fact, strings.TrimSpace(rest)
		}
	}
	return "", section
}

func infoNewsArticleBody(it rhinapiInfoItem) string {
	title := infoClean(it.Title)
	date := infoClean(it.Date)
	if date == "" {
		date = infoClean(it.PublishedAt)
	}
	if date == "" {
		date = infoItemField(it, "published_at", "date", "tanggal")
	}
	date = uiDate(date)
	kind := infoNewsType(it.Type)
	if kind == "" {
		kind = infoNewsType(infoItemField(it, "type", "kind", "category"))
	}
	var lines []string
	if title != "" {
		lines = append(lines, "*"+title+"*")
	}
	if date != "" && kind != "" {
		lines = append(lines, "_"+date+" · "+kind+"_")
	} else if date != "" || kind != "" {
		lines = append(lines, "_"+date+kind+"_")
	}
	summary := infoItemField(it, "summary", "description")
	if summary == "" {
		summary = infoClean(it.Description)
	}
	if summary != "" && !strings.EqualFold(summary, title) {
		lines = append(lines, summary)
	}
	return strings.Join(lines, "\n")
}

func infoNewsArticleChoices(data rhinapiInfoData) []RhinAPIChoice {
	choices := make([]RhinAPIChoice, 0, len(data.Items))
	for i, it := range data.Items {
		title := infoClean(it.Title)
		if title == "" {
			title = fmt.Sprintf("Artikel %d", i+1)
			it.Title = title
		}
		detail := &RhinAPIDetail{Body: infoNewsArticleBody(it)}
		if link := infoNewsURL(fallback(it.URL, it.Link)); link != "" {
			detail.CTAs = []interactive.CTA{{Text: "Baca Berita", URL: link}}
		}
		choices = append(choices, RhinAPIChoice{Title: title, Detail: detail})
	}
	return choices
}

func infoNewsArticlePages(data rhinapiInfoData) []RhinAPIPage {
	choices := infoNewsArticleChoices(data)
	if len(choices) == 0 {
		return nil
	}
	if len(choices) == 1 {
		return []RhinAPIPage{{Title: "Berita", Body: choices[0].Detail.Body, CTAs: choices[0].Detail.CTAs}}
	}
	return []RhinAPIPage{{
		Title:   "Berita",
		Body:    fmt.Sprintf("%d artikel tersedia. Pilih judul untuk membaca selengkapnya.", len(choices)),
		Choices: choices,
		Kind:    "Berita",
	}}
}

// A single article with a real photo uses the single-result transport.
func infoNewsCarouselCards(data rhinapiInfoData) (string, string, []rhinapiCard, bool) {
	if len(data.Items) == 0 || len(data.Items) > rhinapiCardMaxCards {
		return "", "", nil, false
	}
	var cards []rhinapiCard
	for _, it := range data.Items {
		title := infoClean(it.Title)
		if title == "" {
			return "", "", nil, false
		}
		link := infoNewsURL(fallback(it.URL, it.Link))
		image := rhinapiInfoSafeURL(it.ImageURL)
		if image == "" {
			image = rhinapiInfoSafeURL(it.Poster)
		}
		if image == "" {
			image = rhinapiInfoSafeURL(infoItemField(it, "image_url", "image", "thumbnail"))
		}
		card := rhinapiCard{Title: title, Body: infoNewsArticleBody(it), suppressBodyTitle: true}
		if link != "" {
			card.CTAURL = link
			card.CTALabel = "Baca Berita"
		}
		if image != "" {
			card.MediaURLs = []string{image}
		}
		cards = append(cards, card)
	}
	if len(cards) == 1 && (len(cards[0].MediaURLs) == 0 || cards[0].CTAURL == "") {
		return "", "", nil, false
	}
	return "Berita", "", cards, true
}

func infoRadioChoices(data rhinapiInfoData) []RhinAPIChoice {
	var choices []RhinAPIChoice
	for idx, it := range data.Stations {
		name := infoClean(it.Name)
		if name == "" {
			name = infoClean(it.Title)
		}
		if name == "" {
			name = fmt.Sprintf("Stasiun %d", idx+1)
		}
		var meta []string
		bitrate := infoClean(it.Bitrate)
		if bitrate == "" || strings.EqualFold(bitrate, "unknown") {
			bitrate = infoItemField(it, "bitrate")
		}
		if bitrate != "" && !strings.EqualFold(bitrate, "unknown") {
			meta = append(meta, uiFact("Kualitas suara", bitrate+" kbps"))
		}
		if popularity := infoItemField(it, "popularity"); popularity != "" {
			meta = append(meta, uiFact("Popularitas", uiMetric(popularity)))
		}
		if tags := infoItemField(it, "tags"); tags != "" {
			meta = append(meta, uiFact("Genre", tags))
		}
		stream := rhinapiInfoSafeURL(it.StreamURL)
		if stream == "" {
			stream = rhinapiInfoSafeURL(infoItemField(it, "stream_url", "stream"))
		}
		home := rhinapiInfoSafeURL(it.Homepage)
		if home == "" {
			home = rhinapiInfoSafeURL(infoItemField(it, "homepage", "situs"))
		}
		links := catalogCTAs(stream, "Putar Radio")
		if home != stream {
			links = append(links, catalogCTAs(home, "Buka Situs")...)
		}
		choices = append(choices, RhinAPIChoice{Title: name, Detail: &RhinAPIDetail{Body: uiCard(name, meta...), CTAs: links}})
	}
	return choices
}

func infoRadioCarouselCards(data rhinapiInfoData) (string, string, []rhinapiCard, bool) {
	if len(data.Stations) < 2 || len(data.Stations) > rhinapiCardMaxCards {
		return "", "", nil, false
	}
	var cards []rhinapiCard
	for _, choice := range infoRadioChoices(data) {
		card := rhinapiCard{Title: choice.Title, Body: choice.Detail.Body, suppressBodyTitle: true}
		if links := choice.Detail.CTAs; len(links) > 0 {
			card.CTAURL, card.CTALabel, card.MoreCTAs = links[0].URL, links[0].Text, links[1:]
		}
		cards = append(cards, card)
	}
	return "Radio", "", cards, true
}
