// util_http.go — the default fetch seams for the utility commands. GETs go
// through the installed SSRF-safe fetcher (ai/tools.SafeFetch: public-URL
// validation, per-hop redirect re-validation, dial-time public-IP pin, bounded
// body). Tests replace these funcs on utilDeps and stay offline.
package commands

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/media"
)

// httpTimeout caps every provider call (v1 fetchGuards defaults). It bounds the
// DNS lookup too: ValidatePublicURL resolves the provider host, so it must run
// under this deadline so a non-resolving or slow host cannot hang the handler.
const httpTimeout = 30 * time.Second

// httpGetBounded GETs url with a content-type filter + size bound. The URL and
// every redirect hop are SSRF-validated, the connection is pinned to a
// validated public IP, and the body is capped exactly (a body over maxBytes is
// an error, never a silent truncation) — v1 fetchPublicBoundedBuffer +
// fetchPublicImageBuffer.
func httpGetBounded(ctx context.Context, rawURL string, maxBytes int64, acceptRe *regexp.Regexp) ([]byte, error) {
	return httpGetBoundedVia(ctx, nil, nil, rawURL, maxBytes, acceptRe)
}

// httpGetBoundedVia is httpGetBounded with optional per-instance seams
// (Deps.ProviderHTTPClient/ProviderLookup). nil for both keeps the production
// behaviour; the URL/redirect guards and the exact body cap are the same either
// way, and an injected lookup still has every address checked by the block list.
func httpGetBoundedVia(ctx context.Context, client *http.Client, lookup tools.LookupFunc, rawURL string, maxBytes int64, acceptRe *regexp.Regexp) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()
	data, _, err := tools.SafeFetchWithLookup(ctx, client, rawURL, int(maxBytes), lookup)
	if err != nil {
		// SafeFetch already strips *url.Error from transport failures (no
		// query/key leak); unwrap defensively so this seam never forwards one.
		return nil, sanitizeFetchError(err)
	}
	// SafeFetch owns status/size/redirect policy; the content-type filter is
	// this seam's own (v1 assertContentType).
	if acceptRe != nil {
		if ct := http.DetectContentType(data); !acceptRe.MatchString(ct) {
			return nil, fmt.Errorf("unexpected content-type %q", ct)
		}
	}
	return data, nil
}

// httpGetUA GETs url with a caller-supplied User-Agent. It shares the same
// SSRF policy as httpGetBounded (URL and every redirect hop validated, dial
// pinned to a validated public IP, exact body cap) through the same
// tools.NewPublicHTTPClient factory — no separate/unsafe client.
func httpGetUA(ctx context.Context, rawURL, ua string, maxBytes int64) ([]byte, error) {
	return httpGetUAVia(ctx, nil, nil, rawURL, ua, maxBytes)
}

// httpGetUAVia is httpGetUA with optional per-instance seams; nil for both keeps
// the production client and every guard.
func httpGetUAVia(ctx context.Context, client *http.Client, lookup tools.LookupFunc, rawURL, ua string, maxBytes int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cleaned, err := tools.ValidatePublicURL(ctx, rawURL, lookup)
	if err != nil {
		return nil, err
	}
	client = tools.NewPublicHTTPClientWithLookup(client, lookup)
	if tr, ok := client.Transport.(*http.Transport); ok {
		defer tr.CloseIdleConnections()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cleaned.String(), nil)
	if err != nil {
		// NewRequest echoes the URL on parse failure; the URL is provider-owned
		// but keep the error generic anyway.
		return nil, errors.New("fetch: invalid request URL")
	}
	req.Header.Set("User-Agent", ua)
	resp, err := client.Do(req)
	if err != nil {
		return nil, sanitizeFetchError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return nil, media.TooLarge(uint64(resp.ContentLength), maxBytes)
	}
	data, err := media.ReadBounded(ctx, resp.Body, maxBytes)
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	return data, nil
}

// sanitizeFetchError unwraps net/http's *url.Error so its echoed URL — which
// carries the provider query key — never reaches a log or an error string. It
// loops because a transport failure can nest several *url.Error values; the
// innermost cause is preserved so errors.Is still matches context and
// ErrPrivateAddress (tools.SafeFetch does the same for GETs).
func sanitizeFetchError(err error) error {
	for {
		var uerr *url.Error
		if !errors.As(err, &uerr) || uerr.Err == nil {
			return err
		}
		err = uerr.Err
	}
}
