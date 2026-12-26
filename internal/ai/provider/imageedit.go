package provider

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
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
// JSON body to `{RHIN_BASE_URL}/images/generations` (rhinImageEdit.js:315), or
// /images/edits when there is a source picture (RhinAI contract), and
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

// imageRequest is the /images/generations and /images/edits wire body (v1 rhinImageEdit.js:168-212).
// Only fields the source actually sends are present; no invented keys.
type imageRequest struct {
	Model            string  `json:"model"`
	Prompt           string  `json:"prompt"`
	N                int     `json:"n"`
	Size             string  `json:"size"`
	Quality          string  `json:"quality"`
	Background       string  `json:"background"`
	ImageDetail      string  `json:"image_detail"`
	OutputFmt        string  `json:"output_format"`
	Codec            string  `json:"codec"`
	RespFormat       string  `json:"response_format"`
	Compression      *int    `json:"output_compression,omitempty"`
	NegativePrompt   *string `json:"negative_prompt,omitempty"`
	Seed             *int64  `json:"seed,omitempty"`
	PromptExtend     *bool   `json:"prompt_extend,omitempty"`
	PromptExtendMode *string `json:"prompt_extend_mode,omitempty"`
	EnableThinking   *bool   `json:"enable_thinking,omitempty"`
	ThinkingMode     *bool   `json:"thinking_mode,omitempty"`
	Watermark        bool    `json:"watermark"`
	Image            string  `json:"image,omitempty"`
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

// buildImageRequest assembles the payload. The source image (when present)
// is sent once, as a data URI under image, and sets the size; URL-first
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
		req.Image = imageDataURI(img)
		if req.Size == "" || req.Size == defaultImageSize {
			req.Size = editSize(model, img.Data, o.maxOutput)
		}
	}
	return req
}

