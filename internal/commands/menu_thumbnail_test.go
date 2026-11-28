package commands

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

var testJPEG = []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F'}

func useTempThumbnail(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "thumbnail.jpg")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMenuThumbnailEnvValidJPEG(t *testing.T) {
	path := useTempThumbnail(t, testJPEG)
	t.Setenv("RHINZERO_MENU_THUMBNAIL", path)
	resetMenuThumbnailCache()
	t.Cleanup(resetMenuThumbnailCache)

	got, ok := resolveMenuThumbnail()
	if !ok || !bytes.Equal(got, testJPEG) {
		t.Fatalf("resolveMenuThumbnail() = %d bytes, %v; want %d bytes, true", len(got), ok, len(testJPEG))
	}
}

func TestMenuThumbnailEnvOversizeRejected(t *testing.T) {
	data := append(bytes.Repeat([]byte{0xFF}, menuThumbnailMaxBytes+1), 0xD8, 0xFF)
	data[0], data[1], data[2] = 0xFF, 0xD8, 0xFF
	path := useTempThumbnail(t, data)
	t.Setenv("RHINZERO_MENU_THUMBNAIL", path)
	t.Chdir(t.TempDir()) // no fallback asset under the test CWD
	resetMenuThumbnailCache()
	t.Cleanup(resetMenuThumbnailCache)

	if got, ok := resolveMenuThumbnail(); ok || got != nil {
		t.Fatalf("oversize thumbnail accepted: %d bytes, %v", len(got), ok)
	}
}

func TestMenuThumbnailEnvNotImageRejected(t *testing.T) {
	path := useTempThumbnail(t, []byte("not an image at all"))
	t.Setenv("RHINZERO_MENU_THUMBNAIL", path)
	t.Chdir(t.TempDir())
	resetMenuThumbnailCache()
	t.Cleanup(resetMenuThumbnailCache)

	if got, ok := resolveMenuThumbnail(); ok || got != nil {
		t.Fatalf("non-image thumbnail accepted: %d bytes, %v", len(got), ok)
	}
}

func TestMenuThumbnailAllAbsent(t *testing.T) {
	t.Setenv("RHINZERO_MENU_THUMBNAIL", "")
	t.Chdir(t.TempDir())
	resetMenuThumbnailCache()
	t.Cleanup(resetMenuThumbnailCache)

	if got, ok := resolveMenuThumbnail(); ok || got != nil {
		t.Fatalf("absent thumbnail returned %d bytes, %v", len(got), ok)
	}
}
