// rhinapi_profile_render.go renders the canonical profile.public fields{}
// object as bounded, human-readable cards. Values arrive already normalized by
// the gateway; this file still drops placeholders, unsafe URLs and provider-ish
// keys, renders known structures compactly, and caps every list.
package commands

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	rhinapiProfileMaxFieldRows   = 90
	rhinapiProfileMaxListItems   = 5
	rhinapiProfileMaxMapPairs    = 8
	rhinapiProfileMaxNestedDepth = 1
)

var rhinapiProfileLabels = map[string]string{
	"account_status":              "status akun",
	"game":                        "game",
	"region_display":              "wilayah lengkap",
	"level_display":               "level detail",
	"rank":                        "peringkat",
	"highest_rank":                "peringkat tertinggi",
	"season_rank":                 "peringkat musim",
	"pvp_rank":                    "peringkat pvp",
	"rank_points":                 "poin peringkat",
	"highest_rank_points":         "poin peringkat tertinggi",
	"highest_stars":               "bintang tertinggi",
	"credit_score":                "skor kredit",
	"reputation":                  "reputasi",
	"achievement_score":           "skor pencapaian",
	"achievement_count":           "jumlah pencapaian",
	"battle_likes":                "suka pertandingan",
	"likes":                       "suka",
	"live_popularity":             "popularitas live",
	"watchers":                    "pengamat",
	"last_login_display":          "terakhir login",
	"last_login_at":               "terakhir login",
	"last_login_timestamp":        "terakhir login",
	"registered_at":               "terdaftar",
	"created_at_guess":            "perkiraan dibuat",
	"first_seen_at":               "pertama terlihat",
	"registered_at_display":       "terdaftar",
	"level_celestial":             "level celestial",
	"account_age":                 "umur akun",
	"collection":                  "koleksi",
	"career":                      "karier",
	"total_heroes_played":         "hero dimainkan",
	"role_emblems":                "emblem role",
	"modes":                       "mode",
	"top_heroes":                  "hero teratas",
	"heroes":                      "hero",
	"recent_matches":              "pertandingan terakhir",
	"handle":                      "handle",
	"url":                         "tautan",
	"category":                    "kategori",
	"external_url":                "tautan luar",
	"is_private":                  "akun privat",
	"is_business":                 "akun bisnis",
	"posts":                       "postingan",
	"followers_formatted":         "pengikut",
	"following_formatted":         "mengikuti",
	"friends":                     "teman",
	"groups_count":                "jumlah grup",
	"public_repos":                "repo publik",
	"public_gists":                "gist publik",
	"subscribers":                 "subscriber",
	"video_count":                 "video",
	"created_at":                  "dibuat",
	"updated_at":                  "diperbarui",
	"location":                    "lokasi",
	"company":                     "perusahaan",
	"blog":                        "blog",
	"website":                     "situs",
	"banner_url":                  "banner",
	"channel_id":                  "channel",
	"bio_links":                   "tautan bio",
	"repositories":                "repositori",
	"badges":                      "lencana",
	"groups":                      "grup",
	"stats":                       "statistik",
	"analytics":                   "statistik",
	"profile":                     "profil",
	"urls":                        "tautan",
	"timestamps":                  "waktu",
	"user":                        "pengguna",
	"commerce":                    "toko",
	"video_urls":                  "video",
	"boards":                      "board",
	"sample_boards":               "contoh board",
	"posts_formatted":             "postingan",
	"followers_count":             "pengikut",
	"following_count":             "mengikuti",
	"is_verified":                 "terverifikasi",
	"engagement_rate":             "tingkat interaksi",
	"avg_likes":                   "rata-rata suka",
	"avg_comments":                "rata-rata komentar",
	"win_rate":                    "win rate",
	"matches":                     "pertandingan",
	"wins":                        "menang",
	"losses":                      "kalah",
	"mvp":                         "MVP",
	"kda":                         "KDA",
	"stars":                       "bintang",
	"forks":                       "fork",
	"language":                    "bahasa",
	"description":                 "deskripsi",
	"name":                        "nama",
	"display_name":                "nama tampilan",
	"full_name":                   "nama lengkap",
	"title":                       "judul",
	"username":                    "username",
	"bio":                         "bio",
	"public":                      "publik",
	"private":                     "privat",
	"verified":                    "terverifikasi",
	"total_posts":                 "total postingan",
	"followers":                   "pengikut",
	"following":                   "mengikuti",
	"presence":                    "status",
	"status":                      "status",
	"rolimons":                    "rolimons",
	"friends_count":               "jumlah teman",
	"account_age_years":           "umur akun (tahun)",
	"account_age_days":            "umur akun (hari)",
	"is_banned":                   "dibanned",
	"is_premium":                  "premium",
	"is_affiliate":                "afiliasi",
	"is_organization":             "organisasi",
	"verified_type":               "jenis verifikasi",
	"default_language":            "bahasa default",
	"listed_count":                "jumlah listing",
	"favourites_count":            "favorit",
	"media_count":                 "jumlah media",
	"tweet_count":                 "jumlah post",
	"threads_count":               "jumlah thread",
	"board_count":                 "jumlah board",
	"pin_count":                   "jumlah pin",
	"repo_count":                  "jumlah repo",
	"gist_count":                  "jumlah gist",
	"channel_title":               "judul channel",
	"subscriber_count":            "subscriber",
	"video_count_total":           "total video",
	"view_count":                  "jumlah tayangan",
	"total_views":                 "total tayangan",
	"damage_taken":                "damage diterima",
	"gold":                        "gold",
	"hero_damage":                 "damage hero",
	"join":                        "join",
	"team_fight":                  "team fight",
	"turret_damage":               "damage turret",
	"max_kills":                   "kill terbanyak",
	"max_assists":                 "assist terbanyak",
	"max_damage_per_minute":       "damage/menit tertinggi",
	"max_damage_taken_per_minute": "damage diterima/menit tertinggi",
	"max_gold_per_minute":         "gold/menit tertinggi",
	"max_kda":                     "KDA tertinggi",
	"win_streak":                  "win streak",
	"first_blood":                 "first blood",
	"double":                      "double kill",
	"triple":                      "triple kill",
	"maniac":                      "maniac",
	"savage":                      "savage",
	"legendary":                   "legendary",
}

