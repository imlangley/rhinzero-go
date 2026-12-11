// mediafire.go — the bounded MediaFire landing-page scraper (v1
// toolkit/downloaders/mediafire.js#mediafireDl). It only parses a page that
// the command layer fetched through the SSRF-safe GET seam; network, caps and
// the document send stay in internal/commands. Keeping this pure makes the
// scrape testable with a fixture and keeps the download package free of HTTP.
package download

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// MediaFireMaxHTMLBytes bounds one MediaFire landing page read
// (v1 MAX_MEDIAFIRE_HTML_BYTES).
const MediaFireMaxHTMLBytes = 2 << 20

// Scrape errors. Messages never echo the page URL (it can carry a share token)
// and are safe to log.
var (
	ErrMediaFireNoDownload = errors.New("mediafire: download button not found")
	ErrMediaFireNoLink     = errors.New("mediafire: scrambled download url not found")
	ErrMediaFireBadLink    = errors.New("mediafire: unsafe download url")
	ErrMediaFireTooLarge   = errors.New("mediafire: page exceeds the html cap")
)

var (
	mediaFireButtonTagRe = regexp.MustCompile(`(?is)<[a-z][^>]*\bid\s*=\s*["']?downloadButton["']?[^>]*>`)
	mediaFireLabelTagRe  = regexp.MustCompile(`(?is)<[a-z][^>]*\bclass\s*=\s*["'][^"']*\bdl-btn-label\b[^"']*["'][^>]*>`)
	mediaFireSizeRe      = regexp.MustCompile(`(?i)([\d.,]+)\s*(B|KB|MB|GB|TB)`)
	mediaFireThousandsRe = regexp.MustCompile(`^\d{1,3}(,\d{3})+$`)
	mediaFireParenRe     = regexp.MustCompile(`\(([^)]*)\)`)
)

// The three attributes ParseMediaFireHTML reads; compiled once, like the tag
// regexes above, instead of per htmlAttr call.
var (
	mediaFireScrambledURLAttrRe = regexp.MustCompile(`(?is)\bdata-scrambled-url\s*=\s*["']([^"']*)["']`)
	mediaFireHrefAttrRe         = regexp.MustCompile(`(?is)\bhref\s*=\s*["']([^"']*)["']`)
	mediaFireTitleAttrRe        = regexp.MustCompile(`(?is)\btitle\s*=\s*["']([^"']*)["']`)
)

// MediaFireFile is one scraped direct-download descriptor (v1 mediafireDl's
// return shape). Mime is the bare lowercased extension, like v1's
// `fileName.split(".").pop()`; SizeBytes is 0 when the page had no parseable
// size.
type MediaFireFile struct {
	Title     string
	Size      string
	SizeBytes int64
	Mime      string
	Link      string
}

// ParseMediaFireHTML extracts the #downloadButton descriptor from a landing
// page. The scrambled URL is standard base64; a plain public href on the same
// button is the fallback pinned by the task. A missing button/link and a
// non-public/credentialed link are distinct errors so the caller can fail
// closed without guessing.
func ParseMediaFireHTML(page []byte) (MediaFireFile, error) {
	// Enforce the cap in the parser too, so a caller that bypassed the fetch
	// bound cannot make this scan an unbounded buffer.
	if len(page) > MediaFireMaxHTMLBytes {
		return MediaFireFile{}, ErrMediaFireTooLarge
	}
	tag := mediaFireButtonTagRe.Find(page)
	if len(tag) == 0 {
		return MediaFireFile{}, ErrMediaFireNoDownload
	}
	tagText := string(tag)

	link := strings.TrimSpace(htmlAttr(tagText, mediaFireScrambledURLAttrRe))
	if link != "" {
		decoded, err := decodeMediaFireScrambled(link)
		if err != nil {
			return MediaFireFile{}, err
		}
		link = decoded
	} else {
		link = strings.TrimSpace(htmlAttr(tagText, mediaFireHrefAttrRe))
	}
	if link == "" {
		return MediaFireFile{}, ErrMediaFireNoLink
	}
	if err := validateMediaFireLink(link); err != nil {
		return MediaFireFile{}, err
	}

	title := ""
	if label := mediaFireLabelTagRe.Find(page); len(label) > 0 {
		title = strings.TrimSpace(htmlAttr(string(label), mediaFireTitleAttrRe))
	}
	if title == "" {
		title = "Unknown file"
	}

	size := "Unknown size"
	if idx := bytes.Index(page, tag); idx >= 0 {
		rest := page[idx+len(tag):]
		if end := bytes.IndexByte(rest, '<'); end >= 0 {
			if m := mediaFireParenRe.FindSubmatch(rest[:end]); m != nil {
				size = strings.TrimSpace(string(m[1]))
			}
		}
	}
	sizeBytes, _ := ParseMediaFireSize(size)

	mime := ""
	if i := strings.LastIndex(title, "."); i >= 0 && i+1 < len(title) {
		mime = strings.ToLower(title[i+1:])
	}
	return MediaFireFile{Title: title, Size: size, SizeBytes: sizeBytes, Mime: mime, Link: link}, nil
}

