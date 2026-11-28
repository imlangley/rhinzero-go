// menu_thumbnail.go — local-first menu thumbnail loader (v1 others.js parity).
// The asset is operator-local and git-ignored; it is never committed with the repo.
package commands

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const menuThumbnailMaxBytes = 1 << 20 // 1 MiB, matches v1 getBuffer maxBytes

var (
	menuThumbnailOnce sync.Once
	menuThumbnailData []byte
	menuThumbnailOK   bool
)

// resetMenuThumbnailCache clears the once cache so tests can use a new env path.
func resetMenuThumbnailCache() {
	menuThumbnailOnce = sync.Once{}
	menuThumbnailData, menuThumbnailOK = nil, false
}

// menuThumbnailCandidates is ordered local-first: env override, dev CWD asset,
// then the production install. Empty/absent entries are skipped.
func menuThumbnailCandidates() []string {
	return []string{
		strings.TrimSpace(os.Getenv("RHINZERO_MENU_THUMBNAIL")),
		filepath.Join("assets", "thumbnail.jpg"),
		"/opt/rhinzero-go/assets/thumbnail.jpg",
	}
}

// resolveMenuThumbnail returns the cached thumbnail bytes, or (nil, false) when
// no candidate is a valid JPEG/PNG within the size bound. Missing media is not
// an error: callers simply send without a thumbnail.
func resolveMenuThumbnail() ([]byte, bool) {
	menuThumbnailOnce.Do(func() {
		for _, path := range menuThumbnailCandidates() {
			if data, ok := readMenuThumbnail(path); ok {
				menuThumbnailData, menuThumbnailOK = data, true
				return
			}
		}
	})
	return menuThumbnailData, menuThumbnailOK
}

// readMenuThumbnail bounds the read to maxBytes+1 so an oversized file is
// rejected without loading it whole.
func readMenuThumbnail(path string) ([]byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, menuThumbnailMaxBytes+1))
	if err != nil || len(data) == 0 || len(data) > menuThumbnailMaxBytes {
		return nil, false
	}
	return data, isThumbnailMagic(data)
}

func isThumbnailMagic(data []byte) bool {
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return true
	}
	return len(data) >= 4 && data[0] == 0x89 && data[1] == 0x50 && data[2] == 0x4E && data[3] == 0x47
}
