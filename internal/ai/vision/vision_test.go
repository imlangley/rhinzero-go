package vision

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"github.com/HugoSmits86/nativewebp"
	"github.com/imlangley/rhinzero-go/internal/ai"
)

// Real, fully decodable fixtures. ValidateImage now runs a bounded DECODE (not
// a header sniff), so a truncated magic-byte stub is no longer a valid input —
// these are encoded by the actual codecs the endpoints accept.
func solidRGBA(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 200, A: 255})
		}
	}
	return img
}

func realPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, solidRGBA(w, h)); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	return buf.Bytes()
}

func realJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, solidRGBA(w, h), &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("jpeg encode: %v", err)
	}
	return buf.Bytes()
}

func realWebP(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := nativewebp.Encode(&buf, solidRGBA(w, h), &nativewebp.Options{}); err != nil {
		t.Fatalf("webp encode: %v", err)
	}
	return buf.Bytes()
}

// animatedWebP builds a structurally valid animated WebP — the container shape
// of a WhatsApp sound sticker — by wrapping a real still WebP frame in
// ANIM/ANMF chunks. x/image/webp cannot decode it (no top-level VP8/VP8L
// chunk), which is exactly the input ValidateImage used to reject. canvas
// declares the VP8X canvas independently so an oversized header is testable.
func animatedWebP(t *testing.T, w, h, canvas int) []byte {
	t.Helper()
	still := realWebP(t, w, h)
	var frame []byte
	for off := 12; off+8 <= len(still); {
		size := int(binary.LittleEndian.Uint32(still[off+4 : off+8]))
		if fcc := string(still[off : off+4]); fcc == "VP8 " || fcc == "VP8L" {
			frame = still[off : off+8+size]
			break
		}
		off += 8 + size + size&1
	}
	if frame == nil {
		t.Fatal("still webp carries no image chunk")
	}
	putU24 := func(b []byte, v int) {
		b[0], b[1], b[2] = byte(v), byte(v>>8), byte(v>>16)
	}
	var body bytes.Buffer
	vp8x := make([]byte, 10)
	vp8x[0] = 0x02 // animation flag
	putU24(vp8x[4:7], canvas-1)
	putU24(vp8x[7:10], canvas-1)
	writeChunk(&body, "VP8X", vp8x)
	writeChunk(&body, "ANIM", make([]byte, 6))
	anmf := make([]byte, 16)
	putU24(anmf[6:9], w-1)
	putU24(anmf[9:12], h-1)
	putU24(anmf[12:15], 100) // 100 ms frame
	writeChunk(&body, "ANMF", append(anmf, frame...))

	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(4+body.Len()))
	out.WriteString("WEBP")
	out.Write(body.Bytes())
	return out.Bytes()
}

func writeChunk(w *bytes.Buffer, fourcc string, payload []byte) {
	w.WriteString(fourcc)
	_ = binary.Write(w, binary.LittleEndian, uint32(len(payload)))
	w.Write(payload)
	if len(payload)%2 == 1 {
		w.WriteByte(0)
	}
}

type editProviderFunc func(context.Context, ai.ImageEditRequest) (ai.ImageEditResponse, error)

func (f editProviderFunc) EditImage(ctx context.Context, req ai.ImageEditRequest) (ai.ImageEditResponse, error) {
	return f(ctx, req)
}

func TestValidateImageAcceptsRealFormats(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		mime string
	}{
		{"png", realPNG(t, 32, 32), "image/png"},
		{"jpeg", realJPEG(t, 32, 32), "image/jpeg"},
		{"webp", realWebP(t, 32, 32), "image/webp"},
	}
	for _, tc := range cases {
		got, err := ValidateImage(tc.data, "application/octet-stream")
		if err != nil {
			t.Fatalf("%s rejected: %v", tc.name, err)
		}
		// The decoder's format wins over the declared (and wrong) MIME.
		if got != tc.mime {
			t.Errorf("%s mime = %q, want %q", tc.name, got, tc.mime)
		}
	}
}