// ParseMediaFireSize ports v1's parseSizeBytes: decimal handling differs per
// locale ("1,234.5" vs "1,5"), units are binary powers, and an unparseable
// string reports false instead of a bogus size.
func ParseMediaFireSize(text string) (int64, bool) {
	m := mediaFireSizeRe.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return 0, false
	}
	raw := m[1]
	var normalized string
	switch {
	case strings.Contains(raw, ".") && strings.Contains(raw, ","):
		normalized = strings.ReplaceAll(raw, ",", "")
	case strings.Contains(raw, ",") && mediaFireThousandsRe.MatchString(raw):
		normalized = strings.ReplaceAll(raw, ",", "")
	default:
		normalized = strings.ReplaceAll(raw, ",", ".")
	}
	value, err := strconv.ParseFloat(normalized, 64)
	if err != nil || math.IsInf(value, 0) || math.IsNaN(value) || value <= 0 {
		return 0, false
	}
	unit := strings.ToUpper(m[2])
	power := map[string]int{"B": 0, "KB": 1, "MB": 2, "GB": 3, "TB": 4}[unit]
	bytes := value * math.Pow(1024, float64(power))
	// Reject a value that overflows int64 (or rounds to 0) instead of letting
	// int64() wrap to a negative size the caller would read as "small".
	if math.IsInf(bytes, 0) || math.IsNaN(bytes) || bytes >= math.MaxInt64 || bytes < 1 {
		return 0, false
	}
	return int64(math.Round(bytes)), true
}

func decodeMediaFireScrambled(value string) (string, error) {
	clean := strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', '\t', ' ':
			return -1
		}
		return r
	}, value)
	decoded, err := base64.StdEncoding.DecodeString(clean)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(clean)
	}
	if err != nil {
		return "", fmt.Errorf("%w: scrambled url is not base64", ErrMediaFireNoLink)
	}
	return strings.TrimSpace(string(decoded)), nil
}

// validateMediaFireLink enforces the trust boundary on the decoded link: only
// public http(s), no embedded credentials. The actual fetch still runs through
// the SSRF-safe client with a per-hop re-check.
func validateMediaFireLink(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return fmt.Errorf("%w: unparseable or hostless", ErrMediaFireBadLink)
	}
	if u.User != nil {
		return fmt.Errorf("%w: embedded credentials", ErrMediaFireBadLink)
	}
	if s := strings.ToLower(u.Scheme); s != "http" && s != "https" {
		return fmt.Errorf("%w: scheme %q", ErrMediaFireBadLink, s)
	}
	return nil
}

// htmlAttr reads one double- or single-quoted attribute from a start tag using
// a precompiled attribute regexp. It is deliberately small: the MediaFire page
// is untrusted, so it only looks at the tag it was given. Unquoted attribute
// values are not supported (the real page always quotes them); the button regex
// tolerates an unquoted id, but the value regexes do not.
func htmlAttr(tag string, re *regexp.Regexp) string {
	if m := re.FindStringSubmatch(tag); m != nil {
		return html.UnescapeString(m[1])
	}
	return ""
}
