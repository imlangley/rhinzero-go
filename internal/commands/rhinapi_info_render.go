// rhinapi_info_render.go - human cards for the RhinAPI info/religi/utility
// commands, built from the real provider schemas instead of dumping raw keys.
package commands

import (
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func infoClean(value string) string {
	value = strings.TrimSpace(decodeProviderText(value))
	if rhinapiPlaceholderValue(value) {
		return ""
	}
	return value
}

func infoField(f rhinapiInfoFields, keys ...string) string {
	for _, want := range keys {
		for key, value := range f {
			if strings.EqualFold(strings.TrimSpace(key), want) {
				if v := infoClean(string(value)); v != "" {
					return v
				}
			}
		}
	}
	return ""
}

func infoItemField(it rhinapiInfoItem, keys ...string) string {
	return infoField(it.Fields, keys...)
}

// infoFieldLabels are the provider fields worth showing. RhinAPI passes on every
// field a source sends, so a key without a label here stays out of the reply.
var infoFieldLabels = map[string]string{
	"title": "Judul", "judul": "Judul", "name": "Nama", "nama": "Nama",
	"date": "Tanggal", "tanggal": "Tanggal", "published_at": "Diterbitkan",
	"time": "Waktu", "jam": "Jam", "day": "Hari", "hari": "Hari",
	"type": "Jenis", "tipe": "Jenis", "category": "Kategori", "strcategory": "Kategori",
	"country": "Negara", "strcountry": "Negara", "area": "Daerah", "strarea": "Daerah",
	"youtube": "YouTube", "stryoutube": "YouTube", "idmeal": "ID",
	"codec": "Codec", "bitrate": "Bitrate", "homepage": "Situs",
	"popularity": "Popularitas", "tags": "Tag", "stream_url": "Stream",
	"text": "Teks", "teks": "Teks", "translation": "Terjemahan", "terjemahan": "Terjemahan",
	"description": "Deskripsi", "deskripsi": "Deskripsi", "synopsis": "Sinopsis",
	"author": "Penulis", "artist": "Artis", "artis": "Artis",
	"zodiak": "Zodiak", "arti": "Arti", "makna": "Makna",
	"total_pasal": "Total pasal", "perjanjian": "Perjanjian", "singkatan": "Singkatan",
	"nomor": "Nomor", "number": "Nomor", "score": "Skor", "status": "Status",
	"neighbors":   "Negara tetangga",
	"ingredients": "Bahan", "character": "Tokoh", "anime": "Anime",
}

func infoFieldLabel(key string) string {
	if label, ok := infoFieldLabels[strings.ToLower(strings.TrimSpace(key))]; ok {
		return label
	}
	key = strings.ReplaceAll(strings.TrimSpace(key), "_", " ")
	if key == "" {
		return "Keterangan"
	}
	r := []rune(key)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

func infoFieldLine(label, value string) string {
	value = infoClean(value)
	if value == "" {
		return ""
	}
	switch strings.ToLower(label) {
	case "tanggal", "dibuat", "diterbitkan", "diperbarui", "berakhir", "kedaluwarsa", "terdaftar":
		value = uiDate(value)
	}
	return uiFact(label, value)
}

// infoPaginateSections builds pages without truncating long text: sections are
// packed per page and an oversized section is split on line/word boundaries.
func infoPaginateSections(title string, sections []string) []RhinAPIPage {
	// Keep each interactive page small enough to render reliably as a native
	// list card; longer bodies are split across cached pages, never truncated.
	const pageLimit = 800
	limit := pageLimit
	var pages []RhinAPIPage
	var rows []string
	flush := func() {
		if len(rows) == 0 {
			return
		}
		pages = append(pages, RhinAPIPage{Body: uiCard(title, rows...)})
		rows = nil
	}
	for _, section := range sections {
		section = strings.TrimSpace(section)
		if section == "" {
			continue
		}
		for _, chunk := range infoSplitSection(section, limit/2) {
			trial := append(append([]string(nil), rows...), chunk)
			if len(rows) >= 10 || (len(rows) > 0 && utf8.RuneCountInString(uiCard(title, trial...)) > limit) {
				flush()
				trial = []string{chunk}
			}
			rows = trial
		}
	}
	flush()
	const maxPageChoices = rhinapiPickMaxChoices - 2
	if len(pages) > 1 {
		for i := range pages {
			var choices []RhinAPIChoice
			for j := range pages {
				if j == i {
					continue
				}
				choices = append(choices, RhinAPIChoice{Title: "Halaman " + strconv.Itoa(j+1), Jump: j + 1})
				if len(choices) >= maxPageChoices {
					break
				}
			}
			pages[i].Choices = choices
		}
	}
	return pages
}

func infoSplitSection(section string, maxRunes int) []string {
	if maxRunes <= 200 {
		maxRunes = 200
	}
	if utf8.RuneCountInString(section) <= maxRunes {
		return []string{section}
	}
	var chunks []string
	var cur strings.Builder
	curRunes := 0
	addLine := func(line string) {
		line = strings.TrimRight(line, " \t")
		r := utf8.RuneCountInString(line)
		if curRunes > 0 && curRunes+1+r > maxRunes {
			chunks = append(chunks, strings.TrimSpace(cur.String()))
			cur.Reset()
			curRunes = 0
		}
		if r > maxRunes {
			// Split one very long line on word boundaries.
			for _, word := range strings.Fields(line) {
				wr := utf8.RuneCountInString(word)
				if curRunes > 0 && curRunes+1+wr > maxRunes {
					chunks = append(chunks, strings.TrimSpace(cur.String()))
					cur.Reset()
					curRunes = 0
				}
				if curRunes > 0 {
					cur.WriteByte(' ')
					curRunes++
				}
				cur.WriteString(word)
				curRunes += wr
			}
			return
		}
		if curRunes > 0 {
			cur.WriteByte('\n')
			curRunes++
		}
		cur.WriteString(line)
		curRunes += r
	}
	for _, line := range strings.Split(section, "\n") {
		addLine(line)
	}
	if strings.TrimSpace(cur.String()) != "" {
		chunks = append(chunks, strings.TrimSpace(cur.String()))
	}
	if len(chunks) == 0 {
		return []string{section}
	}
	return chunks
}

func infoFormatNumber(raw string, decimals int) string {
	raw = strings.TrimSpace(raw)
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil || f != f {
		return raw
	}
	return uiMetric(strconv.FormatFloat(f, 'f', decimals, 64))
}

func infoTitleCase(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	r := []rune(strings.ToLower(value))
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// krlCredit is required by the timetable's license wherever the data is shown.
const krlCredit = "Data: ModaHub by PetakPeta (modahub.petakpeta.com) dan © kontributor OpenStreetMap, ODbL 1.0"

// rhinapiInfoSections selects a schema-aware renderer for one info command.
func rhinapiInfoSections(spec rhinapiInfoSpec, data rhinapiInfoData, flags map[string]string) (string, []string) {
	title := "Hasil " + spec.name
	var sections []string
	switch spec.name {
	case "cuaca":
		title = "Cuaca"
		sections = infoWeatherSections(data)
	case "gempa":
		title = "Gempa Terkini"
		sections = infoEarthquakeSections(data)
	case "libur":
		title = "Kalender Libur"
		sections = infoHolidaySections(data)
	case "krl":
		title = "Jadwal KRL"
		sections = infoGenericItemSections(data, map[string]string{
			"station": "Stasiun", "station_name": "Stasiun", "line": "Jalur", "rute": "Rute",
			"route": "Rute", "from": "Dari", "to": "Ke", "departure": "Berangkat",
			"arrival": "Tiba", "time": "Jam", "jam": "Jam", "destination": "Tujuan",
			"tujuan": "Tujuan", "platform": "Peron", "peron": "Peron", "train_id": "Kereta",
			"ka_name": "Kereta",
		})
		if len(sections) > 0 {
			sections = append(sections, uiNote(krlCredit))
		}
	case "tv":
		title = "Jadwal TV"
		sections = infoTVSections(data)
	case "shalat":
		title = "Jadwal Shalat"
		sections = infoPrayerSections(data)
	case "quran":
		title = "Al-Qur'an"
		sections = infoQuranSections(data)
	case "hadis":
		title = "Hadis"
		sections = infoHadithSections(data)
	case "islami":
		title = "Teks Islami"
		sections = infoIslamicSections(data)
	case "kitab":
		title = "Kitab"
		sections = infoScriptureSections(data)
	case "lokasi":
		title = "Lokasi"
		sections = infoPlaceSections(data)
	case "bola":
		title = "Bola"
		sections = infoFootballSections(data)
	case "kripto":
		title = "Harga Kripto"
		sections = infoCryptoSections(data)
		sections = append(sections, "_data harga, bukan nasihat investasi._")
	case "primbon":
		title = "Primbon"
		sections = infoPrimbonSections(data)
	case "whois":
		title = "WHOIS"
		sections = infoWhoisSections(data)
	case "aksara":
		title = "Aksara"
		sections = infoAksaraSections(data)
	default:
		sections = infoGenericItemSections(data, nil)
	}
	return title, sections
}

// rhinapiInfoCommandPages selects a schema-aware renderer for one info command.
func rhinapiInfoCommandPages(spec rhinapiInfoSpec, data rhinapiInfoData, flags map[string]string) (string, []RhinAPIPage) {
	if spec.name == "berita" {
		return "Berita", infoNewsArticlePages(data)
	}
	if spec.name == "radio" {
		return "Radio", resultPages("Radio", infoRadioChoices(data))
	}
	title, sections := rhinapiInfoSections(spec, data, flags)
	if len(sections) == 0 {
		return title, nil
	}
	return title, infoPaginateSections(title, sections)
}

func infoWeatherSections(data rhinapiInfoData) []string {
	if len(data.Items) == 0 {
		rows := []string{}
		for _, line := range []string{
			infoFieldLine("Lokasi", data.Location), infoFieldLine("Kota", data.City),
		} {
			if line != "" {
				rows = append(rows, line)
			}
		}
		return rows
	}
	first := data.Items[0]
	loc := []string{}
	desa := fallback(infoItemField(first, "desa"), infoField(data.Fields, "desa"))
	kecamatan := fallback(infoItemField(first, "kecamatan"), infoField(data.Fields, "kecamatan"))
	kotkab := fallback(infoItemField(first, "kotkab", "kota", "kabupaten"), fallback(infoField(data.Fields, "kotkab", "kota", "kabupaten"), fallback(first.City, data.City)))
	provinsi := fallback(infoItemField(first, "provinsi"), infoField(data.Fields, "provinsi"))
	title := infoClean(first.Title)
	if title == "" {
		title = infoClean(first.Location)
	}
	if title == "" {
		title = desa
	}
	if title == "" {
		title = infoClean(data.Location)
	}
	if line := infoFieldLine("Lokasi", title); line != "" {
		loc = append(loc, line)
	}
	if kecamatan != "" && kecamatan != title {
		loc = append(loc, uiFact("Kecamatan", kecamatan))
	}
	if kotkab != "" && kotkab != title {
		loc = append(loc, uiFact("Kota/Kabupaten", kotkab))
	}
	if provinsi != "" {
		loc = append(loc, uiFact("Provinsi", provinsi))
	}
	out := []string{}
	if len(loc) > 0 {
		out = append(out, strings.Join(loc, "\n"))
	}
	forecast := []string{}
	for _, it := range data.Items {
		condition := infoItemField(it, "weather_desc", "cuaca", "condition", "kondisi")
		if condition == "" {
			condition = infoClean(it.Condition)
		}
		if condition == "" {
			if raw := infoItemField(it, "weather"); raw != "" && !infoIsNumeric(raw) {
				condition = raw
			}
		}
		temp := infoItemField(it, "temperature_c", "temperature", "suhu", "t")
		if temp == "" {
			temp = infoClean(string(it.Temperature))
		}
		temp = infoNumberUnit(temp, "°C")
		humidity := infoItemField(it, "humidity", "kelembapan", "hu")
		if humidity == "" {
			humidity = infoClean(string(it.Humidity))
		}
		humidity = infoNumberUnit(humidity, "%")
		wind := infoItemField(it, "ws", "wind", "angin")
		if wind == "" {
			wind = infoClean(string(it.Wind))
		}
		wind = infoWindText(wind, infoItemField(it, "wd", "wind_direction"))
		when := infoItemField(it, "local_datetime", "time", "datetime", "waktu")
		if when == "" {
			when = infoClean(it.Time)
		}
		when = infoWeatherClock(when)
		parts := []string{}
		if condition != "" {
			parts = append(parts, condition)
		}
		if temp != "" {
			parts = append(parts, temp)
		}
		if humidity != "" {
			parts = append(parts, "kelembapan "+humidity)
		}
		if wind != "" {
			parts = append(parts, "angin "+wind)
		}
		if len(parts) == 0 {
			continue
		}
		forecast = append(forecast, uiFact(fallback(when, "Sekarang"), strings.Join(parts, ", ")))
	}
	if len(forecast) > 0 {
		out = append(out, strings.Join(forecast, "\n"))
	} else {
		out = append(out, uiFact("Catatan", "prakiraan cuacanya belum bisa diambil nih; data di atas cuma lokasi."))
	}
	return out
}

func infoIsNumeric(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	_, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	return err == nil
}

var infoWindDirections = map[string]string{
	"N": "utara", "NE": "timur laut", "E": "timur", "SE": "tenggara",
	"S": "selatan", "SW": "barat daya", "W": "barat", "NW": "barat laut", "VARIABLE": "berubah-ubah",
}

// infoWindText reads "4.6", "4.6 N" or a ready text. Compass codes become
// Indonesian and a bare number gets the unit the weather source uses.
func infoWindText(raw, direction string) string {
	speed, inline, _ := strings.Cut(strings.TrimSpace(raw), " ")
	if !infoIsNumeric(speed) {
		return strings.TrimSpace(raw)
	}
	if direction == "" {
		direction = inline
	}
	text := uiMetric(speed) + " km/jam"
	if name, ok := infoWindDirections[strings.ToUpper(strings.TrimSpace(direction))]; ok {
		return text + " dari " + name
	}
	return text
}

var (
	infoClockRe   = regexp.MustCompile(`\b(\d{2}):(\d{2})(?::\d{2})?\b`)
	infoDecimalRe = regexp.MustCompile(`(\d)\.(\d)`)
)

func infoNumberUnit(raw, unit string) string {
	raw = strings.TrimSpace(infoClean(raw))
	if raw == "" || !infoIsNumeric(raw) {
		return raw
	}
	return uiMetric(raw) + unit
}

func infoWeatherClock(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if date := uiDate(raw); date != raw {
		return date
	}
	raw = strings.TrimSuffix(strings.Replace(raw, "T", " ", 1), "Z")
	if len(raw) >= 19 && strings.HasSuffix(raw, ":00") {
		raw = raw[:len(raw)-3]
	}
	return uiDate(raw)
}

func infoEarthquakeSections(data rhinapiInfoData) []string {
	var out []string
	for _, it := range data.Items {
		lines := []string{}
		title := infoClean(it.Title)
		if title == "" {
			title = infoClean(it.Location)
		}
		if title == "" {
			title = infoItemField(it, "wilayah", "region")
		}
		magnitude := infoItemField(it, "magnitude")
		if magnitude == "" {
			magnitude = infoClean(string(it.Magnitude))
		}
		depth := infoItemField(it, "kedalaman", "depth")
		if depth == "" {
			depth = infoClean(string(it.Depth))
		}
		if title != "" {
			lines = append(lines, "*"+title+"*")
		}
		if magnitude != "" {
			lines = append(lines, uiFact("Magnitudo", uiMetric(magnitude)))
		}
		if depth != "" {
			lines = append(lines, uiFact("Kedalaman", depth))
		}
		if v := infoItemField(it, "tanggal"); v != "" || infoItemField(it, "jam") != "" {
			tanggal := infoItemField(it, "tanggal")
			if tanggal == "" {
				tanggal = infoClean(it.Date)
			}
			lines = append(lines, uiFact("Waktu", infoClockRe.ReplaceAllString(strings.TrimSpace(uiDate(tanggal)+" "+infoItemField(it, "jam")), "$1.$2")))
		} else if date := infoClean(it.Date); date != "" {
			lines = append(lines, uiFact("Waktu", date))
		}
		lintang := infoItemField(it, "lintang")
		bujur := infoItemField(it, "bujur")
		if lintang != "" || bujur != "" {
			lines = append(lines, uiFact("Koordinat", infoDecimalRe.ReplaceAllString(strings.TrimSpace(lintang+" "+bujur), "$1,$2")))
		} else if v := infoItemField(it, "coordinates"); v != "" {
			lines = append(lines, uiFact("Koordinat", v))
		} else if v := infoClean(string(it.Coordinates)); v != "" {
			lines = append(lines, uiFact("Koordinat", v))
		}
		if v := infoItemField(it, "dirasakan", "felt"); v != "" {
			lines = append(lines, uiFact("Dirasakan", v))
		} else if v := infoClean(string(it.Felt)); v != "" {
			lines = append(lines, uiFact("Dirasakan", v))
		}
		if v := infoItemField(it, "potensi", "potential"); v != "" {
			lines = append(lines, uiFact("Potensi", v))
		} else if v := infoClean(string(it.Potential)); v != "" {
			lines = append(lines, uiFact("Potensi", v))
		}
		// Earthquake data must name its source; other replies name none.
		if v := infoItemField(it, "attribution"); v != "" && len(lines) > 0 {
			lines = append(lines, uiFact("Sumber data", v))
		}
		if len(lines) > 0 {
			out = append(out, strings.Join(lines, "\n"))
		}
	}
	return out
}

func infoHolidaySections(data rhinapiInfoData) []string {
	var out []string
	for _, it := range data.Items {
		judul := infoClean(it.Title)
		if judul == "" {
			judul = infoItemField(it, "judul", "name")
		}
		tanggal := infoItemField(it, "tanggal", "date")
		if tanggal == "" {
			tanggal = infoClean(it.Date)
		}
		tipe := infoItemField(it, "tipe", "type")
		row := "- "
		if tanggal != "" {
			row += uiDate(tanggal) + " · "
		}
		row += judul
		if tipe != "" && !strings.EqualFold(tipe, judul) {
			row += " (" + infoTitleCase(strings.ReplaceAll(tipe, "_", " ")) + ")"
		}
		if strings.TrimSpace(judul) != "" || tanggal != "" {
			out = append(out, row)
		}
	}
	return out
}

func infoGenericItemSections(data rhinapiInfoData, labels map[string]string) []string {
	items := data.Items
	if len(items) == 0 {
		items = data.Stations
	}
	var out []string
	if len(items) == 0 {
		lines := []string{}
		for _, pair := range []struct{ label, value string }{
			{"Judul", data.Title}, {"Lokasi", data.Location}, {"Kota", data.City},
			{"Tanggal", data.Date}, {"Waktu", data.Time},
		} {
			if line := infoFieldLine(pair.label, pair.value); line != "" {
				lines = append(lines, line)
			}
		}
		if len(lines) > 0 {
			out = append(out, strings.Join(lines, "\n"))
		}
		return out
	}
	for _, it := range items {
		lines := []string{}
		name := infoClean(it.Name)
		if name == "" {
			name = infoClean(it.Title)
		}
		if name != "" {
			lines = append(lines, "- "+name)
		}
		keys := make([]string, 0, len(it.Fields))
		for k := range it.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v := infoClean(fieldText(string(it.Fields[k])))
			lk := strings.ToLower(strings.TrimSpace(k))
			_, known := infoFieldLabels[lk]
			if _, own := labels[lk]; v == "" || (!known && !own) ||
				((lk == "train_id" || lk == "destination") && strings.Contains(name, v)) {
				continue
			}
			if lk == "source" || lk == "sumber" || lk == "provider" || lk == "penyedia" {
				continue
			}
			label := infoFieldLabel(k)
			if labels != nil {
				if mapped, ok := labels[lk]; ok {
					label = mapped
				}
			}
			if label == "ID" || label == "Judul" || label == "Nama" {
				continue
			}
			if strings.Contains(v, "://") || catalogSecretKey(lk) || lk == "request_id" {
				continue
			}
			lines = append(lines, "  "+uiFact(label, uiMetadata(lk, v)))
		}
		if len(lines) > 0 {
			out = append(out, strings.Join(lines, "\n"))
		}
	}
	return out
}

// infoNewsType normalizes known lowercase feed labels without rewriting
// proper category names.
func infoNewsType(kind string) string {
	kind = infoClean(kind)
	if strings.EqualFold(kind, "news") {
		return "Berita"
	}
	if strings.EqualFold(kind, "article") {
		return "Artikel"
	}
	return infoTitleCase(kind)
}

// infoNewsURL keeps the article link safe while dropping tracking parameters
// (utm_*, fbclid, ...) that only wrap the URL across many chat lines.
func infoNewsURL(raw string) string {
	safe := publicURL(raw)
	if safe == "" {
		return ""
	}
	u, err := url.Parse(safe)
	if err != nil {
		return safe
	}
	q := u.Query()
	if len(q) > 0 {
		changed := false
		for key := range q {
			lower := strings.ToLower(key)
			if strings.HasPrefix(lower, "utm_") || lower == "fbclid" || lower == "gclid" ||
				lower == "yclid" || lower == "igshid" || lower == "mc_cid" || lower == "mc_eid" {
				q.Del(key)
				changed = true
			}
		}
		if changed {
			u.RawQuery = q.Encode()
		}
	}
	return u.String()
}

// infoNewsTimeStyle puts a readable space before Indonesian timezone suffixes
// (00:00WIB -> 00:00 WIB).
func infoNewsTimeStyle(value string) string {
	value = infoClean(value)
	for _, suffix := range []string{"WIB", "WITA", "WIT"} {
		if strings.HasSuffix(value, suffix) && len(value) > len(suffix) {
			head := value[:len(value)-len(suffix)]
			if !strings.HasSuffix(head, " ") {
				return head + " " + suffix
			}
			return value
		}
	}
	return value
}

func infoTVSections(data rhinapiInfoData) []string {
	var out []string
	for _, it := range data.Items {
		lines := []string{}
		name := infoClean(it.Title)
		if name == "" {
			name = infoItemField(it, "channel", "channel_name")
		}
		if name == "" {
			name = infoClean(it.Subtitle)
		}
		if name != "" {
			lines = append(lines, "- "+name)
		}
		program := infoItemField(it, "program", "acara", "title")
		if program != "" && program != name {
			lines = append(lines, "  "+uiFact("Acara", program))
		}
		timeValue := infoItemField(it, "time", "jam", "start", "mulai")
		if timeValue == "" {
			timeValue = infoClean(it.Time)
		}
		if timeValue != "" {
			timeValue = infoNewsTimeStyle(timeValue)
			lines = append(lines, "  "+uiFact("Tayang", timeValue))
		}
		if end := infoItemField(it, "end", "selesai"); end != "" {
			lines = append(lines, "  "+uiFact("Selesai", infoNewsTimeStyle(end)))
		}
		if genre := infoItemField(it, "genre"); genre != "" {
			lines = append(lines, "  "+uiFact("Genre", genre))
		}
		if len(lines) > 0 {
			out = append(out, strings.Join(lines, "\n"))
		}
	}
	return out
}

func infoPrayerSections(data rhinapiInfoData) []string {
	if len(data.Items) == 0 {
		return nil
	}
	city := infoClean(data.City)
	date := infoClean(data.Date)
	isSchedule := false
	for _, it := range data.Items {
		if infoClean(it.Text) != "" {
			isSchedule = true
			break
		}
	}
	var out []string
	if isSchedule {
		head := []string{}
		if city != "" {
			head = append(head, uiFact("Kota", city))
		}
		if date != "" {
			head = append(head, uiFact("Tanggal", uiDate(date)))
		}
		if len(head) > 0 {
			out = append(out, strings.Join(head, "\n"))
		}
		for _, it := range data.Items {
			label := infoTitleCase(infoClean(it.Title))
			if label == "" {
				label = infoTitleCase(infoClean(it.Name))
			}
			value := infoClean(it.Text)
			if label == "" && value == "" {
				continue
			}
			out = append(out, "- "+uiFact(label, value))
		}
		return out
	}
	for _, it := range data.Items {
		name := infoClean(it.Name)
		if name == "" {
			name = infoClean(it.Title)
		}
		if name != "" {
			out = append(out, "- "+name)
		}
	}
	return out
}

func infoQuranSections(data rhinapiInfoData) []string {
	if strings.EqualFold(infoClean(data.Mode), "daily") {
		out := []string{}
		if title := infoClean(data.Title); title != "" {
			out = append(out, "*"+title+"*")
		}
		if text := infoClean(data.Text); text != "" {
			out = append(out, text)
		}
		if tr := infoClean(data.Translation); tr != "" {
			out = append(out, tr)
		}
		return out
	}
	var out []string
	head := []string{}
	if title := infoClean(data.Title); title != "" {
		head = append(head, "*"+title+"*")
	}
	if tr := infoClean(data.Translation); tr != "" {
		head = append(head, tr)
	}
	if len(head) > 0 {
		out = append(out, strings.Join(head, "\n"))
	}
	if text := infoClean(data.Text); text != "" {
		out = append(out, text)
	}
	for _, it := range data.Items {
		lines := []string{}
		number := infoClean(it.Number)
		title := infoClean(it.Title)
		if number != "" {
			lines = append(lines, "*Ayat "+number+"*")
		} else if title != "" {
			lines = append(lines, "*"+title+"*")
		}
		if text := infoClean(it.Text); text != "" {
			lines = append(lines, text)
		}
		if tr := infoClean(it.Translation); tr != "" {
			lines = append(lines, tr)
		}
		if notes := infoClean(string(it.Footnotes)); notes != "" {
			lines = append(lines, "_"+notes+"_")
		}
		if len(lines) > 0 {
			out = append(out, strings.Join(lines, "\n"))
		} else if title != "" {
			out = append(out, "- "+title)
		}
	}
	return out
}

func infoHadithSections(data rhinapiInfoData) []string {
	var out []string
	if title := infoClean(data.Title); title != "" {
		out = append(out, "*"+title+"*")
	}
	if text := infoClean(data.Text); text != "" {
		out = append(out, text)
	}
	if tr := infoClean(data.Translation); tr != "" {
		out = append(out, "_"+tr+"_")
	}
	for _, it := range data.Items {
		lines := []string{}
		if title := infoClean(it.Title); title != "" {
			lines = append(lines, "*"+title+"*")
		}
		if text := infoClean(it.Text); text != "" {
			lines = append(lines, text)
		}
		if tr := infoClean(it.Translation); tr != "" {
			lines = append(lines, "_"+tr+"_")
		}
		if len(lines) > 0 {
			out = append(out, strings.Join(lines, "\n"))
			continue
		}
		if name := infoClean(it.Name); name != "" {
			out = append(out, "- "+name)
		}
	}
	return out
}

func infoIslamicSections(data rhinapiInfoData) []string {
	var out []string
	head := []string{}
	if title := infoClean(data.Title); title != "" {
		head = append(head, "*"+title+"*")
	}
	if kind := infoClean(data.Type); kind != "" {
		head = append(head, uiFact("Jenis", infoTitleCase(kind)))
	}
	if len(head) > 0 {
		out = append(out, strings.Join(head, "\n"))
	}
	if text := infoClean(data.Text); text != "" {
		out = append(out, text)
	}
	for _, it := range data.Items {
		name := infoClean(it.Title)
		if name == "" {
			name = infoClean(it.Name)
		}
		if name != "" {
			out = append(out, "- "+name)
		}
		if text := infoClean(it.Text); text != "" {
			out = append(out, text)
		}
	}
	return out
}

func infoScriptureSections(data rhinapiInfoData) []string {
	var out []string
	if title := infoClean(data.Title); title != "" {
		out = append(out, "*"+title+"*")
	}
	if text := infoClean(data.Text); text != "" {
		out = append(out, text)
	}
	for _, it := range data.Items {
		name := infoClean(it.Title)
		if name == "" {
			name = infoClean(it.Name)
		}
		bagian := []string{}
		if v := infoItemField(it, "singkatan"); v != "" {
			bagian = append(bagian, "("+v+")")
		}
		if v := infoItemField(it, "perjanjian"); v != "" {
			bagian = append(bagian, "· "+v)
		}
		if v := infoItemField(it, "total_pasal"); v != "" {
			bagian = append(bagian, "· "+v+" pasal")
		}
		row := "- " + name
		if len(bagian) > 0 && name != "" {
			row += " " + strings.Join(bagian, " ")
		}
		if strings.TrimSpace(name) != "" {
			out = append(out, row)
		}
	}
	return out
}

func infoPlaceSections(data rhinapiInfoData) []string {
	var out []string
	neighbors := []string{}
	for _, it := range data.Items {
		label := infoClean(it.Title)
		if label == "" {
			label = infoClean(it.Name)
		}
		if strings.EqualFold(infoClean(it.Day), "neighbors") {
			if label != "" {
				neighbors = append(neighbors, label)
			}
			continue
		}
		lines := []string{}
		if label != "" {
			lines = append(lines, "- "+label)
		}
		if subtitle := infoClean(it.Subtitle); subtitle != "" && subtitle != label {
			lines = append(lines, "  "+subtitle)
		}
		for _, k := range sortedInfoFieldKeys(it.Fields) {
			v := infoClean(fieldText(string(it.Fields[k])))
			if v == "" || strings.EqualFold(k, "source") || strings.EqualFold(k, "provider") {
				continue
			}
			lines = append(lines, "  "+uiFact(infoFieldLabel(k), v))
		}
		if len(lines) > 0 {
			out = append(out, strings.Join(lines, "\n"))
		}
	}
	if len(neighbors) > 0 {
		head := "Negara tetangga"
		if q := infoClean(data.City); q != "" {
			head += " " + q
		}
		out = append([]string{head + ": " + strings.Join(neighbors, ", ")}, out...)
	}
	if len(out) == 0 {
		if line := infoFieldLine("Lokasi", data.Location); line != "" {
			out = append(out, line)
		} else if line := infoFieldLine("Kota", data.City); line != "" {
			out = append(out, line)
		}
	}
	return out
}

func infoFootballSections(data rhinapiInfoData) []string {
	var out []string
	for _, it := range data.Items {
		title := infoClean(it.Title)
		if title == "" {
			title = infoItemField(it, "match")
		}
		if title == "" {
			continue
		}
		lines := []string{"- " + title}
		score := infoItemField(it, "score")
		status := infoItemField(it, "status")
		statusLabel := status
		switch strings.ToUpper(status) {
		case "RESULT", "FT", "FINISHED":
			statusLabel = "selesai"
		case "LIVE", "INPLAY":
			statusLabel = "live"
		case "NS", "NOT_STARTED":
			statusLabel = "belum mulai"
		}
		line2 := []string{}
		if score != "" {
			line2 = append(line2, "Skor "+score)
		}
		if statusLabel != "" {
			line2 = append(line2, infoTitleCase(statusLabel))
		}
		if len(line2) > 0 {
			lines = append(lines, "  "+strings.Join(line2, " · "))
		}
		league := infoItemField(it, "league", "competition")
		if league == "" {
			league = infoClean(it.Subtitle)
		}
		date := infoItemField(it, "date")
		if date == "" {
			date = infoClean(it.Date)
		}
		timeValue := infoItemField(it, "time")
		line3 := []string{}
		if league != "" {
			line3 = append(line3, league)
		}
		if date != "" {
			line3 = append(line3, uiDate(date))
		}
		if timeValue != "" {
			line3 = append(line3, timeValue)
		}
		if len(line3) > 0 {
			lines = append(lines, "  "+strings.Join(line3, " · "))
		}
		if venue := infoItemField(it, "channel", "venue"); venue != "" {
			lines = append(lines, "  "+uiFact("Stadion", venue))
		}
		out = append(out, strings.Join(lines, "\n"))
	}
	return out
}

func infoCryptoSections(data rhinapiInfoData) []string {
	var out []string
	for _, it := range data.Items {
		symbol := infoClean(it.ID)
		name := infoClean(it.Title)
		if name == "" {
			name = symbol
		}
		if name == "" {
			continue
		}
		head := "- " + name
		if symbol != "" && symbol != name {
			head += " (" + symbol + ")"
		}
		lines := []string{head}
		usd := infoItemField(it, "price_usd")
		idr := infoItemField(it, "price_idr")
		if usd != "" || idr != "" {
			price := []string{}
			if usd != "" {
				price = append(price, "US$ "+infoFormatNumber(usd, 2))
			}
			if idr != "" {
				price = append(price, "Rp "+infoFormatNumber(idr, 0))
			}
			lines = append(lines, "  "+uiFact("Harga", strings.Join(price, " · ")))
		}
		change := infoItemField(it, "change_24h_percent", "change_24h")
		if change != "" {
			label := uiMetric(strings.TrimSuffix(change, "%") + "%")
			if f, err := strconv.ParseFloat(strings.TrimSpace(change), 64); err == nil && f > 0 {
				label = "+" + label
			}
			lines = append(lines, uiFact("Perubahan 24 jam", label))
		}
		high := infoItemField(it, "high_24h_usd")
		low := infoItemField(it, "low_24h_usd")
		if high != "" || low != "" {
			hl := []string{}
			if high != "" {
				hl = append(hl, "tertinggi US$ "+infoFormatNumber(high, 2))
			}
			if low != "" {
				hl = append(hl, "terendah US$ "+infoFormatNumber(low, 2))
			}
			lines = append(lines, "  "+strings.Join(hl, " · "))
		}
		out = append(out, strings.Join(lines, "\n"))
	}
	return out
}

func infoPrimbonSections(data rhinapiInfoData) []string {
	var out []string
	if title := infoClean(data.Title); title != "" && !strings.EqualFold(title, infoClean(data.Type)) {
		out = append(out, "*"+title+"*")
	}
	if text := infoClean(data.Text); text != "" {
		out = append(out, text)
	}
	for _, k := range sortedInfoFieldKeys(data.Fields) {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "source" || lk == "provider" || lk == "keyword" || lk == "total" {
			continue
		}
		v := infoClean(string(data.Fields[k]))
		if v == "" {
			continue
		}
		label := infoFieldLabel(k)
		out = append(out, "*"+label+"*\n"+v)
	}
	if len(out) == 0 {
		for _, it := range data.Items {
			name := infoClean(it.Title)
			if name == "" {
				name = infoClean(it.Name)
			}
			if name != "" {
				out = append(out, "- "+name)
			}
		}
	}
	return out
}

func infoWhoisSections(data rhinapiInfoData) []string {
	lines := []string{}
	if v := infoClean(data.Domain); v != "" {
		lines = append(lines, uiFact("Domain", v))
	}
	if v := infoClean(data.Registrar); v != "" {
		lines = append(lines, uiFact("Registrar", v))
	}
	if v := infoClean(data.CreatedAt); v != "" {
		lines = append(lines, uiFact("Dibuat", uiDate(v)))
	}
	if v := infoClean(data.ExpiresAt); v != "" {
		lines = append(lines, uiFact("Kedaluwarsa", uiDate(v)))
	}
	for _, s := range data.Status {
		for _, part := range infoSplitWhoisWords(s, "client ", "server ") {
			if part != "" {
				lines = append(lines, uiFact("Status", part))
			}
		}
	}
	for _, n := range data.Nameservers {
		if v := infoClean(n); v != "" {
			lines = append(lines, uiFact("Nameserver", v))
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return []string{strings.Join(lines, "\n")}
}

// infoSplitWhoisWords splits upstream-mashed status strings on known status
// prefixes so each status gets its own line; a single status is unchanged.
func infoSplitWhoisWords(raw string, prefixes ...string) []string {
	raw = infoClean(raw)
	if raw == "" {
		return nil
	}
	parts := []string{raw}
	for _, prefix := range prefixes {
		var next []string
		for _, part := range parts {
			lower := strings.ToLower(part)
			start := 0
			for {
				idx := strings.Index(lower[start:], prefix)
				if idx < 0 {
					break
				}
				idx += start
				if idx > 0 {
					if before := strings.TrimSpace(part[:idx]); before != "" {
						next = append(next, before)
					}
					part = strings.TrimSpace(part[idx:])
					lower = strings.ToLower(part)
					start = len(prefix)
					continue
				}
				start += len(prefix)
			}
			if part = strings.TrimSpace(part); part != "" {
				next = append(next, part)
			}
		}
		parts = next
	}
	return parts
}

func infoAksaraSections(data rhinapiInfoData) []string {
	lines := []string{}
	direction := infoClean(data.Direction)
	if direction != "" {
		label := direction
		switch direction {
		case "latin-jawa":
			label = "Latin ke Jawa"
		case "jawa-latin":
			label = "Jawa ke Latin"
		}
		lines = append(lines, uiFact("Arah", label))
	}
	if text := infoClean(data.Text); text != "" {
		lines = append(lines, uiBold("Hasil"), text)
	}
	if len(lines) == 0 {
		return nil
	}
	return []string{strings.Join(lines, "\n")}
}

func sortedInfoFieldKeys(f rhinapiInfoFields) []string {
	keys := make([]string, 0, len(f))
	for k := range f {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// infoRandomCaption renders one random.item result (cat/meal/anime-quote) with
// human labels and no request/provider footer.
func infoRandomCaption(data rhinapiInfoData, item rhinapiInfoItem) string {
	source := strings.ToLower(infoClean(data.Source))
	lines := []string{}
	if source == "cat" {
		return ""
	}
	if title := infoClean(item.Title); title != "" {
		lines = append(lines, "*"+title+"*")
	}
	if artist := infoClean(item.Artist); artist != "" {
		lines = append(lines, uiFact("Artis", artist))
	}
	if text := infoClean(item.Text); text != "" {
		if source == "meal" {
			lines = append(lines, uiFact("Langkah", clampRunes(text, 700)))
		} else {
			lines = append(lines, text)
		}
	}
	if tr := infoClean(item.Translation); tr != "" {
		lines = append(lines, tr)
	}
	keys := make([]string, 0, len(item.Fields))
	for k := range item.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "source" || lk == "idmeal" || lk == "strtags" || lk == "provider" {
			continue
		}
		v := infoClean(fieldText(string(item.Fields[k])))
		if _, known := infoFieldLabels[lk]; !known || v == "" {
			continue
		}
		if lk == "stryoutube" || catalogSecretKey(lk) || strings.Contains(v, "://") {
			continue
		}
		lines = append(lines, uiFact(infoFieldLabel(k), uiMetadata(lk, v)))
	}
	return strings.Join(lines, "\n")
}
