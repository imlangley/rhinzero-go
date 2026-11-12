// util_http.go — the default fetch seams for the utility commands. GETs go
// through the installed SSRF-safe fetcher (ai/tools.SafeFetch: public-URL
// validation, per-hop redirect re-validation, dial-time public-IP pin, bounded
// body). POSTs use their own small client because they are multipart uploads
// with the provider key in the query string; it upholds the SAME policy —
// URL validation up front, per-hop redirect re-validation, and a dial-time
// pin to a validated public IP — so the key can never reach a private or
// rebound host. Tests replace these funcs on utilDeps and stay fully offline.
package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

// httpTimeout caps every provider call (v1 fetchGuards defaults). It bounds the
// DNS lookup too: ValidatePublicURL resolves the provider host, so it must run
// under this deadline so a non-resolving or slow host cannot hang the handler.
const httpTimeout = 30 * time.Second

// maxUploadResponse bounds the provider's JSON/text reply, rejecting a body
// larger than the cap instead of silently truncating it.
const maxUploadResponse = 1 << 20

// maxUploadBody bounds the assembled multipart request body. v1 uploaders send
// the media buffer as-is; this caps what one upload may hold/transmit.
const maxUploadBody = 16 << 20

// httpGetBounded GETs url with a content-type filter + size bound. The URL and
// every redirect hop are SSRF-validated, the connection is pinned to a
// validated public IP, and the body is capped exactly (a body over maxBytes is
// an error, never a silent truncation) — v1 fetchPublicBoundedBuffer +
// fetchPublicImageBuffer.
func httpGetBounded(ctx context.Context, rawURL string, maxBytes int64, acceptRe *regexp.Regexp) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()
	data, _, err := tools.SafeFetch(ctx, nil, rawURL, int(maxBytes))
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

// httpPostForm POSTs the multipart form and returns the body (v1
// fetchWithTimeout uploaders). The provider URL is validated under the call
// deadline, the body is capped before assembly, the client pins DNS at dial
// time and re-validates every redirect, and the response is bounded.
func httpPostForm(ctx context.Context, rawURL string, form *formBody) ([]byte, error) {
	// DNS deadline: ValidatePublicURL resolves the provider host, so it must
	// run under a deadline — a non-resolving or slow host cannot hang here.
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()
	// Fail fast on an already-canceled/deadline ctx (mirrors tools.SafeFetch):
	// no request is built once the caller's timer is done.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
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
		// NewRequest wraps parse failures in *url.Error, which echoes the raw
		// URL (query/key); report a generic cause with no URL. Context is
		// already checked above, so no context error can occur here.
		return nil, errors.New("upload: invalid request URL")
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := uploadClient().Do(req)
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
		return nil, fmt.Errorf("upload response exceeded %d bytes", maxUploadResponse)
	}
	return out, nil
}

var (
	uploadClientOnce sync.Once
	uploadHTTPClient *http.Client
)

// uploadClient is the shared POST client: a small fixed provider set, so one
// client with connection reuse is appropriate (unlike SafeFetch's per-call
// clone for arbitrary URLs). Its transport pins DNS at dial time and its
// redirect policy re-validates every hop.
func uploadClient() *http.Client {
	uploadClientOnce.Do(func() {
		uploadHTTPClient = &http.Client{
			Transport:     uploadTransport(),
			CheckRedirect: uploadRedirectPolicy,
		}
	})
	return uploadHTTPClient
}

// uploadRedirectPolicy bounds redirects and refuses ANY change of origin
// (scheme or host) on the keyed upload. The provider key rides the query
// string and the multipart body carries the media; a redirect to a different
// origin — even a public one, and even a 301/302 that drops the body — could
// replay the key or route data off the operator's host. Same-origin hops are
// still re-validated through the shared SSRF guard.
func uploadRedirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) >= tools.MaxRedirectHops {
		return fmt.Errorf("redirect chain exceeded %d hops", tools.MaxRedirectHops)
	}
	prev := via[len(via)-1]
	if !sameOrigin(prev.URL, req.URL) {
		// No URL/host echo: the target could carry the key in its query.
		return errors.New("upload redirect refused: origin changed (key must not leave the provider host)")
	}
	_, err := tools.ValidatePublicURL(req.Context(), req.URL.String(), nil)
	return err
}

// uploadTransport returns a transport whose dial is pinned to a validated
// public IP (the same policy tools.SafeFetch applies to GETs; tools' own
// transport wiring is unexported, but the BlockedIP predicate is shared so no
// weaker address check is cloned). An env proxy is dropped and any custom TLS
// dial is cleared so net/http performs its own SNI-verified handshake over the
// pinned socket.
func uploadTransport() http.RoundTripper {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return http.DefaultTransport
	}
	c := base.Clone() // clone before wrapping: never mutate the shared transport
	c.Proxy = nil
	c.DialTLS = nil
	c.DialTLSContext = nil
	c.DialContext = pinnedDialContext(&net.Dialer{Timeout: httpTimeout})
	return c
}

// pinnedDialContext resolves the target host at connect time, refuses it if ANY
// address is non-public, and dials the validated IP rather than the hostname —
// closing the DNS-rebinding gap between URL validation and the TCP connect.
func pinnedDialContext(d *net.Dialer) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if ip := net.ParseIP(host); ip != nil {
			if tools.BlockedIP(ip) {
				return nil, fmt.Errorf("tools: %q blocked: %w", host, tools.ErrPrivateAddress)
			}
			return d.DialContext(ctx, network, addr)
		}
		addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(addrs) == 0 {
			return nil, fmt.Errorf("tools: %q: no addresses: %w", host, tools.ErrPrivateAddress)
		}
		for _, a := range addrs {
			if tools.BlockedIP(a.IP) {
				return nil, fmt.Errorf("tools: %q resolves to blocked address %q: %w", host, a.IP, tools.ErrPrivateAddress)
			}
		}
		var lastErr error
		for _, a := range addrs {
			conn, derr := d.DialContext(ctx, network, net.JoinHostPort(a.IP.String(), port))
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		return nil, lastErr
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
