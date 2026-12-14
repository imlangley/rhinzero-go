package image

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// testChunk writes one padded RIFF chunk.
func testChunk(fourcc string, payload []byte) []byte {
	var b bytes.Buffer
	b.WriteString(fourcc)
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(payload)))
	b.Write(payload)
	if len(payload)%2 == 1 {
		b.WriteByte(0)
	}
	return b.Bytes()
}

// testWebP wraps chunks in a correctly sized RIFF/WEBP container.
func testWebP(chunks ...[]byte) []byte {
	var body bytes.Buffer
	for _, c := range chunks {
		body.Write(c)
	}
	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(4+body.Len()))
	out.WriteString("WEBP")
	out.Write(body.Bytes())
	return out.Bytes()
}

func putTestU24(b []byte, v int) {
	b[0], b[1], b[2] = byte(v), byte(v>>8), byte(v>>16)
}

// testAnimatedWebP builds the container shape ValidateAnimatedWebP accepts.
func testAnimatedWebP(flag byte, canvas int, withFrame bool) []byte {
	vp8x := make([]byte, 10)
	vp8x[0] = flag
	putTestU24(vp8x[4:7], canvas-1)
	putTestU24(vp8x[7:10], canvas-1)
	chunks := [][]byte{testChunk("VP8X", vp8x), testChunk("ANIM", make([]byte, 6))}
	if withFrame {
		anmf := make([]byte, 16)
		putTestU24(anmf[6:9], canvas-1)
		putTestU24(anmf[9:12], canvas-1)
		putTestU24(anmf[12:15], 100)
		chunks = append(chunks, testChunk("ANMF", anmf))
	}
	return testWebP(chunks...)
}

func TestWebPDeclaredEndAndChunks(t *testing.T) {
	data := testWebP(testChunk("ABCD", []byte{1, 2, 3}), testChunk("EFGH", []byte{4}))
	if end, ok := WebPDeclaredEnd(data); !ok || end != len(data) {
		t.Fatalf("declared end = %d,%v, want %d,true", end, ok, len(data))
	}
	if _, ok := WebPDeclaredEnd([]byte("RIFF")); ok {
		t.Fatal("short buffer reported a WebP header")
	}
	// A prefix keeps the full container's declared end: callers that walk a
	// prefix must supply their own limit.
	if end, ok := WebPDeclaredEnd(data[:16]); !ok || end != len(data) {
		t.Fatalf("prefix declared end = %d,%v, want %d,true", end, ok, len(data))
	}

	var got []WebPChunk
	if !WebPChunks(data, len(data), func(c WebPChunk) bool { got = append(got, c); return true }) {
		t.Fatal("complete container reported an incomplete walk")
	}
	if len(got) != 2 || got[0].FourCC != "ABCD" || !bytes.Equal(got[0].Data, []byte{1, 2, 3}) ||
		got[1].FourCC != "EFGH" || !bytes.Equal(got[1].Data, []byte{4}) {
		t.Fatalf("chunks = %+v", got)
	}

	// Early stop must not be reported as a complete walk.
	stops := 0
	if WebPChunks(data, len(data), func(WebPChunk) bool { stops++; return false }) {
		t.Fatal("early stop reported a complete walk")
	}
	if stops != 1 {
		t.Fatalf("early stop visited %d chunks, want 1", stops)
	}
	// Trailing bytes and a payload overrun are both incomplete.
	trailing := append(append([]byte{}, data...), 0)
	if WebPChunks(trailing, len(trailing), func(WebPChunk) bool { return true }) {
		t.Fatal("trailing byte reported a complete walk")
	}
	bad := append([]byte("RIFF\x08\x00\x00\x00WEBP"), []byte("ABCD\x05\x00\x00\x00xy")...)
	if WebPChunks(bad, len(bad), func(WebPChunk) bool { return true }) {
		t.Fatal("payload overrun reported a complete walk")
	}
	// Invalid bounds are rejected outright, never clamped into a "complete" walk.
	called := false
	if WebPChunks(data, 11, func(WebPChunk) bool { called = true; return true }) || called {
		t.Fatal("limit below the header accepted")
	}
	called = false
	if WebPChunks(data, len(data)+1, func(WebPChunk) bool { called = true; return true }) || called {
		t.Fatal("limit past the buffer accepted")
	}
}

