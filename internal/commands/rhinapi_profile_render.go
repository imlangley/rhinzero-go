// rhinapi_profile_render.go turns the canonical profile.public payload into
// tailored, bounded sections per platform. Section source links become CTA
// buttons; raw media URLs are never printed in card bodies.
package commands

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type rhinapiProfileSection struct {
	Title    string
	Rows     []string
	CTAURL   string
	CTALabel string
}

func rhinapiProfileSections(target rhinapiStalkTarget, profile rhinapiResearchProfile) []rhinapiProfileSection {
	var sections []rhinapiProfileSection
	switch target.platform {
	case "mlbb":
		sections = rhinapiProfileMLBBSections(profile)
	case "instagram":
		sections = rhinapiProfileInstagramSections(profile)
	case "tiktok":
		sections = rhinapiProfileTikTokVideoSections(profile, rhinapiProfileTikTokSections(profile))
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
			return "Ya"
		}
		return "Tidak"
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
	key := rhinapiProfileLabelKey(label)
	for i, row := range *rows {
		if rhinapiProfileLabelKey(rhinapiProfileFactLabel(row)) == key {
			(*rows)[i] = uiFact(label, value)
			return
		}
	}
	*rows = append(*rows, uiFact(label, value))
}

func rhinapiProfileFactLabel(row string) string {
	row = strings.TrimSpace(strings.TrimPrefix(row, "- "))
	if strings.HasPrefix(row, "*") {
		if end := strings.Index(row[1:], "*"); end >= 0 {
			return row[1 : end+1]
		}
	}
	if i := strings.Index(row, ":"); i >= 0 {
		return row[:i]
	}
	return ""
}

func rhinapiProfileLabelKey(label string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.Trim(label, "*_ `")), " "))
}

// uiPercent formats a provider percentage. Providers already send percent
// units, so a value below one is a small percentage, never a fraction.
func uiPercent(raw string) string {
	raw = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), "%"))
	if raw == "" {
		return ""
	}
	return uiMetric(raw + "%")
}

func profileVerification(value string) string {
	switch strings.ToLower(value) {
	case "true", "yes", "ya", "1":
		return "Ya"
	case "false", "no", "tidak", "0":
		return "" // an unverified account is the normal case, not a fact
	}
	return value
}

func rhinapiProfileHasLabel(rows []string, label string) bool {
	want := rhinapiProfileLabelKey(label)
	for _, row := range rows {
		if rhinapiProfileLabelKey(rhinapiProfileFactLabel(row)) == want {
			return true
		}
	}
	return false
}

func rhinapiProfileAddField(rows *[]string, fields map[string]any, key, label string) {
	rhinapiProfileAddFact(rows, label, uiMetadata(key, rhinapiProfileStringField(fields, key)))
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

// rhinapiRankStars matches a provider's inline star count, whose star glyph
// arrives as "★", "?" or nothing depending on the source encoding.
var rhinapiRankStars = regexp.MustCompile(`\s*\([^0-9()]*(\d+)\)\s*$`)

func rhinapiProfileRankText(m map[string]any) string {
	if len(m) == 0 {
		return ""
	}
	display := rhinapiProfileStringField(m, "display")
	stars := rhinapiProfileStringField(m, "stars")
	if found := rhinapiRankStars.FindStringSubmatch(display); found != nil {
		display = strings.TrimSpace(strings.TrimSuffix(display, found[0]))
		if stars == "" {
			stars = found[1]
		}
	}
	if display == "" {
		display = strings.TrimSpace(rhinapiProfileStringField(m, "name") + " " + rhinapiProfileStringField(m, "division"))
	}
	if display != "" && stars != "" {
		display += " (" + uiMetric(stars) + " bintang)"
	}
	return display
}

func rhinapiProfileAgeText(m map[string]any) string {
	if text := rhinapiProfileStringField(m, "text"); text != "" {
		return strings.ToLower(text)
	}
	var parts []string
	for _, unit := range [...][2]string{{"years", "tahun"}, {"days", "hari"}} {
		if n := rhinapiProfileStringField(m, unit[0]); n != "" && n != "0" {
			parts = append(parts, n+" "+unit[1])
		}
	}
	return strings.Join(parts, " ")
}

// rhinapiProfileLocalTime formats a WIB "02/01/2006, 15.04.05" display value.
func rhinapiProfileLocalTime(raw string) string {
	t, err := time.Parse("02/01/2006, 15.04.05", raw)
	if err != nil {
		return uiDate(raw)
	}
	return uiDate(t.Format("2006-01-02 15:04")) + " WIB"
}

func rhinapiProfileDuration(raw string) string {
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return raw
	}
	seconds := int(d.Seconds())
	if seconds < 60 {
		return fmt.Sprintf("%d detik", seconds)
	}
	if seconds%60 == 0 {
		return fmt.Sprintf("%d menit", seconds/60)
	}
	return fmt.Sprintf("%d menit %d detik", seconds/60, seconds%60)
}

