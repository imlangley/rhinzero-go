package download

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseMetadataFieldsAndRejectsPartial(t *testing.T) {
	meta, err := ParseMetadata(`{"title":"Judul","uploader":"@akun","duration":125,"view_count":12345,"like_count":678,"upload_date":"20261125","format":"mp4","filesize":"2048"}`)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Title != "Judul" || meta.Uploader != "@akun" || meta.Duration != 125 ||
		meta.ViewCount != 12345 || meta.LikeCount != 678 || meta.UploadDate != "20261125" ||
		meta.Format != "mp4" || meta.FileSize != 2048 {
		t.Fatalf("metadata = %+v", meta)
	}
	for _, raw := range []string{"", "{", `{"title":"x"} {"title":"y"}`, strings.Repeat("x", maxMetadataBytes+1), "[]"} {
		if _, err := ParseMetadata(raw); err == nil {
			t.Fatalf("accepted bad metadata: %.20q", raw)
		}
	}
}

func TestReadMediaMetadataUsesSameProcessInfoJson(t *testing.T) {
	dir := t.TempDir()
	media := filepath.Join(dir, "Judul-abc123.mp4")
	info := filepath.Join(dir, "Judul-abc123.info.json")
	if err := os.WriteFile(media, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	body := `{"title":"Judul","uploader":"@akun","duration":61,"view_count":900}`
	if err := os.WriteFile(info, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	meta, err := ReadMediaMetadata(media)
	if err != nil || meta.Title != "Judul" || meta.Uploader != "@akun" || meta.Duration != 61 || meta.ViewCount != 900 {
		t.Fatalf("same-process sidecar = %+v, err=%v", meta, err)
	}
	if _, err := ReadMediaMetadata(filepath.Join(dir, "missing.mp4")); err == nil {
		t.Fatal("missing info json was treated as success")
	}
	bad := filepath.Join(dir, "bad.mp4")
	if err := os.WriteFile(bad, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad.info.json"), []byte(`{"title":"broken"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadMediaMetadata(bad); err == nil {
		t.Fatal("malformed info json was treated as success")
	}
	large := filepath.Join(dir, "large.mp4")
	if err := os.WriteFile(large, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "large.info.json"), []byte(strings.Repeat("x", maxMetadataBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadMediaMetadata(large); err == nil {
		t.Fatal("oversized info json was treated as success")
	}
}

type gallerySidecarExec struct{}

func (gallerySidecarExec) Run(_ context.Context, opts ExecOptions) (string, string, error) {
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	if err := png.Encode(&buf, img); err != nil {
		return "", "", err
	}
	files := map[string]string{
		"post_1.jpg":           buf.String(),
		"post_1.metadata.json": `{"title":"Gallery","uploader":"@galeri","view_count":7}`,
		"post_1.json":          `{"like_count":3}`,
		"post_1.info.json":     `{"title":"WRONG-YT-DLP"}`,
		"post_1.jpg.part":      "unfinished",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(opts.Dir, name), []byte(body), 0o600); err != nil {
			return "", "", err
		}
	}
	return "", "", nil
}

func TestGallerySidecarsAreNeverMedia(t *testing.T) {
	dir := t.TempDir()
	paths, err := (GalleryDLRunner{}).RunAll(context.Background(), gallerySidecarExec{}, "https://example.com/g", dir, GalleryDLOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || filepath.Base(paths[0]) != "post_1.jpg" {
		t.Fatalf("media paths = %q, want only post_1.jpg", paths)
	}
	meta, err := ReadGalleryMetadata(dir)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Title != "Gallery" || meta.Uploader != "@galeri" || meta.ViewCount != 7 || meta.LikeCount != 3 {
		t.Fatalf("gallery sidecars = %+v", meta)
	}
	if meta.Title == "WRONG-YT-DLP" {
		t.Fatal("yt-dlp info json fed gallery caption")
	}
}