// editSize asks RhinAI to keep the source's pixel size. That comes back as PNG,
// about 3 bytes a pixel at worst, so a picture whose result could pass the output
// cap uses "auto", which keeps only the shape. GPT models have no "original".
func editSize(model string, src []byte, maxOutput int64) string {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(src))
	if err != nil || int64(cfg.Width)*int64(cfg.Height)*3 > maxOutput || strings.Contains(strings.ToLower(model), "gpt") {
		return defaultImageSize
	}
	return "original"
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
	if b64 := cmp.Or(item.B64JSON, item.Base64, item.ImageBase64); b64 != "" {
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

// generateImage sends one image request and returns bounded bytes.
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

	path := "/images/generations"
	if payload.Image != "" {
		path = "/images/edits"
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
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
// tell a safe no-work rejection from terminal failures.
type imageHTTPError struct {
	status int
	err    error
}

func (e *imageHTTPError) Error() string { return e.err.Error() }
func (e *imageHTTPError) Unwrap() error { return e.err }

// imageFallbackEligible reports whether a primary failure is safe proof of no
// work: unconfigured primary or an explicit 401/403/429 rejection. Bad input,
// 5xx, timeout/cancel, transport/read/decode and result-fetch failures are
// terminal because RhinAI may already have produced (and billed) the image.
func imageFallbackEligible(err error) bool {
	if errors.Is(err, ErrAPINotConfigured) {
		return true
	}
	var he *imageHTTPError
	if errors.As(err, &he) {
		switch he.status {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
			return true
		}
	}
	return false
}

// rhinAPIImageCompatible keeps the fallback honest: every explicit per-request
// generation option (including NegativePrompt, which RhinAPI only supports for
// an explicit anime style we do not have) and every non-default output option
// the operator configured for the primary must be honored by the primary, not
// silently dropped by the fallback.
func (c *Client) rhinAPIImageCompatible(prompt string, gen *ai.ImageGenerationOptions) bool {
	if strings.TrimSpace(prompt) == "" {
		return false
	}
	if gen != nil && (gen.Size != nil || gen.NegativePrompt != nil || gen.Seed != nil ||
		gen.PromptExtend != nil || gen.Watermark != nil || gen.PromptExtendMode != nil ||
		gen.EnableThinking != nil || gen.ThinkingMode != nil) {
		return false
	}
	o := c.imageOpts
	return imageOptionDefault(o.size, defaultImageSize) &&
		imageOptionDefault(o.quality, defaultImageQuality) &&
		imageOptionDefault(o.background, defaultImageBackground) &&
		imageOptionDefault(o.detail, defaultImageDetail) &&
		imageOptionDefault(o.codec, defaultImageCodec)
}

func imageOptionDefault(v, def string) bool { return v == "" || v == def }

const (
	rhinAPIImageUploadMax  = 64 << 20 // RhinAPI tools.tourl upload cap
	rhinAPIImageTourlMax   = 1 << 20  // bounded JSON envelope for one upload URL
	rhinAPIImageDefaultMax = 16 << 20 // IMAGE_EDIT_MAX_OUTPUT_MB default
)

// rhinAPIImageFallback performs one RhinAPI call for a compatible request:
// prompt-only generation uses /v1/ai/image style=auto; a source image uses
// /v1/ai/image-edit style=edit. Source bytes are staged at most once through
// tools.tourl; a public HTTPS source URL is reused after the public-URL guard.
func (c *Client) rhinAPIImageFallback(ctx context.Context, img ai.MediaPart, prompt string) (ai.ImageEditResponse, error) {
	maxOut := c.imageOpts.maxOutput
	if maxOut <= 0 {
		maxOut = rhinAPIImageDefaultMax
	}
	params := url.Values{}
	route := "/v1/ai/image"
	if img.URL != "" || len(img.Data) > 0 {
		sourceURL, err := c.rhinAPIImageSourceURL(ctx, img)
		if err != nil {
			return ai.ImageEditResponse{}, err
		}
		route = "/v1/ai/image-edit"
		params.Set("image_url", sourceURL)
		params.Set("style", "edit")
		params.Set("prompt", prompt)
	} else {
		params.Set("prompt", prompt)
		params.Set("style", "auto")
	}
	media, _, err := c.RhinAPI.GetBinary(ctx, route, params, maxOut)
	if err != nil {
		return ai.ImageEditResponse{}, err
	}
	// The service's declared Content-Type is never proof; sniff+decode the bytes.
	mime, err := validateResultImage(media.Data, maxOut)
	if err != nil {
		return ai.ImageEditResponse{}, err
	}
	return ai.ImageEditResponse{Data: media.Data, MimeType: mime}, nil
}

// rhinAPIImageSourceURL returns a public HTTPS image URL for RhinAPI: an input
// URL is validated by the shared SSRF guard and reused directly; source bytes
// are uploaded once to tools.tourl and the returned URL is re-validated.
func (c *Client) rhinAPIImageSourceURL(ctx context.Context, img ai.MediaPart) (string, error) {
	if strings.TrimSpace(img.URL) != "" {
		u, err := aitools.ValidatePublicURL(ctx, img.URL, nil)
		if err != nil {
			return "", errCause("provider: rhinapi image source URL rejected", err)
		}
		if u.Scheme != "https" {
			return "", errors.New("provider: rhinapi image source URL must be https")
		}
		return u.String(), nil
	}
	if len(img.Data) == 0 {
		return "", errors.New("provider: rhinapi image source is empty")
	}
	if len(img.Data) > rhinAPIImageUploadMax {
		return "", fmt.Errorf("provider: rhinapi image upload exceeds %d bytes", rhinAPIImageUploadMax)
	}
	var out struct {
		URL string `json:"url"`
	}
	_, err := c.RhinAPI.Post(ctx, "/v1/tools/tourl", nil, img.Data,
		rhinAPIImageUploadMax, rhinAPIImageTourlMax, &out)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(out.URL) == "" {
		return "", errors.New("provider: rhinapi upload response carried no URL")
	}
	u, err := aitools.ValidatePublicURL(ctx, out.URL, nil)
	if err != nil {
		return "", errCause("provider: rhinapi upload URL rejected", err)
	}
	if u.Scheme != "https" {
		return "", errors.New("provider: rhinapi upload URL must be https")
	}
	return u.String(), nil
}
