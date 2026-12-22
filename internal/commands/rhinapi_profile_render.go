// rhinapi_profile_render.go turns the canonical profile.public payload into
// tailored, bounded sections per platform. Section source links become CTA
// buttons; raw media URLs are never printed in card bodies.
package commands

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
)

type rhinapiProfileSection struct {
	Title    string
	Rows     []string
	CTAURL   string
	CTALabel string
}

// rhinapiProfileMaxBody keeps each native profile card safely under WhatsApp's
// interactive body limit; longer sections split into cached pages.
const rhinapiProfileMaxBody = 900

// rhinapiProfileSections dispatches on the stalk platform so each format shows
// only the relevant fields instead of dumping every canonical key.
func rhinapiProfileSections(target rhinapiStalkTarget, profile rhinapiResearchProfile) []rhinapiProfileSection {
	var sections []rhinapiProfileSection
	switch target.platform {
	case "mlbb":
		sections = rhinapiProfileMLBBSections(profile)
	case "instagram":
		sections = rhinapiProfileInstagramSections(profile)
	case "tiktok":
		sections = rhinapiProfileTikTokSections(profile)
	case "github":
		sections = rhinapiProfileGitHubSections(profile)
	default:
		sections = rhinapiProfileGenericSections(target, profile)
	}
	// Every platform's canonical profile URL becomes a Source CTA on the
	// summary card unless that card already carries a richer site/link CTA.
	for i := range sections {
		if sections[i].Title != "Ringkasan" || sections[i].CTAURL != "" {
			continue
		}
		if link := rhinapiProfilePublicLink(profile.Fields, "url", "profile_url"); link != "" {
			sections[i].CTAURL = link
			sections[i].CTALabel = "Buka Profil"
		}
	}
	return sections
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
			return ""
		}
		return s
	case bool:
		if v {
			return "ya"
		}
		return "ga"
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

func rhinapiProfileStringField(fields map[string]any, key string) string {
	if fields == nil {
		return ""
	}
	return rhinapiProfileScalarText(fields[key])
}

func rhinapiProfileMapField(fields map[string]any, key string) map[string]any {
	if fields == nil {
		return nil
	}
	m, _ := fields[key].(map[string]any)
	return m
}

func rhinapiProfileListField(fields map[string]any, key string) []any {
	if fields == nil {
		return nil
	}
	list, _ := fields[key].([]any)
	return list
}

func rhinapiProfileBoolField(fields map[string]any, key string) (bool, bool) {
	if fields == nil {
		return false, false
	}
	switch v := fields[key].(type) {
	case bool:
		return v, true
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "1", "yes", "ya":
			return true, true
		case "false", "0", "no", "tidak":
			return false, true
		}
	}
	return false, false
}

func rhinapiProfileAddFact(rows *[]string, label, value string) {
	value = rhinapiResearchDisplay(value, rhinapiResearchMaxFieldRunes)
	if value == "" {
		return
	}
	*rows = append(*rows, uiFact(label, value))
}

func rhinapiProfileAddField(rows *[]string, fields map[string]any, key, label string) {
	rhinapiProfileAddFact(rows, label, rhinapiProfileStringField(fields, key))
}

func rhinapiProfilePublicLink(fields map[string]any, keys ...string) string {
	if fields == nil {
		return ""
	}
	for _, key := range keys {
		raw, _ := fields[key].(string)
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		safe, err := rhinapiResearchPublicURL(raw)
		if err == nil && safe != "" {
			return safe
		}
	}
	return ""
}

func rhinapiProfileRankText(m map[string]any) string {
	if len(m) == 0 {
		return ""
	}
	display := rhinapiProfileStringField(m, "display")
	if display == "" {
		name := rhinapiProfileStringField(m, "name")
		div := rhinapiProfileStringField(m, "division")
		display = strings.TrimSpace(name + " " + div)
	}
	if display == "" {
		return rhinapiProfileStringField(m, "name")
	}
	if stars := rhinapiProfileStringField(m, "stars"); stars != "" && !strings.Contains(display, stars) {
		display += " (" + stars + " bintang)"
	}
	return display
}

func rhinapiProfileAgeText(m map[string]any) string {
	if len(m) == 0 {
		return ""
	}
	if text := rhinapiProfileStringField(m, "text"); text != "" {
		return text
	}
	years := rhinapiProfileStringField(m, "years")
	days := rhinapiProfileStringField(m, "days")
	var parts []string
	if years != "" && years != "0" {
		parts = append(parts, years+" tahun")
	}
	if days != "" && days != "0" {
		parts = append(parts, days+" hari")
	}
	return strings.Join(parts, " ")
}

func rhinapiProfileFieldRowsOrdered(m map[string]any, order []string, labels map[string]string) []string {
	if len(m) == 0 {
		return nil
	}
	var parts []string
	for _, key := range order {
		value := rhinapiProfileStringField(m, key)
		if value == "" {
			continue
		}
		label := labels[key]
		if label == "" {
			label = key
		}
		parts = append(parts, label+": "+value)
	}
	if len(parts) == 0 {
		return nil
	}
	return parts
}

func rhinapiProfileCompactRow(m map[string]any, order []string, labels map[string]string) string {
	parts := rhinapiProfileFieldRowsOrdered(m, order, labels)
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " · ")
}

// ---------- MLBB ----------

