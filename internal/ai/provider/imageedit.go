package provider

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
)

// ── Image generation/editing (v1 services/media/rhinImageEdit.js) ───────────
//
// v1 does NOT use /chat/completions for images. It POSTs an OpenAI-images-shaped
// JSON body to `{RHIN_BASE_URL}/images/generations` (rhinImageEdit.js:315) and
// accepts either a JSON envelope (b64_json / base64 / image_base64, or a url to
// download through the SSRF guard) or a raw image body. This file ports that
// core contract; optional per-request generation fields and fallbacks are separate.

// Source defaults (v1 rhinImageEdit.js:22,29-60).
const (
	defaultImageEditModel  = "cx/gpt-5.5-image"
	defaultImageSize       = "auto"
	defaultImageQuality    = "low"
	defaultImageBackground = "auto"
	defaultImageDetail     = "low"
	defaultImageCodec      = "png"
	defaultImageResponse   = "json" // v1 default; wire sends b64_json unless "binary"
	defaultImageCompress   = 80
	defaultImageTimeout    = 95 * time.Second // IMAGE_REQUEST_TIMEOUT_MS default
)

// imageOptions is the resolved option set for one generation request. Field
// names mirror the env names consumed in internal/config.
type imageOptions struct {
	size        string
	quality     string
	background  string
	detail      string
	codec       string
	responseFmt string
	compression int
	maxOutput   int64 // decoded-image byte cap
}

// imageRequest is the /images/generations wire body (v1 rhinImageEdit.js:168-212).
// Only fields the source actually sends are present; no invented keys.
type imageRequest struct {
	Model            string   `json:"model"`
	Prompt           string   `json:"prompt"`
	N                int      `json:"n"`
	Size             string   `json:"size"`
	Quality          string   `json:"quality"`
	Background       string   `json:"background"`
	ImageDetail      string   `json:"image_detail"`
	OutputFmt        string   `json:"output_format"`
	Codec            string   `json:"codec"`
	RespFormat       string   `json:"response_format"`
	Compression      *int     `json:"output_compression,omitempty"`
	NegativePrompt   *string  `json:"negative_prompt,omitempty"`
	Seed             *int64   `json:"seed,omitempty"`
	PromptExtend     *bool    `json:"prompt_extend,omitempty"`
	PromptExtendMode *string  `json:"prompt_extend_mode,omitempty"`
	EnableThinking   *bool    `json:"enable_thinking,omitempty"`
	ThinkingMode     *bool    `json:"thinking_mode,omitempty"`
	Watermark        bool     `json:"watermark"`
	Image            string   `json:"image,omitempty"`
	ImageURL         string   `json:"image_url,omitempty"`
	Images           []string `json:"images,omitempty"`
}

// stableOptions builds the option set once from env, validating each enum to
// its source default so no arbitrary value is ever sent.
func stableOptions(env imageOptionEnv) imageOptions {
	fmt := env.responseFmt
	switch fmt { // v1:178 forces b64_json unless "binary" was chosen
	case "binary", "b64_json":
	default:
		fmt = "b64_json"
	}
	comp := env.compression
	if comp < 0 {
		comp = 0
	}
	if comp > 100 {
		comp = 100
	}
	return imageOptions{
		size:        env.size,
		quality:     env.quality,
		background:  env.background,
		detail:      env.detail,
		codec:       env.codec,
		responseFmt: fmt,
		compression: comp,
		maxOutput:   int64(env.maxOutputMB) << 20,
	}
}

// imageOptionEnv is the raw, already-validated option input from config.Env.
type imageOptionEnv struct {
	size, quality, background, detail, codec, responseFmt string
	compression, maxOutputMB                              int
}

