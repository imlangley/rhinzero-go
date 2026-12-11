package wa

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func waTestChunk(fourcc string, payload []byte) []byte {
	var b bytes.Buffer
	b.WriteString(fourcc)
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(payload)))
	b.Write(payload)
	if len(payload)%2 == 1 {
		b.WriteByte(0)
	}
	return b.Bytes()
}

func waTestWebP(chunks ...[]byte) []byte {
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

// TestWebPIsAnimatedOnlyReadsContainerShape: the send-path probe is tolerant
// about the RIFF length (it never compares the declared size to the buffer) and
// counts a VP8X animation flag as animation.
func TestWebPIsAnimatedOnlyReadsContainerShape(t *testing.T) {
	vp8x := make([]byte, 10)
	vp8x[0] = 0x02
	flagOnly := waTestWebP(waTestChunk("VP8X", vp8x))
	if !webpIsAnimated(flagOnly) {
		t.Fatal("VP8X animation flag not detected")
	}
	stillVP8X := waTestWebP(waTestChunk("VP8X", make([]byte, 10)))
	if webpIsAnimated(stillVP8X) {
		t.Fatal("VP8X without the animation flag reported as animated")
	}
	animOnly := waTestWebP(waTestChunk("ANIM", make([]byte, 6)))
	if !webpIsAnimated(animOnly) {
		t.Fatal("ANIM chunk not detected")
	}
	// The probe ignores the declared RIFF size entirely.
	tolerant := append([]byte{}, animOnly...)
	binary.LittleEndian.PutUint32(tolerant[4:8], 0xffffffff)
	if !webpIsAnimated(tolerant) {
		t.Fatal("declared RIFF size ignored as expected")
	}
}

func TestValidateSoundWebPContract(t *testing.T) {
	anmf := make([]byte, 24)
	anmf[12] = 100
	valid := waTestWebP(
		waTestChunk("ANIM", make([]byte, 6)),
		waTestChunk("ANMF", anmf),
	)
	if err := validateSoundWebP(valid); err != nil {
		t.Fatalf("valid sound sticker rejected: %v", err)
	}
	// Strict RIFF length: a byte past the declared end is rejected.
	if err := validateSoundWebP(append(append([]byte{}, valid...), 0)); err == nil {
		t.Fatal("trailing byte accepted by sound validation")
	}
	// ANIM payload must be exactly 6 bytes.
	if err := validateSoundWebP(waTestWebP(waTestChunk("ANIM", make([]byte, 5)), waTestChunk("ANMF", anmf))); err == nil {
		t.Fatal("ANIM payload != 6 accepted")
	}
	// ANMF payload must be at least 24 bytes.
	shortFrame := waTestWebP(waTestChunk("ANIM", make([]byte, 6)), waTestChunk("ANMF", make([]byte, 20)))
	if err := validateSoundWebP(shortFrame); err == nil {
		t.Fatal("20-byte ANMF accepted")
	}
	// Duration 0 is rejected; 10001 ms is rejected; 100 ms is accepted.
	noDuration := waTestWebP(
		waTestChunk("ANIM", make([]byte, 6)),
		waTestChunk("ANMF", make([]byte, 24)),
	)
	if err := validateSoundWebP(noDuration); err == nil {
		t.Fatal("zero-duration sound sticker accepted")
	}
	tooLong := make([]byte, 24)
	tooLong[12], tooLong[13], tooLong[14] = 17, 39, 0
	if err := validateSoundWebP(waTestWebP(
		waTestChunk("ANIM", make([]byte, 6)),
		waTestChunk("ANMF", tooLong),
	)); err == nil {
		t.Fatal("10001 ms sound sticker accepted")
	}
}