func rhinapiProfileMLBBSections(profile rhinapiResearchProfile) []rhinapiProfileSection {
	f := profile.Fields
	sections := make([]rhinapiProfileSection, 0, 5)

	// Ringkasan: operator-trimmed set. Level, following, followers, raw region,
	// credit score, likes, live popularity, watchers and hero-lain counts are
	// intentionally omitted.
	var summary []string
	rhinapiProfileAddFact(&summary, "nama", rhinapiProfileText(profile.Name))
	rhinapiProfileAddFact(&summary, "username", rhinapiProfileText(profile.Username))
	if bio := rhinapiProfileText(rhinapiResearchRealText(profile.Bio)); bio != "" {
		rhinapiProfileAddFact(&summary, "bio", bio)
	}
	region := rhinapiProfileStringField(f, "region_display")
	if region == "" {
		region = rhinapiProfileText(profile.Region)
	}
	rhinapiProfileAddFact(&summary, "wilayah", region)
	server := rhinapiProfileText(profile.Server)
	if server == "" {
		server = rhinapiProfileStringField(f, "server")
	}
	rhinapiProfileAddFact(&summary, "server", server)
	rhinapiProfileAddFact(&summary, "status akun", rhinapiProfileStringField(f, "account_status"))
	if rank := rhinapiProfileRankText(rhinapiProfileMapField(f, "rank")); rank != "" {
		rhinapiProfileAddFact(&summary, "peringkat", rank)
	}
	if rank := rhinapiProfileRankText(rhinapiProfileMapField(f, "highest_rank")); rank != "" {
		rhinapiProfileAddFact(&summary, "peringkat tertinggi", rank)
	}
	rhinapiProfileAddFact(&summary, "peringkat pvp", rhinapiProfileStringField(f, "pvp_rank"))
	rhinapiProfileAddFact(&summary, "poin peringkat", rhinapiProfileStringField(f, "rank_points"))
	rhinapiProfileAddFact(&summary, "terakhir login", rhinapiProfileStringField(f, "last_login_display"))
	if age := rhinapiProfileAgeText(rhinapiProfileMapField(f, "account_age")); age != "" {
		rhinapiProfileAddFact(&summary, "umur akun", age)
	}
	rhinapiProfileAddFact(&summary, "verifikasi", rhinapiProfileText(string(profile.Verified)))
	if len(summary) > 0 {
		sections = append(sections, rhinapiProfileSection{Title: "Ringkasan", Rows: summary})
	}

	if c := rhinapiProfileMapField(f, "collection"); len(c) > 0 {
		var rows []string
		rhinapiProfileAddField(&rows, c, "total_heroes", "hero")
		rhinapiProfileAddField(&rows, c, "total_skins", "skin")
		if collector := rhinapiProfileMapField(c, "collector"); len(collector) > 0 {
			tier := rhinapiProfileStringField(collector, "tier")
			if tier == "" {
				tier = rhinapiProfileStringField(collector, "skin_tier")
			}
			if tier == "" {
				if lvl := rhinapiProfileStringField(collector, "level"); lvl != "" {
					tier = "level " + lvl
				}
			}
			rhinapiProfileAddFact(&rows, "kolektor", tier)
		}
		if values := rhinapiProfileMapField(c, "estimated_value"); len(values) > 0 {
			var parts []string
			if rupiah := rhinapiProfileStringField(values, "rupiah"); rupiah != "" {
				parts = append(parts, "Rp "+rupiah)
			}
			if diamonds := rhinapiProfileStringField(values, "diamonds"); diamonds != "" {
				parts = append(parts, diamonds+" diamond")
			}
			rhinapiProfileAddFact(&rows, "nilai koleksi", strings.Join(parts, " · "))
		}
		if len(rows) > 0 {
			sections = append(sections, rhinapiProfileSection{Title: "Koleksi", Rows: rows})
		}
	}

	if c := rhinapiProfileMapField(f, "career"); len(c) > 0 {
		var rows []string
		var parts []string
		if v := rhinapiProfileStringField(c, "matches"); v != "" {
			parts = append(parts, v+" match")
		}
		if v := rhinapiProfileStringField(c, "wins"); v != "" {
			parts = append(parts, "menang "+v)
		}
		if v := rhinapiProfileStringField(c, "losses"); v != "" {
			parts = append(parts, "kalah "+v)
		}
		if v := rhinapiProfileStringField(c, "win_rate"); v != "" {
			parts = append(parts, "WR "+v+"%")
		}
		if v := rhinapiProfileStringField(c, "mvp"); v != "" {
			parts = append(parts, "MVP "+v)
		}
		rhinapiProfileAddFact(&rows, "karier", strings.Join(parts, " · "))
		if avg := rhinapiProfileMapField(c, "averages"); len(avg) > 0 {
			value := rhinapiProfileCompactRow(avg,
				[]string{"kda", "gold", "hero_damage", "damage_taken", "team_fight", "turret_damage", "join"},
				map[string]string{
					"kda": "KDA", "gold": "gold", "hero_damage": "damage hero",
					"damage_taken": "damage diterima", "team_fight": "team fight",
					"turret_damage": "damage turret", "join": "join",
				})
			rhinapiProfileAddFact(&rows, "rata-rata", value)
		}
		if multi := rhinapiProfileMapField(c, "multi_kill"); len(multi) > 0 {
			value := rhinapiProfileCompactRow(multi,
				[]string{"savage", "legendary", "maniac", "triple", "double"},
				map[string]string{"savage": "savage", "legendary": "legendary", "maniac": "maniac", "triple": "triple", "double": "double"})
			rhinapiProfileAddFact(&rows, "multi kill", value)
		}
		if records := rhinapiProfileMapField(c, "records"); len(records) > 0 {
			value := rhinapiProfileCompactRow(records,
				[]string{"max_kills", "max_assists", "max_kda", "win_streak"},
				map[string]string{"max_kills": "kill terbanyak", "max_assists": "assist terbanyak", "max_kda": "KDA tertinggi", "win_streak": "win streak"})
			rhinapiProfileAddFact(&rows, "rekor", value)
		}
		if len(rows) > 0 {
			sections = append(sections, rhinapiProfileSection{Title: "Statistik", Rows: rows})
		}
	}

	var activity []string
	if matches := rhinapiProfileListField(f, "recent_matches"); len(matches) > 0 {
		shown := 0
		for _, raw := range matches {
			if shown >= 5 {
				break
			}
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			var parts []string
			if mode := rhinapiProfileStringField(m, "mode"); mode != "" {
				parts = append(parts, mode)
			}
			if hero := rhinapiProfileStringField(m, "hero"); hero != "" {
				parts = append(parts, hero)
			}
			if kda := rhinapiProfileStringField(m, "kda"); kda != "" {
				parts = append(parts, "KDA "+kda)
			}
			result := rhinapiProfileStringField(m, "result")
			if result == "" {
				if win, ok := rhinapiProfileBoolField(m, "win"); ok {
					if win {
						result = "menang"
					} else {
						result = "kalah"
					}
				}
			}
			if result != "" {
				parts = append(parts, result)
			}
			if dur := rhinapiProfileStringField(m, "duration_display"); dur != "" {
				parts = append(parts, dur)
			}
			if len(parts) == 0 {
				continue
			}
			rhinapiProfileAddFact(&activity, fmt.Sprintf("pertandingan %d", shown+1), strings.Join(parts, " · "))
			shown++
		}
	}
	heroList := rhinapiProfileListField(f, "top_heroes")
	if len(heroList) == 0 {
		heroList = rhinapiProfileListField(f, "heroes")
	}
	if len(heroList) > 0 {
		shown := 0
		for _, raw := range heroList {
			if shown >= 5 {
				break
			}
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			hero := rhinapiProfileStringField(m, "hero")
			if hero == "" {
				hero = rhinapiProfileStringField(m, "name")
			}
			if hero == "" {
				continue
			}
			parts := []string{hero}
			if role := rhinapiProfileStringField(m, "role"); role != "" {
				parts = append(parts, role)
			}
			if v := rhinapiProfileStringField(m, "matches"); v != "" {
				parts = append(parts, v+" main")
			}
			if v := rhinapiProfileStringField(m, "win_rate"); v != "" {
				parts = append(parts, "WR "+v+"%")
			}
			rhinapiProfileAddFact(&activity, fmt.Sprintf("hero teratas %d", shown+1), strings.Join(parts, " · "))
			shown++
		}
	}
	if emblems := rhinapiProfileListField(f, "role_emblems"); len(emblems) > 0 {
		shown := 0
		for _, raw := range emblems {
			if shown >= 6 {
				break
			}
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			name := rhinapiProfileStringField(m, "name")
			if name == "" {
				continue
			}
			var parts []string
			if v := rhinapiProfileStringField(m, "share_pct"); v != "" {
				parts = append(parts, v+"%")
			}
			if v := rhinapiProfileStringField(m, "matches"); v != "" {
				parts = append(parts, v+" main")
			}
			if v := rhinapiProfileStringField(m, "win_rate"); v != "" {
				parts = append(parts, "WR "+v+"%")
			}
			rhinapiProfileAddFact(&activity, "role "+rhinapiResearchDisplay(name, 40), strings.Join(parts, " · "))
			shown++
		}
	}
	if len(activity) > 0 {
		sections = append(sections, rhinapiProfileSection{Title: "Aktivitas", Rows: activity})
	}

	// Mode section: only Classic, Ranked, and Brawl.
	if modes := rhinapiProfileListField(f, "modes"); len(modes) > 0 {
		allowed := []string{"Classic", "Ranked", "Brawl"}
		byMode := make(map[string]map[string]any, len(allowed))
		for _, raw := range modes {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			key := strings.ToLower(rhinapiProfileStringField(m, "mode"))
			if key == "" {
				key = strings.ToLower(rhinapiProfileStringField(m, "key"))
			}
			for _, want := range allowed {
				if key == strings.ToLower(want) {
					byMode[key] = m
				}
			}
		}
		var rows []string
		for _, want := range allowed {
			m := byMode[strings.ToLower(want)]
			if len(m) == 0 {
				continue
			}
			var parts []string
			if v := rhinapiProfileStringField(m, "matches"); v != "" {
				parts = append(parts, v+" main")
			}
			if v := rhinapiProfileStringField(m, "win_rate"); v != "" {
				parts = append(parts, "WR "+v+"%")
			}
			if v := rhinapiProfileStringField(m, "mvp"); v != "" {
				parts = append(parts, "MVP "+v)
			}
			rhinapiProfileAddFact(&rows, "mode "+want, strings.Join(parts, " · "))
		}
		if len(rows) > 0 {
			sections = append(sections, rhinapiProfileSection{Title: "Mode", Rows: rows})
		}
	}
	return sections
}

