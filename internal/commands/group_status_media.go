// group_status_media.go - the ONE status-publish payload guard, shared by
// `.upswgc` (group_status_cmds.go) and `.broadcast mode swgc`
// (broadcast_cmds.go prepareSWGCMedia).
//
// A status upload is bounded by LOCAL policy (operator decision: the WhatsApp
// app FAQ's 90 s status video plus a 100 MB inline ceiling), not by an upstream
// guarantee this code can verify. The transport
// (internal/app/group_status_transport.go) keeps the same byte caps and the
// same duration check as a last gate, but the user-facing rejection has to
// happen here: the command layer gives media-specific recovery as a
// *dispatch.UsageError, so the dispatcher sends one message and
// refunds in full instead of reporting a media failure.
//
// Both call sites run this AFTER the bytes arrive and BEFORE any upload/send, so
// a batch is aborted before its first target rather than producing a partial
// report for a deterministic rejection.
package commands

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/media/sticker"
)

// groupStatusBoxWalkCap bounds how many ISO-BMFF boxes the duration reader
// walks per level. A real moov sits within a handful of top-level boxes.
const groupStatusBoxWalkCap = 64

// groupStatusMediaGuard applies the per-kind limits to a downloaded status
// payload: the shared sticker guard for a sticker, the byte ceiling for
// image/audio/video and, for video, the 90 s duration limit. declaredSeconds is
// the source leaf's own video length, used only when the container cannot be
// measured.
func groupStatusMediaGuard(kind string, data []byte, declaredSeconds uint32) error {
	if kind == "" {
		return nil // text status: the transport validates the caption
	}
	if kind == "sticker" {
		// One guard for the static/animated split, the sticker canvas and the
		// animation length; the transport calls the same function.
		return GroupStatusStickerGuard(data)
	}
	size := uint64(len(data))
	limit := statusInlineLimit(kind)
	if size > uint64(limit) {
		return &dispatch.UsageError{Message: groupStatusSizeHint(kind)}
	}
	if kind == "video" {
		return groupStatusVideoGuard(data, declaredSeconds)
	}
	return nil
}

// GroupStatusStickerGuard is the ONE sticker check for a status publish: both
// `.upswgc`/`.broadcast mode swgc` run it before the batch and the transport runs
// it again before any upload. A structurally valid animated WebP is judged by its
// canvas and frame duration - the installed decoder reads only still WebP, so
// forcing it through DecodeBounded would refuse a valid sticker - while every
// other payload must decode as a still inside the sticker canvas.
func GroupStatusStickerGuard(data []byte) error {
	if mediaimage.ValidateAnimatedWebP(data, sticker.MaxSide) {
		limitMS := media.MaxStickerSeconds * 1000
		ms, ok := mediaimage.WebPDurationMS(data)
		if !ok || ms == 0 || ms > uint64(limitMS) {
			return &dispatch.UsageError{Message: groupStatusStickerDurationHint(ms, ok, limitMS)}
		}
		if len(data) > media.MaxStickerAnimatedBytes {
			return &dispatch.UsageError{Message: groupStatusSizeHint("sticker")}
		}
		return nil
	}
	if len(data) > media.MaxStickerStaticBytes {
		return &dispatch.UsageError{Message: groupStatusSizeHint("sticker")}
	}
	if _, _, err := mediaimage.DecodeBounded(bytes.NewReader(data),
		int64(media.MaxStickerStaticBytes), sticker.MaxSide); err != nil {
		// Plain cause (no numbers apply): neither a bounded still inside the
		// sticker canvas nor a valid animation is a broken sticker payload.
		return fmt.Errorf("group status: sticker is not a valid still within the sticker canvas: %w", err)
	}
	return nil
}

func groupStatusSizeHint(kind string) string {
	switch kind {
	case "image":
		return "gambar aslinya kegedean buat status. coba kompres atau kecilkan resolusinya dulu ya."
	case "audio":
		return "audio aslinya kegedean buat status. coba kompres atau potong audionya dulu ya."
	case "video":
		return "video aslinya kegedean buat status. coba kompres atau potong videonya dulu ya."
	case "sticker":
		return "stiker aslinya kegedean buat status. coba kompres stikernya atau pakai stiker lain ya."
	default:
		return "file aslinya kegedean buat status. coba kompres dulu ya."
	}
}

func groupStatusStickerDurationHint(ms uint64, readable bool, limitMS int) string {
	if !readable || ms == 0 {
		return fmt.Sprintf("durasi stiker animasi status ga kebaca. pakai stiker dengan durasi yang jelas, maksimal %d detik ya.", limitMS/1000)
	}
	return fmt.Sprintf("stiker animasinya terlalu panjang buat status. potong jadi maksimal %d detik atau pakai stiker lain ya.", limitMS/1000)
}

