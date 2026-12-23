package tools

// v1 search strategy (services/ai/webTools.js:1567-1605, buildSearchQueryVariants
// :999-1095, executeWebSearchDetailed:1976-2143). Intent defaults, query
// rewrite, bounded variants/empty retry/country heal, ranking and candidate
// hints live here; provider calls stay bounded and sequential.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

var errSearchPermanent = errors.New("search permanently unavailable")

type permanentSearchError struct{ err error }

func (e permanentSearchError) Error() string        { return e.err.Error() }
func (e permanentSearchError) Unwrap() error        { return e.err }
func (e permanentSearchError) Is(target error) bool { return target == errSearchPermanent }

const (
	searchVariantParallel = 4
	searchContextResults  = 12
	searchContextBudget   = 6000
)

var (
	relativeTimeCueRe = regexp.MustCompile(`(?i)\b(hari\s*ini|saat\s*ini|sekarang|besok|lusa|kemarin|kemaren|kmrn|tdi|tadi|barusan|baru\s*aja|baru\s*saja|minggu\s*ini|minggu\s*lalu|bulan\s*ini|bulan\s*lalu|tahun\s*ini|today|tomorrow|yesterday|tonight|this\s*week|last\s*week)\b`)
	freshnessQueryRe  = regexp.MustCompile(`(?i)\b(terbaru|terkini|teranyar|hari\s*ini|saat\s*ini|sekarang|baru\s*aja|baru\s*saja|barusan|breaking|latest|today|now|recent|berita|news|kabar|viral|tren|trend|trending|rilis|jadwal|besok|kemarin|kemaren|kmrn|tdi|tadi)\b`)
	currentNewsCueRe  = regexp.MustCompile(`(?i)\b(terbaru|terkini|teranyar|hari\s*ini|saat\s*ini|sekarang|baru\s*aja|baru\s*saja|barusan|latest|today|now|recent|viral|tren|trend|trending|kemarin|kemaren|kmrn|tdi|tadi)\b`)
	newsDomainRe      = regexp.MustCompile(`(?i)\b(kejadian|peristiwa|politik|ekonomi|bencana|gempa|banjir|cuaca|skor|score|pertandingan|kurs|rupiah|ihsg|presiden|pemerintah|menteri|dpr|kpu|mk|ojk|liga|transfer|turnamen|kejuaraan|final|piala|world\s*cup|election|pemilu|iklim|climate|ai|openai|llm|patch|meta|nba|f1)\b`)
	explicitNewsRe    = regexp.MustCompile(`(?i)\b(berita|news|kabar|breaking)\b`)
	priceLikeRe       = regexp.MustCompile(`(?i)\b(harga|price|kurs|valuation|quote)\b`)
	priceSensitiveRe  = regexp.MustCompile(`(?i)\b(harga|berapa harga|idr|rupiah)\b`)
	indonesiaLocaleRe = regexp.MustCompile(`(?i)\b(indonesia|indo|ri|jakarta|rupiah|kurs|ihsg|dpr|kpu|mk|bi|ojk|pemerintah|presiden|menteri|rakyat|berita|kabar|viral|politik|ekonomi)\b`)
	foreignLocaleRe   = regexp.MustCompile(`(?i)\b(amerika|america|as|us|usa|united states|jepang|japan|china|cina|korea|rusia|russia|uk|inggris|britain|eropa|europe|global|singapore|malaysia|thailand|india|australia|kanada|jerman|prancis|france)\b`)
	scheduleDetailRe  = regexp.MustCompile(`(?i)\b(jadwal|schedule|fixture|fixtures|kickoff|match\s*day|scores?\s*fixtures?|klasemen|bracket|babak|final|semifinal|quarter|ronde|round\s*of|lineup|susunan|skor|hasil|live\s*score|standings|analisis|analysis|recap)\b`)
	liveEventTopicRe  = regexp.MustCompile(`(?i)\b(piala\s*dunia|world\s*cup|euro|copa|liga|premier\s*league|champions\s*league|final|semifinal|pertandingan|match|skor|score|hasil|fixture|nba|mlb|f1|motogp|valorant|mlbb|dota|cs2|election|pemilu|presiden|openai|gpt|claude|llm|patch|meta|climate|iklim|gempa|banjir|cuaca|weather|cve|harga|price|kurs|bitcoin|btc|eth|saham|ihsg|launch|rilis)\b`)
	personOsintRe     = regexp.MustCompile(`(?i)\b(siapa|about|profil|profile|cari\s*tau|cari\s*in|dox|osint|jejak|footprint|biodata|lulusan|alumni|smk|sma|universitas|uin|linkedin|github)\b`)
	mediaFandomRe     = regexp.MustCompile(`(?i)\b(cosplay|cosplayer|fanart|wallpaper|gambar|foto|pic|photo|anime|manga|character|karakter|waifu|husbando|booru|pinterest|pixiv|safebooru|danbooru)\b`)
	nonPersonTechRe   = regexp.MustCompile(`(?i)\b(error|bug|lag|down|rusak|jelek|bagus|seru|main|game|ps5|hp|wifi|login|password)\b`)
	whoCueRe          = regexp.MustCompile(`(?i)\b(siapa|profil|lulusan|alumni|cari\s*tau|tentang)\b`)
	schoolRe          = regexp.MustCompile(`(?i)\b(smk|smkn|sma|smp|universitas|uin|institut|lulusan|alumni|sekolah|kampus)\b`)
	properNameRe      = regexp.MustCompile(`^\p{Lu}[\p{L}'’.-]*(?:\s+\p{Lu}[\p{L}'’.-]*){1,3}$`)
	quotedPersonRe    = regexp.MustCompile(`"[^"]{3,80}"`)
	priceExcludeRe    = regexp.MustCompile(`(?i)\b(harga|price|kurs|cve-|gempa|jadwal|schedule|fixture|skor|score|klasemen)\b`)
	fillerRe          = regexp.MustCompile(`(?i)\b(bro|tolong|dong|ya|yuk|pls|please|info|cariin|cari|search|ntar|nanti|analisis|analisa|analysis|jelasin|jelaskan|bisa\s*ga|bisa\s*gak|lu|gua|gue|kamu|coba|tau|tahu|kasih|kasi|lihat|liat|cek|check|data-?data(?:nya)?|datanya|semua|aja|sih|deh|nih|kok|lah|kan|buat|biar|supaya|tentang|soalnya|soal)\b`)
	questionFillerRe  = regexp.MustCompile(`(?i)^(mengapa|kenapa|kenapakah|mengapakah|why|how come|apa sebab|apa penyebab)\s+`)
	causalClauseRe    = regexp.MustCompile(`(?i)\s+(?:karena|sebab|karna|gara-?gara|because|due to|owing to)\s+.+$`)
	entityQuoteRe     = regexp.MustCompile(`\b\p{Lu}[\p{L}'’.-]*(?:\s+\p{Lu}[\p{L}'’.-]*){1,3}\b`)
	rankDetailRe      = regexp.MustCompile(`(?i)\b(scores?-fixtures|fixtures?|jadwal|results?|wiki|episode|chapter|recap)\b`)
	rankPenaltyRe     = regexp.MustCompile(`(?i)\b(preview|prediction|live\s*stream|sign\s*in|log\s*in)\b`)
)

