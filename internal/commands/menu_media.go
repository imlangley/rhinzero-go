// menu_media.go — .setthumb / .setvideo: one owner command that stores THE
// menu media (.menu / .allmenu header), auto-detecting image vs video from the
// payload itself (v1 owner.js:1229-1250 split the two by command name; the
// sniff now decides, and .setvideo stays an alias so v1 users are not broken).
//
// Storage is local only, inside the app data dir (config.Env.AuthDir — the
// directory that already holds config.json and the WA session). v1 uploaded
// videos to TermaiCdn and stored the URL; that third-party round trip is a
// recorded deviation, not ported.
//
// One authoritative record: exactly one file (menu-media.bin) holds the active
// media and its kind is derived from the bytes on every read. There is no
// second selector that can contradict the record; legacy per-kind files from
// earlier builds are removed on write/reset and otherwise ignored.
package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/disintegration/imaging"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

const (
	// menuImageInputCap bounds the inbound image. It is the shared menu image
	// bound, not the adapter's wider inline cap: the image is decoded and
	// re-encoded to a 1280px JPEG, so a larger source only costs RAM.
	menuImageInputCap = media.MaxMenuImageBytes
	// menuImageSide is the re-encoded JPEG's longest side.
	menuImageSide = 1280
	// menuVideoCap bounds the stored video (operator spec). The adapter now
	// routes anything over the shared inline cap to a document, so this bound
	// is reachable and is the real gate, not a placeholder. The 60 s rule
	// applies when the envelope carries a trusted duration (see
	// menuMediaSeconds).
	menuVideoCap = media.MaxMenuVideoBytes
	// menuVideoSecondsCap mirrors the operator spec (60 s).
	menuVideoSecondsCap = 60
)

const (
	menuMediaImage = "image"
	menuMediaVideo = "video"
	// menuMediaName is the single active record. The stored bytes are always
	// validated: image = re-encoded JPEG, video = MP4 container.
	menuMediaName = "menu-media.bin"
	// legacy per-kind files written by the first cut of this feature.
	menuMediaLegacyImage = "menu-media.jpg"
	menuMediaLegacyVideo = "menu-media.mp4"
)

// menuMediaPath is the one active record path.
func menuMediaPath(dir string) string { return filepath.Join(dir, menuMediaName) }

func menuLegacyPaths(dir string) []string {
	return []string{filepath.Join(dir, menuMediaLegacyImage), filepath.Join(dir, menuMediaLegacyVideo)}
}

// sniffMenuMedia classifies stored/inbound bytes without trusting a caller's
// MIME: JPEG (the only image form stored) or an MP4 container.
func sniffMenuMedia(data []byte) string {
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return menuMediaImage
	}
	if len(data) >= 8 && string(data[4:8]) == "ftyp" {
		return menuMediaVideo
	}
	return ""
}

// menuMedia loads the stored menu media. Missing or unreadable files read as
// absent so a corrupt file degrades to the text menu, never a send failure;
// unexpected disk errors are logged, not swallowed silently.
func (dp *Deps) menuMedia() (kind string, data []byte, ok bool) {
	dir := dp.menuMediaDir()
	if dir == "" {
		return "", nil, false
	}
	path := menuMediaPath(dir)
	fi, err := os.Lstat(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("menu_media_stat_failed", "err", err.Error())
		}
		return "", nil, false
	}
	if !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > menuVideoCap {
		slog.Warn("menu_media_invalid_file", "size", fi.Size(), "regular", fi.Mode().IsRegular())
		return "", nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		slog.Warn("menu_media_open_failed", "err", err.Error())
		return "", nil, false
	}
	defer f.Close()
	// Bounded read: one byte over the cap proves corruption without loading
	// an arbitrarily large file.
	data, err = io.ReadAll(io.LimitReader(f, menuVideoCap+1))
	if err != nil {
		slog.Warn("menu_media_read_failed", "err", err.Error())
		return "", nil, false
	}
	if int64(len(data)) > menuVideoCap {
		slog.Warn("menu_media_oversize", "size", len(data))
		return "", nil, false
	}
	kind = sniffMenuMedia(data)
	if kind == "" {
		slog.Warn("menu_media_unrecognized")
		return "", nil, false
	}
	return kind, data, true
}

func (dp *Deps) menuMediaDir() string {
	if dp.Env == nil || dp.Env.AuthDir == "" {
		return ""
	}
	return dp.Env.AuthDir
}