func TestValidateImageAcceptsAnimatedWebP(t *testing.T) {
	// A WhatsApp sound sticker: animated WebP, no still decoder can read it.
	// v1 forwards the bytes to the provider, so validation must accept the
	// bounded container instead of reporting "gambar tidak didukung".
	got, err := ValidateImage(animatedWebP(t, 64, 64, 512), "image/webp")
	if err != nil {
		t.Fatalf("animated sticker rejected: %v", err)
	}
	if got != "image/webp" {
		t.Fatalf("mime = %q, want image/webp", got)
	}
}

func TestValidateImageRejects(t *testing.T) {
	valid := realPNG(t, 8, 8)

	if _, err := ValidateImage(nil, ""); err == nil {
		t.Error("empty accepted")
	}
	if _, err := ValidateImage([]byte("hello world this is not an image"), ""); err == nil {
		t.Error("text accepted")
	}
	if _, err := ValidateImage(make([]byte, MaxImageBytes+1), ""); err == nil {
		t.Error("oversized accepted")
	}
	// Header magic but garbage body: a header-only sniff would pass this; the
	// bounded decode must not.
	truncated := append([]byte{}, valid[:20]...) // valid PNG header prefix, no IDAT
	if _, err := ValidateImage(truncated, "image/png"); err == nil {
		t.Error("truncated header-only payload accepted")
	}
	// A valid PNG whose header declares a >MaxImageDimension canvas must be
	// rejected before pixel allocation.
	huge := hugeDimensionPNGHeader(t)
	if _, err := ValidateImage(huge, "image/png"); err == nil {
		t.Error("oversized-dimension header accepted")
	}
	// Animated WebP is accepted structurally, never blindly: a truncated
	// container or an oversized declared canvas is still refused.
	animated := animatedWebP(t, 64, 64, 512)
	if _, err := ValidateImage(animated[:len(animated)-1], "image/webp"); err == nil {
		t.Error("truncated animated webp accepted")
	}
	if _, err := ValidateImage(animatedWebP(t, 64, 64, MaxImageDimension+1), "image/webp"); err == nil {
		t.Error("oversized animated canvas accepted")
	}
	// GIF is not in the allowlist, even though it decodes fine.
	gif := append([]byte("GIF89a"), make([]byte, 64)...)
	if _, err := ValidateImage(gif, "image/gif"); err == nil {
		t.Error("gif accepted")
	}
}

// hugeDimensionPNGHeader builds a PNG that declares a 50000x50000 canvas but
// truncates right after IHDR, so a decoder must reject on the header alone.
func hugeDimensionPNGHeader(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	var full bytes.Buffer
	if err := png.Encode(&full, img); err != nil {
		t.Fatalf("encode: %v", err)
	}
	raw := full.Bytes()
	// Patch IHDR width/height (bytes 16..24) to a bomb-sized canvas.
	bomb := append([]byte{}, raw[:33]...)
	for i, b := range []byte{0x00, 0x00, 0xC3, 0x50} { // 50000
		bomb[16+i] = b
		bomb[20+i] = b
	}
	return bomb
}