// rhinapiProfileSkipKeys are technical, sensitive, or unrendered provider
// internals. Explicitly excluded provider/source keys never reach the UI.
var rhinapiProfileSkipKeys = map[string]bool{
	"face_id": true, "face_path": true, "poster": true, "image_url": true,
	"skin_ids": true, "skin_records": true, "skin_image_url": true,
	"avatar_border_url": true, "avatar_border_style": true, "is_custom_avatar": true,
	"user_id": true, "season_max_rank_id": true, "mcl": true, "affinity": true,
	"visitors": true, "team_id": true, "found": true, "source": true, "provider": true,
	"sumber": true, "penyedia": true, "request_id": true, "meta": true,
	"api": true, "node_id": true, "id": true, "sec_uid": true,
	"profile_url": true, "urls": true, "timestamps": true,
	"first_skin_id": true, "first_skin_at": true, "first_skin_at_display": true,
	"earliest_recorded_at": true, "pre_2019_skin_count": true, "is_og_pre_2019": true,
	"note": true, "time_index": true,
	"last_login_at": true, "last_login_timestamp": true, "registered_at": true,
	"created_at_guess": true, "first_seen_at": true, "level_celestial": true,
	"profile": true,
}

var rhinapiProfileOrder = []string{
	"account_status", "game", "region_display", "level_display",
	"rank", "highest_rank", "season_rank", "pvp_rank",
	"rank_points", "highest_rank_points", "highest_stars",
	"credit_score", "reputation", "achievement_score", "achievement_count",
	"battle_likes", "likes", "live_popularity", "watchers",
	"last_login_display", "registered_at_display", "account_age",
	"collection", "career", "total_heroes_played", "role_emblems", "modes",
	"top_heroes", "heroes", "recent_matches",
	"handle", "url", "category", "external_url", "is_private", "is_business",
	"posts", "followers_formatted", "following_formatted", "friends", "groups_count",
	"public_repos", "public_gists", "subscribers", "video_count",
	"created_at", "updated_at", "location", "company", "blog", "website",
	"banner_url", "channel_id", "bio_links", "repositories", "badges", "groups",
	"stats", "analytics", "user", "commerce", "video_urls",
}

