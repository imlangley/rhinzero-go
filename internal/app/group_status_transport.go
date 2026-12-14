// group_status_transport.go - the live WhatsApp side of group-status (story-to-
// group) publishing. NEW file; adapter.go / group_transport.go / the four
// native files are frozen and never edited here.
//
// WHAT THIS IS: the *source/proto* correct assembly of v1's
// groupStatusMessageV2 envelope (helpers/Events/group.js:1441-1454,
// broadcastService.js:443-454):
//
//	inner  := text leaf (ExtendedTextMessage) or uploaded media leaf
//	          (image/video/audio/sticker), caption applied
//	secret := 32 crypto-random bytes
//	message := &waE2E.Message{GroupStatusMessageV2: &waE2E.FutureProofMessage{
//	    Message: &waE2E.Message{<inner leaf>, MessageContextInfo:
//	        &waE2E.MessageContextInfo{MessageSecret: secret}}}}
//	sent to the GROUP JID through the shared SendProto funnel.
//
// WHAT IT IS NOT: a verified device-rendering path. The pinned whatsmeow
// (c88388f9) classifies outgoing messages generically (send.go
// getTypeFromMessage does NOT unwrap GroupStatusMessageV2 / set
// is_group_status), so this stanza deliberately carries no parity guarantee for
// the native client. This transport is source-proto/send tested ONLY; it makes
// no render claim and there is no native/device evidence. See the freeze note
// for the exact unproven attribute.
package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/disintegration/imaging"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/ai/vision"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/media"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/store"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"golang.org/x/net/html"
)

// groupStatusSecretLen is the v1 messageSecret size (crypto.randomBytes(32)).
const groupStatusSecretLen = 32

// Per-kind byte caps for a status publish from the shared LOCAL policy
// (internal/media). These are operator-chosen guards, not an upstream guarantee
// this code can verify: video takes the inline video cap, image/audio the inline
// image/audio cap (the shared prepare path turns anything larger into a document
// bubble, which a status cannot carry) and text 16 KiB. A sticker's byte/shape
// limits belong to commands.GroupStatusStickerGuard, which the transport calls.
// This is the transport's OWN last-gate bound, applied after the command layer's
// user-facing guard; an image also gets a pixel-dimension check.
const (
	groupStatusImageCap = media.MaxInlineImageAudioBytes
	groupStatusVideoCap = media.MaxInlineVideoBytes
	groupStatusAudioCap = media.MaxInlineImageAudioBytes
	groupStatusTextCap  = media.MaxStatusTextBytes
)

// Bounded link-preview resolution (v1 connection/linkPreview.js:14-24). A
// preview is an enhancement: every failure leaves the text leaf unchanged.
const (
	statusPreviewHeadBytes       = 96 << 10
	statusPreviewImageBytes      = 4 << 20
	statusPreviewThumbEdge       = 320
	statusPreviewThumbBytes      = media.MaxThumbnailBytes
	statusPreviewTimeout         = 8 * time.Second
	statusPreviewMetadataURL     = 8192
	statusPreviewTitleCap        = 200
	statusPreviewDescriptionCap  = 500
	statusPreviewMatchedTextCap  = 2048
	statusPreviewErrorDrainBytes = 1 << 10
)

var statusPreviewJPEGQualities = [...]int{80, 60, 40}

const (
	statusPreviewUserAgent  = "Mozilla/5.0 (compatible; rhinzero-go)"
	statusPreviewHTMLAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
)

// groupStatusPreview is the shared, source-confirmed preview contract declared
// in commands. The transport only validates and copies its whitelisted fields.
type groupStatusPreview = commands.GroupStatusPreview

// statusPreviewFetcher injects the HTTP and DNS seams. Production uses the
// shared SSRF-safe client (pinned public-IP dial, per-hop redirect guard);
// tests supply a local RoundTripper and resolver, never a socket.
type statusPreviewFetcher struct {
	client  func() *http.Client
	lookup  func(context.Context, string) ([]net.IP, error)
	timeout time.Duration
}

