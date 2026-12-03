package quote

import (
	"bytes"
	"image"
	"image/png"
	"testing"
)

func TestRenderSquarePNG(t *testing.T) {
	out, err := Render(Input{Text: "halo dunia", SenderName: "Budi", Timestamp: "19:42"})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if img.Bounds().Dx() != 1024 || img.Bounds().Dy() != 1024 {
		t.Fatalf("size = %v, want 1024x1024", img.Bounds())
	}
	if img.At(512, 512) == img.At(2, 2) {
		t.Fatal("canvas is blank: bubble and backdrop are identical")
	}
}

func TestRenderGroupQuoteAndLongText(t *testing.T) {
	long := ""
	for i := 0; i < 40; i++ {
		long += "kata "
	}
	out, err := Render(Input{
		Text:       long,
		SenderName: "Dimas",
		Group:      true,
		Timestamp:  "19.42",
		Quote:      &Quote{SenderName: "Rizky", Text: "katanya otw dari jam 7"},
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if img.Bounds() != image.Rect(0, 0, 1024, 1024) {
		t.Fatalf("size = %v", img.Bounds())
	}
}

func TestRenderEmptyText(t *testing.T) {
	if _, err := Render(Input{Text: "   "}); err == nil {
		t.Fatal("empty text must fail")
	}
}

// Unknown names must not be fabricated and must not panic: no group header,
// no quote-name row.
func TestRenderUnknownNames(t *testing.T) {
	out, err := Render(Input{
		Text:      "halo",
		Group:     true,
		Timestamp: "1:00",
		Quote:     &Quote{Text: "pesan lama"},
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if img.Bounds() != image.Rect(0, 0, 1024, 1024) {
		t.Fatalf("size = %v", img.Bounds())
	}
}

func BenchmarkRender(b *testing.B) {
	in := Input{Text: "macet parah coy sumpah", SenderName: "Dimas", Group: true, Timestamp: "19.42",
		Quote: &Quote{SenderName: "Rizky", Text: "katanya otw dari jam 7"}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := Render(in); err != nil {
			b.Fatal(err)
		}
	}
}
