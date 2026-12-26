// Package vision implements bounded image input (v1 services/ai/
// imageVision.js) and the image-edit/preset/filter catalog (v1
// helpers/Events/ai.js .txt2img/.imageedit/.aipreset/.aiedit/.resetaichat).
package vision

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/media"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
)

// MaxImageBytes is the hard cap for one picture the chat model looks at; WA
// media can exceed it and must be rejected before base64 inflation.
const MaxImageBytes = media.MaxVisionBytes

// MaxEditBytes is the cap for one picture going into or out of an image edit.
// RhinAI takes 25 MiB; the base64 copies of that do not fit this bot's RAM.
const MaxEditBytes = media.MaxImageEditBytes

// MaxImageDimension is the pixel cap per side. media/image.DecodeBounded
// checks it from the header BEFORE allocating the pixel buffer, so a crafted
// 50,000×50,000 header is rejected without an OOM.
const MaxImageDimension = 4096

// formatMime maps an image.Decode format name onto the MIME the endpoints
// accept. Only JPEG/PNG/WebP are served; GIF/BMP/etc. are rejected even though
// the standard library can decode them.
var formatMime = map[string]string{
	"jpeg": "image/jpeg",
	"png":  "image/png",
	"webp": "image/webp",
}

// ValidateImage proves the bytes are a REAL, fully decodable JPEG/PNG/WebP and
// returns the MIME derived from the decoder's format — never the caller's
// declared type. A header-only sniff is not enough: a truncated or lying
// payload accepted here would flow straight into a provider or an outbound
// send. Decoding is bounded by MaxImageBytes and MaxImageDimension, so an
// oversized or bomb-shaped image is rejected before pixel allocation.
func ValidateImage(data []byte, _ string) (string, error) {
	return validateImage(data, MaxImageBytes)
}

// ValidateEditImage is ValidateImage with the larger image-edit cap.
func ValidateEditImage(data []byte) (string, error) {
	return validateImage(data, MaxEditBytes)
}

func validateImage(data []byte, maxBytes int64) (string, error) {
	if len(data) == 0 {
		return "", errors.New("vision: empty image")
	}
	if int64(len(data)) > maxBytes {
		return "", fmt.Errorf("vision: image too large: %w", media.TooLarge(uint64(len(data)), maxBytes))
	}
	_, format, err := mediaimage.DecodeBounded(bytes.NewReader(data), maxBytes, MaxImageDimension)
	if err != nil {
		// x/image/webp has no animation decoder, so an animated WebP (a real
		// WhatsApp sound sticker) can never pass the full decode. v1 hands
		// sticker bytes to the provider as-is (aiInput.js isAnimatedStickerLike),
		// so accept a structurally complete, size/canvas-bounded animation
		// instead of rejecting a genuine sticker.
		if mediaimage.ValidateAnimatedWebP(data, MaxImageDimension) {
			return "image/webp", nil
		}
		return "", fmt.Errorf("vision: undecodable or oversized image: %w", err)
	}
	mime, ok := formatMime[format]
	if !ok {
		return "", fmt.Errorf("vision: unsupported image format %q", format)
	}
	return mime, nil
}

// ── Preset & filter catalog (v1 helpers/Events/ai.js aifilters + edits) ────

// Preset is a style-transfer prompt for .aipreset (img2img style transfer).
type Preset struct {
	Name   string
	Prompt string
}

// Edit is a one-word image edit instruction for .aiedit.
type Edit struct {
	Name   string
	Prompt string
}

// Presets ported from v1 aifilters (helpers/Events/ai.js:407-420 —
// sdimg2img weight|prompt format collapsed to plain prompt text; the leading
// "N[...]" block is preserved verbatim because the image-edit backend parses
// it). v1's aifilters has NO ghibli key: ghibli lives only in the edits map,
// so `.ghibli` routes through the edit path.
var Presets = []Preset{
	{Name: "naruto", Prompt: "1552[11850:0.7]|Naruto uzumaki, Anime Naruto, wearing a konoha headband"},
	{Name: "statue", Prompt: "1552[469:0.9]|stone statue"},
	{Name: "jadipatung", Prompt: "1552[469:0.9]|stone statue"},
	{Name: "disney3d", Prompt: "1122[14072:0.85]|cartoon, disney cartoon, 3d, disney 3d cartoon"},
	{Name: "disney3d_ip", Prompt: "1009[]|Disney 3d ip, disney pixar 3d ip character"},
	{Name: "disneypixar", Prompt: "8[]|disney pixar, disney cartoon Pixar"},
	{Name: "disney", Prompt: "1492[5617:0.8]"},
	{Name: "luffy", Prompt: "1552[1662:0.8]|luffy, luffy one piece, wearing a straw hat "},
	{Name: "cyberpunk", Prompt: "1548[]|cyberpunk"},
	{Name: "wangdong", Prompt: "1552[13077:0.9]"},
	{Name: "cartoon", Prompt: "916[]"},
}