// buildImageRequest assembles the payload exactly as v1 does. The source image
// (when present) is sent as a data URI under image/image_url/images; URL-first
// R2 upload of the source is the parent uploader's concern, so this port keeps
// the self-contained data-URI form and never invents a URL field.
func buildImageRequest(model, prompt string, img ai.MediaPart, o imageOptions, gen *ai.ImageGenerationOptions) imageRequest {
	req := imageRequest{
		Model:       model,
		Prompt:      prompt,
		N:           1,
		Size:        o.size,
		Quality:     o.quality,
		Background:  o.background,
		ImageDetail: o.detail,
		OutputFmt:   o.codec,
		Codec:       o.codec,
		RespFormat:  o.responseFmt,
		Watermark:   false, // v1:167 clean outputs unless explicitly requested
	}
	if gen != nil {
		if gen.Size != nil {
			req.Size = *gen.Size
		}
		req.NegativePrompt = gen.NegativePrompt
		req.Seed = gen.Seed
		req.PromptExtend = gen.PromptExtend
		req.PromptExtendMode = gen.PromptExtendMode
		req.EnableThinking = gen.EnableThinking
		req.ThinkingMode = gen.ThinkingMode
		if gen.Watermark != nil {
			req.Watermark = *gen.Watermark
		}
	}
	// v1:179-181 sends output_compression only for a non-PNG codec.
	if o.codec != "png" {
		c := o.compression
		req.Compression = &c
	}
	if img.URL != "" || len(img.Data) > 0 {
		uri := imageDataURI(img)
		req.Image = uri
		req.ImageURL = uri
		req.Images = []string{uri}
	}
	return req
}

// imageDataURI renders the source image as a data URI (v1 imageDataUri()):
// sniffed MIME, then base64.
func imageDataURI(img ai.MediaPart) string {
	if img.URL != "" {
		return img.URL
	}
	mime := img.MimeType
	if mime == "" {
		mime = http.DetectContentType(img.Data)
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(img.Data)
}

// imageResult is the JSON envelope v1 accepts: json.data[0] or json.result.data[0]
// with b64_json | base64 | image_base64 | url (v1:214-228).
type imageResult struct {
	Data []struct {
		B64JSON     string `json:"b64_json"`
		Base64      string `json:"base64"`
		ImageBase64 string `json:"image_base64"`
		URL         string `json:"url"`
	} `json:"data"`
	Result *struct {
		Data []struct {
			B64JSON     string `json:"b64_json"`
			Base64      string `json:"base64"`
			ImageBase64 string `json:"image_base64"`
			URL         string `json:"url"`
		} `json:"data"`
	} `json:"result"`
}

// jsonWireCap returns the byte cap for a base64 JSON envelope carrying an
// image whose decoded size is at most decodedMax. base64 expands 3 decoded
// bytes to 4 encoded characters, plus a small allowance for JSON structure and
// a trailing newline, so the envelope cannot be silently truncated.
func jsonWireCap(decodedMax int64) int64 {
	return decodedMax + decodedMax/3 + 1024
}

// decodeImageResult returns either inline bytes or an external URL to fetch.
// Exactly one of (data, url) is non-empty on success.
func decodeImageResult(body []byte, maxBytes int64) (data []byte, url string, err error) {
	var parsed imageResult
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, "", errors.New("provider: image response JSON was malformed")
	}
	items := parsed.Data
	if len(items) == 0 && parsed.Result != nil {
		items = parsed.Result.Data
	}
	if len(items) == 0 {
		return nil, "", errors.New("provider: image response carried no image data")
	}
	item := items[0]
	if b64 := firstNonEmpty(item.B64JSON, item.Base64, item.ImageBase64); b64 != "" {
		decoded, derr := decodeBase64Bounded(b64, maxBytes)
		if derr != nil {
			return nil, "", derr
		}
		return decoded, "", nil
	}
	if item.URL != "" {
		return nil, item.URL, nil
	}
	return nil, "", errors.New("provider: image response carried no image data")
}