// ---------- Instagram ----------

func rhinapiProfileInstagramSections(profile rhinapiResearchProfile) []rhinapiProfileSection {
	f := profile.Fields
	sections := make([]rhinapiProfileSection, 0, 3)
	var summary []string
	rhinapiProfileAddFact(&summary, "nama", rhinapiProfileText(profile.Name))
	rhinapiProfileAddFact(&summary, "username", rhinapiProfileText(profile.Username))
	if bio := rhinapiProfileText(rhinapiResearchRealText(profile.Bio)); bio != "" {
		rhinapiProfileAddFact(&summary, "bio", bio)
	}
	rhinapiProfileAddField(&summary, f, "category", "kategori")
	rhinapiProfileAddFact(&summary, "pengikut", rhinapiProfileText(string(profile.Followers)))
	if len(summary) == 0 || !strings.Contains(strings.Join(summary, "\n"), "pengikut") {
		if v := rhinapiProfileStringField(f, "followers_formatted"); v != "" {
			rhinapiProfileAddFact(&summary, "pengikut", v)
		}
	}
	rhinapiProfileAddFact(&summary, "mengikuti", rhinapiProfileText(string(profile.Following)))
	if !strings.Contains(strings.Join(summary, "\n"), "mengikuti") {
		if v := rhinapiProfileStringField(f, "following_formatted"); v != "" {
			rhinapiProfileAddFact(&summary, "mengikuti", v)
		}
	}
	posts := rhinapiProfileStringField(f, "posts")
	if posts == "" {
		if stats := rhinapiProfileMapField(f, "statistics"); len(stats) > 0 {
			posts = rhinapiProfileStringField(stats, "posts")
		}
	}
	rhinapiProfileAddFact(&summary, "postingan", posts)
	rhinapiProfileAddFact(&summary, "verifikasi", rhinapiProfileText(string(profile.Verified)))
	if len(summary) > 0 {
		sections = append(sections, rhinapiProfileSection{Title: "Ringkasan", Rows: summary})
	}

	if analytics := rhinapiProfileMapField(f, "analytics"); len(analytics) > 0 {
		var rows []string
		rhinapiProfileAddField(&rows, analytics, "avg_likes", "rata-rata suka")
		rhinapiProfileAddField(&rows, analytics, "avg_comments", "rata-rata komentar")
		engagement := rhinapiProfileStringField(analytics, "engagement_rate")
		if engagement == "" {
			if nested := rhinapiProfileMapField(analytics, "engagement_rate"); len(nested) > 0 {
				engagement = rhinapiProfileStringField(nested, "rate")
			}
		}
		rhinapiProfileAddFact(&rows, "tingkat interaksi", engagement)
		if len(rows) > 0 {
			sections = append(sections, rhinapiProfileSection{Title: "Statistik", Rows: rows})
		}
	}

	var account []string
	if private, ok := rhinapiProfileBoolField(f, "is_private"); ok && private {
		rhinapiProfileAddFact(&account, "akun privat", "ya")
	}
	if business, ok := rhinapiProfileBoolField(f, "is_business"); ok && business {
		rhinapiProfileAddFact(&account, "akun bisnis", "ya")
	}
	accountLink := rhinapiProfilePublicLink(f, "external_url")
	if len(account) > 0 || accountLink != "" {
		section := rhinapiProfileSection{Title: "Akun", Rows: account}
		if accountLink != "" {
			section.CTAURL = accountLink
			section.CTALabel = "Buka Tautan"
		}
		sections = append(sections, section)
	}
	return sections
}

