// util_http.go — the default fetch seams for the utility commands. GETs go
// through the installed SSRF-safe fetcher (ai/tools.SafeFetch: public-URL
// validation, per-hop redirect re-validation, bounded body). POSTs are
// bounded, TLS-verified, and re-validate every redirect target because the
// upload API keys ride the query string and must never reach an arbitrary
// host. Tests replace these funcs on utilDeps and stay fully offline.
package commands

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

// httpTimeout caps every provider call (v1 fetchGuards defaults). It bounds the
// DNS lookup too: ValidatePublicURL is called under this deadline so a
// non-resolving provider host cannot hang the handler.
const httpTimeout = 30 * time.Second

// maxUploadResponse bounds the provider's JSON/text reply, rejecting a body
// larger than the cap instead of silently truncating it.
const maxUploadResponse = 1 << 20

// maxUploadBody bounds the assembled multipart request body. v1 uploaders send
// the media buffer as-is; this caps what one upload may hold/transmit.
const maxUploadBody = 16 << 20

// httpGetBounded GETs url with a content-type filter + size bound. The URL and
// every redirect hop are SSRF-validated and the body is capped exactly (a body
// over maxBytes is an error, never a silent truncation) — v1
// fetchPublicBoundedBuffer + fetchPublicImageBuffer.
func httpGetBounded(ctx context.Context, rawURL string, maxBytes int64, acceptRe *regexp.Regexp) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()
	data, _, err := tools.SafeFetch(ctx, nil, rawURL, int(maxBytes))
	if err != nil {
		return nil, err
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

// httpPostForm POSTs the multipart form and returns the body (v1
// fetchWithTimeout uploaders). The provider URL is validated up front and the
// redirect policy re-validates each hop, so a provider redirect can never
// carry the key to a private or unexpected host. The response is bounded and
// an over-size body is rejected, not truncated.
func httpPostForm(ctx context.Context, rawURL string, form *formBody) ([]byte, error) {
	// DNS deadline: ValidatePublicURL resolves the provider host, so it must
	// run under a deadline — a non-resolving or slow host cannot hang here.
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()
	if _, err := tools.ValidatePublicURL(ctx, rawURL, nil); err != nil {
		return nil, err
	}

	// Multipart body cap: reject before assembling a body over the bound,
	// never truncate a media upload.
	var bodyLen int64
	for _, f := range form.Fields {
		bodyLen += int64(len(f.Data)) + int64(len(f.FileName)) + int64(len(f.Name)) + 256
	}
	if bodyLen > maxUploadBody {
		return nil, fmt.Errorf("upload body %d exceeds %d bytes", bodyLen, maxUploadBody)
	}

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	for _, f := range form.Fields {
		if f.FileName == "" {
			if err := writer.WriteField(f.Name, string(f.Data)); err != nil {
				return nil, fmt.Errorf("form field %s: %w", f.Name, err)
			}
			continue
		}
		part, err := writer.CreateFormFile(f.Name, f.FileName)
		if err != nil {
			return nil, fmt.Errorf("form file %s: %w", f.Name, err)
		}
		if _, err := part.Write(f.Data); err != nil {
			return nil, fmt.Errorf("form file %s write: %w", f.Name, err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("form close: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, body)
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := uploadClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxUploadResponse+1))
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	if len(out) > maxUploadResponse {
		return nil, fmt.Errorf("upload response exceeded %d bytes", maxUploadResponse)
	}
	return out, nil
}

// uploadClient is the POST client: TLS-verified by default, redirects bounded
// and re-validated against the SSRF guard on every hop. A fresh client per
// call keeps the policy local (never mutates a shared DefaultClient).
//
// A 307/308 preserves the method and body on the redirect, so the multipart
// blob (and any query-string key) would be replayed to the new host. The key
// must never reach a host other than the one the operator configured, so a
// cross-host 307/308 is refused outright; same-host redirects still
// re-validate through the SSRF guard.
func uploadClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= tools.MaxRedirectHops {
				return fmt.Errorf("redirect chain exceeded %d hops", tools.MaxRedirectHops)
			}
			if prev := via[len(via)-1]; is307or308(prev, req) && !sameHost(prev.URL, req.URL) {
				return fmt.Errorf("refusing cross-host %s redirect: upload key must not leave %s",
					req.Method, prev.URL.Host)
			}
			_, err := tools.ValidatePublicURL(req.Context(), req.URL.String(), nil)
			return err
		},
	}
}

// is307or308 reports whether req follows a 307/308 (method+body preserved) hop.
func is307or308(prev, req *http.Request) bool {
	// net/http fills req.Response for a redirect hop with the origin response.
	if req.Response == nil {
		return prev.Method == http.MethodPost && req.Method == http.MethodPost
	}
	return req.Response.StatusCode == http.StatusTemporaryRedirect ||
		req.Response.StatusCode == http.StatusPermanentRedirect
}

// sameHost compares host (hostname:port) case-insensitively.
func sameHost(a, b *url.URL) bool {
	return strings.EqualFold(a.Host, b.Host)
}