func rhinapiProfileFieldRows(fields map[string]any) []string {
	if len(fields) == 0 {
		return nil
	}
	var rows []string
	seen := make(map[string]bool, len(fields))
	appendRow := func(label, value string) {
		if len(rows) >= rhinapiProfileMaxFieldRows {
			return
		}
		value = rhinapiResearchDisplay(value, rhinapiResearchMaxFieldRunes)
		if value == "" {
			return
		}
		rows = append(rows, uiFact(label, value))
	}
	handled := make(map[string]bool, len(fields))
	for _, key := range rhinapiProfileOrder {
		value, ok := fields[key]
		if !ok {
			continue
		}
		handled[key] = true
		seen[key] = true
		rhinapiAppendProfileField(key, value, fields, appendRow)
		if len(rows) >= rhinapiProfileMaxFieldRows {
			break
		}
	}
	rest := make([]string, 0, len(fields))
	for key := range fields {
		if !handled[key] {
			rest = append(rest, key)
		}
	}
	sort.Strings(rest)
	for _, key := range rest {
		if len(rows) >= rhinapiProfileMaxFieldRows {
			break
		}
		if !rhinapiProfileKeyAllowed(key) {
			continue
		}
		rhinapiAppendProfileField(key, fields[key], fields, appendRow)
	}
	return rows
}

func rhinapiAppendProfileField(key string, value any, all map[string]any, appendRow func(string, string)) {
	if (key == "status" || key == "gender" || key == "nationality") && rhinapiProfileNumericCode(value) {
		return
	}
	if s, ok := value.(string); ok {
		appendRow(rhinapiProfileLabel(key), rhinapiProfileScalarText(s))
		return
	}
	switch key {
	case "rank", "highest_rank", "season_rank", "pvp_rank":
		if m, ok := value.(map[string]any); ok {
			appendRow(rhinapiProfileLabel(key), rhinapiProfileRankText(m))
			return
		}
	case "collection":
		if m, ok := value.(map[string]any); ok {
			rhinapiAppendCollectionRows(m, appendRow)
			return
		}
	case "career":
		if m, ok := value.(map[string]any); ok {
			rhinapiAppendCareerRows(m, appendRow)
			return
		}
	case "account_age":
		if m, ok := value.(map[string]any); ok {
			appendRow("umur akun", rhinapiProfileAgeText(m))
			return
		}
	case "recent_matches":
		if list, ok := value.([]any); ok {
			rhinapiAppendMatchRows(list, appendRow)
			return
		}
	case "modes":
		if list, ok := value.([]any); ok {
			rhinapiAppendModeRows(list, appendRow)
			return
		}
	case "top_heroes":
		if list, ok := value.([]any); ok {
			rhinapiAppendHeroRows("hero teratas", list, appendRow)
			return
		}
	case "heroes":
		if list, ok := value.([]any); ok {
			if top, ok := all["top_heroes"].([]any); ok && len(top) > 0 {
				return
			}
			rhinapiAppendHeroRows("hero", list, appendRow)
			return
		}
	case "role_emblems":
		if list, ok := value.([]any); ok {
			rhinapiAppendRoleRows(list, appendRow)
			return
		}
	}
	switch v := value.(type) {
	case map[string]any:
		appendRow(rhinapiProfileLabel(key), rhinapiProfileCompactMap(v, 1, false))
	case []any:
		rhinapiAppendGenericList(rhinapiProfileLabel(key), v, appendRow)
	case []string:
		items := make([]any, len(v))
		for i := range v {
			items[i] = v[i]
		}
		rhinapiAppendGenericList(rhinapiProfileLabel(key), items, appendRow)
	default:
		appendRow(rhinapiProfileLabel(key), rhinapiProfileScalarText(value))
	}
}

