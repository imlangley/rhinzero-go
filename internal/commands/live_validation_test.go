//go:build livedl

// Live downloader validation harness: exercises the real command engine,
// runners, cookies and send-path capture against one operator-supplied URL. It
// never opens a WhatsApp socket or sends a message; run it manually on the
// service host with a private env. The approved routing policy is reported and
// optionally asserted with LIVE_DL_EXPECT=inline|document.
package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/download"
)

// liveCapturedDoc records one document send (path or bytes).
type liveCapturedDoc struct {
	path string
	name string
	mime string
}

type liveCaptureMedia struct {
	videos     [][]byte
	docs       []liveCapturedDoc
	images     [][]byte
	audio      [][]byte
	captureDir string
}

func (m *liveCaptureMedia) SendSticker(context.Context, string, string, []byte) error { return nil }
func (m *liveCaptureMedia) SendImage(_ context.Context, _, _, _ string, data []byte) error {
	m.images = append(m.images, data)
	return nil
}
func (m *liveCaptureMedia) SendVideo(_ context.Context, _, _, _ string, data []byte) error {
	m.videos = append(m.videos, data)
	return nil
}
func (m *liveCaptureMedia) SendAudio(_ context.Context, _, _ string, data []byte, _ bool) error {
	m.audio = append(m.audio, data)
	return nil
}
func (m *liveCaptureMedia) SendDocument(_ context.Context, _, _, fileName, mime string, data []byte) error {
	dst := filepath.Join(m.captureDir, "sent-document"+liveDocExt(fileName))
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		return err
	}
	m.docs = append(m.docs, liveCapturedDoc{path: dst, name: fileName, mime: mime})
	return nil
}
func (m *liveCaptureMedia) SendDocumentCaption(ctx context.Context, chatJID, quotedID, fileName, mime, _ string, data []byte) error {
	return m.SendDocument(ctx, chatJID, quotedID, fileName, mime, data)
}

func liveDocExt(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if ext == "" || len(ext) > 8 {
		return ".bin"
	}
	return ext
}

func liveProbe(t *testing.T, path string, entries string) map[string]any {
	t.Helper()
	probe := os.Getenv("FFPROBE_BINARY")
	if probe == "" {
		probe = "ffprobe"
	}
	raw, err := exec.Command(probe, "-v", "error", "-show_entries", entries, "-of", "json", path).Output()
	if err != nil {
		t.Fatalf("probe %s: %v", filepath.Base(path), err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("parse probe: %v", err)
	}
	return out
}

func TestLiveDownloaderURL(t *testing.T) {
	url := strings.TrimSpace(os.Getenv("LIVE_DL_URL"))
	if url == "" {
		t.Skip("SKIP: set LIVE_DL_URL to run one real download")
	}
	env := config.LoadEnv(os.LookupEnv)
	dir := t.TempDir()
	media := &liveCaptureMedia{captureDir: t.TempDir()}
	deps := &Deps{
		Env: &env, TempDir: dir, Media: media,
		Queue: download.NewQueue("live-yt", 1, 1),
	}
	start := time.Now()
	if err := deps.downloadAndSend(context.Background(), "live-validation", "", url, planVideo); err != nil {
		t.Fatalf("downloadAndSend: %v", err)
	}
	t.Logf("pipeline elapsed: %s", time.Since(start).Round(time.Millisecond))

	// The approved policy routes a video to one of two RAM send paths. Capture
	// whichever fired instead of assuming an inline H.264 rendition.
	var out string
	inline := false
	switch {
	case len(media.videos) == 1:
		inline = true
		out = filepath.Join(dir, "sent.mp4")
		if err := os.WriteFile(out, media.videos[0], 0o600); err != nil {
			t.Fatal(err)
		}
	case len(media.docs) == 1:
		out = media.docs[0].path
		t.Logf("shipped as document: %s (%s)", media.docs[0].name, media.docs[0].mime)
	default:
		t.Fatalf("sends: %d inline videos, %d documents, want exactly one",
			len(media.videos), len(media.docs))
	}
	if st, err := os.Stat(out); err == nil {
		t.Logf("sent file: %d bytes", st.Size())
	}

	route := "document"
	if inline {
		route = "inline"
	}
	if want := strings.ToLower(strings.TrimSpace(os.Getenv("LIVE_DL_EXPECT"))); want != "" {
		if want != "inline" && want != "document" {
			t.Fatalf("LIVE_DL_EXPECT = %q, want inline or document", want)
		}
		if want != route {
			t.Fatalf("routed as %s, but LIVE_DL_EXPECT=%s", route, want)
		}
	}
	t.Logf("route: %s", route)

	probe := liveProbe(t, out, "stream=codec_type,codec_name,pix_fmt,width,height,avg_frame_rate:format=duration,size")
	streams, _ := probe["streams"].([]any)
	for _, item := range streams {
		stream, _ := item.(map[string]any)
		kind, _ := stream["codec_type"].(string)
		if kind == "video" {
			t.Logf("sent video: codec=%v pix_fmt=%v %vx%v fps=%v", stream["codec_name"], stream["pix_fmt"], stream["width"], stream["height"], stream["avg_frame_rate"])
			// Only the inline rendition is transcoded to H.264; a document
			// branch ships the original bytes, so HEVC is expected and valid.
			if inline {
				if codec, _ := stream["codec_name"].(string); codec != "h264" {
					t.Fatalf("inline video codec = %q, want h264 (fast WhatsApp rendition)", codec)
				}
			}
		}
		if kind == "audio" {
			t.Logf("sent audio: codec=%v", stream["codec_name"])
		}
	}
	if inline {
		ff := os.Getenv("FFMPEG_BINARY")
		if ff == "" {
			ff = "ffmpeg"
		}
		decodeArgs := []string{"-hide_banner", "-nostdin", "-v", "error", "-i", out}
		if st, err := os.Stat(out); err == nil && st.Size() > 64<<20 {
			// A full 4K decode is unnecessary for the send-path proof; five
			// seconds exercises the decoder and container without burning minutes.
			decodeArgs = append(decodeArgs, "-t", "5")
		}
		decodeArgs = append(decodeArgs, "-f", "null", "-")
		if diag, err := exec.Command(ff, decodeArgs...).CombinedOutput(); err != nil {
			t.Fatalf("sent inline media does not decode: %v: %s", err, diag)
		}
	} else {
		// No decode on the document branch: the original container may carry a
		// codec this build cannot render, which is exactly why it is a document.
		t.Logf("document branch: original media shipped unchanged, decode check skipped")
	}
	format, _ := probe["format"].(map[string]any)
	t.Logf("sent bytes: %v duration: %v", format["size"], format["duration"])
	fmt.Println("LIVE_DL_OK")
}
