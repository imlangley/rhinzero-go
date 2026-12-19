package commands

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// rhinapiInfoCarouselCards returns card carousel payloads for info families
// where each result is a titled section with optional source link/media. Other
// families keep their existing paginated picker document.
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
			chunks = infoSplitSection(body, rhinapiCardMaxBody)
		}
		for i, chunk := range chunks {
			cardTitle := heading
			if len(chunks) > 1 {
				cardTitle = fmt.Sprintf("%s %d/%d", heading, i+1, len(chunks))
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

// infoCardHeading pulls an existing bold or bullet heading out of a rendered
// info section so the carousel title is the author's heading, not a generic
// "Bagian N". Long single-line sections stay whole in the body.
func infoCardHeading(section string) (string, string) {
	lines := strings.Split(section, "\n")
	first := strings.TrimSpace(lines[0])
	rest := strings.TrimSpace(strings.Join(lines[1:], "\n"))
	if len(first) > 2 && strings.HasPrefix(first, "*") && strings.HasSuffix(first, "*") {
		if heading := strings.TrimSpace(strings.Trim(first, "*")); heading != "" &&
			utf8.RuneCountInString(heading) <= rhinapiCardMaxTitle {
			return heading, rest
		}
	}
	if strings.HasPrefix(first, "- ") && rest != "" {
		heading := strings.TrimSpace(strings.TrimPrefix(first, "- "))
		if heading != "" && utf8.RuneCountInString(heading) <= rhinapiCardMaxTitle {
			return heading, rest
		}
	}
	return "", section
}

func infoNewsCarouselCards(data rhinapiInfoData) (string, string, []rhinapiCard, bool) {
	var cards []rhinapiCard
	hasDate, hasSummary := false, false
	for _, it := range data.Items {
		title := infoClean(it.Title)
		if title == "" {
			continue
		}
		date := infoClean(it.Date)
		if date == "" {
			date = infoClean(it.PublishedAt)
		}
		if date == "" {
			date = infoItemField(it, "published_at", "date", "tanggal")
		}
		if date != "" {
			hasDate = true
		}
		kind := infoNewsType(it.Type)
		if kind == "" {
			kind = infoNewsType(infoItemField(it, "type", "kind", "category"))
		}
		var meta []string
		if date != "" {
			meta = append(meta, date)
		}
		if kind != "" {
			meta = append(meta, kind)
		}
		var rows []string
		if len(meta) > 0 {
			rows = append(rows, strings.Join(meta, " · "))
		}
		summary := infoItemField(it, "summary", "description")
		if summary == "" {
			summary = infoClean(it.Description)
		}
		if summary != "" {
			hasSummary = true
			rows = append(rows, summary)
		}
		card := rhinapiCard{Title: title, Body: strings.Join(rows, "\n")}
		if link := infoNewsURL(it.URL); link != "" {
			card.CTAURL = link
			card.CTALabel = "Baca berita"
		}
		image := rhinapiInfoSafeURL(it.ImageURL)
		if image == "" {
			image = rhinapiInfoSafeURL(infoItemField(it, "image_url", "image", "thumbnail"))
		}
		if image != "" {
			card.MediaURLs = []string{image}
		}
		cards = append(cards, card)
	}
	if len(cards) == 0 || len(cards) > rhinapiCardMaxCards {
		return "", "", nil, false
	}
	var notes []string
	if !hasDate {
		notes = append(notes, "_Tanggal tidak disertakan layanan untuk kanal ini._")
	}
	if !hasSummary {
		notes = append(notes, "_Ringkasan tidak disertakan layanan untuk kanal ini._")
	}
	return "Berita", strings.Join(notes, "\n"), cards, true
}

func infoRadioCarouselCards(data rhinapiInfoData) (string, string, []rhinapiCard, bool) {
	var cards []rhinapiCard
	for _, it := range data.Stations {
		name := infoClean(it.Name)
		if name == "" {
			name = infoClean(it.Title)
		}
		if name == "" {
			continue
		}
		var meta []string
		codec := infoClean(it.Codec)
		if codec == "" {
			codec = infoItemField(it, "codec")
		}
		if codec != "" {
			meta = append(meta, "Codec "+codec)
		}
		bitrate := infoClean(it.Bitrate)
		if bitrate == "" || strings.EqualFold(bitrate, "unknown") {
			bitrate = infoItemField(it, "bitrate")
		}
		if bitrate != "" && !strings.EqualFold(bitrate, "unknown") {
			meta = append(meta, bitrate+" kbps")
		}
		if popularity := infoItemField(it, "popularity"); popularity != "" {
			meta = append(meta, "Popularitas "+popularity)
		}
		var rows []string
		if len(meta) > 0 {
			rows = append(rows, strings.Join(meta, " · "))
		}
		if tags := infoItemField(it, "tags"); tags != "" {
			rows = append(rows, uiFact("Tag", tags))
		}
		card := rhinapiCard{Title: name, Body: strings.Join(rows, "\n")}
		stream := rhinapiInfoSafeURL(it.StreamURL)
		if stream == "" {
			stream = rhinapiInfoSafeURL(infoItemField(it, "stream_url", "stream"))
		}
		home := rhinapiInfoSafeURL(it.Homepage)
		if home == "" {
			home = rhinapiInfoSafeURL(infoItemField(it, "homepage", "situs"))
		}
		switch {
		case stream != "":
			card.CTAURL = stream
			card.CTALabel = "Putar radio"
		case home != "":
			card.CTAURL = home
			card.CTALabel = "Buka situs"
		}
		cards = append(cards, card)
	}
	if len(cards) == 0 || len(cards) > rhinapiCardMaxCards {
		return "", "", nil, false
	}
	return "Radio", "", cards, true
}