func rhinapiProfileMatchResult(m map[string]any) string {
	switch result := rhinapiProfileStringField(m, "result"); strings.ToLower(result) {
	case "win", "victory", "menang":
		return "Menang"
	case "lose", "loss", "defeat", "kalah":
		return "Kalah"
	case "":
		if win, ok := rhinapiProfileBoolField(m, "win"); ok && win {
			return "Menang"
		} else if ok {
			return "Kalah"
		}
		return ""
	default:
		return result
	}
}

// rhinapiProfilePlayStats is the shared "N pertandingan · rasio menang · MVP"
// line used by heroes, roles and modes.
func rhinapiProfilePlayStats(m map[string]any) []string {
	var parts []string
	if v := rhinapiProfileStringField(m, "matches"); v != "" {
		parts = append(parts, uiMetric(v)+" pertandingan")
	}
	if v := rhinapiProfileStringField(m, "win_rate"); v != "" {
		parts = append(parts, "rasio menang "+uiPercent(v))
	}
	if v := rhinapiProfileStringField(m, "mvp"); v != "" && v != "0" {
		parts = append(parts, uiMetric(v)+" MVP")
	}
	return parts
}

// rhinapiProfileAddCounts adds one labelled number per known key.
func rhinapiProfileAddCounts(rows *[]string, m map[string]any, fields [][2]string) {
	for _, field := range fields {
		rhinapiProfileAddFact(rows, field[1], uiMetric(rhinapiProfileStringField(m, field[0])))
	}
}

// ---------- MLBB ----------

// Lists come ranked from the service, so a card shows the leading entries.
const rhinapiProfileListTop = 5