// ---------- TikTok ----------

func rhinapiProfileTikTokSections(profile rhinapiResearchProfile) []rhinapiProfileSection {
	f := profile.Fields
	stats := rhinapiProfileMapField(f, "stats")
	user := rhinapiProfileMapField(f, "user")
	commerce := rhinapiProfileMapField(f, "commerce")
	if len(commerce) == 0 && len(user) > 0 {
		commerce = rhinapiProfileMapField(user, "commerce")
	}
	sections := make([]rhinapiProfileSection, 0, 4)

	name := rhinapiProfileText(profile.Name)
	if name == "" {
		name = rhinapiProfileStringField(f, "display_name")
	}
	if name == "" {
		name = rhinapiProfileStringField(user, "display_name")
	}
	username := rhinapiProfileText(profile.Username)
	if username == "" {
		username = rhinapiProfileStringField(f, "handle")
	}
	if username == "" {
		username = rhinapiProfileStringField(user, "handle")
	}
	bio := rhinapiProfileText(rhinapiResearchRealText(profile.Bio))
	if bio == "" {
		bio = rhinapiProfileStringField(user, "signature")
	}

	var summary []string
	rhinapiProfileAddFact(&summary, "nama", name)
	rhinapiProfileAddFact(&summary, "username", username)
	if bio != "" {
		rhinapiProfileAddFact(&summary, "bio", bio)
	}
	verified := rhinapiProfileText(string(profile.Verified))
	if verified == "" {
		if ok, set := rhinapiProfileBoolField(user, "verified"); set && ok {
			verified = "ya"
		}
	}
	switch verified {
	case "true":
		verified = "ya"
	case "false":
		verified = ""
	}
	rhinapiProfileAddFact(&summary, "terverifikasi", verified)
	followers := rhinapiProfileText(string(profile.Followers))
	if followers == "" {
		followers = rhinapiProfileStringField(stats, "followers")
	}
	rhinapiProfileAddFact(&summary, "pengikut", followers)
	following := rhinapiProfileText(string(profile.Following))
	if following == "" {
		following = rhinapiProfileStringField(stats, "following")
	}
	rhinapiProfileAddFact(&summary, "mengikuti", following)
	likes := rhinapiProfileStringField(f, "likes")
	if likes == "" {
		likes = rhinapiProfileStringField(stats, "likes")
	}
	rhinapiProfileAddFact(&summary, "suka", likes)
	posts := rhinapiProfileStringField(f, "posts")
	if posts == "" {
		posts = rhinapiProfileStringField(stats, "videos")
	}
	rhinapiProfileAddFact(&summary, "postingan", posts)
	friends := rhinapiProfileStringField(f, "friends")
	if friends == "" {
		friends = rhinapiProfileStringField(stats, "friends")
	}
	rhinapiProfileAddFact(&summary, "teman", friends)
	created := rhinapiProfileStringField(f, "created")
	if created == "" {
		created = rhinapiProfileStringField(user, "created")
	}
	rhinapiProfileAddFact(&summary, "dibuat", created)
	if len(summary) > 0 {
		sections = append(sections, rhinapiProfileSection{Title: "Ringkasan", Rows: summary})
	}

	if analytics := rhinapiProfileMapField(f, "analytics"); len(analytics) > 0 {
		var rows []string
		if score := rhinapiProfileStringField(analytics, "activity_score"); score != "" {
			rhinapiProfileAddFact(&rows, "skor aktivitas", score)
		}
		engagement := rhinapiProfileStringField(analytics, "engagement_rate")
		if engagement == "" {
			if nested := rhinapiProfileMapField(analytics, "engagement_rate"); len(nested) > 0 {
				engagement = rhinapiProfileStringField(nested, "rate")
			}
		}
		rhinapiProfileAddFact(&rows, "tingkat interaksi", engagement)
		if len(rows) > 0 {
			sections = append(sections, rhinapiProfileSection{Title: "Statistik", Rows: rows})
		}
	}

	if videos := rhinapiProfileListField(f, "recent_videos"); len(videos) > 0 {
		var rows []string
		var mediaLink string
		shown := 0
		for _, raw := range videos {
			if shown >= 3 {
				break
			}
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			caption := rhinapiResearchDisplay(rhinapiProfileStringField(m, "caption"), 120)
			if caption == "" {
				continue
			}
			if mediaLink == "" {
				mediaLink = rhinapiProfilePublicLink(m, "url")
			}
			value := caption
			if views := rhinapiProfileStringField(m, "views"); views != "" {
				value += " · " + views + " tayangan"
			}
			rhinapiProfileAddFact(&rows, fmt.Sprintf("video %d", shown+1), value)
			shown++
		}
		if len(rows) > 0 {
			section := rhinapiProfileSection{Title: "Media", Rows: rows}
			if mediaLink != "" {
				section.CTAURL = mediaLink
				section.CTALabel = "Buka Video"
			}
			sections = append(sections, section)
		}
	}

	var account []string
	if category := rhinapiProfileStringField(commerce, "category"); category != "" && !strings.EqualFold(category, "others") && !strings.EqualFold(category, "other") {
		rhinapiProfileAddFact(&account, "kategori", category)
	}
	if private, ok := rhinapiProfileBoolField(f, "is_private"); ok && private {
		rhinapiProfileAddFact(&account, "akun privat", "ya")
	}
	if len(account) > 0 {
		sections = append(sections, rhinapiProfileSection{Title: "Akun", Rows: account})
	}
	return sections
}

