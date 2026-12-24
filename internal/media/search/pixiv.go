package search

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// Pixiv search goes through RhinAPI (ImageSearch). Only the image download is
// left here, because pixiv's CDN requires a Referer.

const (
	pixivUserAgent = "PixivIOSApp/7.13.3 (iOS 14.6; iPhone13,2)"
	pixivReferer   = "https://www.pixiv.net/"
)

// IsPixivImageURL reports whether raw points at pixiv's image CDN. Such URLs
// need the Referer header, so callers must fetch them through PixivImage
// rather than a plain image download.
func IsPixivImageURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Hostname(), "i.pximg.net")
}

// PixivImage downloads one i.pximg.net image with the required Referer. Any
// non-pixiv URL is refused: the guarded pipeline must be used for those.
func (c *Client) PixivImage(ctx context.Context, rawURL string) ([]byte, error) {
	if !IsPixivImageURL(rawURL) {
		return nil, fmt.Errorf("%w: bukan URL i.pximg.net", ErrUnsupportedMedia)
	}
	return c.pixivImage(ctx, rawURL)
}