// statusInlineLimit is the byte ceiling for one status media kind. Each value is
// the SAME constant wa.NormalizeOversizeMedia compares against, so a status never
// hands the prepare path a payload it would turn into a document bubble (a status
// envelope cannot carry a document). It is the PRE-ARRIVAL ceiling: a sticker
// uses the animated one here and GroupStatusStickerGuard refines it once the
// bytes can prove static versus animated.
func statusInlineLimit(kind string) int64 {
	switch kind {
	case "video":
		return media.MaxInlineVideoBytes
	case "sticker":
		return media.MaxStickerAnimatedBytes
	default: // image, audio
		return media.MaxInlineImageAudioBytes
	}
}

// groupStatusVideoGuard enforces the 90 s status-video limit (90 s inclusive).
// The container's own movie duration wins whenever it can be read, so a leaf
// whose metadata is empty OR understates the length cannot smuggle a longer
// video through. A valid declared length is the fallback for a container this
// bounded reader cannot parse; when NEITHER is available the payload is refused
// - an unprovable duration is not treated as short.
func groupStatusVideoGuard(data []byte, declaredSeconds uint32) error {
	limit := media.MaxStatusVideoSeconds
	seconds, ok := groupStatusMP4Seconds(data)
	if !ok {
		if declaredSeconds == 0 {
			return &dispatch.UsageError{Message: groupStatusDurationUnknownHint(limit)}
		}
		seconds = float64(declaredSeconds)
	}
	if seconds > float64(limit) {
		return &dispatch.UsageError{Message: groupStatusDurationHint(seconds, limit)}
	}
	return nil
}

// GroupStatusVideoLimit is the exported last-gate form of groupStatusVideoGuard.
// The transport (internal/app) calls it before any upload so a non-command
// caller cannot publish an over-long or unmeasurable status video either.
func GroupStatusVideoLimit(data []byte, declaredSeconds uint32) error {
	return groupStatusVideoGuard(data, declaredSeconds)
}

func groupStatusDurationHint(seconds float64, limit int) string {
	return fmt.Sprintf("video aslinya terlalu panjang buat status (%.0f detik). potong jadi maksimal %d detik, lalu kirim ulang ya.", math.Ceil(seconds), limit)
}

// groupStatusDurationUnknownHint refuses a video whose length neither the
// container nor the leaf metadata can prove, naming the limit.
func groupStatusDurationUnknownHint(limit int) string {
	return fmt.Sprintf("durasi video status ga kebaca. kirim video dengan durasi yang jelas, maksimal %d detik ya.", limit)
}

// groupStatusMP4Seconds reads the movie duration declared by an ISO-BMFF
// (MP4/MOV) mvhd box. It walks box headers only: no decode, no allocation, and
// at most groupStatusBoxWalkCap boxes per level. ok=false for a non-MP4 payload,
// a fragmented file whose mvhd duration is 0, or a truncated header - the caller
// then falls back to the leaf metadata rather than to a guess.
func groupStatusMP4Seconds(data []byte) (float64, bool) {
	moov, ok := groupStatusFindBox(data, "moov")
	if !ok {
		return 0, false
	}
	mvhd, ok := groupStatusFindBox(moov, "mvhd")
	if !ok || len(mvhd) < 4 {
		return 0, false
	}
	switch mvhd[0] {
	case 0: // version 0: 4-byte timescale at 12, 4-byte duration at 16
		if len(mvhd) < 20 {
			return 0, false
		}
		return groupStatusSeconds(binary.BigEndian.Uint32(mvhd[12:16]), uint64(binary.BigEndian.Uint32(mvhd[16:20])))
	case 1: // version 1: 4-byte timescale at 20, 8-byte duration at 24
		if len(mvhd) < 32 {
			return 0, false
		}
		return groupStatusSeconds(binary.BigEndian.Uint32(mvhd[20:24]), binary.BigEndian.Uint64(mvhd[24:32]))
	}
	return 0, false
}

func groupStatusSeconds(timescale uint32, duration uint64) (float64, bool) {
	if timescale == 0 || duration == 0 {
		return 0, false
	}
	return float64(duration) / float64(timescale), true
}

// groupStatusFindBox returns the payload (header excluded) of the first box of
// type want inside container. A size that overruns the container is refused
// rather than trusted.
func groupStatusFindBox(container []byte, want string) ([]byte, bool) {
	for off, n := 0, 0; off+8 <= len(container) && n < groupStatusBoxWalkCap; n++ {
		size := uint64(binary.BigEndian.Uint32(container[off : off+4]))
		typ := string(container[off+4 : off+8])
		header := uint64(8)
		switch size {
		case 0: // box runs to the end of the container
			size = uint64(len(container) - off)
		case 1: // 64-bit largesize follows the type
			if off+16 > len(container) {
				return nil, false
			}
			size = binary.BigEndian.Uint64(container[off+8 : off+16])
			header = 16
		}
		if size < header || size > uint64(len(container)-off) {
			return nil, false
		}
		if typ == want {
			return container[off+int(header) : off+int(size)], true
		}
		off += int(size)
	}
	return nil, false
}