// groupStatusSeams are the injected operations the status publish needs; a test
// supplies fakes and production binds them from the one live sender.
type groupStatusSeams struct {
	// groupToNonAD validates/normalizes the target: the status must go to the
	// real group JID, never a fabricated one.
	groupToNonAD func(groupJID string) (types.JID, error)
	// prepare uploads the spec and returns the typed inner leaf (no send).
	prepare func(ctx context.Context, spec commands.GroupStatusSpec) (*waE2E.Message, error)
	// preview resolves a bounded text URL preview; nil means no preview. It is
	// only consulted for text statuses with NO source preview (v1
	// broadcastService.js:449-450).
	preview func(ctx context.Context, text string) *groupStatusPreview
	// lookupIP validates quoted-source URLs with the same trusted guard as the
	// fetcher, without opening a socket for validation itself. nil uses the
	// system resolver in production; tests inject a bounded fake.
	lookupIP func(context.Context, string) ([]net.IP, error)
	// send is the shared SendProto funnel (hooks/ephemeral preserved). It
	// returns the ACKed message id, which is the status id a reply will quote.
	send func(ctx context.Context, to types.JID, msg *waE2E.Message) (string, error)
}

// SendGroupStatus implements commands.GroupStatusSender on the live adapter.
// Nothing registers it yet - the parent wires the capability; a missing
// transport leaves `.broadcast mode swgc` / `.upswgc` answering their usage
// hint, never a fake success.
func (w *waAdapter) SendGroupStatus(ctx context.Context, groupJID string, spec commands.GroupStatusSpec) error {
	return w.sendGroupStatus(ctx, groupJID, spec, w.groupStatusSeams())
}

// SendGroupStatus satisfies the shared capability contract.
var _ commands.GroupStatusSender = (*waAdapter)(nil)

// groupStatusSeams binds the production operations from the live sender.
func (w *waAdapter) groupStatusSeams() groupStatusSeams {
	return groupStatusSeams{
		groupToNonAD: func(groupJID string) (types.JID, error) {
			jid, err := types.ParseJID(groupJID)
			if err != nil {
				return types.EmptyJID, fmt.Errorf("wa adapter: group status: invalid group jid: %w", err)
			}
			jid = jid.ToNonAD()
			if jid.IsEmpty() || jid.Server != types.GroupServer {
				return types.EmptyJID, fmt.Errorf("wa adapter: group status: target is not a group jid")
			}
			return jid, nil
		},
		prepare: func(ctx context.Context, spec commands.GroupStatusSpec) (*waE2E.Message, error) {
			if w.sender == nil {
				return nil, errors.New("wa adapter: group status: no sender")
			}
			if spec.MediaKind == "" {
				return &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &spec.Caption}}, nil
			}
			return w.sender.PrepareMedia(ctx, mediaSpecFromStatus(spec))
		},
		preview: func(ctx context.Context, text string) *groupStatusPreview {
			return resolveGroupStatusPreview(ctx, text, statusPreviewFetcher{})
		},
		// Source-preview URL validation uses the trusted guard's default
		// resolver; no HTTP fetch happens on this path.
		lookupIP: nil,
		send: func(ctx context.Context, to types.JID, msg *waE2E.Message) (string, error) {
			if w.sender == nil {
				return "", errors.New("wa adapter: group status: no sender")
			}
			res, err := w.sender.SendProto(ctx, to, msg, nil)
			return string(res.ID), err
		},
	}
}

// mediaSpecFromStatus maps the shared spec onto wa.MediaSpec. The status leaf
// is bare media (no quote, no PTT); the caption rides the leaf verbatim.
func mediaSpecFromStatus(spec commands.GroupStatusSpec) wapkg.MediaSpec {
	return wapkg.MediaSpec{
		Kind:     wapkg.MediaKind(spec.MediaKind),
		Data:     spec.Media,
		MimeType: spec.MimeType,
		Caption:  spec.Caption,
	}
}