// setMenuMedia is the .setthumb / .setvideo handler (owner-only route).
func (dp *Deps) setMenuMedia() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if len(cc.Envelope.Args) > 0 && strings.EqualFold(cc.Envelope.Args[0], "reset") {
			return dp.resetMenuMedia(ctx, cc)
		}
		if dp.DownloadMedia == nil {
			return &dispatch.UsageError{Message: "balas atau kirim gambarnya dulu ya."}
		}
		data, _, err := dp.DownloadMedia(ctx, cc.Envelope)
		if err != nil || len(data) == 0 {
			return &dispatch.UsageError{Message: "balas atau kirim gambarnya dulu ya."}
		}
		kind, err := normalizeMenuMedia(data, cc.Envelope)
		if err != nil {
			return err
		}
		stored, err := encodeMenuMedia(kind, data)
		if err != nil {
			return err
		}
		dir := dp.menuMediaDir()
		if dir == "" {
			return fmt.Errorf("setthumb: app data dir (WA_AUTH_DIR) tidak tersedia")
		}
		// Validate + encode BEFORE touching disk, then write atomically; the
		// previous media survives any failure in between.
		if err := writeMenuMediaFile(menuMediaPath(dir), stored); err != nil {
			return fmt.Errorf("setthumb: simpan media: %w", err)
		}
		// Legacy per-kind files are no longer read; removal is housekeeping
		// only, so a failure cannot contradict the active record.
		for _, legacy := range menuLegacyPaths(dir) {
			if err := os.Remove(legacy); err != nil && !errors.Is(err, fs.ErrNotExist) {
				slog.Warn("menu_media_legacy_remove_failed", "path", legacy, "err", err.Error())
			}
		}
		label := "gambar"
		if kind == menuMediaVideo {
			label = "video"
		}
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
			fmt.Sprintf("*sip*, media menu (%s) udah gua atur.", label))
	}
}

func (dp *Deps) resetMenuMedia(ctx context.Context, cc *dispatch.CommandContext) error {
	dir := dp.menuMediaDir()
	if dir != "" {
		var failed []string
		for _, path := range append([]string{menuMediaPath(dir)}, menuLegacyPaths(dir)...) {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				failed = append(failed, filepath.Base(path))
			}
		}
		if len(failed) > 0 {
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
				"gua gagal reset media menu ("+strings.Join(failed, ", ")+"), media lama masih kepake ya.")
		}
		// Verify the active record is really gone before claiming success.
		if _, err := os.Lstat(menuMediaPath(dir)); err == nil {
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
				"gua gagal reset media menu, file aktifnya masih ada ya.")
		}
	}
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
		"media menu udah gua reset.")
}

// menuMediaSeconds returns the trusted duration for an attached or quoted
// video when the normalized envelope carries one.
func menuMediaSeconds(env ingest.Envelope) (uint32, bool) {
	if env.Media.Kind == ingest.MediaVideo && env.Media.Seconds > 0 {
		return env.Media.Seconds, true
	}
	if q := env.Quoted; q != nil && q.RawQuoted != nil {
		if v := q.RawQuoted.GetVideoMessage(); v != nil && v.GetSeconds() > 0 {
			return v.GetSeconds(), true
		}
	}
	return 0, false
}

// normalizeMenuMedia sniffs the payload itself (never the caller's MIME),
// enforces the input bounds and the 60 s rule when a trusted duration exists.
func normalizeMenuMedia(data []byte, env ingest.Envelope) (string, error) {
	size := int64(len(data))
	mp4 := len(data) >= 8 && string(data[4:8]) == "ftyp"
	if mp4 {
		if size > menuVideoCap {
			return "", &dispatch.UsageError{Message: media.SizeHint(uint64(size), menuVideoCap)}
		}
		if seconds, known := menuMediaSeconds(env); known && seconds > menuVideoSecondsCap {
			return "", &dispatch.UsageError{Message: "video maksimal 60 detik, potong dulu ya."}
		}
		// shortcut: unknown video duration accepted up to size cap; enforce duration if envelope/probe starts supplying it.
		return menuMediaVideo, nil
	}
	if size > menuImageInputCap {
		return "", &dispatch.UsageError{Message: media.SizeHint(uint64(size), menuImageInputCap)}
	}
	// Decode validates the image; the re-encode happens later.
	if _, _, err := image.DecodeBounded(bytes.NewReader(data), menuImageInputCap, 8192); err != nil {
		return "", &dispatch.UsageError{Message: "kirim gambar atau video MP4 ya."}
	}
	return menuMediaImage, nil
}

// encodeMenuMedia prepares bytes for storage: images are re-encoded to JPEG
// with the longest side at most 1280 px; videos must already be MP4 (checked
// by the sniff) and are stored as received.
func encodeMenuMedia(kind string, data []byte) ([]byte, error) {
	if kind != menuMediaImage {
		return data, nil
	}
	img, _, err := image.DecodeBounded(bytes.NewReader(data), menuImageInputCap, 8192)
	if err != nil {
		return nil, &dispatch.UsageError{Message: "gambarnya ga kebaca nih."}
	}
	fit := imaging.Fit(img, menuImageSide, menuImageSide, imaging.Lanczos)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, fit, nil); err != nil {
		return nil, fmt.Errorf("setthumb: encode jpeg: %w", err)
	}
	return out.Bytes(), nil
}

// writeMenuMediaFile writes atomically: temp file in the same directory,
// fsync, rename, then a best-effort directory sync so a crash on Linux does not
// lose the rename. A failed write leaves the previous media untouched.
func writeMenuMediaFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync() // best effort: not supported on every platform
		_ = d.Close()
	}
	return nil
}
