package wa

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
)

// TestStickerPackZIPCapRejectedBeforeRead proves the 128 MiB native pack ceiling
// is the shared pack-ZIP cap and that an over-cap file is refused from its stat
// alone: reading it first would allocate the whole ZIP just to fail.
func TestStickerPackZIPCapRejectedBeforeRead(t *testing.T) {
	if maxStickerPackZIPBytes != media.MaxPackZIPBytes {
		t.Fatalf("pack ZIP cap = %d, want shared %d", maxStickerPackZIPBytes, media.MaxPackZIPBytes)
	}
	path := filepath.Join(t.TempDir(), "pack.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxStickerPackZIPBytes + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = readStickerPackZIP(&pack.Bundle{ZipPath: path})
	if err == nil {
		t.Fatal("over-cap pack ZIP accepted")
	}
	for _, want := range []string{strconv.Itoa(maxStickerPackZIPBytes + 1), strconv.Itoa(maxStickerPackZIPBytes)} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("pack ZIP error %q missing %q", err, want)
		}
	}
}