// validateGroupStatusMedia enforces text/media shape, the local per-kind byte
// caps, the 90 s status-video limit and (for image/sticker) pixel dimensions
// BEFORE any upload.
func validateGroupStatusMedia(spec commands.GroupStatusSpec) error {
	if spec.MediaKind == "" {
		if len(spec.Media) != 0 || strings.TrimSpace(spec.Caption) == "" {
			return errors.New("wa adapter: group status: text status must have text and no media")
		}
		if len(spec.Caption) > groupStatusTextCap {
			return media.TooLarge(uint64(len(spec.Caption)), groupStatusTextCap)
		}
		return nil
	}
	if len(spec.Media) == 0 {
		return errors.New("wa adapter: group status: empty media")
	}
	var cap int64
	switch spec.MediaKind {
	case "image":
		cap = groupStatusImageCap
	case "sticker":
		// One shared guard owns the sticker contract: a structurally valid
		// animated WebP is judged by canvas + frame duration (the still decoder
		// cannot read it), a static sticker by a bounded decode.
		return commands.GroupStatusStickerGuard(spec.Media)
	case "video":
		cap = groupStatusVideoCap
	case "audio":
		cap = groupStatusAudioCap
	default:
		return fmt.Errorf("wa adapter: group status: unsupported media kind %q", spec.MediaKind)
	}
	if int64(len(spec.Media)) > cap {
		return media.TooLarge(uint64(len(spec.Media)), cap)
	}
	// The same 90 s guard the command layer applies, so a caller that does not
	// pass through it (a nested or AI path) still cannot publish an over-long
	// or unprovable video. It answers with the real numbers.
	if spec.MediaKind == "video" {
		if err := commands.GroupStatusVideoLimit(spec.Media, spec.DurationSeconds); err != nil {
			return err
		}
	}
	// An image gets a full decode + dimension guard so an oversized-canvas or
	// truncated payload is refused before upload. Video/audio rely on the byte
	// cap (no cheap dimension probe for those containers here).
	if spec.MediaKind == "image" {
		if _, _, err := mediaimage.DecodeBounded(bytes.NewReader(spec.Media), cap, vision.MaxImageDimension); err != nil {
			return fmt.Errorf("wa adapter: group status: %s not a valid image: %w", spec.MediaKind, err)
		}
	}
	return nil
}

// wrapPreSend maps a failure to a retry signal ONLY when it provably happened
// before any stanza left the client (whatsmeow.ErrNotConnected). Anything else
// (upload error, timeout, cancel, unknown) keeps its cause and is NOT marked
// retryable - no invented retry token.
func wrapPreSend(err error) error {
	if errors.Is(err, whatsmeow.ErrNotConnected) {
		return fmt.Errorf("%w: %w", commands.ErrBroadcastRetryable, err)
	}
	return err
}

// sendGroupStatus is the testable core: validate target + spec, upload (via the
// injected prepare) and send the V2 envelope through the shared funnel. A
// pre-send-not-connected failure is wrapped with commands.ErrBroadcastRetryable;
// ambiguous failures keep their cause unwrapped.
func (w *waAdapter) sendGroupStatus(ctx context.Context, groupJID string, spec commands.GroupStatusSpec, seams groupStatusSeams) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateGroupStatusMedia(spec); err != nil {
		return err
	}
	to, err := seams.groupToNonAD(groupJID)
	if err != nil {
		return err
	}
	inner, err := seams.prepare(ctx, spec)
	if err != nil {
		return fmt.Errorf("wa adapter: group status prepare: %w", wrapPreSend(err))
	}
	if inner == nil {
		return fmt.Errorf("wa adapter: group status: empty prepared media")
	}
	// v1 only previews text statuses (broadcastService.js:449-450). A
	// source-confirmed quote preview WINS and never triggers a fetch; on a
	// mismatch/unsafe source it is dropped entirely and plain text still sends.
	// Only when no source preview exists does the bounded OG fallback run.
	if spec.MediaKind == "" {
		leaf := inner.GetExtendedTextMessage()
		if spec.Preview != nil {
			applySourceStatusPreview(ctx, leaf, spec.Caption, spec.Preview, seams)
		} else if seams.preview != nil {
			if preview := seams.preview(ctx, spec.Caption); preview != nil {
				applyStatusPreviewTo(leaf, spec.Caption, preview)
			}
		}
	}
	// v1 messageSecret: 32 crypto-random bytes. rand.Read failure is returned
	// as a cause, never panicked.
	secret := make([]byte, groupStatusSecretLen)
	if _, err := rand.Read(secret); err != nil {
		return fmt.Errorf("wa adapter: group status: message secret: %w", err)
	}
	// The prepared leaf carries the typed media; attach the secret to the SAME
	// inner message so GroupStatusMessageV2.Message holds the leaf plus the
	// context info. Unproven: whatsmeow only surfaces the OUTER
	// MessageContextInfo on the wire (message.go stores outer secret only), so
	// the nested inner secret's device effect is unverified - recorded, not
	// asserted.
	inner.MessageContextInfo = &waE2E.MessageContextInfo{MessageSecret: secret}
	envelope := &waE2E.Message{
		GroupStatusMessageV2: &waE2E.FutureProofMessage{Message: inner},
	}
	// Hooks/cancellation observed before the send.
	if err := ctx.Err(); err != nil {
		return err
	}
	statusID, err := seams.send(ctx, to, envelope)
	if err != nil {
		return fmt.Errorf("wa adapter: group status send: %w", wrapPreSend(err))
	}
	// The status is only recorded AFTER an ACKed send, so an ambiguous send is
	// never recorded (and never replayed). A record failure is logged and never
	// turns a successful send into a failure.
	w.recordStatusContent(ctx, statusID, spec, inner)
	return nil
}

