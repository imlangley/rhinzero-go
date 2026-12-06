package ffmpeg

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func mp4TestBox(kind string, payload int) []byte {
	size := payload + 8
	box := make([]byte, size)
	binary.BigEndian.PutUint32(box[:4], uint32(size))
	copy(box[4:8], kind)
	return box
}

func writeMP4TestFile(t *testing.T, boxes ...[]byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "layout.mp4")
	var data []byte
	for _, box := range boxes {
		data = append(data, box...)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMP4NeedsCleanRemux(t *testing.T) {
	cases := []struct {
		name  string
		boxes [][]byte
		want  bool
	}{
		{
			name:  "faststart with tiny free passes",
			boxes: [][]byte{mp4TestBox("ftyp", 16), mp4TestBox("moov", 8), mp4TestBox("free", 0), mp4TestBox("mdat", 32)},
			want:  false,
		},
		{
			name:  "plain moov at end with tiny free passes",
			boxes: [][]byte{mp4TestBox("ftyp", 16), mp4TestBox("free", 0), mp4TestBox("mdat", 32), mp4TestBox("moov", 8)},
			want:  false,
		},
		{
			name:  "large free placeholder is suspicious",
			boxes: [][]byte{mp4TestBox("ftyp", 16), mp4TestBox("free", 7280), mp4TestBox("mdat", 32), mp4TestBox("moov", 8)},
			want:  true,
		},
		{
			name:  "second silent mdat is suspicious",
			boxes: [][]byte{mp4TestBox("ftyp", 16), mp4TestBox("moov", 8), mp4TestBox("mdat", 32), mp4TestBox("mdat", 110)},
			want:  true,
		},
		{
			name:  "duplicate moov is suspicious",
			boxes: [][]byte{mp4TestBox("ftyp", 16), mp4TestBox("moov", 8), mp4TestBox("moov", 8), mp4TestBox("mdat", 32)},
			want:  true,
		},
		{
			name:  "missing moov is suspicious",
			boxes: [][]byte{mp4TestBox("ftyp", 16), mp4TestBox("mdat", 32)},
			want:  true,
		},
		{
			name:  "moov after mdat with non-trivial free is suspicious",
			boxes: [][]byte{mp4TestBox("ftyp", 16), mp4TestBox("free", 64), mp4TestBox("mdat", 32), mp4TestBox("moov", 8)},
			want:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := mp4NeedsCleanRemux(writeMP4TestFile(t, tc.boxes...)); got != tc.want {
				t.Fatalf("mp4NeedsCleanRemux = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMP4NeedsCleanRemuxTruncatedBox(t *testing.T) {
	path := filepath.Join(t.TempDir(), "truncated.mp4")
	// A 32-bit size that claims 64 bytes but only carries the 8-byte header.
	if err := os.WriteFile(path, []byte{0, 0, 0, 64, 'm', 'o', 'o', 'v'}, 0o600); err != nil {
		t.Fatal(err)
	}
	if !mp4NeedsCleanRemux(path) {
		t.Fatal("truncated box chain was accepted")
	}
}

func TestMP4NeedsCleanRemuxMissingFile(t *testing.T) {
	if !mp4NeedsCleanRemux(filepath.Join(t.TempDir(), "absent.mp4")) {
		t.Fatal("missing file was accepted")
	}
}
