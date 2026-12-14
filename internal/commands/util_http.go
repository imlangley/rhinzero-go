// util_http.go — the default fetch seams for the utility commands. GETs go
// through the installed SSRF-safe fetcher (ai/tools.SafeFetch: public-URL
// validation, per-hop redirect re-validation, dial-time public-IP pin, bounded
// body). POSTs use their own small client because they are multipart uploads
// with the provider key in the query string; its transport comes from the same
// shared factory (ai/tools.NewPublicHTTPClient), and its redirect policy is
// stricter still — it refuses any origin change so the key cannot be replayed
// to another host. Tests replace these funcs on utilDeps and stay offline.
package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/media"
)

// httpTimeout caps every provider call (v1 fetchGuards defaults). It bounds the
// DNS lookup too: ValidatePublicURL resolves the provider host, so it must run
// under this deadline so a non-resolving or slow host cannot hang the handler.
const httpTimeout = 30 * time.Second

// maxUploadResponse bounds the provider's JSON/text reply, rejecting a body
// larger than the cap instead of silently truncating it.
const maxUploadResponse = 1 << 20

// maxUploadBody bounds the assembled multipart request body. v1 uploaders send
// the media buffer as-is; this caps what one upload may hold/transmit. It stays
// below the shared inline cap on purpose: the body is assembled into a second
// in-memory copy (bytes.Buffer below), so a 100 MB payload would peak at ~2x
// that on a 512 MiB service. Raise only with a streaming body, not a bigger int.
const maxUploadBody = media.MaxMultipartBytes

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

// httpPostForm POSTs the multipart form and returns the body (v1
// fetchWithTimeout uploaders). The provider URL is validated under the call
// deadline, the body is capped before assembly, the client pins DNS at dial
// time and re-validates every redirect, and the response is bounded.
func httpPostForm(ctx context.Context, rawURL string, form *formBody) ([]byte, error) {
	return httpPostFormVia(ctx, nil, nil, rawURL, form)
}

type multipartSize int64

func (s *multipartSize) Write(p []byte) (int, error) {
	*s += multipartSize(len(p))
	return len(p), nil
}

func writeMultipart(w *multipart.Writer, form *formBody) error {
	for _, f := range form.Fields {
		var part io.Writer
		var err error
		if f.FileName == "" {
			part, err = w.CreateFormField(f.Name)
		} else {
			part, err = w.CreateFormFile(f.Name, f.FileName)
		}
		if err != nil {
			return fmt.Errorf("form field %s: %w", f.Name, err)
		}
		if _, err := part.Write(f.Data); err != nil {
			return fmt.Errorf("form field %s write: %w", f.Name, err)
		}
	}
	return w.Close()
}

// httpPostFormVia is httpPostForm with optional per-instance seams; nil for both
// keeps the production keyed-upload client and every guard.
func httpPostFormVia(ctx context.Context, client *http.Client, lookup tools.LookupFunc, rawURL string, form *formBody) ([]byte, error) {
	// DNS deadline: ValidatePublicURL resolves the provider host, so it must
	// run under a deadline — a non-resolving or slow host cannot hang here.
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()
	// Fail fast on an already-canceled/deadline ctx (mirrors tools.SafeFetch):
	// no request is built once the caller's timer is done.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := tools.ValidatePublicURL(ctx, rawURL, lookup); err != nil {
		return nil, err
	}

	// Count real boundaries and escaped headers without copying the payload.
	var bodyLen multipartSize
	probe := multipart.NewWriter(&bodyLen)
	if err := writeMultipart(probe, form); err != nil {
		return nil, err
	}
	if bodyLen > maxUploadBody {
		return nil, fmt.Errorf("upload exceeds buffer: %w", media.TooLarge(uint64(bodyLen), maxUploadBody))
	}

	body := &bytes.Buffer{}
	body.Grow(int(bodyLen))
	writer := multipart.NewWriter(body)
	if err := writer.SetBoundary(probe.Boundary()); err != nil {
		return nil, err
	}
	if err := writeMultipart(writer, form); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, body)
	if err != nil {
		// NewRequest wraps parse failures in *url.Error, which echoes the raw
		// URL (query/key); report a generic cause with no URL. Context is
		// already checked above, so no context error can occur here.
		return nil, errors.New("upload: invalid request URL")
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := uploadClientFor(client, lookup).Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", sanitizeFetchError(err))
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
		return nil, fmt.Errorf("upload response too large: %w", media.AtLeast(uint64(len(out)), maxUploadResponse))
	}
	return out, nil
}

var (
	uploadClientOnce sync.Once
	uploadHTTPClient *http.Client
)

// uploadClient is the shared POST client: a small fixed provider set, so one
// long-lived client with connection reuse is appropriate (unlike SafeFetch's
// per-call clone for arbitrary URLs). The transport comes from the shared
// factory (tools.NewPublicHTTPClient), which clones on a dial-time public-IP
// pin with no proxy or custom TLS dial; the redirect policy is then replaced
// with this seam's stricter credential policy, which still re-validates each
// hop's publicness. The factory's cloned idle pool lives as long as this
// process-wide client.
func uploadClient() *http.Client {
	uploadClientOnce.Do(func() {
		c := tools.NewPublicHTTPClient(nil)
		c.CheckRedirect = uploadRedirectPolicy
		uploadHTTPClient = c
	})
	return uploadHTTPClient
}

// uploadClientFor is uploadClient with an optional per-instance base client
// (Deps.ProviderHTTPClient). base == nil keeps the process-wide production
// client; otherwise the same SSRF factory clones the injected client and this
// seam's same-origin redirect policy is applied, so the key can never leave the
// provider host and the body/response caps are unchanged.
func uploadClientFor(base *http.Client, lookup tools.LookupFunc) *http.Client {
	if base == nil && lookup == nil {
		return uploadClient()
	}
	c := tools.NewPublicHTTPClientWithLookup(base, lookup)
	c.CheckRedirect = uploadRedirectPolicyFor(lookup)
	return c
}

// uploadRedirectPolicy bounds redirects and refuses ANY change of origin
// (scheme or host) on the keyed upload. The provider key rides the query
// string and the multipart body carries the media; a redirect to a different
// origin — even a public one, and even a 301/302 that drops the body — could
// replay the key or route data off the operator's host. Same-origin hops are
// still re-validated through the shared SSRF guard.
func uploadRedirectPolicy(req *http.Request, via []*http.Request) error {
	return uploadRedirectPolicyFor(nil)(req, via)
}

// uploadRedirectPolicyFor is uploadRedirectPolicy resolved with lookup; nil is
// the system resolver. The origin check and the block decision are unchanged.
func uploadRedirectPolicyFor(lookup tools.LookupFunc) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= tools.MaxRedirectHops {
			return fmt.Errorf("redirect chain exceeded %d hops", tools.MaxRedirectHops)
		}
		prev := via[len(via)-1]
		if !sameOrigin(prev.URL, req.URL) {
			// No URL/host echo: the target could carry the key in its query.
			return errors.New("upload redirect refused: origin changed (key must not leave the provider host)")
		}
		_, err := tools.ValidatePublicURL(req.Context(), req.URL.String(), lookup)
		return err
	}
}

// sameOrigin compares scheme and host (hostname:port) case-insensitively. A
// redirect that changes either is a different origin and must not receive the
// keyed upload.
func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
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