// recordStatusContent stores the caption and one vision-usable image of a
// status this bot just posted, so a later reply can resolve it. Image bytes and
// a video's prepared JPEG thumbnail are kept; text/audio keep only the caption.
func (w *waAdapter) recordStatusContent(ctx context.Context, statusID string, spec commands.GroupStatusSpec, inner *waE2E.Message) {
	if w.db == nil || strings.TrimSpace(statusID) == "" {
		return
	}
	rec := store.StatusContent{
		StatusID:  statusID,
		MediaKind: spec.MediaKind,
		Mime:      spec.MimeType,
		Caption:   spec.Caption,
	}
	switch spec.MediaKind {
	case "image", "sticker":
		rec.Image = spec.Media
		if rec.Mime == "" {
			rec.Mime = "image/jpeg"
		}
	case "video":
		// Vision sees the thumbnail, never the whole video.
		if v := inner.GetVideoMessage(); v != nil && len(v.GetJPEGThumbnail()) > 0 {
			rec.Image = v.GetJPEGThumbnail()
			rec.Mime = "image/jpeg"
		}
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := w.db.RecordStatusContent(recordCtx, rec); err != nil && w.logger != nil {
		w.logger.Warn("group_status_record_failed", "err", err)
	}
}

// firstStatusPreviewURL mirrors v1 extractFirstHttpUrl via the shared command
// helper, so quote matching and preview application use one scanner.
func firstStatusPreviewURL(text string) string { return commands.GroupStatusFirstURL(text) }

func cleanStatusText(s string, cap int) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) > cap {
		s = string(runes[:cap])
	}
	return s
}

func statusStringPtr(s string) *string { return &s }

// fetch does one validated GET. Page responses accept a bounded prefix of an
// oversized body (v1 readBoundedPrefix); image responses reject oversize.
// Errors never carry the raw URL query or response body.
func (f statusPreviewFetcher) fetch(ctx context.Context, raw string, maxBytes int, allowPrefix bool, wantImage bool) ([]byte, string, error) {
	if ctx == nil {
		return nil, "", errors.New("status preview: nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	if maxBytes <= 0 {
		return nil, "", errors.New("status preview: invalid byte cap")
	}
	cleaned, err := tools.ValidatePublicURL(ctx, raw, f.lookup)
	if err != nil {
		return nil, "", err
	}
	timeout := f.timeout
	if timeout <= 0 {
		timeout = statusPreviewTimeout
	}
	fetchCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var c *http.Client
	if f.client != nil {
		c = f.client()
	} else {
		c = tools.NewPublicHTTPClient(nil)
		defer c.CloseIdleConnections()
	}
	if c == nil {
		return nil, "", errors.New("status preview: no client")
	}
	// Revalidate every redirect with the same guard. Production's dial is
	// pinned by NewPublicHTTPClient; an injected test transport opens no socket.
	cc := *c
	cc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > tools.MaxRedirectHops {
			return errors.New("status preview: too many redirects")
		}
		_, rerr := tools.ValidatePublicURL(req.Context(), req.URL.String(), f.lookup)
		return rerr
	}
	c = &cc

	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, cleaned.String(), nil)
	if err != nil {
		return nil, "", errors.New("status preview: invalid request")
	}
	req.Header.Set("User-Agent", statusPreviewUserAgent)
	if wantImage {
		req.Header.Set("Accept", "image/*")
	} else {
		req.Header.Set("Accept", statusPreviewHTMLAccept)
	}
	resp, err := c.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, "", fmt.Errorf("status preview: %w", err)
		}
		return nil, "", errors.New("status preview: fetch failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, statusPreviewErrorDrainBytes)) //nolint:errcheck // bounded drain for connection reuse
		return nil, "", fmt.Errorf("status preview: HTTP %d", resp.StatusCode)
	}
	contentType := resp.Header.Get("Content-Type")
	if wantImage {
		mediaType, _, perr := mime.ParseMediaType(contentType)
		if perr != nil || !strings.HasPrefix(strings.ToLower(mediaType), "image/") {
			return nil, "", errors.New("status preview: not an image")
		}
	} else if contentType != "" {
		mediaType, _, perr := mime.ParseMediaType(contentType)
		if perr != nil || (!strings.Contains(mediaType, "text/html") && !strings.Contains(mediaType, "application/xhtml")) {
			return nil, "", errors.New("status preview: not html")
		}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if err != nil {
		return nil, "", errors.New("status preview: read failed")
	}
	if len(body) > maxBytes {
		if !allowPrefix {
			return nil, "", fmt.Errorf("status preview: body exceeds %d bytes", maxBytes)
		}
		body = body[:maxBytes]
	}
	final := cleaned.String()
	if resp.Request != nil && resp.Request.URL != nil {
		final = resp.Request.URL.String()
	}
	return body, final, nil
}