// ---------- GitHub ----------

func rhinapiProfileGitHubSections(profile rhinapiResearchProfile) []rhinapiProfileSection {
	f := profile.Fields
	stats := rhinapiProfileMapField(f, "stats")
	sections := make([]rhinapiProfileSection, 0, 3)
	var summary []string
	rhinapiProfileAddFact(&summary, "nama", rhinapiProfileText(profile.Name))
	rhinapiProfileAddFact(&summary, "username", rhinapiProfileText(profile.Username))
	if bio := rhinapiProfileText(rhinapiResearchRealText(profile.Bio)); bio != "" {
		rhinapiProfileAddFact(&summary, "bio", bio)
	}
	rhinapiProfileAddFact(&summary, "pengikut", rhinapiProfileText(string(profile.Followers)))
	rhinapiProfileAddFact(&summary, "mengikuti", rhinapiProfileText(string(profile.Following)))
	repos := rhinapiProfileStringField(f, "public_repos")
	if repos == "" {
		repos = rhinapiProfileStringField(stats, "public_repos")
	}
	rhinapiProfileAddFact(&summary, "repo publik", repos)
	gists := rhinapiProfileStringField(f, "public_gists")
	if gists == "" {
		gists = rhinapiProfileStringField(stats, "public_gists")
	}
	rhinapiProfileAddFact(&summary, "gist publik", gists)
	rhinapiProfileAddField(&summary, f, "company", "perusahaan")
	rhinapiProfileAddField(&summary, f, "location", "lokasi")
	var summaryLink, summaryCTALabel string
	if site := rhinapiProfilePublicLink(f, "blog", "website"); site != "" {
		summaryLink = site
		summaryCTALabel = "Buka Situs"
	}
	rhinapiProfileAddField(&summary, f, "created_at", "dibuat")
	rhinapiProfileAddField(&summary, f, "updated_at", "diperbarui")
	rhinapiProfileAddFact(&summary, "verifikasi", rhinapiProfileText(string(profile.Verified)))
	if len(summary) > 0 || summaryLink != "" {
		sections = append(sections, rhinapiProfileSection{
			Title: "Ringkasan", Rows: summary, CTAURL: summaryLink, CTALabel: summaryCTALabel,
		})
	}

	if repos := rhinapiProfileListField(f, "repositories"); len(repos) > 0 {
		var rows []string
		shown := 0
		for _, raw := range repos {
			if shown >= 5 {
				break
			}
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			name := rhinapiProfileStringField(m, "full_name")
			if name == "" {
				name = rhinapiProfileStringField(m, "name")
			}
			if name == "" {
				continue
			}
			parts := []string{name}
			if lang := rhinapiProfileStringField(m, "language"); lang != "" {
				parts = append(parts, lang)
			}
			if stars := rhinapiProfileStringField(m, "stars"); stars != "" {
				parts = append(parts, "★ "+stars)
			}
			if forks := rhinapiProfileStringField(m, "forks"); forks != "" {
				parts = append(parts, "fork "+forks)
			}
			if desc := rhinapiResearchDisplay(rhinapiProfileStringField(m, "description"), 120); desc != "" {
				parts = append(parts, desc)
			}
			rhinapiProfileAddFact(&rows, fmt.Sprintf("repo %d", shown+1), strings.Join(parts, " · "))
			shown++
		}
		if len(rows) > 0 {
			sections = append(sections, rhinapiProfileSection{Title: "Aktivitas", Rows: rows})
		}
	}

	return sections
}