func rhinapiProfileNumericCode(value any) bool {
	switch v := value.(type) {
	case float64, int, int64:
		return true
	case string:
		_, err := strconv.Atoi(strings.TrimSpace(v))
		return err == nil
	default:
		return false
	}
}

func rhinapiProfileKeyAllowed(key string) bool {
	key = strings.ToLower(strings.TrimSpace(key))
	if key == "" || rhinapiProfileSkipKeys[key] {
		return false
	}
	if strings.HasSuffix(key, "_url") || strings.HasSuffix(key, "_image") {
		return false
	}
	switch key {
	case "source", "provider", "sumber", "penyedia", "request", "request_id", "meta":
		return false
	}
	return true
}

func rhinapiProfileLabel(key string) string {
	key = strings.ToLower(strings.TrimSpace(key))
	if label, ok := rhinapiProfileLabels[key]; ok {
		return label
	}
	key = strings.ReplaceAll(key, "_", " ")
	key = rhinapiResearchDisplay(key, 40)
	if key == "" {
		return "lainnya"
	}
	r := []rune(key)
	r[0] = []rune(strings.ToUpper(string(r[0])))[0]
	return string(r)
}

func rhinapiProfileScalarText(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		s := strings.TrimSpace(v)
		if s == "" || rhinapiPlaceholderValue(s) {
			return ""
		}
		lower := strings.ToLower(s)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
			safe, err := rhinapiResearchPublicURL(s)
			if err != nil {
				return ""
			}
			return safe
		}
		return s
	case bool:
		if v {
			return "ya"
		}
		return "tidak"
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	default:
		return ""
	}
}

func rhinapiProfileRankText(m map[string]any) string {
	display := rhinapiProfileScalarText(m["display"])
	if display == "" {
		name := rhinapiProfileScalarText(m["name"])
		div := rhinapiProfileScalarText(m["division"])
		display = strings.TrimSpace(name + " " + div)
	}
	if display == "" {
		return rhinapiProfileScalarText(m["name"])
	}
	if stars := rhinapiProfileScalarText(m["stars"]); stars != "" && !strings.Contains(display, stars) {
		display += " · " + stars + " bintang"
	}
	return display
}

func rhinapiProfileAgeText(m map[string]any) string {
	if text := rhinapiProfileScalarText(m["text"]); text != "" {
		return text
	}
	years := rhinapiProfileScalarText(m["years"])
	days := rhinapiProfileScalarText(m["days"])
	parts := make([]string, 0, 2)
	if years != "" && years != "0" {
		parts = append(parts, years+" tahun")
	}
	if days != "" && days != "0" {
		parts = append(parts, days+" hari")
	}
	return strings.Join(parts, " ")
}