// statusPreviewHTMLMeta is the structured-metadata-only result of parsing a
// bounded head. A bare <title> is not metadata and cannot make a card.
type statusPreviewHTMLMeta struct {
	title       string
	description string
	image       string
	hasVideo    bool
}

func statusNodeText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.TextNode {
			b.WriteString(cur.Data)
		}
		for ch := cur.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch)
		}
	}
	walk(n)
	return b.String()
}

func parseStatusPreviewHTML(body []byte) *statusPreviewHTMLMeta {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil
	}
	meta := make(map[string]string)
	var docTitle string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch strings.ToLower(n.Data) {
			case "meta":
				key, value := "", ""
				for _, attr := range n.Attr {
					switch strings.ToLower(attr.Key) {
					case "property", "name":
						if key == "" {
							key = strings.ToLower(strings.TrimSpace(attr.Val))
						}
					case "content":
						if value == "" {
							value = attr.Val
						}
					}
				}
				if key != "" && value != "" {
					if _, exists := meta[key]; !exists {
						meta[key] = value
					}
				}
			case "title":
				if docTitle == "" {
					docTitle = statusNodeText(n)
				}
			}
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch)
		}
	}
	walk(doc)
	first := func(keys ...string) string {
		for _, key := range keys {
			if value := meta[key]; value != "" {
				return value
			}
		}
		return ""
	}
	structuredTitle := first("og:title", "twitter:title")
	description := first("og:description", "twitter:description", "description")
	image := first("og:image:secure_url", "og:image:url", "og:image", "twitter:image")
	video := first("og:video:secure_url", "og:video:url", "og:video")
	if structuredTitle == "" && description == "" && image == "" && video == "" {
		return nil
	}
	image = strings.TrimSpace(image)
	if len(image) > statusPreviewMetadataURL {
		image = ""
	}
	title := cleanStatusText(structuredTitle, statusPreviewTitleCap)
	if title == "" {
		title = cleanStatusText(docTitle, statusPreviewTitleCap)
	}
	return &statusPreviewHTMLMeta{
		title:       title,
		description: cleanStatusText(description, statusPreviewDescriptionCap),
		image:       image,
		hasVideo:    video != "",
	}
}

// makeStatusThumbnail re-encodes a bounded source image to <=64 KiB JPEG at
// <=320px. Each attempt is a full encode: no truncated image is ever inlined.
func makeStatusThumbnail(data []byte) ([]byte, uint32, uint32, bool) {
	if len(data) == 0 || len(data) > statusPreviewImageBytes {
		return nil, 0, 0, false
	}
	img, _, err := mediaimage.DecodeBounded(bytes.NewReader(data), int64(statusPreviewImageBytes), vision.MaxImageDimension)
	if err != nil {
		return nil, 0, 0, false
	}
	out := img
	if bounds := img.Bounds(); bounds.Dx() > statusPreviewThumbEdge || bounds.Dy() > statusPreviewThumbEdge {
		out = imaging.Fit(img, statusPreviewThumbEdge, statusPreviewThumbEdge, imaging.Lanczos)
	}
	bounds := out.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 {
		return nil, 0, 0, false
	}
	for _, quality := range statusPreviewJPEGQualities {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: quality}); err != nil {
			return nil, 0, 0, false
		}
		if buf.Len() <= statusPreviewThumbBytes {
			return append([]byte(nil), buf.Bytes()...), uint32(bounds.Dx()), uint32(bounds.Dy()), true
		}
	}
	return nil, 0, 0, false
}

