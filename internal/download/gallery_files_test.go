package download

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestGalleryFilesOrderAndRejectUnfinished(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"post_10.png", "post_2.png", "post_1.png", "post_3.png.part", "meta.json", "audio.mp3"} {
		writeFile(t, filepath.Join(dir, name), "bytes")
	}
	writeFile(t, filepath.Join(dir, "empty.png"), "")
	runner := &fakeExec{}
	files, err := (GalleryDLRunner{}).RunAll(context.Background(), runner, "https://example.com/gallery", dir, GalleryDLOptions{MaxItems: 3, Binary: "configured-gallery"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"post_1.png", "post_2.png", "post_10.png"}
	if len(files) != len(want) {
		t.Fatalf("finished files: %v", files)
	}
	for i := range want {
		if filepath.Base(files[i]) != want[i] {
			t.Fatalf("media order: %v", files)
		}
	}
	if runner.lastCall().Binary != "configured-gallery" {
		t.Fatal("binary override ignored")
	}
}

func TestGalleryRejectsTruncatedProcessOutput(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "post.png"), "bytes")
	if _, err := (GalleryDLRunner{}).RunAll(context.Background(), &fakeExec{err: ErrOutputTruncated}, "https://example.com/gallery", dir, GalleryDLOptions{}); !errors.Is(err, ErrOutputTruncated) {
		t.Fatalf("truncation reported success or lost cause: %v", err)
	}
}

func TestRunnerErrorClassificationPreservesCause(t *testing.T) {
	cause := errors.New("fixture process failure")
	for _, classify := range []func(error) error{classifyYTDLPError, classifyGalleryDLError} {
		if !errors.Is(classify(cause), cause) {
			t.Fatal("subprocess cause lost during classification")
		}
		if !errors.Is(classify(context.DeadlineExceeded), context.DeadlineExceeded) {
			t.Fatal("deadline cause lost during classification")
		}
	}
}
