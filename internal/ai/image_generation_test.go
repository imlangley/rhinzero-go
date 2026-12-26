package ai

import (
	"context"
	"errors"
	"testing"
)

func strPtr(s string) *string { return &s }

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
	if got, err := NormalizeImageGeneration(nil); got != nil || err != nil {
		t.Errorf("nil normalize = %+v, %v", got, err)
	}
}

func TestAIParityImageGenerationContext(t *testing.T) {
	ctx := context.Background()
	if _, ok := ImageGenerationFromContext(ctx); ok {
		t.Fatal("empty context returned generation options")
	}
	want := ImageGenerationOptions{Size: strPtr("1024x1024")}
	ctx = WithImageGeneration(ctx, want)
	got, ok := ImageGenerationFromContext(ctx)
	if !ok || got.Size == nil || *got.Size != "1024x1024" {
		t.Fatalf("context options = %+v, %v", got, ok)
	}
}