// resolveGroupStatusPreview is the v1 fallback (linkPreview.js:306-349):
// guard first, reuse no untrusted leaf, read bounded HTML, then try a bounded
// thumbnail. Every failure returns nil so the text status still sends.
func resolveGroupStatusPreview(ctx context.Context, text string, fetcher statusPreviewFetcher) *groupStatusPreview {
	if ctx == nil || ctx.Err() != nil {
		return nil
	}
	link := firstStatusPreviewURL(text)
	if link == "" || len(link) > statusPreviewMatchedTextCap {
		return nil
	}
	if _, err := tools.ValidatePublicURL(ctx, link, fetcher.lookup); err != nil {
		return nil
	}
	body, finalURL, err := fetcher.fetch(ctx, link, statusPreviewHeadBytes, true, false)
	if err != nil {
		return nil
	}
	meta := parseStatusPreviewHTML(body)
	if meta == nil {
		return nil
	}
	preview := &groupStatusPreview{MatchedText: link, Title: meta.title, Description: meta.description}
	if meta.hasVideo {
		preview.PreviewType = waE2E.ExtendedTextMessage_VIDEO
	}
	if meta.image != "" {
		base, err := url.Parse(finalURL)
		if err == nil {
			ref, err := url.Parse(meta.image)
			if err == nil {
				imageURL := base.ResolveReference(ref).String()
				if _, err := tools.ValidatePublicURL(ctx, imageURL, fetcher.lookup); err == nil {
					imageBytes, _, err := fetcher.fetch(ctx, imageURL, statusPreviewImageBytes, false, true)
					if err == nil {
						if thumb, w, h, ok := makeStatusThumbnail(imageBytes); ok {
							preview.JPEGThumbnail = thumb
							preview.ThumbnailWidth = w
							preview.ThumbnailHeight = h
						}
					}
				}
			}
		}
	}
	return preview
}

// statusSafeURLCopy applies the non-network URL shape guard to a preview URL.
// The source path additionally runs tools.ValidatePublicURL with a trusted
// resolver; this keeps the fallback path from emitting malformed URLs.
func statusSafeURLCopy(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return u.String()
}

// statusSafeDirectPath keeps the opaque HQ path but refuses an absolute URL:
// a signed/private URL must never be copied through as a media descriptor.
func statusSafeDirectPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return ""
	}
	return s
}

// copyStatusDescriptor validates and deep-copies one complete HQ/favicon
// descriptor (v1 linkPreview.js:89-106). An incomplete set drops the whole
// descriptor; no URL is refetched.
func copyStatusDescriptor(directPath string, mediaKey, sha256, encSHA256 []byte, hasTimestamp bool, timestamp int64, width, height uint32) *waE2E.MMSThumbnailMetadata {
	path := statusSafeDirectPath(directPath)
	if path == "" || len(mediaKey) != 32 || len(sha256) != 32 || len(encSHA256) != 32 {
		return nil
	}
	out := &waE2E.MMSThumbnailMetadata{
		ThumbnailDirectPath: statusStringPtr(path),
		MediaKey:            append([]byte(nil), mediaKey...),
		ThumbnailSHA256:     append([]byte(nil), sha256...),
		ThumbnailEncSHA256:  append([]byte(nil), encSHA256...),
	}
	if hasTimestamp && timestamp >= 0 {
		out.MediaKeyTimestamp = &timestamp
	}
	if width > 0 {
		out.ThumbnailWidth = &width
	}
	if height > 0 {
		out.ThumbnailHeight = &height
	}
	return out
}

