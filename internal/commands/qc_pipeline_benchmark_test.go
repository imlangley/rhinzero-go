package commands

import (
	"bytes"
	"context"
	"image/png"
	"testing"

	ffmpeg "github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/media/quote"
	"github.com/imlangley/rhinzero-go/internal/media/sticker"
)

var qcPipelineSink []byte

func BenchmarkQCPipelinePNG(b *testing.B) {
	benchmarkQCPipeline(b, false)
}

func BenchmarkQCPipelineImage(b *testing.B) {
	benchmarkQCPipeline(b, true)
}

func benchmarkQCPipeline(b *testing.B, imagePath bool) {
	in := quote.Input{Text: "info mabar malam ini ges 🔥", SenderName: "Raka", Group: true, Timestamp: "16:39",
		Quote: &quote.Quote{SenderName: "GGG", Text: "woiwowowosidbdj"}}
	if imagePath {
		canvas, err := quote.RenderImage(in)
		if err != nil {
			b.Fatal(err)
		}
		if _, _, err := ffmpeg.ConvertImageToSticker(context.Background(), canvas, sticker.Metadata{}); err != nil {
			b.Fatal(err)
		}
	} else {
		pngBytes, err := renderQuotePNG(in)
		if err != nil {
			b.Fatal(err)
		}
		if _, _, err := ffmpeg.ConvertToSticker(context.Background(), pngBytes, false, sticker.Metadata{}); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		var out []byte
		if imagePath {
			canvas, err := quote.RenderImage(in)
			if err != nil {
				b.Fatal(err)
			}
			out, _, err = ffmpeg.ConvertImageToSticker(context.Background(), canvas, sticker.Metadata{})
			if err != nil {
				b.Fatal(err)
			}
		} else {
			pngBytes, err := renderQuotePNG(in)
			if err != nil {
				b.Fatal(err)
			}
			out, _, err = ffmpeg.ConvertToSticker(context.Background(), pngBytes, false, sticker.Metadata{})
			if err != nil {
				b.Fatal(err)
			}
		}
		qcPipelineSink = out
	}
}

// renderQuotePNG is the old PNG route the QC benchmarks compare against.
func renderQuotePNG(in quote.Input) ([]byte, error) {
	canvas, err := quote.RenderImage(in)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	err = png.Encode(&buf, canvas)
	return buf.Bytes(), err
}
