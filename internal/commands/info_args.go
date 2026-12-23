package commands

import (
	"regexp"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

// infoArgAliases maps the Indonesian first word people type to the service
// option. The original option words keep working.
var infoArgAliases = map[string]map[string]string{
	"shalat": {"daftar": "cities", "kota": "cities", "jadwal": "schedule"},
	"quran":  {"daftar": "surah-list", "cari": "search", "harian": "daily"},
	"hadis":  {"daftar": "books", "kitab": "books", "baca": "hadith", "cari": "search"},
	"lokasi": {"negara": "country", "kota": "city", "kodepos": "postal"},
	"random": {"kutipan": "anime-quote", "kucing": "cat", "makanan": "meal"},
	"bola":   {"langsung": "live", "siaran": "tv"},
}

// infoFlagLabels names each service parameter the way a person would.
var infoFlagLabels = map[string]string{
	"q": "kata kunci", "city": "kota", "date": "tanggal", "mode": "pilihan", "number": "nomor",
	"book": "kitab", "source": "pilihan", "type": "jenis", "from": "stasiun asal", "to": "stasiun tujuan",
	"station": "stasiun", "text": "teks", "domain": "domain", "direction": "arah huruf", "name": "nama",
	"partner": "nama pasangan", "tag": "jenis radio", "channel": "saluran", "count": "jumlah",
	"nsfw": "pilihan", "adm4": "kode wilayah", "id": "kategori", "tags": "tanda",
}

func infoFlagLabel(name string) string {
	if label, ok := infoFlagLabels[name]; ok {
		return label
	}
	return name
}

var infoLocalDate = regexp.MustCompile(`^(\d{1,2})[-/](\d{1,2})[-/](\d{4})$`)

// infoISODate accepts the everyday day-month-year order next to the service's
// year-month-day form.
func infoISODate(value string) string {
	m := infoLocalDate.FindStringSubmatch(value)
	if m == nil {
		return value
	}
	pad := func(s string) string {
		if len(s) == 1 {
			return "0" + s
		}
		return s
	}
	return m[3] + "-" + pad(m[2]) + "-" + pad(m[1])
}

// infoNaturalArgs turns plain Indonesian phrasing ("krl bogor ke depok",
// "shalat bandung") into service parameters and returns the words that still
// need positional mapping. Explicit parameters always win.
func infoNaturalArgs(name string, rest []string, flags map[string]string) []string {
	if len(rest) == 0 {
		return rest
	}
	if service, ok := infoArgAliases[name][strings.ToLower(rest[0])]; ok {
		rest = append([]string{service}, rest[1:]...)
	}
	if len(flags) > 0 {
		return rest
	}
	switch name {
	case "krl":
		from, to, ok := strings.Cut(strings.Join(rest, " "), " ke ")
		if !ok {
			flags["station"] = from
			return nil
		}
		flags["from"], flags["to"] = strings.TrimSpace(strings.TrimPrefix(from, "dari ")), strings.TrimSpace(to)
		return nil
	case "radio":
		switch strings.ToLower(strings.Join(rest, " ")) {
		case "musik", "music":
			flags["tag"] = "music"
		case "berita", "news":
			flags["tag"] = "news"
		default:
			flags["q"] = strings.Join(rest, " ")
		}
		return nil
	case "shalat":
		return infoPrayerArgs(rest, flags)
	case "primbon":
		infoPrimbonArgs(rest, flags)
		return nil
	}
	return rest
}

func infoPrayerArgs(rest []string, flags map[string]string) []string {
	mode := strings.ToLower(rest[0])
	if mode == "cities" {
		return rest
	}
	if mode == "schedule" {
		rest = rest[1:]
	}
	flags["mode"] = "schedule"
	if n := len(rest); n > 1 && regexp.MustCompile(`^\d+[-/]\d+[-/]\d+$`).MatchString(rest[n-1]) {
		flags["date"], rest = rest[n-1], rest[:n-1]
	}
	if len(rest) > 0 {
		flags["city"] = strings.Join(rest, " ")
	}
	return nil
}

func infoPrimbonArgs(rest []string, flags map[string]string) {
	kind := strings.ToLower(rest[0])
	flags["type"] = kind
	value := strings.Join(rest[1:], " ")
	if value == "" {
		return
	}
	switch kind {
	case "zodiak", "nomorhoki", "rejeki-hoki-weton":
		flags["date"] = value
	case "tafsirmimpi":
		flags["q"] = value
	case "ramalanjodoh", "ramalanjodohbali", "kecocokan-nama-pasangan":
		name, partner, ok := strings.Cut(value, " dan ")
		if !ok {
			name, partner, _ = strings.Cut(value, "&")
		}
		flags["name"] = strings.TrimSpace(name)
		if partner = strings.TrimSpace(partner); partner != "" {
			flags["partner"] = partner
		}
	default:
		flags["name"] = value
	}
}

// infoHelp is the command's own help: every line with "{c}" is a command to
// type, the rest are notes.
func infoHelp(prefix string, spec rhinapiInfoSpec) string {
	var examples, notes []string
	for _, line := range spec.menu {
		if strings.HasPrefix(line, "{c}") {
			examples = append(examples, strings.ReplaceAll(line, "{c}", prefix))
		} else {
			notes = append(notes, uiNote(strings.ReplaceAll(line, "{c}", prefix)))
		}
	}
	if len(examples) == 0 {
		return strings.Join(notes, "\n")
	}
	return uiJoin(append([]string{usageSteps(examples...)}, notes...)...)
}

// infoArgError says what is wrong and shows how to type the command.
func infoArgError(prefix string, spec rhinapiInfoSpec, reason string) error {
	return &dispatch.UsageError{Message: uiJoin(reason, infoHelp(prefix, spec))}
}

func infoChoice(title, purpose, command, raw string) RhinAPIChoice {
	return RhinAPIChoice{Title: title, Description: purpose, Command: command, RawArgs: raw}
}

// infoOptions lists what a bare command can fetch with one tap. Commands that
// need typed input have no options and answer with their help only.
var infoOptions = map[string][]RhinAPIChoice{
	"berita": {
		infoChoice("Kompas", "Berita nasional dari Kompas", "berita", "kompas"),
		infoChoice("CNN Indonesia", "Berita nasional dari CNN", "berita", "cnn"),
		infoChoice("Antara", "Kantor berita negara", "berita", "antara"),
		infoChoice("Liputan6", "Berita nasional dari Liputan6", "berita", "liputan6"),
		infoChoice("CNBC Indonesia", "Berita ekonomi dan bisnis", "berita", "cnbc"),
		infoChoice("Merdeka", "Berita nasional dari Merdeka", "berita", "merdeka"),
		infoChoice("Tribunnews", "Berita daerah dan nasional", "berita", "tribunnews"),
		infoChoice("Suara", "Berita nasional dari Suara", "berita", "suara"),
		infoChoice("SINDOnews", "Berita nasional dari SINDO", "berita", "sindonews"),
		infoChoice("JKT48", "Kabar terbaru JKT48", "berita", "jkt48"),
		infoChoice("Anime", "Kabar dunia anime", "berita", "anime"),
	},
	"shalat": {infoChoice("Daftar Kota", "Kota yang jadwalnya tersedia", "shalat", "cities")},
	"quran": {
		infoChoice("Daftar Surah", "Semua surah Al-Qur'an", "quran", "surah-list"),
		infoChoice("Ayat Harian", "Satu ayat pilihan hari ini", "quran", "daily"),
	},
	"hadis": {infoChoice("Daftar Kitab", "Kitab hadis yang tersedia", "hadis", "books")},
	"islami": {
		infoChoice("Doa", "Kumpulan doa per kategori", "islami", "doa"),
		infoChoice("Wirid", "Bacaan zikir dan wirid", "islami", "wirid"),
		infoChoice("Khutbah", "Naskah khutbah", "islami", "khutbah"),
		infoChoice("Maulid", "Bacaan maulid Nabi", "islami", "maulid"),
		infoChoice("Tahlil", "Bacaan tahlil lengkap", "islami", "tahlil"),
	},
	"bola": {
		infoChoice("Skor Langsung", "Pertandingan yang sedang berjalan", "bola", "live"),
		infoChoice("Siaran TV", "Jadwal tayang pertandingan", "bola", "tv"),
	},
	"radio": {
		infoChoice("Musik", "Stasiun radio musik", "radio", "--tag music"),
		infoChoice("Berita", "Stasiun radio berita", "radio", "--tag news"),
	},
	"random": {
		infoChoice("Kutipan Anime", "Kata-kata tokoh anime", "random", "anime-quote"),
		infoChoice("Kucing", "Foto kucing acak", "random", "cat"),
		infoChoice("Makanan", "Ide menu dan resep", "random", "meal"),
	},
}