// Query-shaping patterns run on every search and every variant; compiling them
// once keeps per-call work out of the request path.
var (
	personQuoteCaptureRe = regexp.MustCompile(`"([^"]{3,80})"`)
	personNameJunkRe     = regexp.MustCompile(`[^\p{L}\p{N}\s'-]`)
	personNameCueRe      = regexp.MustCompile(`(?i)\b(cari|tau|tentang|about|di|internet|gue|saya|aku|semua|aja|lulusan)\b`)
	hariIniSpaceRe       = regexp.MustCompile(`(?i)\bhari\s+ini\b`)
	waMentionRe          = regexp.MustCompile(`(?i)@\d{5,}|@s\.whatsapp\.net|@g\.us|@lid\b`)
	longDigitsRe         = regexp.MustCompile(`\b\d{10,15}\b`)
	stopWordRe           = regexp.MustCompile(`(?i)\b(yang|itu|ini|dengan|pada|di|ke|ama|sama)\b`)
	multiQuoteRe         = regexp.MustCompile(`"{3,}`)
	doubleQuoteRe        = regexp.MustCompile(`""+`)
	yearTokenRe          = regexp.MustCompile(`\b20\d{2}\b`)
	yesterdayCueRe       = regexp.MustCompile(`(?i)\b(kemarin|kemaren|kmrn|yesterday|tdi|tadi|barusan)\b`)
	todayCueRe           = regexp.MustCompile(`(?i)\b(hari\s*ini|today|sekarang)\b`)
	variantStopWordRe    = regexp.MustCompile(`(?i)\b(yang|dari|untuk|dengan|karena|pada|adalah|akan|sudah|udah|itu|ini|dia|mereka|kami|kita|sebuah|para)\b`)
	personContextCueRe   = regexp.MustCompile(`(?i)\b(cari|tau|tentang|about|di|internet|gue|saya|aku|semua|aja|lulusan|siapa|profil)\b`)
	quotedSpanRe         = regexp.MustCompile(`"([^"]+)"`)
	countrySeparatorRe   = regexp.MustCompile(`[_-]+`)
)