// applyStatusPreviewTo copies only whitelisted fields, and only when
// matchedText is still the first link of the status text (v1
// mediaUpload.js:257-262). Byte slices are always copied, never aliased.
func applyStatusPreviewTo(leaf *waE2E.ExtendedTextMessage, text string, p *groupStatusPreview) {
	if p == nil || leaf == nil || p.MatchedText == "" {
		return
	}
	if link := firstStatusPreviewURL(text); link == "" || !commands.SameGroupStatusURL(p.MatchedText, link) {
		return
	}
	leaf.MatchedText = statusStringPtr(p.MatchedText)
	if title := cleanStatusText(p.Title, statusPreviewTitleCap); title != "" {
		leaf.Title = statusStringPtr(title)
	}
	if description := cleanStatusText(p.Description, statusPreviewDescriptionCap); description != "" {
		leaf.Description = statusStringPtr(description)
	}
	previewType := p.PreviewType
	leaf.PreviewType = &previewType
	if len(p.JPEGThumbnail) > 0 && len(p.JPEGThumbnail) <= statusPreviewThumbBytes &&
		p.ThumbnailWidth > 0 && p.ThumbnailWidth <= statusPreviewThumbEdge &&
		p.ThumbnailHeight > 0 && p.ThumbnailHeight <= statusPreviewThumbEdge {
		leaf.JPEGThumbnail = append([]byte(nil), p.JPEGThumbnail...)
		width, height := p.ThumbnailWidth, p.ThumbnailHeight
		leaf.ThumbnailWidth = &width
		leaf.ThumbnailHeight = &height
	}
	if d := copyStatusDescriptor(p.ThumbnailDirectPath, p.MediaKey, p.ThumbnailSHA256,
		p.ThumbnailEncSHA256, p.HasMediaKeyTimestamp, p.MediaKeyTimestamp,
		p.ThumbnailWidth, p.ThumbnailHeight); d != nil {
		leaf.ThumbnailDirectPath = d.ThumbnailDirectPath
		leaf.MediaKey = d.MediaKey
		leaf.ThumbnailSHA256 = d.ThumbnailSHA256
		leaf.ThumbnailEncSHA256 = d.ThumbnailEncSHA256
		leaf.MediaKeyTimestamp = d.MediaKeyTimestamp
		leaf.ThumbnailWidth = d.ThumbnailWidth
		leaf.ThumbnailHeight = d.ThumbnailHeight
	}
	if p.VideoWidth > 0 {
		width := p.VideoWidth
		leaf.VideoWidth = &width
	}
	if p.VideoHeight > 0 {
		height := p.VideoHeight
		leaf.VideoHeight = &height
	}
	if u := statusSafeURLCopy(p.VideoContentURL); u != "" {
		leaf.VideoContentURL = statusStringPtr(u)
	}
	var md *waE2E.LinkPreviewMetadata
	if p.HasSocialMediaPostType || p.HasLinkMediaDuration || p.LinkInlineVideoMuted ||
		statusSafeURLCopy(p.MetadataVideoContentURL) != "" || p.VideoContentCaption != "" {
		md = &waE2E.LinkPreviewMetadata{}
		if p.HasSocialMediaPostType {
			postType := waE2E.LinkPreviewMetadata_SocialMediaPostType(p.SocialMediaPostType)
			md.SocialMediaPostType = &postType
		}
		if p.HasLinkMediaDuration && p.LinkMediaDuration > 0 {
			duration := p.LinkMediaDuration
			md.LinkMediaDuration = &duration
		}
		if p.LinkInlineVideoMuted {
			muted := true
			md.LinkInlineVideoMuted = &muted
		}
		if u := statusSafeURLCopy(p.MetadataVideoContentURL); u != "" {
			md.VideoContentURL = statusStringPtr(u)
		}
		if caption := cleanStatusText(p.VideoContentCaption, statusPreviewDescriptionCap); caption != "" {
			md.VideoContentCaption = statusStringPtr(caption)
		}
	}
	leaf.LinkPreviewMetadata = md
	if p.Favicon != nil {
		leaf.FaviconMmsMetadata = copyStatusDescriptor(p.Favicon.ThumbnailDirectPath, p.Favicon.MediaKey,
			p.Favicon.ThumbnailSHA256, p.Favicon.ThumbnailEncSHA256, p.Favicon.HasMediaKeyTimestamp,
			p.Favicon.MediaKeyTimestamp, p.Favicon.ThumbnailWidth, p.Favicon.ThumbnailHeight)
	}
}