// decodeBase64Bounded decodes a base64 image body, bounded to maxBytes of
// DECODED output. The encoded length is bounded first so the decoder never
// allocates at most maxBytes+2 for padding; the true decoded cap is checked after.
func decodeBase64Bounded(s string, maxBytes int64) ([]byte, error) {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, s)
	if s == "" {
		return nil, errors.New("provider: image response carried no image data")
	}
	// Bound the allocation before decoding. DecodedLen is ceil(n/4)*3, which
	// can exceed the true decoded length by up to 2 for a padded payload, so
	// allow that slack and let the post-decode check be authoritative.
	if int64(base64.StdEncoding.DecodedLen(len(s))) > maxBytes+2 {
		return nil, fmt.Errorf("provider: image exceeds %d bytes", maxBytes)
	}
	d, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(d) == 0 {
		return nil, errors.New("provider: image response base64 was invalid")
	}
	if int64(len(d)) > maxBytes {
		return nil, fmt.Errorf("provider: image exceeds %d bytes", maxBytes)
	}
	return d, nil
}

// validateResultImage confirms the bytes are a bounded, decodable image and
// returns the sniffed MIME; the declared MIME is never trusted.
func validateResultImage(data []byte, maxBytes int64) (string, error) {
	if len(data) == 0 {
		return "", errors.New("provider: image response carried no image data")
	}
	if int64(len(data)) > maxBytes {
		return "", fmt.Errorf("provider: image exceeds %d bytes", maxBytes)
	}
	mime := http.DetectContentType(data[:min(len(data), 512)])
	switch mime {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
	default:
		return "", errors.New("provider: image response was not a supported image")
	}
	if _, _, err := mediaimage.DecodeBounded(bytes.NewReader(data), maxBytes, 4096); err != nil {
		return "", errors.New("provider: image response was not a decodable image")
	}
	return mime, nil
}

// generateImage sends one /images/generations request and returns bounded bytes.
// The timeout is owned here (v1 IMAGE_REQUEST_TIMEOUT_MS): the caller's context
// is wrapped, so a background root context cannot hang the request forever.
func (c *Client) generateImage(ctx context.Context, model, prompt string, img ai.MediaPart, gen *ai.ImageGenerationOptions) (ai.ImageEditResponse, error) {
	opts := c.imageOpts
	payload := buildImageRequest(model, prompt, img, opts, gen)
	body, err := json.Marshal(payload)
	if err != nil {
		return ai.ImageEditResponse{}, errors.New("provider: image request encode failed")
	}
	timeout := c.imageTimeout
	if timeout <= 0 {
		timeout = defaultImageTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := ctx.Err(); err != nil { // fail before any effect
		return ai.ImageEditResponse{}, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/images/generations", bytes.NewReader(body))
	if err != nil {
		return ai.ImageEditResponse{}, errors.New("provider: image request build failed")
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	httpReq.Header.Set("User-Agent", "rhinzero-go")

	resp, err := c.http.Do(httpReq)
	if err != nil {
		// Preserve the cause (errors.Is/As) but never echo the request URL/key.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ai.ImageEditResponse{}, fmt.Errorf("provider: image request: %w", ctxErr)
		}
		return ai.ImageEditResponse{}, errCause("provider: image request failed", err)
	}
	defer resp.Body.Close()

	contentType := resp.Header.Get("Content-Type")
	isJSON := strings.Contains(strings.ToLower(contentType), "application/json")
	// Separate wire caps: a raw image is bounded by the decoded cap, but the
	// base64 JSON envelope is ~4/3 larger, so IT needs the larger cap. Both use
	// max+1 so a payload one byte over the real bound is detectable without a
	// second read. The decoded image is still bounded by opts.maxOutput later.
	wireCap := opts.maxOutput
	if isJSON {
		wireCap = jsonWireCap(opts.maxOutput)
	}
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, wireCap+1))
	if rerr != nil {
		// Retain the cause/cancellation for errors.Is; Error() stays generic.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ai.ImageEditResponse{}, fmt.Errorf("provider: image response read: %w", ctxErr)
		}
		return ai.ImageEditResponse{}, errCause("provider: image response read failed", rerr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// v1 never surfaces the body; a 4xx can echo keys/prompts.
		return ai.ImageEditResponse{}, &imageHTTPError{
			status: resp.StatusCode,
			err:    fmt.Errorf("provider: image request failed: HTTP %d", resp.StatusCode),
		}
	}
	if int64(len(raw)) > wireCap {
		return ai.ImageEditResponse{}, fmt.Errorf("provider: image response exceeds %d bytes", wireCap)
	}

	if !isJSON {
		// Raw image body (v1:339-341).
		mime, verr := validateResultImage(raw, opts.maxOutput)
		if verr != nil {
			return ai.ImageEditResponse{}, verr
		}
		return ai.ImageEditResponse{Data: raw, MimeType: mime}, nil
	}

	data, url, derr := decodeImageResult(raw, opts.maxOutput)
	if derr != nil {
		return ai.ImageEditResponse{}, derr
	}
	if url != "" {
		// v1 downloads the URL via its public SSRF guard. Fetch through the same
		// installed guard: public http(s) only, redirects re-validated per hop,
		// bounded bytes. Provider-relative URLs are resolved against baseURL.
		fetched, ferr := c.fetchResultURL(ctx, url, opts.maxOutput)
		if ferr != nil {
			return ai.ImageEditResponse{}, ferr
		}
		data = fetched
	}
	mime, verr := validateResultImage(data, opts.maxOutput)
	if verr != nil {
		return ai.ImageEditResponse{}, verr
	}
	return ai.ImageEditResponse{Data: data, MimeType: mime}, nil
}