// searchEntityReplacements is the v1 entity normalization table, compiled once.
var searchEntityReplacements = []struct {
	re *regexp.Regexp
	to string
}{
	{regexp.MustCompile(`(?i)\bargen(?:tina)?\b`), "Argentina"},
	{regexp.MustCompile(`(?i)\bspanyol\b|\bspain\b`), "Spain"},
	{regexp.MustCompile(`(?i)\b(?:vs\.?|versus|melawan|lawan|ama|sama)\b`), "vs"},
	{regexp.MustCompile(`(?i)\bpiala\s*dunia\b`), "World Cup"},
	{regexp.MustCompile(`(?i)\bpertandingan\b`), "match"},
	{regexp.MustCompile(`(?i)\bhasil\b`), "result"},
	{regexp.MustCompile(`(?i)\bskor\b`), "score"},
	{regexp.MustCompile(`(?i)\bstatistik\b`), "stats"},
}

func isFreshnessSensitiveQuery(q string) bool { return freshnessQueryRe.MatchString(q) }
func isPriceSensitiveQuery(q string) bool     { return priceSensitiveRe.MatchString(q) }
func isPriceLikeIntent(q string) bool         { return priceLikeRe.MatchString(q) }
func isScheduleOrDetailQuery(q string) bool   { return scheduleDetailRe.MatchString(q) }

// isPersonOsintQuery ports v1 webTools.js:666-682: a schedule/price/media/tech
// query is not OSINT, and the extracted name must look like a real multi-token
// proper name (or be explicitly quoted with a person cue).
func isPersonOsintQuery(q string) bool {
	value := strings.TrimSpace(q)
	if value == "" {
		return false
	}
	if isScheduleOrDetailQuery(value) || priceExcludeRe.MatchString(value) {
		return false
	}
	if mediaFandomRe.MatchString(value) {
		return false
	}
	if nonPersonTechRe.MatchString(value) && !whoCueRe.MatchString(value) {
		return false
	}
	name := extractPersonNameCore(value)
	if name == "" || len(strings.Fields(name)) < 2 {
		return false
	}
	proper := properNameRe.MatchString(name)
	if !proper && !quotedPersonRe.MatchString(value) {
		return false
	}
	if personOsintRe.MatchString(value) && proper {
		return true
	}
	if schoolRe.MatchString(value) && proper {
		return true
	}
	if properNameRe.MatchString(value) {
		return true
	}
	return quotedPersonRe.MatchString(value) && proper && personOsintRe.MatchString(value)
}

// extractPersonNameCore ports v1 webTools.js:566-581.
func extractPersonNameCore(query string) string {
	value := strings.TrimSpace(query)
	if m := personQuoteCaptureRe.FindStringSubmatch(value); len(m) > 1 {
		return strings.TrimSpace(m[1])
	}
	if m := entityQuoteRe.FindString(value); m != "" {
		return strings.TrimSpace(m)
	}
	loose := personNameJunkRe.ReplaceAllString(value, " ")
	loose = personNameCueRe.ReplaceAllString(loose, " ")
	parts := strings.Fields(loose)
	if len(parts) >= 2 && len(parts) <= 5 {
		if len(parts) > 4 {
			parts = parts[:4]
		}
		return strings.Join(parts, " ")
	}
	return ""
}

func isLikelyIndonesianNewsLocaleQuery(q string) bool {
	return indonesiaLocaleRe.MatchString(q) && !foreignLocaleRe.MatchString(q)
}
func isCurrentNewsQuery(q string) bool {
	return explicitNewsRe.MatchString(q) || (newsDomainRe.MatchString(q) && currentNewsCueRe.MatchString(q))
}
func requiresLiveWebSearch(q string) bool {
	if isCurrentNewsQuery(q) || isPriceSensitiveQuery(q) {
		return true
	}
	return (isFreshnessSensitiveQuery(q) || relativeTimeCueRe.MatchString(q)) && liveEventTopicRe.MatchString(q)
}

func stripSearchFillers(q string) string {
	out := q
	out = hariIniSpaceRe.ReplaceAllString(out, " hari ini ")
	out = waMentionRe.ReplaceAllString(out, " ")
	out = longDigitsRe.ReplaceAllString(out, " ")
	out = questionFillerRe.ReplaceAllString(out, "")
	out = fillerRe.ReplaceAllString(out, " ")
	out = stopWordRe.ReplaceAllString(out, " ")
	return strings.Join(strings.Fields(out), " ")
}

func normalizeSearchEntities(q string) string {
	for _, r := range searchEntityReplacements {
		q = r.re.ReplaceAllString(q, r.to)
	}
	return strings.Join(strings.Fields(q), " ")
}