// ---------- Other platforms ----------

func rhinapiProfileSocialSummary(profile rhinapiResearchProfile, nameFallback, usernameFallback string) []string {
	var rows []string
	name := rhinapiProfileText(profile.Name)
	if name == "" {
		name = rhinapiProfileText(nameFallback)
	}
	username := rhinapiProfileText(profile.Username)
	if username == "" {
		username = rhinapiProfileText(usernameFallback)
	}
	rhinapiProfileAddFact(&rows, "nama", name)
	rhinapiProfileAddFact(&rows, "username", username)
	if bio := rhinapiProfileText(rhinapiResearchRealText(profile.Bio)); bio != "" {
		rhinapiProfileAddFact(&rows, "bio", bio)
	}
	verification := rhinapiProfileText(string(profile.Verified))
	switch verification {
	case "true":
		verification = "ya"
	case "false":
		verification = ""
	}
	rhinapiProfileAddFact(&rows, "verifikasi", verification)
	return rows
}

func rhinapiProfileGenericSections(target rhinapiStalkTarget, profile rhinapiResearchProfile) []rhinapiProfileSection {
	f := profile.Fields
	sections := make([]rhinapiProfileSection, 0, 4)
	var summary []string
	var statsRows []string
	var activityRows []string
	var accountRows []string
	var summaryLink, summaryCTALabel string

	switch target.platform {
	case "youtube":
		summary = rhinapiProfileSocialSummary(profile, "", "")
		rhinapiProfileAddFact(&summary, "pengikut", rhinapiProfileText(string(profile.Followers)))
		rhinapiProfileAddFact(&summary, "subscriber", rhinapiProfileStringField(f, "subscribers"))
		if raw := rhinapiProfileStringField(f, "videos_raw"); raw != "" && raw != "-1" {
			rhinapiProfileAddFact(&summary, "video", raw)
		}
	case "twitter":
		summary = rhinapiProfileSocialSummary(profile, "", "")
		rhinapiProfileAddFact(&summary, "pengikut", rhinapiProfileText(string(profile.Followers)))
		rhinapiProfileAddFact(&summary, "mengikuti", rhinapiProfileText(string(profile.Following)))
		rhinapiProfileAddFact(&summary, "postingan", rhinapiProfileStringField(f, "posts"))
		rhinapiProfileAddFact(&summary, "suka", rhinapiProfileStringField(f, "likes"))
		rhinapiProfileAddField(&summary, f, "location", "lokasi")
		rhinapiProfileAddField(&summary, f, "created_at", "dibuat")
	case "threads":
		summary = rhinapiProfileSocialSummary(profile, "", "")
		rhinapiProfileAddFact(&summary, "pengikut", rhinapiProfileText(string(profile.Followers)))
		rhinapiProfileAddFact(&summary, "mengikuti", rhinapiProfileText(string(profile.Following)))
		rhinapiProfileAddFact(&summary, "postingan", rhinapiProfileStringField(f, "posts"))
	case "pinterest":
		summary = rhinapiProfileSocialSummary(profile, "", "")
		rhinapiProfileAddFact(&summary, "pengikut", rhinapiProfileText(string(profile.Followers)))
		rhinapiProfileAddFact(&summary, "mengikuti", rhinapiProfileText(string(profile.Following)))
		rhinapiProfileAddFact(&summary, "postingan", rhinapiProfileStringField(f, "posts"))
		rhinapiProfileAddFact(&summary, "board", rhinapiProfileStringField(f, "boards"))
		rhinapiProfileAddField(&summary, f, "created_at", "dibuat")
		if link := rhinapiProfilePublicLink(f, "external_url"); link != "" {
			summaryLink = link
			summaryCTALabel = "Buka Situs"
		}
		if boards := rhinapiProfileListField(f, "sample_boards"); len(boards) > 0 {
			var names []string
			for _, raw := range boards {
				if s := rhinapiProfileScalarText(raw); s != "" {
					names = append(names, s)
				} else if m, ok := raw.(map[string]any); ok {
					if s := rhinapiProfileStringField(m, "name"); s != "" {
						names = append(names, s)
					}
				}
				if len(names) >= 4 {
					break
				}
			}
			if len(names) > 0 {
				rhinapiProfileAddFact(&activityRows, "contoh board", strings.Join(names, " · "))
			}
		}
	case "discord":
		handle := rhinapiProfileStringField(f, "handle")
		summary = rhinapiProfileSocialSummary(profile, "", handle)
		if handle != "" {
			rhinapiProfileAddFact(&summary, "handle", handle)
		}
		rhinapiProfileAddField(&summary, f, "created_at", "dibuat")
	case "roblox":
		summary = rhinapiProfileSocialSummary(profile, "", "")
		rhinapiProfileAddFact(&summary, "pengikut", rhinapiProfileText(string(profile.Followers)))
		rhinapiProfileAddFact(&summary, "teman", rhinapiProfileStringField(f, "friends"))
		if presence := rhinapiProfileMapField(f, "presence"); len(presence) > 0 {
			rhinapiProfileAddField(&summary, presence, "status", "status")
		}
		if groups := rhinapiProfileListField(f, "groups"); len(groups) > 0 {
			rhinapiProfileAddFact(&summary, "grup", strconv.Itoa(len(groups)))
			var names []string
			for _, raw := range groups {
				if s := rhinapiProfileScalarText(raw); s != "" {
					names = append(names, s)
				}
			}
			if len(names) > 0 {
				rhinapiProfileAddFact(&accountRows, "contoh grup", strings.Join(names[:min(4, len(names))], " · "))
			}
		}
		age := rhinapiProfileStringField(f, "account_age_years")
		days := rhinapiProfileStringField(f, "account_age_days")
		if age != "" || days != "" {
			var parts []string
			if age != "" && age != "0" {
				parts = append(parts, age+" tahun")
			}
			if days != "" && days != "0" {
				parts = append(parts, days+" hari")
			}
			rhinapiProfileAddFact(&summary, "umur akun", strings.Join(parts, " "))
		}
	case "spotify":
		summary = rhinapiProfileSocialSummary(profile, "", "")
		rhinapiProfileAddFact(&summary, "pengikut", rhinapiProfileText(string(profile.Followers)))
		rhinapiProfileAddFact(&summary, "mengikuti", rhinapiProfileText(string(profile.Following)))
		for _, key := range []string{"followers", "listeners", "playlists", "public_playlists"} {
			if v := rhinapiProfileStringField(f, key); v != "" {
				rhinapiProfileAddFact(&statsRows, rhinapiProfileGenericLabel(key), v)
			}
		}
	default:
		summary = rhinapiProfileSocialSummary(profile, "", "")
		rhinapiProfileAddFact(&summary, "wilayah", rhinapiProfileStringField(f, "region_display"))
		if !strings.Contains(strings.Join(summary, "\n"), "wilayah") {
			if v := rhinapiProfileText(profile.Region); v != "" && target.argKind >= rhinapiStalkArgsGameZoneOptional {
				rhinapiProfileAddFact(&summary, "wilayah", v)
			}
		}
		if server := rhinapiProfileText(profile.Server); server != "" {
			rhinapiProfileAddFact(&summary, "server", server)
		} else if v := rhinapiProfileStringField(f, "server"); v != "" {
			rhinapiProfileAddFact(&summary, "server", v)
		}
		if v := rhinapiProfileText(string(profile.Level)); v != "" {
			rhinapiProfileAddFact(&summary, "level", v)
		}
		rhinapiProfileAddFact(&summary, "pengikut", rhinapiProfileText(string(profile.Followers)))
		rhinapiProfileAddFact(&summary, "mengikuti", rhinapiProfileText(string(profile.Following)))
	}

	// Common social counts when the platform did not handle them above.
	if target.platform == "youtube" || target.platform == "twitter" || target.platform == "threads" ||
		target.platform == "pinterest" || target.platform == "discord" || target.platform == "roblox" ||
		target.platform == "spotify" {
		if !strings.Contains(strings.Join(summary, "\n"), "pengikut") {
			rhinapiProfileAddFact(&summary, "pengikut", rhinapiProfileText(string(profile.Followers)))
		}
		if !strings.Contains(strings.Join(summary, "\n"), "mengikuti") {
			rhinapiProfileAddFact(&summary, "mengikuti", rhinapiProfileText(string(profile.Following)))
		}
	}
	if len(summary) > 0 || summaryLink != "" {
		sections = append(sections, rhinapiProfileSection{
			Title: "Ringkasan", Rows: summary, CTAURL: summaryLink, CTALabel: summaryCTALabel,
		})
	}
	if len(statsRows) > 0 {
		sections = append(sections, rhinapiProfileSection{Title: "Statistik", Rows: statsRows})
	}
	if len(activityRows) > 0 {
		sections = append(sections, rhinapiProfileSection{Title: "Aktivitas", Rows: activityRows})
	}
	if len(accountRows) > 0 {
		sections = append(sections, rhinapiProfileSection{Title: "Akun", Rows: accountRows})
	}
	return sections
}

