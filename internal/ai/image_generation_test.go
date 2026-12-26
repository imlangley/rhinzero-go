package ai

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }
func int64Ptr(n int64) *int64 { return &n }

func TestAIParityImageGenerationNormalize(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"auto", "auto"},
		{" AUTO ", "auto"},
		{"16:9", "16:9"},
		{" 9 : 16 ", "9:16"},
		{"1024 x 1024", "1024x1024"},
		{"1024*1536", "1024*1536"},
		{"1024×1536", "1024×1536"},
	}
	for _, tc := range cases {
		got, err := NormalizeImageGeneration(&ImageGenerationOptions{Size: strPtr(tc.in)})
		if err != nil || got.Size == nil || *got.Size != tc.want {
			t.Errorf("size %q = %+v, %v; want %q", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"huge", "100", "1024x", "x1024", "1M", "1K", "4k", "16:"} {
		if _, err := NormalizeImageGeneration(&ImageGenerationOptions{Size: strPtr(bad)}); !errors.Is(err, ErrInvalidImageGenerationOptions) {
			t.Errorf("size %q err = %v, want ErrInvalidImageGenerationOptions", bad, err)
		}
	}

	negative := "  " + strings.Repeat("x", 600) + "  "
	got, err := NormalizeImageGeneration(&ImageGenerationOptions{NegativePrompt: strPtr(negative)})
	if err != nil {
		t.Fatal(err)
	}
	if got.NegativePrompt == nil || len([]rune(*got.NegativePrompt)) != 500 {
		t.Errorf("negative prompt = %v", got.NegativePrompt)
	}

	for _, seed := range []int64{0, 1, 2147483647} {
		got, err := NormalizeImageGeneration(&ImageGenerationOptions{Seed: int64Ptr(seed)})
		if err != nil || got.Seed == nil || *got.Seed != seed {
			t.Errorf("seed %d = %+v, %v", seed, got, err)
		}
	}
	for _, seed := range []int64{-1, 2147483648} {
		if _, err := NormalizeImageGeneration(&ImageGenerationOptions{Seed: int64Ptr(seed)}); !errors.Is(err, ErrInvalidImageGenerationOptions) {
			t.Errorf("seed %d err = %v", seed, err)
		}
	}

	for _, mode := range []string{"direct", " AGENT "} {
		got, err := NormalizeImageGeneration(&ImageGenerationOptions{PromptExtendMode: strPtr(mode)})
		if err != nil || got.PromptExtendMode == nil {
			t.Errorf("mode %q = %+v, %v", mode, got, err)
		}
	}
	if _, err := NormalizeImageGeneration(&ImageGenerationOptions{PromptExtendMode: strPtr("turbo")}); !errors.Is(err, ErrInvalidImageGenerationOptions) {
		t.Errorf("invalid mode err = %v", err)
	}

	// Source drops enable_thinking only on an explicit prompt_extend=false.
	got, err = NormalizeImageGeneration(&ImageGenerationOptions{
		PromptExtend: boolPtr(false), EnableThinking: boolPtr(true),
	})
	if err != nil || got.EnableThinking != nil {
		t.Errorf("enable_thinking with prompt_extend=false = %+v, %v", got, err)
	}
	got, err = NormalizeImageGeneration(&ImageGenerationOptions{
		PromptExtend: boolPtr(true), EnableThinking: boolPtr(false),
	})
	if err != nil || got.EnableThinking == nil || *got.EnableThinking {
		t.Errorf("enable_thinking explicit false = %+v, %v", got, err)
	}
	got, err = NormalizeImageGeneration(&ImageGenerationOptions{EnableThinking: boolPtr(true)})
	if err != nil || got.EnableThinking == nil || !*got.EnableThinking {
		t.Errorf("enable_thinking without prompt_extend = %+v, %v", got, err)
	}

	got, err = NormalizeImageGeneration(&ImageGenerationOptions{Watermark: boolPtr(false)})
	if err != nil || got.Watermark == nil || *got.Watermark {
		t.Errorf("explicit watermark=false = %+v, %v", got, err)
	}
	if got, err := NormalizeImageGeneration(nil); got != nil || err != nil {
		t.Errorf("nil normalize = %+v, %v", got, err)
	}
}

func TestAIParityImageGenerationContext(t *testing.T) {
	ctx := context.Background()
	if _, ok := ImageGenerationFromContext(ctx); ok {
		t.Fatal("empty context returned generation options")
	}
	want := ImageGenerationOptions{Size: strPtr("1024x1024"), Seed: int64Ptr(7)}
	ctx = WithImageGeneration(ctx, want)
	got, ok := ImageGenerationFromContext(ctx)
	if !ok || got.Size == nil || *got.Size != "1024x1024" || got.Seed == nil || *got.Seed != 7 {
		t.Fatalf("context options = %+v, %v", got, ok)
	}
}
