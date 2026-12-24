package actions

import (
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func rhinapiActions() []Descriptor {
	const qmax = 200
	query := queryArgs()
	text := argsFrom("text")
	joined := func(keys ...string) mapFn {
		return func(v map[string]any) (string, string, string, error) {
			parts := make([]string, 0, len(keys))
			for _, key := range keys {
				if value := strings.TrimSpace(valueString(v[key])); value != "" {
					parts = append(parts, value)
				}
			}
			return strings.Join(parts, " "), "", "", nil
		}
	}
	flagArgs := func(keys ...string) mapFn {
		return func(v map[string]any) (string, string, string, error) {
			parts := make([]string, 0, len(keys)*2)
			for _, key := range keys {
				if value := strings.TrimSpace(valueString(v[key])); value != "" {
					parts = append(parts, "--"+key, value)
				}
			}
			return strings.Join(parts, " "), "", "", nil
		}
	}
	sourceQuery := func(source string) mapFn { return joined(source, "query") }
	url := urlOnly()
	noArgs := fixedArgs("")
	image := func(map[string]any) (string, string, string, error) { return "", "", "", nil }
	d := []Descriptor{
		action("rhinapi_stalk", "stalk", "Check a public social or game profile; not private or complete profile history. When the user means their own account and gives no handle or ID, take it from USER FACTS (private chat only) and ask if it is not saved. MLBB needs the zone.", always, joined("platform", "username", "zone"), msgField(), enumField("platform", "profile platform", true, "tiktok", "instagram", "twitter", "github", "youtube", "discord", "mlbb", "facebook", "roblox", "freefire", "pinterest", "threads", "spotify", "genshin", "hok", "coc", "8ballpool", "stumbleguys"), boundedText("username", "exact username", true, 64), boundedText("zone", "optional profile zone", false, 64)),
		action("rhinapi_cari", "cari", "Search one registered research source; results may be metadata rather than complete media.", always, sourceQuery("source"), msgField(), enumField("source", "research source", true, "spotify", "soundcloud", "applemusic", "recipe", "npm", "pypi", "device", "font", "sticker", "job", "chord", "sound", "capcut-template", "wikipedia"), boundedText("query", "search terms", true, qmax)),
		action("rhinapi_carivideo", "carivideo", "Search video metadata; not a guaranteed complete stream or download.", always, sourceQuery("source"), msgField(), enumField("source", "video source", true, "youtube", "tiktok"), boundedText("query", "video query", true, qmax)),
		action("rhinapi_kbbi", "kbbi", "Look up one Indonesian dictionary term.", always, query, msgField(), boundedText("query", "dictionary term", true, 64)),
		action("rhinapi_batalkuis", "batalkuis", "Cancel the current quiz round in this chat.", always, noArgs, msgField()),
		action("rhinapi_threads", "threadsdl", "Download supported media from an explicit Threads post through RhinAPI and the shared downloader.", hasURLOrRef, url, msgField(), boundedText("url", "exact URL from request", true, 512)),
	}
	catalogOps := map[string][]string{
		"anime": {"search", "latest", "schedule", "list", "detail", "episode", "batch", "sources", "trailer"},
		"komik": {"search", "list", "detail", "chapter"},
		"film":  {"search", "list", "detail", "sources"},
		"drama": {"search", "trending", "latest", "recommended", "detail"},
	}
	// Mirrors the requirements parseCatalogArgs enforces.
	catalogHelp := map[string]string{
		"anime": "Anime catalog. search needs q; latest takes nothing; list takes mode (recommended, popular, ongoing, movie); schedule takes day (senin..minggu); trailer needs title; detail needs id or url; episode and batch need id; sources needs server, or title plus episode.",
		"komik": "Comic/manga/manhwa catalog. search needs q; list takes mode (latest, popular, recommended, home); detail needs id or url; chapter needs id and chapter.",
		"film":  "Movie and TV series catalog. search needs q; list takes mode (home, trending, ranking, movies, tv, kdrama, indo, hollywood); detail needs id or url; sources needs id, plus season and episode for a tv- id.",
		"drama": "Short drama catalog by platform. search needs q; trending, latest and recommended take an optional platform; detail needs id or url.",
	}
	catalogCmd := map[string]string{"anime": "anime", "komik": "komik", "film": "film", "drama": "drama"}
	for _, key := range []string{"anime", "komik", "film", "drama"} {
		fields := []Field{msgField(), enumField("op", "registered operation", true, catalogOps[key]...), boundedText("q", "search text for op=search", false, qmax), boundedText("id", "item ID where operation requires it", false, 128), boundedText("url", "public item URL where operation permits it", false, 512), boundedText("source", "registered source where operation permits it", false, 64), boundedText("platform", "registered drama platform where operation permits it", false, 32), boundedText("mode", "registered list mode where operation permits it", false, 32), boundedText("day", "supported schedule day", false, 16), boundedText("chapter", "comic chapter ID where required", false, 64), boundedText("server", "server filter where supported", false, 64), boundedText("title", "anime title: for trailer, or with episode for sources", false, 128), boundedText("episode", "episode where operation requires it", false, 32), boundedText("season", "season where supported; a movie.sources id starting tv- needs season and episode", false, 32)}
		d = append(d, action("rhinapi_catalog_"+key, catalogCmd[key], catalogHelp[key]+" Take id and url from an earlier result, never invent them.", always, catalogArgs, fields...))
	}
	d = append(d,
		action("rhinapi_mlbbapi", "mlbb", "Look up Mobile Legends data with a finite mode; no gameplay/session action.", always, joined("mode", "query"), msgField(), enumField("mode", "MLBB mode", true, "build", "counter", "tier", "equipment", "synergy", "damage"), boundedText("query", "hero or query", false, 64)),
		action("rhinapi_gameapi", "kataloggame", "Search supported game catalog metadata; SAMP is not available.", always, gameCatalogArgs, msgField(), enumField("source", "game catalog source", true, "pokemon", "dragonball", "giveaway", "free-game"), boundedText("query", "optional search text", false, 64), enumField("platform", "optional platform filter", false, "steam", "pc", "epic", "all")),
		action("rhinapi_kuis", "kuis", "Start one registered quiz type; answer/cancel are separate actions.", always, joined("type"), msgField(), enumField("type", "quiz type", true, "family100", "tebakgambar", "tebaklontong", "tebakbendera", "asahotak", "tebakkata", "tebakkalimat", "tebakkimia", "tebaklogo", "surah", "siapakahaku", "tebakhewan", "tebaklirik", "lengkapikalimat", "maths", "cc-sd", "tebaktebakan", "tebakgame", "karakter-freefire", "tebakkartun", "tebakheroml", "tebakjkt", "tebaklagu", "tekateki", "susunkata", "kabupaten", "tebakwarna", "tebakbenda", "tebakemoji")),
		action("rhinapi_jawab", "jawab", "Submit a free-text answer to the current quiz in this chat.", always, text, msgField(), boundedText("text", "answer", true, 200)))

	info := []Descriptor{
		infoAction("cuaca", "Weather forecast for an Indonesian city or regency (q = its name only, no village or district) or a BMKG area code (adm4); supply exactly one of q or adm4.", flagArgs("adm4", "q"), boundedText("adm4", "optional BMKG area code; omit q when supplied", false, 16), boundedText("q", "named city/location (e.g. Yogyakarta); omit adm4 when supplied", false, 100)),
		infoAction("gempa", "Latest earthquake information.", noArgs),
		infoAction("libur", "Public holidays; `date` as year, month or day, or omit for the default list.", flagArgs("date"), boundedText("date", "YYYY, YYYY-MM or YYYY-MM-DD", false, 10)),
		infoAction("krl", "Indonesian commuter train (KRL) schedule: give `station` alone, or both `from` and `to`.", flagArgs("from", "to", "station"), boundedText("from", "origin", false, 64), boundedText("to", "destination", false, 64), boundedText("station", "single station", false, 64)),
		infoAction("tv", "TV programme schedule; `channel` narrows it to one station.", flagArgs("channel"), boundedText("channel", "optional channel", false, 64)),
		infoAction("berita", "Latest news from one `source`; `q` filters by keyword.", flagArgs("source", "q"), enumField("source", "news source", true, "kompas", "cnn", "antara", "liputan6", "cnbc", "merdeka", "tribunnews", "suara", "sindonews", "jkt48", "anime"), boundedText("q", "optional query", false, 100)),
		infoAction("shalat", "Prayer times: `city` is required (`date` optional); mode=cities lists the supported cities.", flagArgs("mode", "city", "date"), enumField("mode", "supported prayer operation", false, "schedule", "cities", "kota", "jadwal"), boundedText("city", "optional city", false, 100), boundedText("date", "optional date", false, 10)),
		infoAction("quran", "Read the Quran: mode=surah or tafsir need `number` 1-114; search needs `q`; surah-list and daily take neither.", flagArgs("mode", "number", "q"), enumField("mode", "Quran operation", false, "surah-list", "surah", "tafsir", "search", "daily"), boundedText("number", "optional chapter number", false, 3), boundedText("q", "optional search query", false, 100)),
		infoAction("hadis", "Read hadith: mode=books lists the books; hadith needs `book` and usually `number`; search needs `q`.", flagArgs("mode", "book", "number", "q"), enumField("mode", "hadith operation", false, "books", "hadith", "search"), boundedText("book", "book number", false, 4), boundedText("number", "hadith number", false, 4), boundedText("q", "search query", false, 100)),
		infoAction("kitab", "Search Bible verses by keyword.", flagArgs("q"), boundedText("q", "scripture query", true, 100)),
		infoAction("islami", "Islamic texts by `type`. For doa, wirid and maulid `id` is a category name, never a number; omit it to see the categories.", flagArgs("type", "id"), enumField("type", "registered text type", true, "doa", "wirid", "khutbah", "maulid", "tahlil"), boundedText("id", "optional item ID", false, 100)),
		infoAction("lokasi", "Look up a country, a city, or a postal code.", flagArgs("mode", "q"), enumField("mode", "location type", true, "country", "city", "postal"), boundedText("q", "location name/code", true, 100)),
		infoAction("bola", "Football: mode=live for live scores, mode=tv for the broadcast schedule.", flagArgs("mode"), enumField("mode", "football mode", true, "tv", "live")),
		infoAction("kripto", "Price data for one crypto asset; not investment advice.", flagArgs("q"), boundedText("q", "asset query", true, 100)),
		infoAction("primbon", "Primbon fortune telling, for fun; fill the field the `type` needs (date, name, partner or q).", flagArgs("type", "q", "name", "date", "partner"), enumField("type", "registered primbon type", true, "zodiak", "artinama", "tafsirmimpi", "nomorhoki", "ramalanjodoh", "ramalanjodohbali", "rejeki-hoki-weton", "sifat-usaha-bisnis", "kecocokan-nama-pasangan"), boundedText("q", "optional query", false, 100), boundedText("name", "optional name", false, 100), boundedText("date", "optional date", false, 10), boundedText("partner", "optional partner", false, 100)),
		infoAction("radio", "Find a radio station by name (`q`) or genre (`tag`) and play it.", flagArgs("tag", "q"), boundedText("tag", "optional station tag", false, 32), boundedText("q", "optional station query", false, 100)),
		infoAction("random", "Fetch a safe random entry from the required source; NSFW mode is omitted without a private-chat consent gate.", flagArgs("source", "count", "tags"), enumField("source", "required random source", true, "anime-quote", "cat", "meal"), boundedText("count", "optional count", false, 4), boundedText("tags", "optional tags", false, 100)),
		infoAction("whois", "Public domain registration metadata.", flagArgs("domain"), boundedText("domain", "domain name, not URL", true, 253)),
		infoAction("aksara", "Latin/Javanese transliteration.", flagArgs("direction", "text"), enumField("direction", "direction", true, "latin-jawa", "jawa-latin", "l2j", "j2l"), boundedText("text", "text to transliterate", true, 1000)),
		infoAction("qr", "Make a QR code image from text or a link.", flagArgs("text"), boundedText("text", "QR payload", true, 500)),
	}
	d = append(d, info...)

	imageEligible := mediaKind("image")
	for _, x := range []struct {
		key, cmd, desc string
		eligible       func(ai.ToolContext) bool
		fields         []Field
		mapper         mapFn
	}{
		{"ocr", "ocr", "Read text only from an explicitly supplied attached/quoted image.", imageEligible, []Field{msgField()}, image},
		{"describe", "deskripsikan", "Describe an explicitly supplied attached/quoted image.", imageEligible, []Field{msgField()}, image},
		{"translate", "terjemahkan", "Translate user text to a supported target language.", always, []Field{msgField(), enumField("language", "target language", true, "id", "en", "ja", "ko", "ar", "zh", "ms", "es", "fr", "de"), boundedText("text", "translation text", true, 1000)}, joined("language", "text")},
		{"detect_text", "deteksi", "Classify explicitly supplied text for AI-generated indicators; not proof of authorship.", always, []Field{msgField(), boundedText("text", "text to classify", true, 1000)}, text},
		{"colorize", "colorize", "Colorize an explicitly supplied image.", imageEligible, []Field{msgField()}, image},
		{"unblur", "unblur", "Attempt restoration on an explicitly supplied image.", imageEligible, []Field{msgField()}, image},
		{"clay", "clay", "Apply clay style to an explicitly supplied image.", imageEligible, []Field{msgField()}, image},
		{"zombie", "zombie", "Apply zombie style to an explicitly supplied image.", imageEligible, []Field{msgField()}, image},
		{"baby", "baby", "Apply baby transformation; handler requires two images and a gender.", imageEligible, []Field{msgField(), enumField("gender", "required gender", true, "boy", "girl", "random")}, joined("gender")},
		{"editfilter", "editfilter", "Apply a bounded user-specified image-filter prompt.", imageEligible, []Field{msgField(), boundedText("prompt", "filter prompt", true, 200)}, argsFrom("prompt")},
		{"subtitle_youtube", "subtitleyt", "Fetch YouTube transcript metadata; availability and completeness depend on source.", hasURLOrRef, []Field{msgField(), boundedText("url", "exact user-request YouTube URL", true, 512)}, url},
		{"canvas", "canvas", "Render a registered canvas style with optional text.", always, []Field{msgField(), boundedText("style", "registered canvas style", true, 64), boundedText("text", "optional canvas text", false, 200)}, joined("style", "text")},
		{"igqc", "igqc", "Render Instagram-style chat art from bounded text.", always, []Field{msgField(), boundedText("text", "chat text", true, 500)}, text},
		{"ttqc", "ttqc", "Render TikTok-style chat art from bounded text.", always, []Field{msgField(), boundedText("text", "chat text", true, 500)}, text},
		{"textpro", "textpro", "Render bounded text with a requested TextPro theme.", always, []Field{msgField(), boundedText("theme", "provider theme", true, 64), boundedText("text", "effect text", true, 100)}, joined("theme", "text")},
		{"photooxy", "photooxy", "Render bounded text with a requested PhotoOxy theme.", always, []Field{msgField(), boundedText("theme", "provider theme", true, 64), boundedText("text", "effect text", true, 100)}, joined("theme", "text")},
		{"ephoto360", "ephoto360", "Render bounded text with a requested EPhoto360 theme.", always, []Field{msgField(), boundedText("theme", "provider theme", true, 64), boundedText("text", "effect text", true, 100)}, joined("theme", "text")},
	} {
		d = append(d, action("rhinapi_media_"+x.key, x.cmd, x.desc, x.eligible, x.mapper, x.fields...))
	}
	return d
}

func infoAction(cmd, description string, mapper mapFn, fields ...Field) Descriptor {
	return action("rhinapi_info_"+cmd, cmd, description, always, mapper, append([]Field{msgField()}, fields...)...)
}
func catalogArgs(v map[string]any) (string, string, string, error) {
	parts := []string{strings.TrimSpace(valueString(v["op"]))}
	for _, k := range []string{"q", "id", "url", "source", "platform", "mode", "day", "chapter", "server", "title", "episode", "season"} {
		if x := strings.TrimSpace(valueString(v[k])); x != "" {
			parts = append(parts, "--"+k, x)
		}
	}
	return strings.Join(parts, " "), "", "", nil
}
func gameCatalogArgs(v map[string]any) (string, string, string, error) {
	parts := []string{strings.TrimSpace(valueString(v["source"]))}
	if q := strings.TrimSpace(valueString(v["query"])); q != "" {
		parts = append(parts, q)
	}
	if p := strings.TrimSpace(valueString(v["platform"])); p != "" {
		parts = append(parts, "--platform", p)
	}
	return strings.Join(parts, " "), "", "", nil
}