func rhinapiProfileMLBBSections(profile rhinapiResearchProfile) []rhinapiProfileSection {
	f := profile.Fields
	sections := make([]rhinapiProfileSection, 0, 10)
	add := func(title string, rows []string) {
		if len(rows) > 0 {
			sections = append(sections, rhinapiProfileSection{Title: title, Rows: rows})
		}
	}

	// Show one complete region value and omit unrelated counters.
	var summary []string
	rhinapiProfileAddFact(&summary, "nama", rhinapiProfileText(profile.Name))
	rhinapiProfileAddFact(&summary, "ID akun", rhinapiProfileText(profile.Username))
	rhinapiProfileAddFact(&summary, "bio", rhinapiProfileText(rhinapiResearchRealText(profile.Bio)))
	region := rhinapiProfileStringField(f, "region_display")
	for _, part := range []string{rhinapiProfileStringField(f, "region"), rhinapiProfileText(profile.Region)} {
		if part == "" || strings.Contains(strings.ToLower(region), strings.ToLower(part)) {
			continue
		}
		if region == "" || strings.Contains(strings.ToLower(part), strings.ToLower(region)) {
			region = part
		} else {
			region += " · " + part
		}
	}
	server := rhinapiProfileText(profile.Server)
	if server == "" {
		server = rhinapiProfileStringField(f, "server")
	}
	rhinapiProfileAddFact(&summary, "server", server)
	rhinapiProfileAddFact(&summary, "wilayah", region)
	status := rhinapiProfileStringField(f, "account_status")
	if strings.EqualFold(status, "verified") {
		status = "Terverifikasi"
	}
	if status == "" && profileVerification(string(profile.Verified)) == "Ya" {
		status = "Terverifikasi"
	}
	rhinapiProfileAddFact(&summary, "status akun", status)
	rhinapiProfileAddFact(&summary, "umur akun", rhinapiProfileAgeText(rhinapiProfileMapField(f, "account_age")))
	rhinapiProfileAddFact(&summary, "terakhir login", rhinapiProfileLocalTime(rhinapiProfileStringField(f, "last_login_display")))
	add("Ringkasan", summary)

	var rank []string
	rhinapiProfileAddFact(&rank, "peringkat", rhinapiProfileRankText(rhinapiProfileMapField(f, "rank")))
	rhinapiProfileAddFact(&rank, "peringkat tertinggi", rhinapiProfileRankText(rhinapiProfileMapField(f, "highest_rank")))
	rhinapiProfileAddCounts(&rank, f, [][2]string{{"pvp_rank", "peringkat PvP"}, {"rank_points", "poin peringkat"}})
	add("Peringkat", rank)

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
			rupiah := uiMetric(rhinapiProfileStringField(values, "rupiah"))
			diamonds := uiMetric(rhinapiProfileStringField(values, "diamonds"))
			switch {
			case rupiah != "" && diamonds != "":
				rhinapiProfileAddFact(&rows, "nilai koleksi", "Rp"+rupiah+" ("+diamonds+" diamond)")
			case rupiah != "":
				rhinapiProfileAddFact(&rows, "nilai koleksi", "Rp"+rupiah)
			case diamonds != "":
				rhinapiProfileAddFact(&rows, "nilai koleksi", diamonds+" diamond")
			}
		}
		add("Koleksi", rows)
	}

	if c := rhinapiProfileMapField(f, "career"); len(c) > 0 {
		var rows []string
		rhinapiProfileAddCounts(&rows, c, [][2]string{{"matches", "pertandingan"}, {"wins", "menang"}, {"losses", "kalah"}})
		rhinapiProfileAddFact(&rows, "rasio kemenangan", uiPercent(rhinapiProfileStringField(c, "win_rate")))
		rhinapiProfileAddCounts(&rows, c, [][2]string{{"mvp", "MVP"}})
		add("Statistik", rows)

		var average []string
		rhinapiProfileAddCounts(&average, rhinapiProfileMapField(c, "averages"), [][2]string{
			{"kda", "KDA"}, {"gold", "gold"}, {"hero_damage", "damage ke hero"}, {"damage_taken", "damage diterima"},
			{"turret_damage", "damage ke turret"},
		})
		rhinapiProfileAddFact(&average, "partisipasi team fight", uiPercent(rhinapiProfileStringField(rhinapiProfileMapField(c, "averages"), "team_fight")))
		add("Rata-rata per Pertandingan", average)

		var records []string
		rhinapiProfileAddCounts(&records, rhinapiProfileMapField(c, "records"), [][2]string{
			{"max_kills", "kill terbanyak"}, {"max_assists", "assist terbanyak"}, {"max_kda", "KDA tertinggi"}, {"win_streak", "menang beruntun"},
		})
		rhinapiProfileAddCounts(&records, rhinapiProfileMapField(c, "multi_kill"), [][2]string{
			{"savage", "savage"}, {"maniac", "maniac"}, {"legendary", "legendary"}, {"triple", "triple kill"}, {"double", "double kill"},
		})
		add("Rekor", records)
	}

	var matches []string
	for _, raw := range rhinapiProfileListField(f, "recent_matches") {
		m, _ := raw.(map[string]any)
		hero := rhinapiProfileStringField(m, "hero")
		if hero == "" || len(matches) == rhinapiProfileListTop {
			continue
		}
		var parts []string
		for _, part := range []string{
			rhinapiProfileMatchResult(m), rhinapiProfileStringField(m, "mode"),
			strings.TrimSuffix("KDA "+rhinapiProfileStringField(m, "kda"), "KDA "),
			rhinapiProfileDuration(rhinapiProfileStringField(m, "duration_display")),
		} {
			if part != "" {
				parts = append(parts, part)
			}
		}
		if len(parts) > 0 {
			matches = append(matches, uiFact(hero, strings.Join(parts, " · ")))
		}
	}
	add("Pertandingan Terakhir", matches)

	heroList := rhinapiProfileListField(f, "top_heroes")
	if len(heroList) == 0 {
		heroList = rhinapiProfileListField(f, "heroes")
	}
	var heroes []string
	for _, raw := range heroList {
		m, _ := raw.(map[string]any)
		hero := rhinapiProfileStringField(m, "hero")
		if hero == "" {
			hero = rhinapiProfileStringField(m, "name")
		}
		if hero == "" || len(heroes) == rhinapiProfileListTop {
			continue
		}
		parts := rhinapiProfilePlayStats(m)
		if role := rhinapiProfileStringField(m, "role"); role != "" {
			parts = append([]string{role}, parts...)
		}
		if len(parts) == 0 {
			parts = []string{"sering dimainkan"}
		}
		heroes = append(heroes, uiFact(hero, strings.Join(parts, " · ")))
	}
	add("Hero Teratas", heroes)

	var roles []string
	for _, raw := range rhinapiProfileListField(f, "role_emblems") {
		m, _ := raw.(map[string]any)
		name := rhinapiProfileStringField(m, "name")
		if name == "" {
			continue
		}
		parts := rhinapiProfilePlayStats(m)
		if v := rhinapiProfileStringField(m, "share_pct"); v != "" {
			parts = append([]string{uiPercent(v) + " permainan"}, parts...)
		}
		rhinapiProfileAddFact(&roles, rhinapiResearchDisplay(name, 40), strings.Join(parts, " · "))
	}
	add("Peran", roles)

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
			rhinapiProfileAddFact(&rows, want, strings.Join(rhinapiProfilePlayStats(m), " · "))
		}
		add("Mode", rows)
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
	followers := rhinapiProfileText(string(profile.Followers))
	if followers == "" || followers == "0" {
		if formatted := rhinapiProfileStringField(f, "followers_formatted"); formatted != "" {
			followers = formatted
		}
	}
	rhinapiProfileAddFact(&summary, "pengikut", uiMetric(followers))
	following := rhinapiProfileText(string(profile.Following))
	if following == "" || following == "0" {
		if formatted := rhinapiProfileStringField(f, "following_formatted"); formatted != "" {
			following = formatted
		}
	}
	// The provider also reports an unknown count as zero.
	if following != "0" {
		rhinapiProfileAddFact(&summary, "mengikuti", uiMetric(following))
	}
	posts := rhinapiProfileStringField(f, "posts")
	if posts == "" {
		if stats := rhinapiProfileMapField(f, "statistics"); len(stats) > 0 {
			posts = rhinapiProfileStringField(stats, "posts")
		}
	}
	rhinapiProfileAddFact(&summary, "postingan", uiMetric(posts))
	rhinapiProfileAddFact(&summary, "verifikasi", profileVerification(rhinapiProfileText(string(profile.Verified))))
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
		rhinapiProfileAddFact(&rows, "tingkat interaksi", uiPercent(engagement))
		if len(rows) > 0 {
			sections = append(sections, rhinapiProfileSection{Title: "Statistik", Rows: rows})
		}
	}

	var account []string
	if private, ok := rhinapiProfileBoolField(f, "is_private"); ok && private {
		rhinapiProfileAddFact(&account, "akun privat", "Ya")
	}
	if business, ok := rhinapiProfileBoolField(f, "is_business"); ok && business {
		rhinapiProfileAddFact(&account, "akun bisnis", "Ya")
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
		if ok, set := rhinapiProfileBoolField(user, "verified"); set {
			verified = strconv.FormatBool(ok)
		}
	}
	rhinapiProfileAddFact(&summary, "verifikasi", profileVerification(verified))
	followers := rhinapiProfileText(string(profile.Followers))
	if followers == "" {
		followers = rhinapiProfileStringField(stats, "followers")
	}
	rhinapiProfileAddFact(&summary, "pengikut", uiMetric(followers))
	following := rhinapiProfileText(string(profile.Following))
	if following == "" {
		following = rhinapiProfileStringField(stats, "following")
	}
	rhinapiProfileAddFact(&summary, "mengikuti", uiMetric(following))
	likes := rhinapiProfileStringField(f, "likes")
	if likes == "" {
		likes = rhinapiProfileStringField(stats, "likes")
	}
	rhinapiProfileAddFact(&summary, "suka", uiMetric(likes))
	posts := rhinapiProfileStringField(f, "posts")
	if posts == "" {
		posts = rhinapiProfileStringField(stats, "videos")
	}
	rhinapiProfileAddFact(&summary, "postingan", uiMetric(posts))
	friends := rhinapiProfileStringField(f, "friends")
	if friends == "" {
		friends = rhinapiProfileStringField(stats, "friends")
	}
	rhinapiProfileAddFact(&summary, "teman", uiMetric(friends))
	created := rhinapiProfileStringField(f, "created")
	if created == "" {
		created = rhinapiProfileStringField(user, "created")
	}
	rhinapiProfileAddFact(&summary, "dibuat", uiDate(created))
	if len(summary) > 0 {
		sections = append(sections, rhinapiProfileSection{Title: "Ringkasan", Rows: summary})
	}

	if analytics := rhinapiProfileMapField(f, "analytics"); len(analytics) > 0 {
		var rows []string
		if score := rhinapiProfileStringField(analytics, "activity_score"); score != "" {
			rhinapiProfileAddFact(&rows, "skor aktivitas", uiMetric(score))
		}
		engagement := rhinapiProfileStringField(analytics, "engagement_rate")
		if engagement == "" {
			if nested := rhinapiProfileMapField(analytics, "engagement_rate"); len(nested) > 0 {
				engagement = rhinapiProfileStringField(nested, "rate")
			}
		}
		rhinapiProfileAddFact(&rows, "tingkat interaksi", uiPercent(engagement))
		if len(rows) > 0 {
			sections = append(sections, rhinapiProfileSection{Title: "Statistik", Rows: rows})
		}
	}

	var account []string
	if category := rhinapiProfileStringField(commerce, "category"); category != "" && !strings.EqualFold(category, "others") && !strings.EqualFold(category, "other") {
		rhinapiProfileAddFact(&account, "kategori", category)
	}
	if private, ok := rhinapiProfileBoolField(f, "is_private"); ok && private {
		rhinapiProfileAddFact(&account, "akun privat", "Ya")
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
	rhinapiProfileAddFact(&summary, "pengikut", uiMetric(rhinapiProfileText(string(profile.Followers))))
	rhinapiProfileAddFact(&summary, "mengikuti", uiMetric(rhinapiProfileText(string(profile.Following))))
	repos := rhinapiProfileStringField(f, "public_repos")
	if repos == "" {
		repos = rhinapiProfileStringField(stats, "public_repos")
	}
	rhinapiProfileAddFact(&summary, "repo publik", uiMetric(repos))
	gists := rhinapiProfileStringField(f, "public_gists")
	if gists == "" {
		gists = rhinapiProfileStringField(stats, "public_gists")
	}
	rhinapiProfileAddFact(&summary, "gist publik", uiMetric(gists))
	rhinapiProfileAddField(&summary, f, "company", "perusahaan")
	rhinapiProfileAddField(&summary, f, "location", "lokasi")
	var summaryLink, summaryCTALabel string
	if site := rhinapiProfilePublicLink(f, "blog", "website"); site != "" {
		summaryLink = site
		summaryCTALabel = "Buka Situs"
	}
	rhinapiProfileAddField(&summary, f, "created_at", "dibuat")
	rhinapiProfileAddField(&summary, f, "updated_at", "diperbarui")
	rhinapiProfileAddFact(&summary, "verifikasi", profileVerification(rhinapiProfileText(string(profile.Verified))))
	if len(summary) > 0 || summaryLink != "" {
		sections = append(sections, rhinapiProfileSection{
			Title: "Ringkasan", Rows: summary, CTAURL: summaryLink, CTALabel: summaryCTALabel,
		})
	}

	if repos := rhinapiProfileListField(f, "repositories"); len(repos) > 0 {
		shown := 0
		for _, raw := range repos {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			name := rhinapiProfileStringField(m, "full_name")
			if name == "" {
				name = rhinapiProfileStringField(m, "name")
			}
			if name == "" || shown == rhinapiProfileListTop {
				continue
			}
			var rows []string
			rhinapiProfileAddFact(&rows, "nama", name)
			if desc := rhinapiProfileStringField(m, "description"); desc != "" {
				rhinapiProfileAddFact(&rows, "deskripsi", desc)
			}
			rhinapiProfileAddField(&rows, m, "language", "bahasa")
			rhinapiProfileAddField(&rows, m, "stars", "bintang")
			rhinapiProfileAddField(&rows, m, "forks", "fork")
			shown++
			sections = append(sections, rhinapiProfileSection{
				Title: fmt.Sprintf("Repositori %d", shown), Rows: rows,
				CTAURL: rhinapiProfilePublicLink(m, "html_url", "url"), CTALabel: "Buka Repositori",
			})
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
	rhinapiProfileAddFact(&rows, "verifikasi", profileVerification(rhinapiProfileText(string(profile.Verified))))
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
		subscribers := rhinapiProfileStringField(f, "subscribers")
		if subscribers == "" {
			subscribers = rhinapiProfileText(string(profile.Followers))
		}
		videos := rhinapiProfileStringField(f, "videos")
		if raw := rhinapiProfileStringField(f, "videos_raw"); videos == "" && raw != "-1" {
			videos = raw
		}
		rhinapiProfileAddFact(&summary, "subscriber", uiMetric(subscribers))
		rhinapiProfileAddFact(&summary, "tayangan", uiMetric(rhinapiProfileStringField(f, "views")))
		rhinapiProfileAddFact(&summary, "video", uiMetric(videos))
	case "twitter":
		summary = rhinapiProfileSocialSummary(profile, "", "")
		rhinapiProfileAddFact(&summary, "pengikut", uiMetric(rhinapiProfileText(string(profile.Followers))))
		rhinapiProfileAddFact(&summary, "mengikuti", uiMetric(rhinapiProfileText(string(profile.Following))))
		rhinapiProfileAddFact(&summary, "postingan", uiMetric(rhinapiProfileStringField(f, "posts")))
		rhinapiProfileAddFact(&summary, "suka", uiMetric(rhinapiProfileStringField(f, "likes")))
		rhinapiProfileAddFact(&summary, "daftar", uiMetric(rhinapiProfileStringField(f, "lists")))
		rhinapiProfileAddField(&summary, f, "description", "bio")
		rhinapiProfileAddField(&summary, f, "location", "lokasi")
		rhinapiProfileAddField(&summary, f, "created_at", "dibuat")
	case "threads":
		summary = rhinapiProfileSocialSummary(profile, "", "")
		rhinapiProfileAddFact(&summary, "pengikut", uiMetric(rhinapiProfileText(string(profile.Followers))))
		rhinapiProfileAddFact(&summary, "mengikuti", uiMetric(rhinapiProfileText(string(profile.Following))))
		rhinapiProfileAddFact(&summary, "postingan", uiMetric(rhinapiProfileStringField(f, "posts")))
	case "pinterest":
		summary = rhinapiProfileSocialSummary(profile, "", "")
		rhinapiProfileAddFact(&summary, "pengikut", uiMetric(rhinapiProfileText(string(profile.Followers))))
		rhinapiProfileAddFact(&summary, "mengikuti", uiMetric(rhinapiProfileText(string(profile.Following))))
		rhinapiProfileAddFact(&summary, "postingan", uiMetric(rhinapiProfileStringField(f, "posts")))
		rhinapiProfileAddFact(&summary, "papan", uiMetric(rhinapiProfileStringField(f, "boards")))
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
				rhinapiProfileAddFact(&activityRows, "contoh papan", strings.Join(names, " · "))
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
		rhinapiProfileAddFact(&summary, "pengikut", uiMetric(rhinapiProfileText(string(profile.Followers))))
		rhinapiProfileAddFact(&summary, "teman", uiMetric(rhinapiProfileStringField(f, "friends")))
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
		rhinapiProfileAddFact(&summary, "pengikut", uiMetric(rhinapiProfileText(string(profile.Followers))))
		rhinapiProfileAddFact(&summary, "mengikuti", uiMetric(rhinapiProfileText(string(profile.Following))))
		for _, key := range []string{"followers", "listeners", "playlists", "public_playlists"} {
			if key == "followers" && rhinapiProfileHasLabel(summary, "pengikut") {
				continue
			}
			if v := rhinapiProfileStringField(f, key); v != "" {
				rhinapiProfileAddFact(&statsRows, rhinapiProfileGenericLabel(key), uiMetric(v))
			}
		}
	default:
		summary = rhinapiProfileSocialSummary(profile, "", "")
		rhinapiProfileAddFact(&summary, "wilayah", rhinapiProfileStringField(f, "region_display"))
		if region := rhinapiProfileStringField(f, "region"); region != "" && !rhinapiProfileHasLabel(summary, "wilayah") {
			rhinapiProfileAddFact(&summary, "wilayah", region)
		}
		for _, key := range []string{"description", "bio", "category", "website", "posts", "likes", "views", "subscribers", "verified", "created"} {
			if value := rhinapiProfileStringField(f, key); value != "" {
				if key == "website" {
					if link := rhinapiProfilePublicLink(f, "website"); link != "" {
						summaryLink, summaryCTALabel = link, "Buka Situs"
					}
					continue
				}
				label := rhinapiProfileGenericLabel(key)
				if key == "created" {
					value = uiDate(value)
				}
				if key == "likes" || key == "views" || key == "posts" || key == "subscribers" {
					value = uiMetric(value)
				}
				if key == "verified" {
					value = profileVerification(value)
				}
				rhinapiProfileAddFact(&summary, label, value)
			}
		}
		if !rhinapiProfileHasLabel(summary, "wilayah") {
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
		rhinapiProfileAddFact(&summary, "pengikut", uiMetric(rhinapiProfileText(string(profile.Followers))))
		rhinapiProfileAddFact(&summary, "mengikuti", uiMetric(rhinapiProfileText(string(profile.Following))))
	}

	// Common social counts when the platform did not handle them above.
	if target.platform == "youtube" || target.platform == "twitter" || target.platform == "threads" ||
		target.platform == "pinterest" || target.platform == "discord" || target.platform == "roblox" ||
		target.platform == "spotify" {
		if target.platform != "youtube" && !rhinapiProfileHasLabel(summary, "pengikut") {
			rhinapiProfileAddFact(&summary, "pengikut", uiMetric(rhinapiProfileText(string(profile.Followers))))
		}
		if !rhinapiProfileHasLabel(summary, "mengikuti") {
			rhinapiProfileAddFact(&summary, "mengikuti", uiMetric(rhinapiProfileText(string(profile.Following))))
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
	case "description":
		return "deskripsi"
	case "category":
		return "kategori"
	case "posts":
		return "postingan"
	case "likes":
		return "suka"
	case "views":
		return "tayangan"
	case "subscribers":
		return "subscriber"
	case "verified":
		return "verifikasi"
	case "created":
		return "dibuat"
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
	return strings.TrimSpace("Profil " + target.label)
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
		if len(section.Rows) == 0 && section.CTAURL == "" {
			continue
		}
		// One self-explanatory field does not deserve its own card.
		if len(out) > 0 && len(section.Rows) == 1 && section.CTAURL == "" && rhinapiProfileInlineSection(section.Title) {
			out[0].Rows = append(slices.Clone(out[0].Rows), section.Rows...)
			continue
		}
		out = append(out, section)
	}
	return out
}

func rhinapiProfileInlineSection(title string) bool {
	switch title {
	case "Akun", "Peringkat", "Statistik", "Aktivitas":
		return true
	}
	return false
}

func rhinapiProfileCompleteText(heading string, sections []rhinapiProfileSection) string {
	blocks := make([]string, 0, len(sections))
	for _, section := range sections {
		blocks = append(blocks, uiCard(section.Title, section.Rows...))
	}
	return uiJoin(uiBold(heading), strings.Join(blocks, "\n\n"))
}