func optimizeSearchQuery(q string) string {
	return normalizeSearchEntities(stripSearchFillers(q))
}

func dropSpeculativeCausalClause(q string) string { return causalClauseRe.ReplaceAllString(q, "") }

func normalizeQuotedQuery(q string) string {
	q = multiQuoteRe.ReplaceAllString(q, `"`)
	q = doubleQuoteRe.ReplaceAllString(q, `"`)
	return strings.Join(strings.Fields(q), " ")
}

func quoteMultiWordEntities(q string) string {
	return entityQuoteRe.ReplaceAllStringFunc(q, func(m string) string {
		if strings.Contains(m, `"`) {
			return m
		}
		return `"` + m + `"`
	})
}

func expandTopicSynonyms(q string) []string {
	low := strings.ToLower(q)
	var out []string
	if strings.Contains(low, "piala dunia") || strings.Contains(low, "world cup") {
		out = append(out, "World Cup fixtures results")
	}
	if strings.Contains(low, "harga") || strings.Contains(low, "price") {
		out = append(out, "price today latest")
	}
	if scheduleDetailRe.MatchString(q) {
		out = append(out, optimizeSearchQuery(q)+" schedule results")
	}
	if isPersonOsintQuery(q) {
		out = append(out, optimizeSearchQuery(q)+" profile")
	}
	return out
}

func resolveRelativeDateHints(now time.Time) (today, yesterday string, year int) {
	wib := now.In(composer.JakartaLocation)
	return wib.Format("2006-01-02"), wib.AddDate(0, 0, -1).Format("2006-01-02"), wib.Year()
}

func buildSearchQueryVariants(query string, now time.Time) []string {
	original := strings.TrimSpace(query)
	if original == "" {
		return nil
	}
	variants := make([]string, 0, 8)
	seen := make(map[string]bool)
	push := func(v string) {
		v = normalizeQuotedQuery(strings.Join(strings.Fields(v), " "))
		key := strings.ToLower(v)
		if len(v) < 3 || seen[key] {
			return
		}
		seen[key] = true
		variants = append(variants, v)
	}
	primary := normalizeQuotedQuery(optimizeSearchQuery(original))
	push(primary)
	push(quoteMultiWordEntities(primary))
	if requiresLiveWebSearch(original) || isFreshnessSensitiveQuery(original) {
		today, yesterday, year := resolveRelativeDateHints(now)
		core := primary
		if !yearTokenRe.MatchString(core) {
			push(fmt.Sprintf("%s %d", core, year))
		}
		if yesterdayCueRe.MatchString(original) {
			push(core + " " + yesterday)
		} else if todayCueRe.MatchString(original) {
			push(core + " " + today)
		}
	}
	push(optimizeSearchQuery(dropSpeculativeCausalClause(stripSearchFillers(original))))
	for _, syn := range expandTopicSynonyms(original) {
		push(syn)
	}
	push(variantStopWordRe.ReplaceAllString(primary, " "))
	if isPersonOsintQuery(original) {
		if personName := extractPersonNameCore(original); personName != "" {
			nameQ := `"` + personName + `"`
			push(nameQ)
			contextBits := strings.TrimSpace(strings.ReplaceAll(primary, personName, " "))
			contextBits = personContextCueRe.ReplaceAllString(contextBits, " ")
			contextBits = strings.Join(strings.Fields(contextBits), " ")
			if contextBits != "" {
				push(nameQ + " " + contextBits)
			}
			push(nameQ + " profile")
			push(nameQ + " filetype:pdf")
			push(nameQ + " LinkedIn")
			parts := strings.Fields(personName)
			if len(parts) >= 3 {
				push(fmt.Sprintf("%q %s", parts[0]+" "+parts[1], strings.Join(parts[2:], " ")))
				push(fmt.Sprintf("%q", parts[0]+" "+parts[len(parts)-1]))
			}
		}
	}
	limit := searchVariantParallel
	if isFreshnessSensitiveQuery(original) || requiresLiveWebSearch(original) || isPersonOsintQuery(original) {
		limit = 8
	}
	if len(variants) > limit {
		variants = variants[:limit]
	}
	return variants
}