// Edits ported from v1's edits map (helpers/Events/ai.js:459-492). Every entry
// here is an actual, selectable v1 key. `hd` and `remove_bg` were NOT in v1 and
// are intentionally absent (they would advertise a capability the catalog does
// not back).
var Edits = []Edit{
	{Name: "hitamkan", Prompt: "change skin color to black"},
	{Name: "irengkan", Prompt: "change skin color to black"},
	{Name: "irengin", Prompt: "change skin color to black"},
	{Name: "putihkan", Prompt: "change skin color to white"},
	{Name: "putihin", Prompt: "change skin color to white"},
	{Name: "merahkan", Prompt: "change skin color to red"},
	{Name: "merahin", Prompt: "change skin color to red"},
	{Name: "orenkan", Prompt: "change skin color to orange"},
	{Name: "orenin", Prompt: "change skin color to orange"},
	{Name: "kuningkan", Prompt: "change skin color to yellow"},
	{Name: "kuningin", Prompt: "change skin color to yellow"},
	{Name: "hijaukan", Prompt: "change skin color to green"},
	{Name: "hijauin", Prompt: "change skin color to green"},
	{Name: "birukan", Prompt: "change skin color to blue"},
	{Name: "boruin", Prompt: "change skin color to blue"},
	{Name: "ungukan", Prompt: "change skin color to purple"},
	{Name: "unguin", Prompt: "change skin color to purple"},
	{Name: "gelapkan", Prompt: "change skin color to dark"},
	{Name: "gelapin", Prompt: "change skin color to dark"},
	{Name: "jadibiru", Prompt: "change skin color to blue"},
	{Name: "ironman", Prompt: "edit the image into Iron Man suit, helmet open showing the original face, keep the face highly accurate and similar to the input photo, cinematic lighting, detailed metallic armor, glowing arc reactor on the chest, realistic Marvel movie style"},
	{Name: "chibi", Prompt: "convert the image into cute chibi anime style, small body proportions, oversized head, large sparkling eyes, colorful soft shading, kawaii expression, pastel color palette, clean line art"},
	{Name: "ghibli", Prompt: "convert the image into Studio Ghibli style animation, soft hand-drawn colors, warm lighting, dreamy atmosphere, high detail background painting, expressive character design"},
	{Name: "tofigur", Prompt: "illustration of a 1/7 scale figure, highly detailed and realistic style, placed on a computer desk. the figure is mounted on a circular transparent acrylic base (no text or logos). on the computer screen, show the 3D modeling process of the same figure. next to the monitor, place a Tamiya-style toy packaging box with the original artwork printed on it. scene should look natural, clean, and photorealistic."},
	{Name: "jadifigur", Prompt: "illustration of a 1/7 scale figure, highly detailed and realistic style, placed on a computer desk. the figure is mounted on a circular transparent acrylic base (no text or logos). on the computer screen, show the 3D modeling process of the same figure. next to the monitor, place a Tamiya-style toy packaging box with the original artwork printed on it. scene should look natural, clean, and photorealistic."},
}

// The v1 edits map also contains the entry ["orenkan","orenin","orany
// oranyekan"] (ai.js:466): the third "key" is a single space-joined string, not
// a real command word, so it can never be parsed as a command. It is an
// unreachable v1 artifact and is deliberately NOT registered here (inventing a
// `.orany`/`.oranyekan` command would be false parity). `orenin` carries the
// same prompt via its own entry below.

// FindPreset resolves a preset name (case-insensitive).
func FindPreset(name string) (Preset, bool) {
	return find(Presets, name, func(p Preset) string { return p.Name })
}

// FindEdit resolves an edit name (case-insensitive).
func FindEdit(name string) (Edit, bool) {
	return find(Edits, name, func(e Edit) string { return e.Name })
}

// PresetList renders the .aipreset list reply from the ACTUAL Presets table, so
// it can never advertise a name that `.aipreset <name>` would reject. v1's own
// text listed `ghibli` under Style/Effect even though aifilters never carried
// it; we do not reproduce that inconsistency (ghibli is an edit, not a preset).
func catalogPrefix(prefixes []string) string {
	if len(prefixes) > 0 {
		return strings.TrimSpace(prefixes[0])
	}
	return "."
}

