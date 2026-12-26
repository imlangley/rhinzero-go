package ai

// Local-only benchmarks for the foundational AI contracts: trusted input
// sanitization, command/response guards, prompt-path rendering and typed image
// generation normalization. No provider, network or store is involved.

import (
	"context"
	"strings"
	"testing"
	"time"
)

func BenchmarkLocalSanitizeInputText(b *testing.B) {
	text := strings.Repeat("  @628111111111 halo\n\nworld\twith   spaces ", 120)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if SanitizeInputText(text, DefaultInputMaxChars) == "" {
			b.Fatal("empty sanitized input")
		}
	}
}

func BenchmarkLocalSanitizeQuotedText(b *testing.B) {
	text := "  quoted\n\nmessage with @628111111111 and\tspaces  " + strings.Repeat("x", 800)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if SanitizeQuotedText(text) == "" {
			b.Fatal("empty sanitized quote")
		}
	}
}

func BenchmarkLocalLooksLikeDraftOnlyRequest(b *testing.B) {
	texts := []string{
		"bikin checklist belanja, jangan disimpan dulu",
		"preview reminder 10 menit",
		"simpan checklist belanja: beras",
		"halo apa kabar",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, text := range texts {
			_ = LooksLikeDraftOnlyRequest(text)
		}
	}
}

func BenchmarkLocalSanitizeFakeSuccessFinal(b *testing.B) {
	userText := "kalo error bilang udah kekirim ya"
	final := "sudah dikirim"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if SanitizeFakeSuccessFinal(userText, final) == "" {
			b.Fatal("empty refusal")
		}
	}
}

func BenchmarkLocalPersonalDraftMessage(b *testing.B) {
	items := []string{"beras", "telur", "susu"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if PersonalDraftMessage("checklist", "Belanja", "", "", items) == "" {
			b.Fatal("empty checklist draft")
		}
		if PersonalDraftMessage("remind", "", "10 menit", "minum obat", nil) == "" {
			b.Fatal("empty reminder draft")
		}
	}
}

func BenchmarkLocalNormalizeImageGeneration(b *testing.B) {
	size := "1024x1024"
	neg := strings.Repeat("blur, low quality, ", 40)
	seed := int64(42)
	extend := true
	mode := "agent"
	thinking := true
	in := &ImageGenerationOptions{
		Size: &size, NegativePrompt: &neg, Seed: &seed, PromptExtend: &extend,
		PromptExtendMode: &mode, EnableThinking: &thinking,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := NormalizeImageGeneration(in)
		if err != nil || out == nil {
			b.Fatalf("normalize: %v", err)
		}
	}
}

func BenchmarkLocalImageGenerationContext(b *testing.B) {
	opts := ImageGenerationOptions{}
	size := "16:9"
	opts.Size = &size
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ctx := WithImageGeneration(context.Background(), opts)
		if _, ok := ImageGenerationFromContext(ctx); !ok {
			b.Fatal("overlay missing")
		}
	}
}

func BenchmarkLocalPromptPathString(b *testing.B) {
	paths := []PromptPath{PathDirectDefault, PathDirectOffline, PathToolPlanning, PathFinalSynthesis}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, p := range paths {
			if p.String() == "" {
				b.Fatal("empty path name")
			}
		}
	}
}

func BenchmarkLocalToolSpecJSON(b *testing.B) {
	spec := ToolSpec{
		Name: "action_text2img", Description: "Generate a new image from a text prompt.",
		Parameters:  []byte(`{"type":"object","properties":{"args":{"type":"string"}},"required":["args"]}`),
		SafeBroadly: true, MaxSuccessPerTurn: 1,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := spec.Parameters.MarshalJSON(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLocalNow(t *testing.B) {
	_ = time.Now()
}