func buildSearchEmptyRetryVariants(query string, tried []string, now time.Time) []string {
	triedSet := make(map[string]bool, len(tried))
	for _, t := range tried {
		triedSet[strings.ToLower(strings.TrimSpace(t))] = true
	}
	var out []string
	push := func(v string) {
		v = strings.Join(strings.Fields(v), " ")
		key := strings.ToLower(v)
		if len(v) < 3 || triedSet[key] {
			return
		}
		triedSet[key] = true
		out = append(out, v)
	}
	stripped := optimizeSearchQuery(stripSearchFillers(dropSpeculativeCausalClause(query)))
	push(stripped)
	push(strings.ReplaceAll(stripped, `"`, ""))
	push(quotedSpanRe.ReplaceAllString(stripped, "$1"))
	if isPersonOsintQuery(query) {
		if personName := extractPersonNameCore(query); personName != "" {
			nameQ := `"` + personName + `"`
			push(nameQ)
			push(nameQ + " filetype:pdf")
			push(nameQ + " LinkedIn")
		}
	}
	if len(out) == 0 && stripped != "" {
		year := now.In(composer.JakartaLocation).Year()
		push(fmt.Sprintf("%s %d OR %d OR %d", stripped, year-1, year, year+1))
	}
	limit := 3
	if isPersonOsintQuery(query) {
		limit = 5
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

var countryAliases = map[string]string{
	"id": "indonesia", "indo": "indonesia", "us": "united states", "usa": "united states",
	"uk": "united kingdom", "gb": "united kingdom", "jp": "japan", "kr": "south korea",
	"sk": "south korea", "cn": "china", "tw": "taiwan", "ae": "united arab emirates",
	"uae": "united arab emirates", "sa": "saudi arabia", "sg": "singapore", "my": "malaysia",
	"th": "thailand", "vn": "vietnam", "ph": "philippines", "au": "australia", "ca": "canada",
	"de": "germany", "fr": "france", "in": "india", "br": "brazil", "mx": "mexico",
	"es": "spain", "ar": "argentina", "ru": "russia", "tr": "turkey", "nl": "netherlands",
	"it": "italy",
}

var countryOK = func() map[string]bool {
	list := `afghanistan albania algeria andorra angola argentina armenia australia austria azerbaijan bahamas bahrain bangladesh barbados belarus belgium belize benin bhutan bolivia bosnia and herzegovina botswana brazil brunei bulgaria burkina faso burundi cambodia cameroon canada cape verde central african republic chad chile china colombia comoros congo costa rica croatia cuba cyprus czech republic denmark djibouti dominican republic ecuador egypt el salvador equatorial guinea eritrea estonia ethiopia fiji finland france gabon gambia georgia germany ghana greece guatemala guinea haiti honduras hungary iceland india indonesia iran iraq ireland israel italy jamaica japan jordan kazakhstan kenya kuwait kyrgyzstan latvia lebanon lesotho liberia libya liechtenstein lithuania luxembourg madagascar malawi malaysia maldives mali malta mauritania mauritius mexico moldova monaco mongolia montenegro morocco mozambique myanmar namibia nepal netherlands new zealand nicaragua niger nigeria north korea north macedonia norway oman pakistan panama papua new guinea paraguay peru philippines poland portugal qatar romania russia rwanda saudi arabia senegal serbia singapore slovakia slovenia somalia south africa south korea south sudan spain sri lanka sudan sweden switzerland syria taiwan tajikistan tanzania thailand togo trinidad and tobago tunisia turkey turkmenistan uganda ukraine united arab emirates united kingdom united states uruguay uzbekistan venezuela vietnam yemen zambia zimbabwe`
	m := map[string]bool{}
	for _, c := range strings.Split(list, " ") {
		if c != "" && c != "and" {
			m[c] = true
		}
	}
	m["bosnia and herzegovina"] = true
	m["cape verde"] = true
	m["central african republic"] = true
	m["costa rica"] = true
	m["czech republic"] = true
	m["dominican republic"] = true
	m["el salvador"] = true
	m["equatorial guinea"] = true
	m["new zealand"] = true
	m["north korea"] = true
	m["north macedonia"] = true
	m["papua new guinea"] = true
	m["saudi arabia"] = true
	m["south africa"] = true
	m["south korea"] = true
	m["south sudan"] = true
	m["sri lanka"] = true
	m["trinidad and tobago"] = true
	m["united arab emirates"] = true
	m["united kingdom"] = true
	m["united states"] = true
	return m
}()

func normalizeSearchCountry(raw, searchType string) string {
	st := strings.ToLower(strings.TrimSpace(searchType))
	if st != "" && st != "web" && st != "general" {
		return ""
	}
	c := strings.ToLower(strings.TrimSpace(raw))
	c = countrySeparatorRe.ReplaceAllString(c, " ")
	c = strings.Join(strings.Fields(c), " ")
	switch c {
	case "", "null", "undefined", "none", "global", "world", "ww":
		return ""
	}
	if alias, ok := countryAliases[c]; ok {
		c = alias
	}
	c = strings.TrimSpace(strings.ReplaceAll(c, ".", ""))
	if alias, ok := countryAliases[c]; ok {
		c = alias
	}
	if !countryOK[c] {
		return ""
	}
	return c
}

type searchRequestOptions struct {
	original, optimized, searchType, country, language string
	maxResults                                         int
	searchDepth, includeAnswer, timeRange              string
	startDate, endDate                                 string
	includeDomains, excludeDomains                     []string
	includeRaw                                         string
	chunksPerSource                                    int
}

func (c *Catalog) buildSearchRequestOptions(opts searchOpts) searchRequestOptions {
	orig := strings.Join(strings.Fields(opts.Query), " ")
	explicit := opts.SearchTypeExplicit
	out := searchRequestOptions{
		original: orig, optimized: optimizeSearchQuery(orig), searchType: opts.SearchType,
		maxResults: opts.MaxResults, searchDepth: opts.SearchDepth, includeAnswer: opts.IncludeAnswer,
		timeRange: opts.TimeRange, startDate: opts.StartDate, endDate: opts.EndDate,
		includeDomains: opts.IncludeDomains, excludeDomains: opts.ExcludeDomains,
		includeRaw: opts.IncludeRaw, chunksPerSource: opts.ChunksPerSource, language: opts.Language,
	}
	if !explicit {
		switch {
		case isCurrentNewsQuery(orig):
			out.searchType = "news"
		case isPriceLikeIntent(orig) || isPriceSensitiveQuery(orig):
			out.searchType = "finance"
		default:
			out.searchType = "web"
		}
	}
	out.country = normalizeSearchCountry(opts.Country, out.searchType)
	idLocale := isCurrentNewsQuery(orig) && isLikelyIndonesianNewsLocaleQuery(orig)
	if out.country == "" && idLocale {
		out.country = normalizeSearchCountry("indonesia", out.searchType)
	}
	if out.language == "" && idLocale {
		out.language = "id"
	}
	return out
}

func (c *Catalog) postSearchRequest(ctx context.Context, body map[string]any) ([]gatewaySearchResult, error) {
	if strings.TrimSpace(c.opts.APIBaseURL) == "" {
		return nil, permanentSearchError{fmt.Errorf("API belum di set: RHIN_API_BASE_URL kosong")} //nolint:staticcheck // v1 user-facing hint
	}
	if strings.TrimSpace(c.opts.APIKey) == "" {
		return nil, permanentSearchError{fmt.Errorf("Search unavailable: RHIN_API_KEY not configured")} //nolint:staticcheck // v1 exact phrase
	}
	if country, ok := body["country"].(string); ok {
		if n := normalizeSearchCountry(country, fmt.Sprint(body["search_type"])); n == "" {
			delete(body, "country")
		} else {
			body["country"] = n
		}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("search encode: %w", err)
	}
	raw, status, err := gatewayPost(ctx, c, "/search", payload, searchTimeout, searchGatewayMaxByte)
	if err != nil {
		if status > 0 {
			return nil, fmt.Errorf("search failed (%d): %w", status, err)
		}
		return nil, err
	}
	if status < 200 || status >= 300 {
		if status == 400 && body["country"] != nil && strings.Contains(strings.ToLower(string(raw)), "invalid country") {
			delete(body, "country")
			return c.postSearchRequest(ctx, body)
		}
		err := fmt.Errorf("search failed (%d)", status)
		if status == 400 || status == 401 || status == 403 {
			// Safe deviation from v1 fan-out: a permanent auth/config rejection
			// must not be retried across variants/models.
			return nil, permanentSearchError{err}
		}
		return nil, err
	}
	var parsed struct {
		Results []gatewaySearchResult `json:"results"`
		Data    *struct {
			Results []gatewaySearchResult `json:"results"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("bad search response: %w", err)
	}
	results := parsed.Results
	if len(results) == 0 && parsed.Data != nil {
		results = parsed.Data.Results
	}
	return results, nil
}

func (c *Catalog) runSearchBatch(ctx context.Context, models, queries []string, opts searchRequestOptions, person bool) ([]gatewaySearchResult, error) {
	merged := make([]gatewaySearchResult, 0)
	seen := make(map[string]bool)
	var firstErr error
	for _, model := range models {
		for i, q := range queries {
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("search: %w", err)
			}
			body := map[string]any{"model": model, "query": q, "max_results": opts.maxResults}
			body["search_type"] = opts.searchType
			if i > 0 || person {
				body["search_type"] = "web"
			}
			if i == 0 && !person {
				if opts.searchDepth != "" {
					body["search_depth"] = opts.searchDepth
				}
				if opts.includeAnswer != "" {
					body["include_answer"] = opts.includeAnswer
				}
				if opts.timeRange != "" {
					body["time_range"] = opts.timeRange
				}
				if opts.startDate != "" {
					body["start_date"] = opts.startDate
				}
				if opts.endDate != "" {
					body["end_date"] = opts.endDate
				}
				if len(opts.includeDomains) > 0 {
					body["include_domains"] = opts.includeDomains
				}
				if len(opts.excludeDomains) > 0 {
					body["exclude_domains"] = opts.excludeDomains
				}
				if opts.includeRaw != "" {
					body["include_raw_content"] = opts.includeRaw
				}
				if opts.chunksPerSource > 0 {
					body["chunks_per_source"] = opts.chunksPerSource
				}
				if opts.country != "" {
					body["country"] = opts.country
				}
				if opts.language != "" {
					body["language"] = opts.language
				}
			}
			if i > 0 || person {
				body["language"] = "en"
			}
			results, err := c.postSearchRequest(ctx, body)
			if err != nil {
				if errors.Is(err, errSearchPermanent) {
					return nil, err
				}
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			for _, r := range results {
				key := strings.ToLower(strings.TrimRight(first(r.URL, r.Link), "/"))
				if key == "" {
					key = strings.ToLower(first(r.Title, "") + "|" + first(r.Snippet, r.Content))
				}
				if key == "" || seen[key] {
					continue
				}
				seen[key] = true
				merged = append(merged, r)
			}
		}
	}
	if len(merged) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return merged, nil
}

func (c *Catalog) searchDetailedPrimary(ctx context.Context, opts searchOpts) (string, error) {
	reqOpts := c.buildSearchRequestOptions(opts)
	person := isPersonOsintQuery(reqOpts.original)
	queries := buildSearchQueryVariants(reqOpts.original, c.now())
	if len(queries) == 0 {
		queries = []string{reqOpts.optimized}
	}
	model := c.searchModel()
	if person {
		model = c.personSearchModel()
	}
	results, err := c.runSearchBatch(ctx, []string{model}, queries, reqOpts, person)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return "", fmt.Errorf("search: %w", cerr)
		}
		return "", err
	}
	lastRetryErr := error(nil)
	// retry runs one fallback stage; cancel and permanent failures stop the
	// chain immediately instead of being discarded or fanned out further.
	retry := func(models, qs []string, personMode bool) bool {
		more, rerr := c.runSearchBatch(ctx, models, qs, reqOpts, personMode)
		if rerr != nil {
			if cerr := ctx.Err(); cerr != nil {
				lastRetryErr = fmt.Errorf("search: %w", cerr)
				return false
			}
			if errors.Is(rerr, errSearchPermanent) {
				lastRetryErr = rerr
				return false
			}
			if lastRetryErr == nil {
				lastRetryErr = rerr
			}
			return true
		}
		results = append(results, more...)
		return true
	}
	tried := append([]string(nil), queries...)
	emptyRetry := buildSearchEmptyRetryVariants(reqOpts.original, tried, c.now())
	if len(emptyRetry) > 0 && len(extractSearchCandidates(results)) == 0 {
		if !retry([]string{model}, emptyRetry, true) {
			return "", lastRetryErr
		}
	}
	if len(extractSearchCandidates(results)) == 0 && !person {
		fallback := c.searchFallbackModel()
		if fallback != "" && fallback != model {
			if !retry([]string{fallback}, triedOrDefault(emptyRetry, queries), false) {
				return "", lastRetryErr
			}
		}
	}
	if len(extractSearchCandidates(results)) == 0 && person {
		for _, alt := range []string{c.searchModel(), c.searchFallbackModel(), "tavily"} {
			if alt == "" || alt == model {
				continue
			}
			if !retry([]string{alt}, triedOrDefault(emptyRetry, queries), true) {
				return "", lastRetryErr
			}
			if len(extractSearchCandidates(results)) > 0 {
				break
			}
		}
	}
	if len(extractSearchCandidates(results)) == 0 {
		if cerr := ctx.Err(); cerr != nil {
			return "", fmt.Errorf("search: %w", cerr)
		}
		if lastRetryErr != nil {
			return "", lastRetryErr
		}
		return "", fmt.Errorf("no useful web results found for %q", reqOpts.original)
	}
	issueSearchArtifacts(ctx, results)
	return formatSearchContext(results, reqOpts.original), nil
}

func issueSearchArtifacts(ctx context.Context, results []gatewaySearchResult) {
	if reg, ok := ai.ArtifactRegistryFrom(ctx); ok {
		for i, candidate := range extractSearchCandidates(results) {
			if i >= 6 {
				break
			}
			reg.Issue(ai.ArtifactURL, candidate.URL, candidate.Title, time.Now())
		}
	}
}

func triedOrDefault(primary, fallback []string) []string {
	if len(primary) > 0 {
		return primary
	}
	return fallback
}

type searchCandidate struct {
	Title, URL, Host, Snippet string
	score                     int
}

func preferredHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, h := range []string{"wikipedia.org", "github.com", "medium.com", "substack.com", "myanimelist.net", "anilist.co", "formula1.com", "fifa.com", "uefa.com", "nba.com", "bbc.", "nytimes.", "reuters.", "theguardian.", "apnews.", "espn.", "kompas.com", "detik.com"} {
		if strings.HasSuffix(h, ".") {
			if strings.HasPrefix(host, h) {
				return true
			}
			continue
		}
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}

func extractSearchCandidates(results []gatewaySearchResult) []searchCandidate {
	var out []searchCandidate
	seen := make(map[string]bool)
	for _, r := range results {
		u := strings.TrimSpace(first(r.URL, r.Link))
		if !strings.HasPrefix(strings.ToLower(u), "http://") && !strings.HasPrefix(strings.ToLower(u), "https://") {
			continue
		}
		key := strings.ToLower(strings.TrimRight(u, "/"))
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, searchCandidate{
			Title: first(r.Title, r.Name, "Result"), URL: u,
			Host: hostOf(u), Snippet: ai.CutUTF16(first(r.KeyPoints, r.Content, r.Snippet, r.Description), 280),
		})
	}
	return out
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

func rankCandidates(in []searchCandidate, query string) []searchCandidate {
	person := isPersonOsintQuery(query)
	for i := range in {
		host := in[i].Host
		blob := strings.ToLower(in[i].Title + " " + in[i].Snippet + " " + in[i].URL)
		score := 0
		if preferredHost(host) {
			score += 25
		}
		if strings.Contains(host, "youtube.com") || strings.Contains(host, "tiktok.com") || strings.Contains(host, "instagram.com") || strings.Contains(host, "facebook.com") || strings.Contains(host, "twitter.com") {
			score -= 90
		}
		if strings.Contains(host, "reddit.com") || strings.Contains(host, "pinterest.com") {
			score -= 20
		}
		if person && strings.Contains(host, "linkedin.com") {
			score += 22
		}
		if rankDetailRe.MatchString(blob) {
			score += 14
		}
		if rankPenaltyRe.MatchString(blob) {
			score -= 16
		}
		if strings.HasSuffix(strings.Split(in[i].URL, "?")[0], ".pdf") {
			score += 4
		}
		score += len(in[i].Snippet) / 40
		in[i].score = score
	}
	sort.SliceStable(in, func(i, j int) bool { return in[i].score > in[j].score })
	return in
}

func formatSearchContext(results []gatewaySearchResult, query string) string {
	candidates := rankCandidates(extractSearchCandidates(results), query)
	if len(candidates) == 0 {
		return "No useful web results found."
	}
	if len(candidates) > searchContextResults {
		candidates = candidates[:searchContextResults]
	}
	// Reserve the promised candidate hints first, so a near-budget SERP cannot
	// truncate them away, then fit the result/snippet body into the remainder.
	hints := ""
	if len(candidates) > 0 {
		var hb strings.Builder
		hb.WriteString("Candidate pages to read (HINTS ONLY - you pick with web_fetch; match user entity/intent):")
		for i, c := range candidates {
			if i >= 6 {
				break
			}
			fmt.Fprintf(&hb, "\n%d. %s | %s", i+1, c.Title, c.URL)
		}
		hb.WriteString("\nIf none match the user subject, web_search again with tighter quotes/context instead of fetching a wrong entity.")
		hints = hb.String()
	}
	baseBudget := searchContextBudget - ai.UTF16Len(hints) - 2
	if baseBudget < 0 {
		baseBudget = 0
	}
	fixed := make([]string, len(candidates))
	for i, c := range candidates {
		fixed[i] = fmt.Sprintf("%d. %s\n   URL: %s", i+1, c.Title, c.URL)
	}
	fixedText := strings.Join(fixed, "\n\n")
	labelLen := len(candidates) * len("\n   Key points: ")
	snippetBudget := (baseBudget - ai.UTF16Len(fixedText) - labelLen) / len(candidates)
	if snippetBudget < 0 {
		snippetBudget = 0
	}
	var sb strings.Builder
	for i, c := range candidates {
		if i > 0 {
			sb.WriteString("\n\n")
		}
		sb.WriteString(fixed[i])
		if snippet := ai.CutUTF16(c.Snippet, snippetBudget); snippet != "" {
			sb.WriteString("\n   Key points: " + snippet)
		}
	}
	out := ai.CutUTF16(sb.String(), baseBudget)
	if hints != "" {
		if out != "" {
			out += "\n\n"
		}
		out += hints
	}
	return ai.CutUTF16(out, searchContextBudget)
}
