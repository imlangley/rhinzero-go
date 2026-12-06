package download

import (
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/media"
)

func TestYTDLPMaxFileBytesExactDecimal(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts YTDLPOptions
		want string
	}{
		{"shared cap wins over MB", YTDLPOptions{MaxFileBytes: int64(media.MaxDownloadBytes), MaxFileMB: 32}, "--max-filesize 200000000"},
		{"one byte", YTDLPOptions{MaxFileBytes: 1}, "--max-filesize 1"},
		{"MB fallback", YTDLPOptions{MaxFileMB: 32}, "--max-filesize 32M"},
		{"default fallback", YTDLPOptions{}, "--max-filesize 150M"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			joined := strings.Join(BuildYTDLPArgs("https://example.com/v", t.TempDir(), tc.opts), " ")
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("args = %s, want %s", joined, tc.want)
			}
			if tc.opts.MaxFileBytes > 0 && strings.Contains(joined, "32M") {
				t.Fatalf("MaxFileMB overrode MaxFileBytes: %s", joined)
			}
		})
	}
}

func TestGalleryDLMaxFileBytesExactDecimal(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts GalleryDLOptions
		want string
	}{
		{"shared cap wins over MB", GalleryDLOptions{MaxFileBytes: int64(media.MaxDownloadBytes), MaxFileMB: 32}, "--filesize-max 200000000"},
		{"one byte", GalleryDLOptions{MaxFileBytes: 1}, "--filesize-max 1"},
		{"MB fallback", GalleryDLOptions{MaxFileMB: 32}, "--filesize-max 32M"},
		{"default fallback", GalleryDLOptions{}, "--filesize-max 150M"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			joined := strings.Join(BuildGalleryDLArgs("https://example.com/g", t.TempDir(), tc.opts), " ")
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("args = %s, want %s", joined, tc.want)
			}
			if tc.opts.MaxFileBytes > 0 && strings.Contains(joined, "32M") {
				t.Fatalf("MaxFileMB overrode MaxFileBytes: %s", joined)
			}
		})
	}
}