func rhinapiAppendCollectionRows(m map[string]any, appendRow func(string, string)) {
	var parts []string
	if v := rhinapiProfileScalarText(m["total_heroes"]); v != "" {
		parts = append(parts, "hero "+v)
	}
	if v := rhinapiProfileScalarText(m["total_skins"]); v != "" {
		parts = append(parts, "skin "+v)
	}
	if collector, ok := m["collector"].(map[string]any); ok {
		tier := rhinapiProfileScalarText(collector["tier"])
		if tier == "" {
			tier = rhinapiProfileScalarText(collector["skin_tier"])
		}
		if tier != "" {
			parts = append(parts, tier)
		} else if lvl := rhinapiProfileScalarText(collector["level"]); lvl != "" {
			parts = append(parts, "level kolektor "+lvl)
		}
	}
	if len(parts) > 0 {
		appendRow("koleksi", strings.Join(parts, " · "))
	}
	if values, ok := m["estimated_value"].(map[string]any); ok {
		var valParts []string
		if rupiah := rhinapiProfileScalarText(values["rupiah"]); rupiah != "" {
			valParts = append(valParts, "Rp "+rupiah)
		}
		if diamonds := rhinapiProfileScalarText(values["diamonds"]); diamonds != "" {
			valParts = append(valParts, diamonds+" diamond")
		}
		if len(valParts) > 0 {
			appendRow("nilai koleksi", strings.Join(valParts, " · "))
		}
	}
}

func rhinapiAppendCareerRows(m map[string]any, appendRow func(string, string)) {
	var parts []string
	if v := rhinapiProfileScalarText(m["matches"]); v != "" {
		parts = append(parts, v+" match")
	}
	if v := rhinapiProfileScalarText(m["wins"]); v != "" {
		parts = append(parts, "menang "+v)
	}
	if v := rhinapiProfileScalarText(m["losses"]); v != "" {
		parts = append(parts, "kalah "+v)
	}
	if v := rhinapiProfileScalarText(m["win_rate"]); v != "" {
		parts = append(parts, "WR "+v+"%")
	}
	if v := rhinapiProfileScalarText(m["mvp"]); v != "" {
		parts = append(parts, "MVP "+v)
	}
	if len(parts) > 0 {
		appendRow("karier", strings.Join(parts, " · "))
	}
	if avg, ok := m["averages"].(map[string]any); ok {
		appendRow("rata-rata", rhinapiProfileCompactMap(avg, 0, false))
	}
	if multi, ok := m["multi_kill"].(map[string]any); ok {
		appendRow("multi kill", rhinapiProfileCompactMap(multi, 0, false))
	}
	if records, ok := m["records"].(map[string]any); ok {
		appendRow("rekor", rhinapiProfileCompactMap(records, 0, false))
	}
}

func rhinapiAppendMatchRows(items []any, appendRow func(string, string)) {
	shown := 0
	for _, raw := range items {
		if shown >= rhinapiProfileMaxListItems {
			break
		}
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		var parts []string
		mode := rhinapiProfileScalarText(m["mode"])
		hero := rhinapiProfileScalarText(m["hero"])
		kda := rhinapiProfileScalarText(m["kda"])
		result := rhinapiProfileScalarText(m["result"])
		if result == "" {
			if win, ok := m["win"].(bool); ok {
				if win {
					result = "menang"
				} else {
					result = "kalah"
				}
			}
		}
		duration := rhinapiProfileScalarText(m["duration_display"])
		if mode != "" {
			parts = append(parts, mode)
		}
		if hero != "" {
			parts = append(parts, hero)
		}
		if kda != "" {
			parts = append(parts, "KDA "+kda)
		}
		if result != "" {
			parts = append(parts, result)
		}
		if duration != "" {
			parts = append(parts, duration)
		}
		if len(parts) == 0 {
			parts = append(parts, rhinapiProfileCompactMap(m, 0, true))
		}
		appendRow(fmt.Sprintf("pertandingan %d", shown+1), strings.Join(parts, " · "))
		shown++
	}
	if remaining := len(items) - shown; remaining > 0 && shown > 0 {
		appendRow("pertandingan lain", fmt.Sprintf("%d lagi", remaining))
	}
}

