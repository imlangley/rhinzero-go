package ai

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/media"
)

// ErrInvalidImageGenerationOptions marks a per-request generation overlay that
// cannot be normalized. Provider callers must return it before any HTTP
// request; its text contains only a field name, never a raw value.
var ErrInvalidImageGenerationOptions = errors.New("ai: invalid image generation options")

// ImageGenerationOptions is the typed per-request overlay for
// /images/generations. Source: services/media/rhinImageEdit.js:164-212 and
// sanitizeImageGenOptions. A nil size keeps the operator/env
// default. RhinAI ignores every other knob, so things to avoid go in the prompt.
type ImageGenerationOptions struct {
	Size *string `json:"size,omitempty"`
}

var imageGenerationSizeRe = regexp.MustCompile(`(?i)^\d+\s*[x*×:]\s*\d+$`)

// NormalizeImageGeneration normalizes the size (trim, 16-char cap, auto, W:H or
// WxH with whitespace removed). It returns a nil overlay unchanged. An invalid
// size returns ErrInvalidImageGenerationOptions with a safe field-only message.
func NormalizeImageGeneration(in *ImageGenerationOptions) (*ImageGenerationOptions, error) {
	if in == nil {
		return nil, nil
	}
	out := &ImageGenerationOptions{}

	if in.Size != nil {
		raw := strings.TrimSpace(*in.Size)
		raw = media.CutRunes(raw, 16)
		switch {
		case raw == "":
			// unset: keep the operator/env size
		case strings.EqualFold(raw, "auto"):
			v := "auto"
			out.Size = &v
		case imageGenerationSizeRe.MatchString(raw):
			v := strings.ToLower(strings.Join(strings.Fields(raw), ""))
			out.Size = &v
		default:
			return nil, fmt.Errorf("%w: size", ErrInvalidImageGenerationOptions)
		}
	}
	return out, nil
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
