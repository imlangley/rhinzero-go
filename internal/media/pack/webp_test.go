package pack

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func packTestChunk(fourcc string, payload []byte) []byte {
	var b bytes.Buffer
	b.WriteString(fourcc)
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(payload)))
	b.Write(payload)
	if len(payload)%2 == 1 {
		b.WriteByte(0)
	}
	return b.Bytes()
}

func packTestWebP(chunks ...[]byte) []byte {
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

// TestWebPContractKeepsStrictAndPrefixPolicies locks the two acceptance modes
// the shared walker now serves: validateWebPStruct requires a complete RIFF
// container, while the animation-count probe deliberately reads only a prefix.
func TestWebPContractKeepsStrictAndPrefixPolicies(t *testing.T) {
	still := packTestWebP(packTestChunk("VP8 ", make([]byte, 20)))
	animated := packTestWebP(
		packTestChunk("ANIM", make([]byte, 6)),
		packTestChunk("ANMF", make([]byte, 16)),
	)
	if got, err := validateWebPStruct(still); err != nil || got {
		t.Fatalf("still: animated=%v err=%v", got, err)
	}
	if got, err := validateWebPStruct(animated); err != nil || !got {
		t.Fatalf("animated: animated=%v err=%v", got, err)
	}
	if isAnimatedWebP(still) || !isAnimatedWebP(animated) {
		t.Fatal("animation probe disagrees with validateWebPStruct")
	}

	// Strict: a byte past the declared end is not a complete container.
	if _, err := validateWebPStruct(append(append([]byte{}, still...), 0)); err == nil {
		t.Fatal("trailing byte accepted by strict validation")
	}
	// Strict: an ANIM chunk alone has no frame.
	if _, err := validateWebPStruct(packTestWebP(packTestChunk("ANIM", make([]byte, 6)))); err == nil {
		t.Fatal("animation without a frame accepted")
	}
	// Prefix: the RIFF size points past the prefix, but ANIM is already visible.
	prefix := animated[:min(animProbeBytes, len(animated))]
	if !animatedFromPrefix(prefix) {
		t.Fatal("animated prefix not detected")
	}
}