func rhinapiAppendModeRows(items []any, appendRow func(string, string)) {
	shown := 0
	for _, raw := range items {
		if shown >= rhinapiProfileMaxListItems+2 {
			break
		}
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		mode := rhinapiProfileScalarText(m["mode"])
		if mode == "" {
			mode = rhinapiProfileScalarText(m["key"])
		}
		var parts []string
		if v := rhinapiProfileScalarText(m["matches"]); v != "" {
			parts = append(parts, v+" main")
		}
		if v := rhinapiProfileScalarText(m["wins"]); v != "" {
			parts = append(parts, "menang "+v)
		}
		if v := rhinapiProfileScalarText(m["win_rate"]); v != "" {
			parts = append(parts, "WR "+v+"%")
		}
		if v := rhinapiProfileScalarText(m["mvp"]); v != "" {
			parts = append(parts, "MVP "+v)
		}
		label := "mode"
		if mode != "" {
			label = "mode " + rhinapiResearchDisplay(mode, 40)
		}
		if len(parts) == 0 {
			parts = append(parts, rhinapiProfileCompactMap(m, 0, true))
		}
		appendRow(label, strings.Join(parts, " · "))
		shown++
	}
}

func rhinapiAppendHeroRows(prefix string, items []any, appendRow func(string, string)) {
	shown := 0
	for _, raw := range items {
		if shown >= rhinapiProfileMaxListItems {
			break
		}
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		hero := rhinapiProfileScalarText(m["hero"])
		if hero == "" {
			hero = rhinapiProfileScalarText(m["name"])
		}
		var parts []string
		if role := rhinapiProfileScalarText(m["role"]); role != "" {
			parts = append(parts, role)
		}
		if v := rhinapiProfileScalarText(m["matches"]); v != "" {
			parts = append(parts, v+" main")
		}
		if v := rhinapiProfileScalarText(m["win_rate"]); v != "" {
			parts = append(parts, "WR "+v+"%")
		}
		if len(parts) == 0 && hero == "" {
			parts = append(parts, rhinapiProfileCompactMap(m, 0, true))
		} else if hero != "" {
			parts = append([]string{hero}, parts...)
		}
		appendRow(fmt.Sprintf("%s %d", prefix, shown+1), strings.Join(parts, " · "))
		shown++
	}
	if remaining := len(items) - shown; remaining > 0 && shown > 0 {
		appendRow(prefix+" lain", fmt.Sprintf("%d lagi", remaining))
	}
}

func rhinapiAppendRoleRows(items []any, appendRow func(string, string)) {
	shown := 0
	for _, raw := range items {
		if shown >= 6 {
			break
		}
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := rhinapiProfileScalarText(m["name"])
		if name == "" {
			continue
		}
		var parts []string
		if v := rhinapiProfileScalarText(m["share_pct"]); v != "" {
			parts = append(parts, v+"%")
		}
		if v := rhinapiProfileScalarText(m["matches"]); v != "" {
			parts = append(parts, v+" main")
		}
		if v := rhinapiProfileScalarText(m["win_rate"]); v != "" {
			parts = append(parts, "WR "+v+"%")
		}
		if len(parts) == 0 {
			parts = append(parts, rhinapiProfileCompactMap(m, 0, true))
		}
		appendRow("role "+rhinapiResearchDisplay(name, 40), strings.Join(parts, " · "))
		shown++
	}
}

func rhinapiAppendGenericList(label string, items []any, appendRow func(string, string)) {
	if len(items) == 0 {
		return
	}
	// A scalar list is rendered inline; a list of objects gets one row each.
	if _, ok := items[0].(map[string]any); !ok {
		values := make([]string, 0, 12)
		for _, item := range items {
			if s := rhinapiProfileScalarText(item); s != "" {
				values = append(values, s)
			}
			if len(values) >= 12 {
				break
			}
		}
		if len(values) > 0 {
			text := strings.Join(values, ", ")
			if len(items) > len(values) {
				text += fmt.Sprintf(" (+%d lagi)", len(items)-len(values))
			}
			appendRow(label, text)
		}
		return
	}
	shown := 0
	for _, raw := range items {
		if shown >= 3 {
			break
		}
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		text := rhinapiProfileCompactMap(m, 0, true)
		if text == "" {
			continue
		}
		appendRow(fmt.Sprintf("%s %d", label, shown+1), text)
		shown++
	}
	if remaining := len(items) - shown; remaining > 0 && shown > 0 {
		appendRow(label+" lain", fmt.Sprintf("%d lagi", remaining))
	}
}

