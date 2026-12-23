package download

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/media"
)

// TestYTDLPDownloadRejectsOversizedOutput proves an output file above the runner
// cap is deleted and reported as a typed size failure, because --max-filesize
// cannot bound a size the provider never declared.
func TestYTDLPDownloadRejectsOversizedOutput(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "big.mp4")
	if err := os.WriteFile(out, []byte(strings.Repeat("x", 64)), 0o600); err != nil {
		t.Fatal(err)
	}
	fe := &fakeExec{stdout: ytdlpFilePrefix + out + "\n"}

	_, err := (YTDLPRunner{}).Run(context.Background(), fe, "https://example.com/x", dir, YTDLPOptions{MaxFileBytes: 32})
	if !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("err = %v, want ErrFileTooLarge", err)
	}
	var size *media.SizeError
	if !errors.As(err, &size) || size.Size != 64 || size.Cap != 32 {
		t.Fatalf("err = %v, want a media.SizeError of 64 bytes against the 32-byte cap", err)
	}
	if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
		t.Fatalf("over-cap staging file still exists (stat err = %v)", statErr)
	}
}

// TestYTDLPDownloadKeepsCapSizedOutput proves the boundary is inclusive.
func TestYTDLPDownloadKeepsCapSizedOutput(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "ok.mp4")
	if err := os.WriteFile(out, []byte(strings.Repeat("x", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	fe := &fakeExec{stdout: ytdlpFilePrefix + out + "\n"}

	got, err := (YTDLPRunner{}).Run(context.Background(), fe, "https://example.com/x", dir, YTDLPOptions{MaxFileBytes: 32})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if got != out {
		t.Fatalf("path = %q, want %q", got, out)
	}
}

// TestGalleryDownloadSkipsOversizedFiles proves the per-file postflight check
// keeps an over-cap file out of a mixed gallery instead of failing the batch.
func TestGalleryDownloadSkipsOversizedFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "small.jpg"), []byte("tiny"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "huge.jpg"), []byte(strings.Repeat("x", 64)), 0o600); err != nil {
		t.Fatal(err)
	}

	paths, err := (GalleryDLRunner{}).RunAll(context.Background(), &fakeExec{}, "https://example.com/x", dir, GalleryDLOptions{MaxFileBytes: 32})
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	if len(paths) != 1 || !strings.HasSuffix(paths[0], "small.jpg") {
		t.Fatalf("paths = %v, want only small.jpg", paths)
	}
}

// TestGalleryDownloadAllOverCapReportsSize proves a batch where nothing is
// under the cap returns the real size and limit instead of "no output file".
func TestGalleryDownloadAllOverCapReportsSize(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "huge.jpg")
	if err := os.WriteFile(big, []byte(strings.Repeat("x", 64)), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := (GalleryDLRunner{}).RunAll(context.Background(), &fakeExec{}, "https://example.com/x", dir, GalleryDLOptions{MaxFileBytes: 32})
	if !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("err = %v, want ErrFileTooLarge", err)
	}
	var size *media.SizeError
	if !errors.As(err, &size) || size.Size != 64 || size.Cap != 32 || size.Minimum {
		t.Fatalf("err = %v, want an exact 64-byte size against the 32-byte cap", err)
	}
	if strings.Contains(size.Hint(), "byte") || !strings.Contains(size.Hint(), "kompres") {
		t.Fatalf("hint = %q, want recovery without exposing the typed sizes", size.Hint())
	}
}