func rhinapiProfileGenericLabel(key string) string {
	switch key {
	case "followers":
		return "pengikut"
	case "listeners":
		return "pendengar"
	case "playlists", "public_playlists":
		return "playlist"
	default:
		return key
	}
}

// ---------- Rendering, pagination and media ----------

func rhinapiProfileText(value string) string {
	return rhinapiResearchDisplay(value, rhinapiResearchMaxFieldRunes)
}

func rhinapiProfilePhotoCandidates(profile rhinapiResearchProfile) []string {
	raw := []string{profile.AvatarURL}
	if profile.Fields != nil {
		for _, key := range []string{"profile_picture_url", "avatar_url"} {
			if s, ok := profile.Fields[key].(string); ok {
				raw = append(raw, s)
			}
		}
		for _, nested := range []string{"user", "profile"} {
			if m := rhinapiProfileMapField(profile.Fields, nested); m != nil {
				for _, key := range []string{"avatar_url", "avatar", "profile_picture_url"} {
					if s, ok := m[key].(string); ok {
						raw = append(raw, s)
					}
				}
			}
		}
	}
	var out []string
	seen := make(map[string]bool)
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
		out = append(out, safe)
	}
	return out
}

func rhinapiProfileHeading(target rhinapiStalkTarget) string {
	heading := "STALK " + strings.ToUpper(target.platform)
	if strings.TrimSpace(target.platform) == "" {
		heading = "STALK"
	}
	return heading
}

