package ffmpeg

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// TestAnimatedWebPToleratesTrailingBytes locks the tolerant RIFF binding of the
// converter: a container whose declared size ends before the buffer is still
// animated, unlike pack/wa/r2 which require an exact match.
func TestAnimatedWebPToleratesTrailingBytes(t *testing.T) {
	base := readTestdata(t, "fixtures-animated.webp")
	trailing := append(append([]byte{}, base...), []byte("tail")...)
	if !isAnimatedWebP(trailing) {
		t.Fatal("trailing bytes made an animated container look still")
	}
	if end, ok := riffEnd(trailing); !ok || end != len(base) {
		t.Fatalf("riffEnd = %d,%v, want %d,true", end, ok, len(base))
	}
	if isAnimatedWebP(trailing[:12]) {
		t.Fatal("header-only buffer reported animated")
	}
}

// TestIsAnimatedWebPAcceptsFinalOddChunkWithoutPad pins the ffmpeg detector's
// original tolerance: its payload bound excludes the RIFF pad byte, so a final
// odd-sized ANMF with no pad is still detected. WebPChunks is deliberately
// stricter; this walker stays separate for that reason.
func TestIsAnimatedWebPAcceptsFinalOddChunkWithoutPad(t *testing.T) {
	var body bytes.Buffer
	body.WriteString("ANMF")
	_ = binary.Write(&body, binary.LittleEndian, uint32(17))
	body.Write(make([]byte, 17)) // odd payload, deliberately no pad byte
	var src bytes.Buffer
	src.WriteString("RIFF")
	_ = binary.Write(&src, binary.LittleEndian, uint32(4+body.Len()))
	src.WriteString("WEBP")
	src.Write(body.Bytes())
	if !isAnimatedWebP(src.Bytes()) {
		t.Fatal("final odd ANMF without a pad byte must stay detected")
	}
}