func PresetList(prefixes ...string) string {
	prefix := catalogPrefix(prefixes)
	groups := []struct {
		name  string
		items []string
	}{
		{"Anime/Cartoon", []string{"naruto", "luffy", "disney", "disney3d", "disney3d_ip", "disneypixar", "cartoon"}},
		{"Style/Effect", []string{"cyberpunk", "wangdong"}},
		{"Patung/Statue", []string{"statue", "jadipatung"}},
	}
	var b strings.Builder
	fmt.Fprintf(&b, "*AI Presets* _(%d available)_\n\n", len(Presets))
	for _, g := range groups {
		b.WriteString("_" + g.name + "_\n")
		for _, name := range g.items {
			if _, ok := FindPreset(name); !ok {
				continue // never advertise a name the catalog cannot serve
			}
			b.WriteString("- `" + name + "`\n")
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "_ketik_ `%saipreset [nama]` _atau langsung_ `%snaruto` _(contoh)_", prefix, prefix)
	return b.String()
}

// EditList renders the .aiedit list reply from the ACTUAL Edits table (5 shown
// per group, matching v1's layout). Names not in the catalog are never listed.
func EditList(prefixes ...string) string {
	prefix := catalogPrefix(prefixes)
	groups := []struct {
		name  string
		items []string
	}{
		{"Warna Kulit", []string{"hitamkan", "irengkan", "irengin", "putihkan", "putihin", "merahkan", "merahin", "orenkan", "orenin", "kuningkan", "kuningin", "hijaukan", "hijauin", "birukan", "boruin", "ungukan", "unguin", "gelapkan", "gelapin", "jadibiru"}},
		{"Character/Style", []string{"ironman", "chibi", "ghibli", "tofigur", "jadifigur"}},
	}
	var b strings.Builder
	fmt.Fprintf(&b, "*AI Edits* _(%d available)_\n\n", len(Edits))
	for _, g := range groups {
		b.WriteString("_" + g.name + "_\n")
		shown := 0
		for _, name := range g.items {
			if _, ok := FindEdit(name); !ok {
				continue
			}
			if shown < 5 {
				b.WriteString("- `" + name + "`\n")
			}
			shown++
		}
		if shown > 5 {
			fmt.Fprintf(&b, "- _+%d lainnya_\n", shown-5)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "_ketik_ `%saiedit [nama]` _atau langsung_ `%sironman` _(contoh)_", prefix, prefix)
	return b.String()
}

func find[T any](items []T, name string, fieldName func(T) string) (T, bool) {
	var zero T
	name = strings.ToLower(strings.TrimSpace(name))
	for _, it := range items {
		if strings.EqualFold(fieldName(it), name) {
			return it, true
		}
	}
	return zero, false
}

// RunImageEdit runs one image edit/generation through the provider's
// ImageEditProvider. presetOrEdit may name a preset/edit from the catalog;
// its prompt replaces freeText when found. image may be nil (txt2img).
//
// The provider's OUTPUT is validated here, not trusted: the returned bytes must
// be non-empty, within MaxEditBytes, and actually FULLY DECODE as JPEG/PNG/
// WebP (ValidateEditImage). The provider's own MimeType field is never trusted — a
// header-only or lying payload must not reach d.Media.SendImage.
func RunImageEdit(ctx context.Context, ep ai.ImageEditProvider, presetOrEdit, freeText string, image []byte) (ai.ImageEditResponse, error) {
	if ep == nil {
		return ai.ImageEditResponse{}, errors.New("vision: image-edit provider required")
	}
	prompt := strings.TrimSpace(freeText)
	if preset, ok := FindPreset(presetOrEdit); ok {
		// ADAPTATION (not exact v1): v1's `.naruto <text>` resets cht.q to the
		// preset prompt and drops the trailing text. We preserve the style
		// prompt and append the user's extra text as guidance, so the style is
		// never lost when a preset/edit word carries trailing input.
		prompt = preset.Prompt
		if freeText != "" {
			prompt = preset.Prompt + ", " + freeText
		}
	} else if edit, ok := FindEdit(presetOrEdit); ok {
		prompt = edit.Prompt
		if freeText != "" {
			prompt = edit.Prompt + ", " + freeText
		}
	}
	if prompt == "" {
		return ai.ImageEditResponse{}, errors.New("vision: prompt required")
	}
	req := ai.ImageEditRequest{Prompt: prompt}
	if gen, ok := ai.ImageGenerationFromContext(ctx); ok {
		req.Generation = &gen
	}
	if len(image) > 0 {
		mime, err := ValidateEditImage(image)
		if err != nil {
			return ai.ImageEditResponse{}, err
		}
		req.Image = ai.MediaPart{MimeType: mime, Data: image}
	}
	resp, err := ep.EditImage(ctx, req)
	if err != nil {
		return ai.ImageEditResponse{}, err
	}
	mime, err := ValidateEditImage(resp.Data)
	if err != nil {
		return ai.ImageEditResponse{}, fmt.Errorf("vision: provider returned an unusable image: %w", err)
	}
	// Replace the provider's claimed MIME with the sniffed one: the bytes are
	// authoritative and the downstream sender must not carry a lie.
	resp.MimeType = mime
	return resp, nil
}
