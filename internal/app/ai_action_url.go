package app

import (
	"net/url"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func aiURLInSource(env ingest.Envelope, want string) bool {
	key := aiActionURLKey(want)
	if key == "" {
		return false
	}
	sources := append([]string(nil), env.URLs...)
	sources = append(sources, ingest.ExtractURLs(env.RawText)...)
	sources = append(sources, ingest.ExtractURLs(env.RawArgs)...)
	if env.Quoted != nil {
		sources = append(sources, env.Quoted.URLs...)
		sources = append(sources, ingest.ExtractURLs(env.Quoted.Text)...)
	}
	for _, source := range sources {
		if aiActionURLKey(source) == key {
			return true
		}
	}
	return false
}

// Unlike v1, retain resource queries: dropping ?v= would authorize another video.
func aiActionURLKey(raw string) string {
	if len(raw) > maxSourceURLSize {
		return ""
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "youtu.be" || host == "youtube.com" || strings.HasSuffix(host, ".youtube.com") {
		query.Del("si")
		for field := range query {
			if strings.HasPrefix(field, "utm_") {
				query.Del(field)
			}
		}
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	return u.Scheme + "://" + strings.ToLower(u.Host) + path + "?" + query.Encode()
}