// fetchResultURL resolves a possibly provider-relative URL against baseURL and
// fetches it through tools.SafeFetch (public-only, per-hop redirect guard, byte
// cap). It never forwards this provider's bearer credential to the target, so a
// cross-origin result URL cannot exfiltrate the key.
func (c *Client) fetchResultURL(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error) {
	target := rawURL
	if !strings.Contains(rawURL, "://") {
		target = c.baseURL + "/" + strings.TrimLeft(rawURL, "/")
	}
	data, _, err := aitools.SafeFetch(ctx, c.fetchClient, target, int(maxBytes))
	if err != nil {
		return nil, errCause("provider: image result fetch failed", err)
	}
	return data, nil
}

// errCause wraps an error with a generic message while preserving the cause
// chain, so errors.Is/As still work. Error() returns only the generic message:
// a raw cause may be a *url.Error embedding the provider URL, query string or
// API key, and must never be printed. The cause stays reachable via Unwrap.
func errCause(msg string, cause error) error {
	return fmt.Errorf("%s: %w", msg, &scrubbedErr{err: cause})
}

// scrubbedErr hides an error's message while keeping errors.Is/As working.
type scrubbedErr struct{ err error }

func (e *scrubbedErr) Error() string { return "provider: upstream request failed" }
func (e *scrubbedErr) Unwrap() error { return e.err }

// imageHTTPError tags a non-2xx image response with its status so EditImage can
// tell transient (429/5xx) from fixed (4xx) failures (v1 error.status).
type imageHTTPError struct {
	status int
	err    error
}

func (e *imageHTTPError) Error() string { return e.err.Error() }
func (e *imageHTTPError) Unwrap() error { return e.err }

// imageEditTransient mirrors v1 rhinImageEdit.js:350: only 429/5xx (or no HTTP
// status at all: transport/decode failures) fall back to Termai.
func imageEditTransient(err error) bool {
	var he *imageHTTPError
	if errors.As(err, &he) {
		return he.status == http.StatusTooManyRequests || he.status >= 500
	}
	return true // no status → read/timeout/transport failure → transient
}

// termaiEditRequest is the /api/img2img/edit body (v1 rhinImageEdit.js:253).
type termaiEditRequest struct {
	Image  string `json:"image"` // data URI of the source image
	Prompt string `json:"prompt"`
}

