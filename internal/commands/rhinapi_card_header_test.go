package commands

import (
	"bytes"
	"image"
	"image/jpeg"
	"strings"
	"testing"
)

func TestRhinapiCardHeaderJPEGDesign(t *testing.T) {
	data, err := rhinapiCardHeaderJPEG("STALK MLBB", "RINGKASAN")
	if err != nil {
		t.Fatalf("header: %v", err)
	}
	if len(data) < 4<<10 || len(data) > 256<<10 {
		t.Fatalf("header size = %d bytes, want a small banner", len(data))
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode header: %v", err)
	}
	if img.Bounds().Dx() != 1000 || img.Bounds().Dy() != 750 || rhinapiHeaderWidth != 1000 || rhinapiHeaderHeight != 750 || float64(rhinapiHeaderWidth)/float64(rhinapiHeaderHeight) != 4.0/3.0 {
		t.Fatalf("header bounds = %v", img.Bounds())
	}
	colors := map[uint32]bool{}
	bright, dark := 0, 0
	for y := 0; y < rhinapiHeaderHeight; y += 4 {
		for x := 0; x < rhinapiHeaderWidth; x += 4 {
			r, g, b, _ := img.At(x, y).RGBA()
			luma := (r*299 + g*587 + b*114) / 1000 >> 8
			if luma > 220 {
				bright++
			}
			if luma < 90 {
				dark++
			}
			colors[uint32(r>>8)<<16|uint32(g>>8)<<8|uint32(b>>8)] = true
		}
	}
	if len(colors) < 20 {
		t.Fatalf("header has only %d sampled colors, want gradient/design", len(colors))
	}
	if bright == 0 || dark == 0 {
		t.Fatalf("header sampled bright=%d dark=%d, want readable text on dark gradient", bright, dark)
	}
	again, err := rhinapiCardHeaderJPEG("STALK MLBB", "RINGKASAN")
	if err != nil || !bytes.Equal(data, again) {
		t.Fatalf("header not deterministic: err=%v equal=%v", err, bytes.Equal(data, again))
	}
	other, err := rhinapiCardHeaderJPEG("Berita", "Judul lain")
	if err != nil || bytes.Equal(data, other) {
		t.Fatalf("different header input produced identical image: err=%v", err)
	}
	branded, err := rhinapiCardHeaderJPEG("STALK MLBB", "RINGKASAN", "Rhinzero")
	if err != nil || !bytes.Equal(data, branded) {
		t.Fatalf("default and explicit brand output differ: err=%v", err)
	}
	custom, err := rhinapiCardHeaderJPEG("STALK MLBB", "RINGKASAN", "Example")
	if err != nil || bytes.Equal(data, custom) {
		t.Fatalf("brand variance not reflected: err=%v", err)
	}
	blankBrand, err := rhinapiCardHeaderJPEG("STALK MLBB", "RINGKASAN", "  ")
	if err != nil || !bytes.Equal(data, blankBrand) {
		t.Fatalf("blank brand should use default: err=%v", err)
	}
}

func TestRhinapiCardPanelIncludesReadableFacts(t *testing.T) {
	facts := "*Pengikut*: 1,2 juta\n*Dibuat*: 12 Desember 2026"
	first, _, err := rhinapiCardPanelJPEG("STALK", "Ringkasan", []string{"Rhinzero"}, facts)
	if err != nil {
		t.Fatalf("panel: %v", err)
	}
	second, _, err := rhinapiCardPanelJPEG("STALK", "Ringkasan", []string{"Rhinzero"}, facts)
	if err != nil || !bytes.Equal(first, second) {
		t.Fatalf("panel not deterministic: err=%v", err)
	}
	img, err := jpeg.Decode(bytes.NewReader(first))
	if err != nil {
		t.Fatalf("decode panel: %v", err)
	}
	if img.Bounds().Dx() != rhinapiHeaderWidth || img.Bounds().Dy() != rhinapiHeaderHeight {
		t.Fatalf("panel bounds = %v", img.Bounds())
	}
	plain, _, err := rhinapiCardPanelJPEG("STALK", "Ringkasan", []string{"Rhinzero"}, "")
	if err != nil || bytes.Equal(first, plain) {
		t.Fatalf("key number missing from panel: err=%v", err)
	}
	// Facts beyond the key numbers stay in the body, so a long body must not
	// refuse the panel and lose the whole carousel.
	if _, _, err := rhinapiCardPanelJPEG("STALK", "Ringkasan", nil, strings.Repeat("fakta penting ", 100)); err != nil {
		t.Fatalf("long body refused the panel: %v", err)
	}
}

func TestRhinapiHeaderLongTitleStaysReadable(t *testing.T) {
	long := "Judul artikel yang sangat panjang untuk memastikan banner tetap rapi dan tidak rusak"
	data, err := rhinapiCardHeaderJPEG("Berita", long)
	if err != nil {
		t.Fatalf("header: %v", err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
		t.Fatalf("decode long-title header: %v", err)
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		t.Fatalf("image.Decode header: %v", err)
	}
	if len(data) > 256<<10 {
		t.Fatalf("long-title header size = %d bytes, want <=256KiB", len(data))
	}
	again, err := rhinapiCardHeaderJPEG("Berita", long)
	if err != nil || !bytes.Equal(data, again) {
		t.Fatalf("long-title header not deterministic: err=%v", err)
	}
}

// rhinapiCardHeaderJPEG renders a tall themed banner with the outer heading as
// kicker and the section title as the main visual. Result facts stay copyable
// in the card body.
func rhinapiCardHeaderJPEG(theme, title string, brand ...string) ([]byte, error) {
	data, _, err := rhinapiCardPanelJPEG(theme, title, brand, "")
	return data, err
}
