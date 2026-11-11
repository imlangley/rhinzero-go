// Package vision implements bounded image input (v1 services/ai/
// imageVision.js) and the image-edit/preset/filter catalog (v1
// helpers/Events/ai.js .txt2img/.imageedit/.aipreset/.aiedit/.resetaichat).
package vision

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func base64Encode(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// MaxImageBytes is the hard cap for one vision/edit image input
// (8 MiB default; WA media can exceed it and must be rejected before
// base64 inflation).
const MaxImageBytes = 8 << 20

var allowedImageMimes = map[string]bool{
	"image/jpeg": true,
	"image/png":  true,
	"image/webp": true,
}

// ValidateImage checks size + magic-byte MIME (http.DetectContentType) and
// returns the detected MIME type. GIF and other formats are rejected —
// vision and image-edit endpoints take JPEG/PNG/WebP only.
func ValidateImage(data []byte, declaredMime string) (string, error) {
	if len(data) == 0 {
		return "", errors.New("vision: empty image")
	}
	if len(data) > MaxImageBytes {
		return "", fmt.Errorf("vision: image exceeds %d bytes", MaxImageBytes)
	}
	sniffed := http.DetectContentType(data[:min(len(data), 512)])
	if !allowedImageMimes[sniffed] {
		return "", fmt.Errorf("vision: unsupported image type %q", sniffed)
	}
	_ = declaredMime // info only; sniffed magic bytes are authoritative
	return sniffed, nil
}

// DataURI returns the OpenAI-compatible data-URI for validated image bytes.
func DataURI(data []byte) (string, error) {
	mime, err := ValidateImage(data, "")
	if err != nil {
		return "", err
	}
	return "data:" + mime + ";base64," + base64Encode(data), nil
}

// RunVisionTurn asks a vision question about one image and returns the
// model's answer text (v1 analyzeImage: image_url data URI + text prompt).
func RunVisionTurn(ctx context.Context, p ai.Provider, image []byte, question string) (string, error) {
	if p == nil {
		return "", errors.New("vision: provider required")
	}
	uri, err := DataURI(image)
	if err != nil {
		return "", err
	}
	q := strings.TrimSpace(question)
	if q == "" {
		q = "Describe this image"
	}
	resp, err := p.Complete(ctx, ai.ChatRequest{
		Tier: ai.TierVision,
		Messages: []ai.Message{{
			Role:        ai.RoleUser,
			Text:        q,
			ImageInputs: []ai.MediaPart{{MimeType: mimeOf(uri), Data: image}},
		}},
		MaxTokens: 4096,
	})
	if err != nil {
		return "", fmt.Errorf("vision: completion: %w", err)
	}
	return strings.TrimSpace(resp.Text), nil
}

func mimeOf(dataURI string) string {
	inner := strings.TrimPrefix(dataURI, "data:")
	if i := strings.Index(inner, ";"); i >= 0 {
		return inner[:i]
	}
	return "image/jpeg"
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

// Presets ported from v1 aifilters (sdimg2img weight|prompt format is
// collapsed to plain prompt text; the leading "N[...]" block is preserved
// verbatim because the image-edit backend parses it).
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
	// ghibli appears as filter AND edit in v1; the edit prompt is the
	// canonical Ghibli style-transfer text.
	{Name: "ghibli", Prompt: "convert the image into Studio Ghibli style animation, soft hand-drawn colors, warm lighting, dreamy atmosphere, high detail background painting, expressive character design"},
}

// Edits ported from v1 edits map (skin-color ops + character/style ops).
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
	{Name: "hd", Prompt: "enhance the image to high definition, sharpen details, reduce noise, keep the original composition and colors"},
	{Name: "remove_bg", Prompt: "remove the background, keep the main subject with a clean transparent background"},
}

// FindPreset resolves a preset name (case-insensitive).
func FindPreset(name string) (Preset, bool) {
	return find(Presets, name, func(p Preset) string { return p.Name })
}

// FindEdit resolves an edit name (case-insensitive).
func FindEdit(name string) (Edit, bool) {
	return find(Edits, name, func(e Edit) string { return e.Name })
}

// PresetList renders the .aipreset list reply (v1 grouped layout).
func PresetList() string {
	groups := map[string][]string{
		"Anime/Cartoon": {"naruto", "luffy", "disney", "disney3d", "disney3d_ip", "disneypixar", "cartoon"},
		"Style/Effect":  {"cyberpunk", "wangdong", "ghibli"},
		"Patung/Statue": {"statue", "jadipatung"},
	}
	order := []string{"Anime/Cartoon", "Style/Effect", "Patung/Statue"}
	var b strings.Builder
	fmt.Fprintf(&b, "*AI Presets* _(%d available)_\n\n", len(Presets))
	for _, g := range order {
		b.WriteString("_" + g + "_\n")
		for _, name := range groups[g] {
			if _, ok := FindPreset(name); ok {
				b.WriteString("▸ `" + name + "`\n")
			}
		}
		b.WriteString("\n")
	}
	b.WriteString("_ketik_ `.aipreset [nama]` _atau langsung_ `.naruto` _(contoh)_")
	return b.String()
}

// EditList renders the .aiedit list reply (v1 grouped layout, 5 shown/group).
func EditList() string {
	groups := map[string][]string{
		"Warna Kulit":     {"hitamkan", "irengkan", "irengin", "putihkan", "putihin", "merahkan", "merahin", "orenkan", "orenin", "kuningkan", "kuningin", "hijaukan", "hijauin", "birukan", "boruin", "ungukan", "unguin", "gelapkan", "gelapin", "jadibiru"},
		"Character/Style": {"ironman", "chibi", "ghibli", "tofigur", "jadifigur", "hd", "remove_bg"},
	}
	order := []string{"Warna Kulit", "Character/Style"}
	var b strings.Builder
	fmt.Fprintf(&b, "*AI Edits* _(%d available)_\n\n", len(Edits))
	for _, g := range order {
		b.WriteString("_" + g + "_\n")
		names := groups[g]
		shown := 0
		for _, name := range names {
			if _, ok := FindEdit(name); !ok {
				continue
			}
			if shown < 5 {
				b.WriteString("▸ `" + name + "`\n")
			}
			shown++
		}
		if shown > 5 {
			fmt.Fprintf(&b, "▸ _+%d lainnya_\n", shown-5)
		}
		b.WriteString("\n")
	}
	b.WriteString("_ketik_ `.aiedit [nama]` _atau langsung_ `.ironman` _(contoh)_")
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
func RunImageEdit(ctx context.Context, ep ai.ImageEditProvider, presetOrEdit, freeText string, image []byte) (ai.ImageEditResponse, error) {
	if ep == nil {
		return ai.ImageEditResponse{}, errors.New("vision: image-edit provider required")
	}
	prompt := strings.TrimSpace(freeText)
	if preset, ok := FindPreset(presetOrEdit); ok && prompt == "" {
		prompt = preset.Prompt
	} else if edit, ok := FindEdit(presetOrEdit); ok && prompt == "" {
		prompt = edit.Prompt
	}
	if prompt == "" {
		return ai.ImageEditResponse{}, errors.New("vision: prompt required")
	}
	req := ai.ImageEditRequest{Prompt: prompt, MaxImages: 1}
	if len(image) > 0 {
		mime, err := ValidateImage(image, "")
		if err != nil {
			return ai.ImageEditResponse{}, err
		}
		req.Image = ai.MediaPart{MimeType: mime, Data: image}
	}
	return ep.EditImage(ctx, req)
}