func TestRunImageEditPresetAndFilter(t *testing.T) {
	png := realPNG(t, 16, 16)
	var gotPrompt string
	var gotImage ai.MediaPart
	ep := editProviderFunc(func(_ context.Context, req ai.ImageEditRequest) (ai.ImageEditResponse, error) {
		gotPrompt, gotImage = req.Prompt, req.Image
		return ai.ImageEditResponse{Data: png, MimeType: "image/png"}, nil
	})

	// Catalog preset by name.
	out, err := RunImageEdit(context.Background(), ep, "naruto", "", png)
	if err != nil {
		t.Fatalf("naruto preset: %v", err)
	}
	if !strings.Contains(gotPrompt, "Naruto uzumaki") {
		t.Fatalf("naruto prompt: %q", gotPrompt)
	}
	if string(out.Data) != string(png) {
		t.Fatal("output bytes mismatch")
	}
	_ = gotImage

	// Catalog edit by alias name (jadifigur = tofigur prompt).
	if _, err := RunImageEdit(context.Background(), ep, "jadifigur", "", png); err != nil {
		t.Fatalf("jadifigur: %v", err)
	}
	if !strings.Contains(gotPrompt, "1/7 scale figure") {
		t.Fatalf("jadifigur prompt: %q", gotPrompt)
	}

	// Free text passes through when no catalog name matches.
	if _, err := RunImageEdit(context.Background(), ep, "unknown-name", "make it sparkly", png); err != nil {
		t.Fatalf("free text: %v", err)
	}
	if gotPrompt != "make it sparkly" {
		t.Fatalf("free text prompt: %q", gotPrompt)
	}

	// txt2img: no image.
	if _, err := RunImageEdit(context.Background(), ep, "", "a red fox in snow", nil); err != nil {
		t.Fatalf("txt2img: %v", err)
	}
	if gotImage.Data != nil {
		t.Fatal("txt2img carried an image")
	}

	// Both empty → error.
	if _, err := RunImageEdit(context.Background(), ep, "", "", nil); err == nil {
		t.Fatal("empty prompt accepted")
	}
}

// TestRunImageEditAliasKeepsTrailingText: a catalog alias with trailing free
// text keeps the style prompt AND the user's guidance (never an empty prompt).
func TestRunImageEditAliasKeepsTrailingText(t *testing.T) {
	png := realPNG(t, 16, 16)
	var gotPrompt string
	ep := editProviderFunc(func(_ context.Context, req ai.ImageEditRequest) (ai.ImageEditResponse, error) {
		gotPrompt = req.Prompt
		return ai.ImageEditResponse{Data: png, MimeType: "image/png"}, nil
	})
	if _, err := RunImageEdit(context.Background(), ep, "naruto", "tambahin topi merah", png); err != nil {
		t.Fatalf("alias+text: %v", err)
	}
	if !strings.Contains(gotPrompt, "Naruto uzumaki") || !strings.Contains(gotPrompt, "tambahin topi merah") {
		t.Fatalf("alias prompt lost content: %q", gotPrompt)
	}
}

// TestRunImageEditRejectsBadProviderOutput proves the provider's OUTPUT is
// validated by a real bounded decode, not trusted: arbitrary binary, empty
// data, oversized payloads, and header-only stubs must all be rejected before a
// caller can send them.
func TestRunImageEditRejectsBadProviderOutput(t *testing.T) {
	valid := realPNG(t, 8, 8)
	cases := []struct {
		name string
		resp ai.ImageEditResponse
	}{
		{"arbitrary binary with lying mime", ai.ImageEditResponse{Data: []byte("#!/bin/sh\nrm -rf /\n"), MimeType: "image/jpeg"}},
		{"empty data", ai.ImageEditResponse{Data: nil, MimeType: "image/png"}},
		{"oversized", ai.ImageEditResponse{Data: make([]byte, MaxEditBytes+1), MimeType: "image/png"}},
		{"header-only stub", ai.ImageEditResponse{Data: valid[:20], MimeType: "image/png"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ep := editProviderFunc(func(context.Context, ai.ImageEditRequest) (ai.ImageEditResponse, error) {
				return tc.resp, nil
			})
			if _, err := RunImageEdit(context.Background(), ep, "", "make it blue", nil); err == nil {
				t.Fatal("bad provider output was accepted")
			}
		})
	}
}