// termaiEdit is v1's img2img fallback (rhinImageEdit.js:236-275): POST
// {api.xterm.url}/api/img2img/edit?key= with {image, prompt}; the response is a
// bounded image body. The key rides in the query string, so error text stays
// generic and never echoes URL or key.
func (c *Client) termaiEdit(ctx context.Context, img ai.MediaPart, prompt string) (ai.ImageEditResponse, error) {
	if strings.TrimSpace(c.xtermURL) == "" || strings.TrimSpace(c.xtermKey) == "" {
		return ai.ImageEditResponse{}, errors.New("provider: image edit fallback (termai) not configured")
	}
	body, err := json.Marshal(termaiEditRequest{Image: imageDataURI(img), Prompt: prompt})
	if err != nil {
		return ai.ImageEditResponse{}, errors.New("provider: image edit fallback encode failed")
	}
	timeout := c.imageTimeout
	if timeout <= 0 {
		timeout = defaultImageTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.xtermURL+"/api/img2img/edit?key="+url.QueryEscape(c.xtermKey), bytes.NewReader(body))
	if err != nil {
		return ai.ImageEditResponse{}, errors.New("provider: image edit fallback request build failed")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "rhinzero-go")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ai.ImageEditResponse{}, fmt.Errorf("provider: image edit fallback: %w", ctxErr)
		}
		return ai.ImageEditResponse{}, errCause("provider: image edit fallback request failed", err)
	}
	defer resp.Body.Close()
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, jsonWireCap(c.imageOpts.maxOutput)+1))
	if rerr != nil {
		return ai.ImageEditResponse{}, errCause("provider: image edit fallback read failed", rerr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ai.ImageEditResponse{}, fmt.Errorf("provider: image edit fallback failed: HTTP %d", resp.StatusCode)
	}
	maxOut := c.imageOpts.maxOutput
	if maxOut <= 0 {
		maxOut = 15 << 20 // v1 IMAGE_EDIT_MAX_OUTPUT_MB default 15
	}
	if int64(len(raw)) > jsonWireCap(maxOut) {
		return ai.ImageEditResponse{}, fmt.Errorf("provider: image edit fallback exceeds %d bytes", jsonWireCap(maxOut))
	}
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(contentType, "application/json") {
		mime, verr := validateResultImage(raw, maxOut)
		if verr != nil {
			return ai.ImageEditResponse{}, verr
		}
		return ai.ImageEditResponse{Data: raw, MimeType: mime}, nil
	}
	data, url, derr := decodeImageResult(raw, maxOut)
	if derr != nil {
		return ai.ImageEditResponse{}, derr
	}
	if url != "" {
		fetched, ferr := c.fetchResultURL(ctx, url, maxOut)
		if ferr != nil {
			return ai.ImageEditResponse{}, ferr
		}
		data = fetched
	}
	mime, verr := validateResultImage(data, maxOut)
	if verr != nil {
		return ai.ImageEditResponse{}, verr
	}
	return ai.ImageEditResponse{Data: data, MimeType: mime}, nil
}

// decodeImagePayload accepts the provider's base64/data-URL/JSON forms only
// when the decoded bytes are a bounded, decodable image. The declared MIME is
// not trusted. It backs the /chat/completions path (no longer EditImage, which
// now speaks /images/generations via decodeImageResult).
func decodeImagePayload(text string) (data []byte, mime string, ok bool) {
	s := strings.TrimSpace(text)
	if s == "" {
		return nil, "", false
	}
	if strings.HasPrefix(s, "{") {
		var wrapper struct {
			B64    string `json:"b64_json"`
			B64Alt string `json:"b64"`
		}
		if err := json.Unmarshal([]byte(s), &wrapper); err != nil {
			return nil, "", false
		}
		s = firstNonEmpty(wrapper.B64, wrapper.B64Alt)
	} else if strings.HasPrefix(s, "data:") {
		header, payload, found := strings.Cut(s, ",")
		if !found || !strings.HasSuffix(header, ";base64") {
			return nil, "", false
		}
		s = payload
	}
	const maxImageBytes = 8 << 20
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, s)
	if len(s) == 0 || base64.StdEncoding.DecodedLen(len(s)) > maxImageBytes {
		return nil, "", false
	}
	d, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(d) == 0 {
		return nil, "", false
	}
	mime = http.DetectContentType(d[:min(len(d), 512)])
	switch mime {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
	default:
		return nil, "", false
	}
	// A small header is not proof of a valid image; check dimensions before decoding.
	if _, _, err := mediaimage.DecodeBounded(bytes.NewReader(d), maxImageBytes, 4096); err != nil {
		return nil, "", false
	}
	return d, mime, true
}
