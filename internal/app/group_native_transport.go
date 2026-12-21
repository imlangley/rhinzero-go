// group_native_transport.go - the live WhatsApp side of the native group
// utilities (.getpp / .getppgc / .inviteinfo). Implemented on waAdapter in a
// NEW file so the active adapter.go / group_transport.go lanes stay untouched.
//
// Native wiring verified against the pinned whatsmeow c88388f9 sources:
//   - Client.GetProfilePictureInfo(ctx, jid, *GetProfilePictureParams)
//     (user.go) returns *types.ProfilePictureInfo{URL,Type,...}; it answers
//     ErrProfilePictureNotSet / ErrProfilePictureUnauthorized instead of a URL.
//   - Client.GetGroupInfoFromLink(ctx, code) (group.go) resolves invite-link
//     metadata WITHOUT joining the group; it returns ErrInviteLinkInvalid /
//     ErrInviteLinkRevoked for a bad code and strips the URL prefix itself, so
//     only the bare code crosses the IPC boundary.
//
// Bounded media: the photo URL is fetched through the package's SSRF-safe,
// redirect-validated, size-capped GET (aitools.SafeFetch) and the bytes must
// FULLY decode as a real JPEG/PNG/WebP (vision.ValidateImage: byte cap + pixel
// dimension cap) before they can reach SendImage. A magic-byte sniff is not
// enough - a truncated header passes a sniff and would send a broken image.
package app

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/ai/vision"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

// profilePhotoFetch is the SSRF-safe bounded GET seam the photo path uses.
// Production pins it to aitools.SafeFetch; tests swap it to stay offline.
var profilePhotoFetch = func(ctx context.Context, rawURL string, maxBytes int) ([]byte, error) {
	data, _, err := aitools.SafeFetch(ctx, nil, rawURL, maxBytes)
	return data, err
}

// ProfilePhoto returns the target's profile photo as bounded, fully-decoded
// image bytes. ok=false, err=nil means "no photo" (not set or hidden); a real
// transport/fetch/validation failure keeps its cause.
func (w *waAdapter) ProfilePhoto(ctx context.Context, jid string) ([]byte, string, bool, error) {
	if w.client == nil {
		return nil, "", false, errors.New("wa adapter: profile photo: no whatsmeow client")
	}
	info, err := w.client.GetProfilePictureInfo(ctx, parseJID(jid), nil)
	if err != nil {
		switch {
		case errors.Is(err, whatsmeow.ErrProfilePictureNotSet),
			errors.Is(err, whatsmeow.ErrProfilePictureUnauthorized):
			return nil, "", false, nil
		default:
			return nil, "", false, fmt.Errorf("wa adapter: profile photo: %w", err)
		}
	}
	if info == nil || info.URL == "" {
		return nil, "", false, nil
	}
	data, mime, err := fetchBoundedProfilePhoto(ctx, info.URL)
	if err != nil {
		return nil, "", false, err
	}
	return data, mime, true, nil
}

// fetchBoundedProfilePhoto GETs one already-resolved photo URL through the
// SSRF-safe bounded seam and proves the bytes are a real image. Over-cap,
// truncated or mislabelled payloads are rejected, never silently sent. Kept
// free of *waAdapter so the bounds are unit-testable without a client.
func fetchBoundedProfilePhoto(ctx context.Context, photoURL string) ([]byte, string, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, nativeFetchTimeout)
	defer cancel()
	data, err := profilePhotoFetch(fetchCtx, photoURL, vision.MaxImageBytes)
	if err != nil {
		return nil, "", fmt.Errorf("wa adapter: profile photo fetch: %w", sanitizePhotoFetchError(err))
	}
	if int64(len(data)) > int64(vision.MaxImageBytes) {
		return nil, "", fmt.Errorf("wa adapter: profile photo: %d bytes exceeds the %d byte cap", len(data), vision.MaxImageBytes)
	}
	// Full decode with the shared byte + pixel-dimension guard. The returned
	// MIME is derived from the decoder's format, never from a declared type.
	mime, err := vision.ValidateImage(data, "")
	if err != nil {
		return nil, "", fmt.Errorf("wa adapter: profile photo: %w", err)
	}
	return data, mime, nil
}

