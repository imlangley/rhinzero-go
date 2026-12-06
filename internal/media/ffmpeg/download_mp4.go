// download_mp4.go — top-level MP4 layout check for downloaded videos.
//
// TikTok's "Haze" upload trick rebuilds a file as ftyp + free + mdat (+ a
// second silent mdat) + moov, leaving an old movie header inside the free box.
// The sample's free box was 7,280 bytes. A normal faststart file, or a plain
// moov-at-end file with only a tiny free box, passes through. A large free
// placeholder, second mdat, duplicate moov, or moov-after-mdat with a
// non-trivial free box is rebuilt with -c copy; pictures are never re-encoded.
package ffmpeg

import (
	"encoding/binary"
	"os"
)

const (
	mp4MaxTopLevelBoxes = 64
	mp4LargeFreeBytes   = 1024
)

// mp4NeedsCleanRemux reports whether the top-level layout is suspicious enough
// to rebuild: moov after mdat, more than one mdat, a large free/skip
// placeholder, duplicate moov, or an unreadable/truncated box chain. A normal
// faststart MP4 returns false and is passed through unchanged.
func mp4NeedsCleanRemux(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() <= 0 {
		return true
	}
	size := st.Size()
	var offset int64
	var moov, mdat int64 = -1, -1
	mdats := 0
	freeBytes := int64(0)
	for boxes := 0; offset < size; boxes++ {
		if boxes >= mp4MaxTopLevelBoxes {
			return true
		}
		var header [8]byte
		if _, err := f.ReadAt(header[:], offset); err != nil {
			return true
		}
		boxSize := int64(binary.BigEndian.Uint32(header[:4]))
		kind := string(header[4:8])
		headerSize := int64(8)
		switch boxSize {
		case 1:
			var extended [8]byte
			if _, err := f.ReadAt(extended[:], offset+8); err != nil {
				return true
			}
			boxSize = int64(binary.BigEndian.Uint64(extended[:]))
			headerSize = 16
		case 0:
			boxSize = size - offset
		}
		if boxSize < headerSize || offset+boxSize > size {
			return true
		}
		switch kind {
		case "moov":
			if moov >= 0 {
				return true
			}
			moov = offset
		case "mdat":
			mdats++
			if mdat < 0 {
				mdat = offset
			}
		case "free", "skip":
			if boxSize > freeBytes {
				freeBytes = boxSize
			}
		}
		offset += boxSize
	}
	if offset != size || moov < 0 || mdat < 0 || mdats > 1 {
		return true
	}
	// A large free/skip placeholder is the Haze signature. A non-trivial free
	// box combined with moov after mdat is the same rebuilt layout; a normal
	// muxer's tiny free box is not enough to trigger a remux.
	if freeBytes > mp4LargeFreeBytes {
		return true
	}
	return moov > mdat && freeBytes > 8
}
