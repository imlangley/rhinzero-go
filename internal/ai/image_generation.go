package ai

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ErrInvalidImageGenerationOptions marks a per-request generation overlay that
// cannot be normalized. Provider callers must return it before any HTTP
// request; its text contains only a field name, never a raw value.
var ErrInvalidImageGenerationOptions = errors.New("ai: invalid image generation options")

// ImageGenerationOptions is the typed per-request overlay for
// /images/generations. Source: services/media/rhinImageEdit.js:164-212 and
// sanitizeImageGenOptions. Nil pointers mean "leave the operator/env default
// (or omit the wire field)"; explicit false/0 are preserved.
type ImageGenerationOptions struct {
	Size             *string `json:"size,omitempty"`
	NegativePrompt   *string `json:"negative_prompt,omitempty"`
	Seed             *int64  `json:"seed,omitempty"`
	PromptExtend     *bool   `json:"prompt_extend,omitempty"`
	Watermark        *bool   `json:"watermark,omitempty"`
	PromptExtendMode *string `json:"prompt_extend_mode,omitempty"`
	EnableThinking   *bool   `json:"enable_thinking,omitempty"`
	ThinkingMode     *bool   `json:"thinking_mode,omitempty"`
}

var imageGenerationSizeRe = regexp.MustCompile(`(?i)^\d+\s*[x*×]\s*\d+$`)

// NormalizeImageGeneration applies the source normalization rules and validates
// the bounded fields. It returns a nil overlay unchanged. Invalid size, seed or
// mode returns ErrInvalidImageGenerationOptions with a safe field-only message.
//
// Source parity details:
//   - size: trim, 16-char cap, auto/1K/2K/4K or WxH (whitespace removed)
//   - negative_prompt: trim, 500-char cap; empty is omitted
//   - seed: 0..2147483647
//   - prompt_extend_mode: direct|agent
//   - enable_thinking: omitted when prompt_extend is explicitly false
func NormalizeImageGeneration(in *ImageGenerationOptions) (*ImageGenerationOptions, error) {
	if in == nil {
		return nil, nil
	}
	out := &ImageGenerationOptions{}

	if in.Size != nil {
		raw := strings.TrimSpace(*in.Size)
		raw = truncateRunes(raw, 16)
		switch {
		case raw == "":
			// unset: keep the operator/env size
		case strings.EqualFold(raw, "auto"):
			v := "auto"
			out.Size = &v
		case strings.EqualFold(raw, "1K"), strings.EqualFold(raw, "2K"), strings.EqualFold(raw, "4K"):
			v := strings.ToUpper(raw)
			out.Size = &v
		case imageGenerationSizeRe.MatchString(raw):
			v := strings.ToLower(strings.Join(strings.Fields(raw), ""))
			out.Size = &v
		default:
			return nil, fmt.Errorf("%w: size", ErrInvalidImageGenerationOptions)
		}
	}

	if in.NegativePrompt != nil {
		v := truncateRunes(strings.TrimSpace(*in.NegativePrompt), 500)
		if v != "" {
			out.NegativePrompt = &v
		}
	}

	if in.Seed != nil {
		v := *in.Seed
		if v < 0 || v > 2147483647 {
			return nil, fmt.Errorf("%w: seed", ErrInvalidImageGenerationOptions)
		}
		out.Seed = &v
	}

	if in.PromptExtend != nil {
		v := *in.PromptExtend
		out.PromptExtend = &v
	}
	if in.Watermark != nil {
		v := *in.Watermark
		out.Watermark = &v
	}
	if in.PromptExtendMode != nil {
		raw := strings.ToLower(strings.TrimSpace(truncateRunes(*in.PromptExtendMode, 16)))
		switch raw {
		case "":
		case "direct", "agent":
			out.PromptExtendMode = &raw
		default:
			return nil, fmt.Errorf("%w: prompt_extend_mode", ErrInvalidImageGenerationOptions)
		}
	}
	if in.EnableThinking != nil {
		// Source drops enable_thinking only on an explicit prompt_extend=false.
		if in.PromptExtend == nil || *in.PromptExtend {
			v := *in.EnableThinking
			out.EnableThinking = &v
		}
	}
	if in.ThinkingMode != nil {
		v := *in.ThinkingMode
		out.ThinkingMode = &v
	}
	return out, nil
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if utf8.ValidString(s) {
		// Count runes without allocating; return the original string when it
		// already fits (the common case for the 16/500 caps).
		n := 0
		for i := range s {
			if n == max {
				return s[:i]
			}
			n++
		}
		return s
	}
	// Invalid UTF-8: keep the exact []rune conversion semantics (each invalid
	// byte becomes U+FFFD) for the clipped result.
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

type imageGenerationContextKey struct{}

// WithImageGeneration carries a typed generation overlay from the parent
// action bridge into the existing vision pipeline without widening RunImageEdit.
func WithImageGeneration(ctx context.Context, opts ImageGenerationOptions) context.Context {
	return context.WithValue(ctx, imageGenerationContextKey{}, opts)
}

// ImageGenerationFromContext returns the typed overlay, if present.
func ImageGenerationFromContext(ctx context.Context) (ImageGenerationOptions, bool) {
	opts, ok := ctx.Value(imageGenerationContextKey{}).(ImageGenerationOptions)
	return opts, ok
}