// applySourceStatusPreview validates a quoted source preview with the trusted
// URL/image primitives before anything reaches the leaf. An unsafe URL, an
// unparsable thumbnail or a mismatched link drops the WHOLE preview; no fetch
// fallback is attempted for a source that claimed to have a preview.
func applySourceStatusPreview(ctx context.Context, leaf *waE2E.ExtendedTextMessage, text string, src *commands.GroupStatusPreview, seams groupStatusSeams) bool {
	if src == nil || leaf == nil || ctx == nil || ctx.Err() != nil {
		return false
	}
	link := firstStatusPreviewURL(text)
	if link == "" || !commands.SameGroupStatusURL(src.MatchedText, link) {
		return false
	}
	if _, err := tools.ValidatePublicURL(ctx, src.MatchedText, seams.lookupIP); err != nil {
		return false
	}
	out := &groupStatusPreview{
		MatchedText:            link,
		Title:                  cleanStatusText(src.Title, statusPreviewTitleCap),
		Description:            cleanStatusText(src.Description, statusPreviewDescriptionCap),
		PreviewType:            src.PreviewType,
		ThumbnailWidth:         src.ThumbnailWidth,
		ThumbnailHeight:        src.ThumbnailHeight,
		VideoWidth:             src.VideoWidth,
		VideoHeight:            src.VideoHeight,
		HasSocialMediaPostType: src.HasSocialMediaPostType,
		SocialMediaPostType:    src.SocialMediaPostType,
		HasLinkMediaDuration:   src.HasLinkMediaDuration,
		LinkMediaDuration:      src.LinkMediaDuration,
		LinkInlineVideoMuted:   src.LinkInlineVideoMuted,
		VideoContentCaption:    cleanStatusText(src.VideoContentCaption, statusPreviewDescriptionCap),
	}
	if len(src.JPEGThumbnail) > 0 && len(src.JPEGThumbnail) <= statusPreviewThumbBytes &&
		src.ThumbnailWidth > 0 && src.ThumbnailWidth <= statusPreviewThumbEdge &&
		src.ThumbnailHeight > 0 && src.ThumbnailHeight <= statusPreviewThumbEdge {
		img, format, err := mediaimage.DecodeBounded(bytes.NewReader(src.JPEGThumbnail),
			int64(statusPreviewThumbBytes), statusPreviewThumbEdge)
		if err == nil && format == "jpeg" && img.Bounds().Dx() == int(src.ThumbnailWidth) &&
			img.Bounds().Dy() == int(src.ThumbnailHeight) {
			out.JPEGThumbnail = append([]byte(nil), src.JPEGThumbnail...)
		}
	}
	if d := copyStatusDescriptor(src.ThumbnailDirectPath, src.MediaKey, src.ThumbnailSHA256,
		src.ThumbnailEncSHA256, src.HasMediaKeyTimestamp, src.MediaKeyTimestamp,
		src.ThumbnailWidth, src.ThumbnailHeight); d != nil {
		out.ThumbnailDirectPath = d.GetThumbnailDirectPath()
		out.MediaKey = append([]byte(nil), d.GetMediaKey()...)
		out.ThumbnailSHA256 = append([]byte(nil), d.GetThumbnailSHA256()...)
		out.ThumbnailEncSHA256 = append([]byte(nil), d.GetThumbnailEncSHA256()...)
		out.HasMediaKeyTimestamp = d.MediaKeyTimestamp != nil
		out.MediaKeyTimestamp = d.GetMediaKeyTimestamp()
	}
	if src.Favicon != nil {
		if d := copyStatusDescriptor(src.Favicon.ThumbnailDirectPath, src.Favicon.MediaKey,
			src.Favicon.ThumbnailSHA256, src.Favicon.ThumbnailEncSHA256,
			src.Favicon.HasMediaKeyTimestamp, src.Favicon.MediaKeyTimestamp,
			src.Favicon.ThumbnailWidth, src.Favicon.ThumbnailHeight); d != nil {
			out.Favicon = &commands.GroupStatusThumbnailMetadata{
				ThumbnailDirectPath:  d.GetThumbnailDirectPath(),
				MediaKey:             append([]byte(nil), d.GetMediaKey()...),
				ThumbnailSHA256:      append([]byte(nil), d.GetThumbnailSHA256()...),
				ThumbnailEncSHA256:   append([]byte(nil), d.GetThumbnailEncSHA256()...),
				HasMediaKeyTimestamp: d.MediaKeyTimestamp != nil,
				MediaKeyTimestamp:    d.GetMediaKeyTimestamp(),
				ThumbnailWidth:       d.GetThumbnailWidth(),
				ThumbnailHeight:      d.GetThumbnailHeight(),
			}
		}
	}
	for _, raw := range []struct {
		value string
		set   func(string)
	}{
		{src.VideoContentURL, func(u string) { out.VideoContentURL = u }},
		{src.MetadataVideoContentURL, func(u string) { out.MetadataVideoContentURL = u }},
	} {
		if raw.value == "" {
			continue
		}
		if _, err := tools.ValidatePublicURL(ctx, raw.value, seams.lookupIP); err != nil {
			continue
		}
		raw.set(raw.value)
	}
	if out.Title == "" && out.Description == "" && len(out.JPEGThumbnail) == 0 && out.ThumbnailDirectPath == "" {
		return false
	}
	applyStatusPreviewTo(leaf, text, out)
	return true
}