func rhinapiProfileHasData(profile rhinapiResearchProfile) bool {
	return profile.Platform != "" || profile.Username != "" || profile.Name != "" ||
		profile.AvatarURL != "" || profile.Bio != "" || profile.Followers != "" ||
		profile.Following != "" || profile.Level != "" || profile.Region != "" ||
		profile.Server != "" || profile.Verified != "" || len(profile.Fields) > 0
}

func rhinapiProfileValidate(profile rhinapiResearchProfile) error {
	if _, err := rhinapiResearchPublicURL(profile.AvatarURL); err != nil {
		return err
	}
	if !rhinapiProfileHasData(profile) {
		return errResearchEmpty
	}
	return nil
}

func rhinapiProfileNonEmptySections(target rhinapiStalkTarget, profile rhinapiResearchProfile) []rhinapiProfileSection {
	raw := rhinapiProfileSections(target, profile)
	out := make([]rhinapiProfileSection, 0, len(raw))
	for _, section := range raw {
		if len(section.Rows) > 0 || section.CTAURL != "" {
			out = append(out, section)
		}
	}
	return out
}

func rhinapiProfileFallbackRows(section rhinapiProfileSection) []string {
	rows := append([]string(nil), section.Rows...)
	if section.CTAURL != "" {
		rows = append(rows, uiFact("Tautan", section.CTAURL))
	}
	return rows
}

func rhinapiProfileCompleteText(heading string, sections []rhinapiProfileSection) string {
	blocks := make([]string, 0, len(sections))
	for _, section := range sections {
		blocks = append(blocks, uiCard(heading+" · "+section.Title, rhinapiProfileFallbackRows(section)...))
	}
	return strings.Join(blocks, "\n\n")
}

func rhinapiProfilePages(target rhinapiStalkTarget, profile rhinapiResearchProfile) ([]RhinAPIPage, error) {
	if err := rhinapiProfileValidate(profile); err != nil {
		return nil, err
	}
	sections := rhinapiProfileNonEmptySections(target, profile)
	if len(sections) == 0 {
		return nil, errResearchEmpty
	}
	return rhinapiProfileBuildPages(rhinapiProfileHeading(target), sections)
}

func rhinapiProfileListPages(heading string, sections []rhinapiProfileSection) ([]RhinAPIPage, error) {
	if len(sections) == 0 {
		return nil, errResearchEmpty
	}
	choices := make([]RhinAPIChoice, 0, len(sections))
	for _, section := range sections {
		detail := &RhinAPIDetail{Body: uiCard(strings.TrimSpace(section.Title), section.Rows...)}
		if section.CTAURL != "" {
			detail.CTAs = []interactive.CTA{{Text: section.CTALabel, URL: section.CTAURL}}
		}
		choices = append(choices, RhinAPIChoice{Title: strings.TrimSpace(section.Title), Detail: detail})
	}
	firstRows := sections[0].Rows
	return []RhinAPIPage{{
		Title:   heading,
		Body:    uiCard(heading, firstRows...),
		Choices: choices,
	}}, nil
}

func rhinapiProfileBuildPages(heading string, sections []rhinapiProfileSection) ([]RhinAPIPage, error) {
	limit := rhinapiProfileMaxBody - 60
	type builtPage struct {
		section int
		body    string
	}
	var built []builtPage
	firstPage := make([]int, len(sections))
	for si, section := range sections {
		firstPage[si] = len(built) + 1
		cardHeading := heading + " · " + section.Title
		var current []string
		flush := func() error {
			if len(current) == 0 {
				return nil
			}
			page, err := rhinapiResearchPage(cardHeading, current, nil)
			if err != nil {
				return err
			}
			built = append(built, builtPage{section: si, body: page.Body})
			current = nil
			return nil
		}
		for _, row := range rhinapiProfileFallbackRows(section) {
			if strings.TrimSpace(row) == "" {
				continue
			}
			trial := append(append([]string(nil), current...), row)
			if len(current) > 0 && utf8.RuneCountInString(uiCard(cardHeading, trial...)) > limit {
				if err := flush(); err != nil {
					return nil, err
				}
				trial = []string{row}
			}
			if utf8.RuneCountInString(uiCard(cardHeading, trial...)) > limit {
				for _, chunk := range rhinapiProfileSplitRow(row, limit-80) {
					page, err := rhinapiResearchPage(cardHeading, []string{chunk}, nil)
					if err != nil {
						return nil, err
					}
					built = append(built, builtPage{section: si, body: page.Body})
				}
				current = nil
				continue
			}
			current = trial
		}
		if err := flush(); err != nil {
			return nil, err
		}
	}
	if len(built) == 0 {
		return nil, errResearchEmpty
	}
	const maxContentChoices = rhinapiPickMaxChoices - 2 // list row limit minus navigation headroom
	pages := make([]RhinAPIPage, 0, len(built))
	for _, bp := range built {
		var choices []RhinAPIChoice
		for si, section := range sections {
			if si == bp.section {
				continue
			}
			choices = append(choices, RhinAPIChoice{Title: section.Title, Jump: firstPage[si]})
			if len(choices) >= maxContentChoices {
				break
			}
		}
		pages = append(pages, RhinAPIPage{Body: bp.body, Choices: choices})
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