// sanitizePhotoFetchError strips net/http's *url.Error wrapper, whose Error()
// echoes the full request URL - a WhatsApp CDN photo URL is signed and its
// query carries credentials. The inner cause is preserved and re-wrapped with
// %w so errors.Is/As (context.Canceled, ErrPrivateAddress, ...) still match
// while no URL or token can reach a log or a user-facing error. This mirrors
// the existing redaction pattern in internal/commands/util_http.go.
func sanitizePhotoFetchError(err error) error {
	for {
		var uerr *url.Error
		if !errors.As(err, &uerr) || uerr.Err == nil {
			return err
		}
		err = uerr.Err
	}
}

// InviteInfo resolves invite-link metadata without joining (v1
// queryGroupInviteInfo). Only group-level public fields are returned.
func (w *waAdapter) InviteInfo(ctx context.Context, code string) (commands.GroupInviteDetail, error) {
	if w.client == nil {
		return commands.GroupInviteDetail{}, errors.New("wa adapter: invite info: no whatsmeow client")
	}
	gi, err := w.client.GetGroupInfoFromLink(ctx, code)
	if err != nil {
		return commands.GroupInviteDetail{}, fmt.Errorf("wa adapter: invite info: %w", err)
	}
	if gi == nil {
		return commands.GroupInviteDetail{}, errors.New("wa adapter: invite info: empty response")
	}
	return inviteDetailFromInfo(gi), nil
}

// inviteDetailFromInfo projects only the public group fields of an invite
// preview - no participant phone numbers or names ever leave here.
func inviteDetailFromInfo(gi *types.GroupInfo) commands.GroupInviteDetail {
	det := commands.GroupInviteDetail{
		JID:      gi.JID.String(),
		Subject:  gi.Name,
		Topic:    gi.Topic,
		Created:  gi.GroupCreated,
		Size:     gi.ParticipantCount,
		Announce: gi.IsAnnounce,
		Locked:   gi.IsLocked,
	}
	if !gi.OwnerJID.IsEmpty() {
		det.Owner = gi.OwnerJID.String()
	}
	return det
}

// profilePictureWriter is the pinned whatsmeow setter surface. The seam keeps
// the adapter testable without a socket while still calling the real method in
// production; errors and the returned picture ID pass through unchanged.
type profilePictureWriter interface {
	SetGroupPhoto(ctx context.Context, jid types.JID, avatar []byte) (string, error)
}

var setGroupPhoto = func(cli profilePictureWriter, ctx context.Context, jid types.JID, avatar []byte) (string, error) {
	return cli.SetGroupPhoto(ctx, jid, avatar)
}

// SetGroupProfilePhoto targets the group JID of the command context. The
// command layer has already applied the admin/bot-admin RouteSpec guards and
// normalized the image to JPEG (v1 sharp 720x720 fit-inside, quality 80).
func (w *waAdapter) SetGroupProfilePhoto(ctx context.Context, groupJID string, photo []byte) (string, error) {
	if w.client == nil {
		return "", errors.New("wa adapter: set group photo: no whatsmeow client")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	jid, err := types.ParseJID(groupJID)
	if err != nil {
		return "", fmt.Errorf("wa adapter: set group photo: parse jid: %w", err)
	}
	if jid.Server != types.GroupServer || jid.User == "" {
		return "", fmt.Errorf("wa adapter: set group photo: not a group JID")
	}
	return setGroupPhoto(w.client, ctx, jid, photo)
}

// SetOwnProfilePhoto targets the bot's own PN JID, matching v1 Exp.number.
// LID digits are never converted into a phone number; a non-PN bot JID is
// refused rather than guessed.
func (w *waAdapter) SetOwnProfilePhoto(ctx context.Context, photo []byte) (string, error) {
	if w.client == nil {
		return "", errors.New("wa adapter: set own photo: no whatsmeow client")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(w.botJID) == "" {
		return "", errors.New("wa adapter: set own photo: no bot JID")
	}
	jid, err := types.ParseJID(w.botJID)
	if err != nil {
		return "", fmt.Errorf("wa adapter: set own photo: parse jid: %w", err)
	}
	jid = jid.ToNonAD()
	if jid.Server != types.DefaultUserServer || jid.User == "" {
		return "", fmt.Errorf("wa adapter: set own photo: bot JID is not a phone JID")
	}
	return setGroupPhoto(w.client, ctx, jid, photo)
}

// Compile-time proof that the live adapter still satisfies the commands seams
// the handlers type-assert; if either side drifts, the build fails here.
var (
	_ commands.GroupNativeTransport    = (*waAdapter)(nil)
	_ commands.GroupProfilePhotoSetter = (*waAdapter)(nil)
	_ commands.OwnProfilePhotoSetter   = (*waAdapter)(nil)
)
