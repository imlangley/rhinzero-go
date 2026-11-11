package sticker

import (
	"bytes"
	"os"
	"testing"
)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	src, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	return src
}

// TestGoldenOutputMatchesNodeWebpmux compares our injectEXIF output to the
// file produced by v1's node-webpmux (fixtures-v1-output.webp, generated
// during the M0.3 spike from v1's real exif writer).
func TestGoldenOutputMatchesNodeWebpmux(t *testing.T) {
	src := readFixture(t, "fixtures-vp8.webp")
	golden := readFixture(t, "fixtures-v1-output.webp")

	meta := Metadata{PackName: "rhinzu pack", Publisher: "rhin"}
	got, err := InjectEXIF(src, meta)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, golden) {
		t.Fatalf("byte mismatch vs node-webpmux: got %d bytes, golden %d bytes", len(got), len(golden))
	}
}

func TestRoundTripVP8VP8LAnimated(t *testing.T) {
	for _, name := range []string{"fixtures-vp8.webp", "fixtures-vp8l.webp", "fixtures-animated.webp"} {
		t.Run(name, func(t *testing.T) {
			src := readFixture(t, name)
			before, err := parseContainer(src)
			if err != nil {
				t.Fatal(err)
			}
			meta := Metadata{PackName: "rhinzu pack", Publisher: "rhin"}
			got, err := InjectEXIF(src, meta)
			if err != nil {
				t.Fatal(err)
			}
			after, err := parseContainer(got)
			if err != nil {
				t.Fatal(err)
			}
			if string(after[0].FourCC) != "VP8X" || string(after[len(after)-1].FourCC) != "EXIF" {
				t.Fatalf("expected VP8X first and EXIF last, got first=%s last=%s",
					after[0].FourCC, after[len(after)-1].FourCC)
			}
			extracted, err := ExtractMetadata(got)
			if err != nil {
				t.Fatalf("ExtractMetadata: %v", err)
			}
			if extracted.PackName != "rhinzu pack" || extracted.Publisher != "rhin" {
				t.Fatalf("unexpected metadata %#v", extracted)
			}
			if extracted.PackID != packID {
				t.Fatalf("expected default pack id %q, got %q", packID, extracted.PackID)
			}
			// Every non-EXIF chunk from the input must be preserved byte-for-byte
			// (VP8X is compared structurally because we may have added or patched it).
			for _, c := range before {
				if c.FourCC == "EXIF" {
					continue
				}
				found := false
				for _, d := range after {
					if c.FourCC == d.FourCC {
						if c.FourCC == "VP8X" {
							if len(d.Data) >= 1 && d.Data[0]&0x08 == 0 {
								t.Fatalf("VP8X EXIF flag not set")
							}
							found = true
							break
						}
						if bytes.Equal(c.Data, d.Data) {
							found = true
							break
						}
					}
				}
				if !found {
					t.Fatalf("chunk %q data changed", c.FourCC)
				}
			}
		})
	}
}

// InjectEXIF must be idempotent: injecting twice yields the same bytes as once.
func TestInjectEXIFIdempotent(t *testing.T) {
	for _, name := range []string{"fixtures-vp8.webp", "fixtures-vp8l.webp", "fixtures-animated.webp"} {
		t.Run(name, func(t *testing.T) {
			src := readFixture(t, name)
			meta := Metadata{PackName: "pack", Publisher: "auth", Emojis: []string{"😀"}}
			once, err := InjectEXIF(src, meta)
			if err != nil {
				t.Fatal(err)
			}
			twice, err := InjectEXIF(once, meta)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(once, twice) {
				t.Fatalf("re-injection changed the bytes: once=%d twice=%d", len(once), len(twice))
			}
		})
	}
}

func TestEXIFBasicFields(t *testing.T) {
	ex, e := BuildWhatsAppEXIF(Metadata{PackName: "pack", Publisher: "auth", Emojis: []string{"😀"}})
	if e != nil {
		t.Fatal(e)
	}
	// 22-byte header: II*\0 | IFD offset 8 | entry count 1 | tag 0x5741 (UserComment) | type 7 (UNDEFINED)
	if len(ex) < 22 || !bytes.Equal(ex[:4], []byte("II*\x00")) || ex[8] != 1 || ex[9] != 0 {
		t.Fatalf("unexpected EXIF header: %x", ex[:min(len(ex), 22)])
	}
	if !bytes.Equal(ex[10:14], []byte{0x41, 0x57, 7, 0}) {
		t.Fatalf("expected tag 0x5741 type 7, got %x", ex[10:14])
	}
	jsonLen := int(ex[14]) | int(ex[15])<<8 | int(ex[16])<<16 | int(ex[17])<<24
	dataOff := int(ex[18]) | int(ex[19])<<8 | int(ex[20])<<16 | int(ex[21])<<24
	if dataOff != 22 || 22+jsonLen != len(ex) {
		t.Fatalf("extent mismatch: off=%d len=%d total=%d", dataOff, jsonLen, len(ex))
	}
	m, err := ParseMetadata(ex)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Emojis) != 1 || m.Emojis[0] != "😀" || m.PackName != "pack" || m.Publisher != "auth" {
		t.Fatalf("unexpected metadata %#v", m)
	}
}

