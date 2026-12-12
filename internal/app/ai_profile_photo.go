// ai_profile_photo.go - trusted bridge from the AI get_profile_photo tool to
// the already-wired native profile-photo transport (.getpp). It reuses
// commands.GroupNativeTransport, so there is no parallel fetch path, no new
// HTTP client and no media message: the bytes go back to the tool only.
//
// Billing: a passive turn is reserved at its text price. Only a REAL, decodable
// avatar is handed to the provider, and only that turn raises its pending
// reservation to the vision total (once, on the same lease). Explicit .rhin,
// owner/free and bare callers stay at their reserved cost; an unavailable or
// malformed avatar never charges anything.
package app

import (
	"context"
	"errors"

	"github.com/imlangley/rhinzero-go/internal/ai/vision"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

// aiProfilePhotoBackend calls the same ProfilePhoto transport .getpp uses.
// ok=false with a nil error means "no photo" (not set or hidden), which the
// tool reports honestly instead of failing.
func (a *App) aiProfilePhotoBackend(ctx context.Context, deps *commands.Deps, jid string) ([]byte, string, bool, error) {
	if deps == nil || deps.GroupLister == nil {
		return nil, "", false, errors.New("profile photo unavailable: no trusted transport")
	}
	tr, ok := deps.GroupLister.(commands.GroupNativeTransport)
	if !ok || tr == nil {
		return nil, "", false, errors.New("profile photo unavailable: no trusted transport")
	}
	data, mime, ok, err := tr.ProfilePhoto(ctx, jid)
	if err != nil {
		return nil, "", false, err
	}
	if !ok || len(data) == 0 {
		return data, mime, ok, nil
	}
	// The tool re-validates before using the bytes; here the decode gate decides
	// whether the vision price is justified. Malformed bytes pass through so the
	// tool keeps its precise "not readable" outcome and nothing is charged.
	if _, verr := vision.ValidateImage(data, mime); verr != nil {
		return data, mime, ok, nil
	}
	// The passive reservation was priced as text. Raise the SAME pending lease
	// before the bytes reach the provider. A denial means no image at all, with
	// the cause preserved for the caller's honest "cannot see it" answer.
	if err := dispatch.EnsureCreditCost(ctx, passiveAIImageCost); err != nil {
		return nil, "", false, err
	}
	return data, mime, ok, nil
}
