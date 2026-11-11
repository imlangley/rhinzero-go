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
	"regexp"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

// httpTimeout caps every provider call (v1 fetchGuards defaults).
const httpTimeout = 30 * time.Second

// maxUploadResponse bounds the provider's JSON/text reply, rejecting a body
// larger than the cap instead of silently truncating it.
const maxUploadResponse = 1 << 20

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
	if _, err := tools.ValidatePublicURL(ctx, rawURL, nil); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()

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
func uploadClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= tools.MaxRedirectHops {
				return fmt.Errorf("redirect chain exceeded %d hops", tools.MaxRedirectHops)
			}
			_, err := tools.ValidatePublicURL(req.Context(), req.URL.String(), nil)
			return err
		},
	}
}