// TestRunImageEditTakesMoreThanVision: an edit may use pictures too big for the
// chat model, both ways, while the vision cap stays where it was.
func TestRunImageEditTakesMoreThanVision(t *testing.T) {
	big := append(realPNG(t, 8, 8), make([]byte, MaxImageBytes)...)
	ep := editProviderFunc(func(_ context.Context, req ai.ImageEditRequest) (ai.ImageEditResponse, error) {
		return ai.ImageEditResponse{Data: req.Image.Data}, nil
	})
	if out, err := RunImageEdit(context.Background(), ep, "", "make it blue", big); err != nil || len(out.Data) != len(big) {
		t.Fatalf("picture between the two caps: %d bytes, %v", len(out.Data), err)
	}
	if _, err := ValidateImage(big, ""); err == nil {
		t.Fatal("vision accepted a picture over its own cap")
	}
}

// TestRunImageEditSniffsOutputMime: a truthful-looking MIME claim is replaced
// with the decoded one so downstream senders never carry a lie.
func TestRunImageEditSniffsOutputMime(t *testing.T) {
	jpeg := realJPEG(t, 8, 8)
	ep := editProviderFunc(func(context.Context, ai.ImageEditRequest) (ai.ImageEditResponse, error) {
		return ai.ImageEditResponse{Data: jpeg, MimeType: "image/png"}, nil // lie
	})
	out, err := RunImageEdit(context.Background(), ep, "", "make it blue", nil)
	if err != nil {
		t.Fatalf("valid jpeg rejected: %v", err)
	}
	if out.MimeType != "image/jpeg" {
		t.Errorf("mime = %q, want decoded image/jpeg", out.MimeType)
	}
}

// TestCatalogListsOnlyExecutableEntries: the list renderers must never
// advertise a name the catalog cannot serve, and every advertised entry must be
// selectable. ghibli is an edit (not a preset); hd/remove_bg are not v1 keys.
func TestCatalogListsOnlyExecutableEntries(t *testing.T) {
	for _, want := range []string{"naruto", "luffy", "cyberpunk", "disney"} {
		if _, ok := FindPreset(want); !ok {
			t.Errorf("preset %q missing", want)
		}
	}
	// ghibli is an edit, never a preset (v1 aifilters has no ghibli key).
	if _, ok := FindPreset("ghibli"); ok {
		t.Error("ghibli must not be a preset")
	}
	for _, want := range []string{"hitamkan", "chibi", "ironman", "jadifigur", "ghibli"} {
		if _, ok := FindEdit(want); !ok {
			t.Errorf("edit %q missing", want)
		}
	}
	// hd / remove_bg were NOT v1 edits: the catalog must not invent them.
	for _, absent := range []string{"hd", "remove_bg"} {
		if _, ok := FindEdit(absent); ok {
			t.Errorf("edit %q present but not a v1 key", absent)
		}
	}
	// Case-insensitive lookup.
	if _, ok := FindPreset("NARUTO"); !ok {
		t.Error("preset lookup not case-insensitive")
	}

	// Every name in each rendered list must resolve in its catalog.
	for _, line := range strings.Split(PresetList(), "\n") {
		if name, ok := listedName(line); ok {
			if _, found := FindPreset(name); !found {
				t.Errorf("preset list advertises %q which FindPreset rejects", name)
			}
		}
	}
	for _, line := range strings.Split(EditList(), "\n") {
		if name, ok := listedName(line); ok {
			if _, found := FindEdit(name); !found {
				t.Errorf("edit list advertises %q which FindEdit rejects", name)
			}
		}
	}
	// ghibli must NOT be advertised as a preset.
	if strings.Contains(PresetList(), "ghibli") {
		t.Error("preset list still advertises ghibli")
	}
}

// listedName extracts the command word from a `- \`name\“ list line.
func listedName(line string) (string, bool) {
	i := strings.Index(line, "`")
	j := strings.LastIndex(line, "`")
	if i < 0 || j <= i {
		return "", false
	}
	name := line[i+1 : j]
	// Skip the trailing "+N lainnya" artifact and the example hints.
	if strings.ContainsAny(name, " +") {
		return "", false
	}
	return name, true
}