func rhinapiProfileCompactMap(m map[string]any, depth int, skipURLs bool) string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, rhinapiProfileMaxMapPairs)
	for _, key := range keys {
		lower := strings.ToLower(strings.TrimSpace(key))
		if lower == "" || rhinapiProfileSkipKeys[lower] {
			continue
		}
		if skipURLs && (lower == "url" || strings.HasSuffix(lower, "_url") || strings.HasSuffix(lower, "_image")) {
			continue
		}
		value := m[key]
		var text string
		switch v := value.(type) {
		case map[string]any:
			if depth <= 0 {
				continue
			}
			nested := rhinapiProfileCompactMap(v, depth-1, skipURLs)
			if nested != "" {
				text = rhinapiProfileLabel(key) + " (" + nested + ")"
			}
		case []any:
			if depth <= 0 {
				continue
			}
			scalars := make([]string, 0, 4)
			for _, item := range v {
				if s := rhinapiProfileScalarText(item); s != "" {
					scalars = append(scalars, s)
				}
				if len(scalars) >= 4 {
					break
				}
			}
			if len(scalars) > 0 {
				text = rhinapiProfileLabel(key) + ": " + strings.Join(scalars, ", ")
			}
		default:
			if s := rhinapiProfileScalarText(value); s != "" {
				text = rhinapiProfileLabel(key) + ": " + s
			}
		}
		if text != "" {
			parts = append(parts, text)
		}
		if len(parts) >= rhinapiProfileMaxMapPairs {
			break
		}
	}
	return clampRunes(strings.Join(parts, " · "), 260)
}

func rhinapiResearchProfileCardPages(heading string, rows []string) ([]RhinAPIPage, error) {
	var pages []RhinAPIPage
	var current []string
	flush := func() error {
		if len(current) == 0 {
			return nil
		}
		page, err := rhinapiResearchPage(heading, current, nil)
		if err != nil {
			return err
		}
		pages = append(pages, page)
		current = nil
		return nil
	}
	for _, row := range rows {
		if strings.TrimSpace(row) == "" {
			continue
		}
		trial := append(append([]string(nil), current...), row)
		if len(current) > 0 && utf8.RuneCountInString(uiCard(heading, trial...)) > rhinapiResearchMaxBodyRunes {
			if err := flush(); err != nil {
				return nil, err
			}
			trial = []string{row}
		}
		if utf8.RuneCountInString(uiCard(heading, trial...)) > rhinapiResearchMaxBodyRunes {
			// A single provider value can still fit per-field limits; split it
			// on word boundaries rather than failing the whole lookup.
			current = append(current, rhinapiProfileSplitRow(row, rhinapiResearchMaxBodyRunes/2)...)
			continue
		}
		current = trial
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if len(pages) == 0 {
		return nil, errResearchEmpty
	}
	return pages, nil
}

func rhinapiProfileSplitRow(row string, maxRunes int) []string {
	if maxRunes < 120 {
		maxRunes = 120
	}
	if utf8.RuneCountInString(row) <= maxRunes {
		return []string{row}
	}
	var chunks []string
	var b strings.Builder
	count := 0
	for _, word := range strings.Fields(row) {
		r := utf8.RuneCountInString(word)
		if count > 0 && count+1+r > maxRunes {
			chunks = append(chunks, strings.TrimSpace(b.String()))
			b.Reset()
			count = 0
		}
		if count > 0 {
			b.WriteByte(' ')
			count++
		}
		b.WriteString(word)
		count += r
	}
	if strings.TrimSpace(b.String()) != "" {
		chunks = append(chunks, strings.TrimSpace(b.String()))
	}
	return chunks
}