func TestParseMetadataRejectsBadInput(t *testing.T) {
	if _, err := ParseMetadata([]byte{0, 1, 2}); err == nil {
		t.Fatal("expected error on truncated input")
	}
	if _, err := ParseMetadata(nil); err == nil {
		t.Fatal("expected error on nil input")
	}
}

func TestEXIFMatchesV1Golden(t *testing.T) {
	got, e := BuildWhatsAppEXIF(Metadata{PackName: "rhinzu pack", Publisher: "rhin"})
	if e != nil {
		t.Fatal(e)
	}
	want := []byte{0x49, 0x49, 0x2a, 0, 8, 0, 0, 0, 1, 0, 0x41, 0x57, 7, 0, 0x82, 0, 0, 0, 0x16, 0, 0, 0}
	want = append(want, []byte(`{"sticker-pack-id":"https://github.com/imlangley","sticker-pack-name":"rhinzu pack","sticker-pack-publisher":"rhin","emojis":[""]}`)...)
	if !bytes.Equal(got, want) {
		t.Fatalf("not v1 golden: got %x", got)
	}
}

// Odd-size chunk must get a single 0 pad byte; parse must skip it.
func TestOddSizeChunkPadding(t *testing.T) {
	c := []chunk{
		{"VP8X", make([]byte, 10)},
		{"ICCP", []byte{1, 2, 3}}, // odd size, needs 1 pad byte
	}
	b := writeContainer(c)
	if b[len(b)-1] != 0 {
		t.Fatalf("missing pad byte at end: %x", b[len(b)-1])
	}
	parsed, err := parseContainer(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed) != 2 || parsed[1].FourCC != "ICCP" {
		t.Fatalf("round trip failed: %+v", parsed)
	}
}

func TestNotWebPRejected(t *testing.T) {
	if _, err := InjectEXIF([]byte("hello, this is not a webp file"), Metadata{}); err == nil {
		t.Fatal("expected error on non-WebP input")
	}
	if _, err := ExtractMetadata([]byte("nope")); err == nil {
		t.Fatal("expected error on non-WebP input")
	}
	if ok, err := HasEXIF([]byte("nope")); err == nil || ok {
		t.Fatalf("expected error on non-WebP input, got ok=%v err=%v", ok, err)
	}
}

// A VP8X-less WebP must gain one with correct canvas dims + EXIF/alpha flags.
func TestVP8XSynthesis(t *testing.T) {
	for _, name := range []string{"fixtures-vp8.webp", "fixtures-vp8l.webp"} {
		t.Run(name, func(t *testing.T) {
			src := readFixture(t, name)
			// fixtures are 100x100, so canvas dims must be 100x100.
			got, err := InjectEXIF(src, Metadata{PackName: "p", Publisher: "a"})
			if err != nil {
				t.Fatal(err)
			}
			chunks, err := parseContainer(got)
			if err != nil {
				t.Fatal(err)
			}
			if chunks[0].FourCC != "VP8X" {
				t.Fatalf("first chunk = %s, want VP8X", chunks[0].FourCC)
			}
			if len(chunks[0].Data) != 10 {
				t.Fatalf("VP8X payload = %d bytes, want 10", len(chunks[0].Data))
			}
			// 100x100 -> canvas-minus-1 = 99 = 0x63 in the 24-bit LE fields.
			w := int(chunks[0].Data[4]) | int(chunks[0].Data[5])<<8 | int(chunks[0].Data[6])<<16
			h := int(chunks[0].Data[7]) | int(chunks[0].Data[8])<<8 | int(chunks[0].Data[9])<<16
			if w != 99 || h != 99 {
				t.Fatalf("VP8X canvas dims = %dx%d (minus-1 encoding), want 99x99", w+1, h+1)
			}
			if chunks[0].Data[0]&0x08 == 0 {
				t.Fatal("EXIF flag not set on synthesized VP8X")
			}
		})
	}
}