func TestValidateAnimatedWebPContract(t *testing.T) {
	valid := testAnimatedWebP(0x02, 512, true)
	if !ValidateAnimatedWebP(valid, 512) {
		t.Fatal("valid animated container rejected")
	}
	if ValidateAnimatedWebP(valid, 511) {
		t.Fatal("canvas above the dimension cap accepted")
	}
	if ValidateAnimatedWebP(valid, 0) {
		t.Fatal("non-positive dimension cap accepted")
	}
	if ValidateAnimatedWebP(testAnimatedWebP(0x00, 512, true), 512) {
		t.Fatal("VP8X without the animation flag accepted")
	}
	if ValidateAnimatedWebP(testAnimatedWebP(0x02, 512, false), 512) {
		t.Fatal("animation without a frame accepted")
	}
	still := testWebP(testChunk("VP8 ", make([]byte, 20)))
	if ValidateAnimatedWebP(still, 512) {
		t.Fatal("still container accepted as animated")
	}
	if ValidateAnimatedWebP(valid[:len(valid)-1], 512) {
		t.Fatal("truncated container accepted")
	}
	shortVP8X := testWebP(
		testChunk("VP8X", make([]byte, 9)),
		testChunk("ANIM", make([]byte, 6)),
		testChunk("ANMF", make([]byte, 16)),
	)
	if ValidateAnimatedWebP(shortVP8X, 512) {
		t.Fatal("9-byte VP8X accepted")
	}
}

// testAnimation builds a valid animated container with frames frames of frameMS
// milliseconds each.
func testAnimation(canvas, frames, frameMS int) []byte {
	vp8x := make([]byte, 10)
	vp8x[0] = 0x02
	putTestU24(vp8x[4:7], canvas-1)
	putTestU24(vp8x[7:10], canvas-1)
	chunks := [][]byte{testChunk("VP8X", vp8x), testChunk("ANIM", make([]byte, 6))}
	for i := 0; i < frames; i++ {
		anmf := make([]byte, 16)
		putTestU24(anmf[6:9], canvas-1)
		putTestU24(anmf[9:12], canvas-1)
		putTestU24(anmf[12:15], frameMS)
		chunks = append(chunks, testChunk("ANMF", anmf))
	}
	return testWebP(chunks...)
}

func TestWebPDurationMS(t *testing.T) {
	if ms, ok := WebPDurationMS(testAnimation(512, 1, 100)); !ok || ms != 100 {
		t.Fatalf("single frame = %d,%v; want 100,true", ms, ok)
	}
	if ms, ok := WebPDurationMS(testAnimation(512, 3, 2000)); !ok || ms != 6000 {
		t.Fatalf("three frames = %d,%v; want 6000,true", ms, ok)
	}
	still := testWebP(testChunk("VP8 ", make([]byte, 20)))
	if _, ok := WebPDurationMS(still); ok {
		t.Fatal("still container reported a duration")
	}
	valid := testAnimation(512, 1, 100)
	if _, ok := WebPDurationMS(valid[:len(valid)-1]); ok {
		t.Fatal("truncated container reported a duration")
	}
	// ValidateAnimatedWebP only proves an ANMF exists; a frame shorter than the
	// 16-byte header cannot carry a readable duration.
	shortFrame := testWebP(
		testChunk("VP8X", append([]byte{0x02}, make([]byte, 9)...)),
		testChunk("ANIM", make([]byte, 6)),
		testChunk("ANMF", make([]byte, 12)),
	)
	if _, ok := WebPDurationMS(shortFrame); ok {
		t.Fatal("short ANMF reported a duration")
	}
}
