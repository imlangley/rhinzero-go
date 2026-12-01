package commands

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func useTempThumbnail(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "thumbnail.jpg")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func useRealThumbnail(t *testing.T) []byte {
	t.Helper()
	src := realMenuJPEG(t, 64)
	t.Setenv("RHINZERO_MENU_THUMBNAIL", useTempThumbnail(t, src))
	t.Chdir(t.TempDir())
	return src
}

func TestMenuThumbnailEnvValidJPEG(t *testing.T) {
	src := useRealThumbnail(t)

	got, ok := resolveMenuThumbnail()
	if !ok || !bytes.Equal(got, src) {
		t.Fatalf("resolveMenuThumbnail() = %d bytes, %v; want the valid JPEG byte-identical (%d bytes)", len(got), ok, len(src))
	}
}

func TestMenuThumbnailEnvOversizeRejected(t *testing.T) {
	data := append(bytes.Repeat([]byte{0xFF}, menuThumbnailMaxBytes+1), 0xD8, 0xFF)
	data[0], data[1], data[2] = 0xFF, 0xD8, 0xFF
	path := useTempThumbnail(t, data)
	t.Setenv("RHINZERO_MENU_THUMBNAIL", path)
	t.Chdir(t.TempDir()) // no fallback asset under the test CWD

	if got, ok := resolveMenuThumbnail(); ok || got != nil {
		t.Fatalf("oversize thumbnail accepted: %d bytes, %v", len(got), ok)
	}
}

func TestMenuThumbnailEnvNotImageRejected(t *testing.T) {
	path := useTempThumbnail(t, []byte("not an image at all"))
	t.Setenv("RHINZERO_MENU_THUMBNAIL", path)
	t.Chdir(t.TempDir())

	if got, ok := resolveMenuThumbnail(); ok || got != nil {
		t.Fatalf("non-image thumbnail accepted: %d bytes, %v", len(got), ok)
	}
}

func TestMenuThumbnailCorruptJPEGRejected(t *testing.T) {
	// A real JPEG header followed by garbage must not pass on magic alone.
	corrupt := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x00}, 64)...)
	path := useTempThumbnail(t, corrupt)
	t.Setenv("RHINZERO_MENU_THUMBNAIL", path)
	t.Chdir(t.TempDir())

	if got, ok := resolveMenuThumbnail(); ok || got != nil {
		t.Fatalf("corrupt JPEG accepted: %d bytes, %v", len(got), ok)
	}
}

func TestMenuThumbnailValidPNGNormalizedToJPEG(t *testing.T) {
	png := tinyMenuPNG(t)
	path := useTempThumbnail(t, png)
	t.Setenv("RHINZERO_MENU_THUMBNAIL", path)
	t.Chdir(t.TempDir())

	got, ok := resolveMenuThumbnail()
	if !ok {
		t.Fatal("valid PNG rejected; want a normalized real JPEG")
	}
	if !bytes.HasPrefix(got, []byte{0xFF, 0xD8, 0xFF}) {
		t.Fatalf("PNG forwarded raw into JPEGThumbnail fields: %x", got[:min(4, len(got))])
	}
	if bytes.Equal(got, png) {
		t.Fatal("PNG bytes forwarded unchanged; want the JPEG re-encode")
	}
}

func TestMenuThumbnailAssetAddedLaterTakesEffect(t *testing.T) {
	t.Setenv("RHINZERO_MENU_THUMBNAIL", "")
	t.Chdir(t.TempDir())

	if _, ok := resolveMenuThumbnail(); ok {
		t.Fatal("absent asset resolved")
	}
	// A newly provided asset must be picked up on the next request, without a
	// restart or cache reset (v1 cachedReadFileSync re-checks per request).
	src := realMenuJPEG(t, 64)
	if err := os.MkdirAll("assets", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("assets", "thumbnail.jpg"), src, 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok := resolveMenuThumbnail()
	if !ok || !bytes.Equal(got, src) {
		t.Fatalf("newly added asset not picked up: %d bytes, %v", len(got), ok)
	}
}

func TestMenuThumbnailAllAbsent(t *testing.T) {
	t.Setenv("RHINZERO_MENU_THUMBNAIL", "")
	t.Chdir(t.TempDir())

	if got, ok := resolveMenuThumbnail(); ok || got != nil {
		t.Fatalf("absent thumbnail returned %d bytes, %v", len(got), ok)
	}
}
