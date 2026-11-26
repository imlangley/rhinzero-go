// newsletter_transport.go - the live WhatsApp side of the newsletter/channel
// commands (.getchid family / .rch) and the owner group-join (.masuk/.join).
// Implemented on waAdapter in a NEW file so the active adapter.go /
// group_transport.go / group_native_transport.go lanes stay untouched.
//
// Native wiring verified against the pinned whatsmeow c88388f9 sources:
//   - Client.GetNewsletterInfoWithInvite(ctx, key) (newsletter.go:279) resolves
//     a channel's metadata from an invite code WITHOUT joining it; it strips a
//     full link prefix itself and returns *types.NewsletterMetadata. The pin's
//     metadata has NO handle field, so Handle stays "".
//   - Client.NewsletterSendReaction(ctx, jid, serverID, reaction, messageID)
//     (newsletter.go:88) reacts to a channel message; an empty reaction clears.
//   - Client.JoinGroupWithLink(ctx, code) (group.go:512) joins the group named
//     by a chat.whatsapp.com invite code and returns the joined JID.
//
// The three client calls go through package-level injectable func seams (the
// same pattern as group_native_transport.go's profilePhotoFetch), so the
// mapping/bounds/error-redaction are unit-testable without a live socket and no
// new waAdapter struct field is added.
//
// Safety: every call is context-checked first, the newsletter JID namespace and
// the server id are validated before the client is touched, and a failure keeps
// its real cause (%w) with no operator phone, URL, or raw body reaching a log
// or a user-facing error.
package app

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

// Newsletter client seams. Production binds the real *whatsmeow.Client methods;
// tests swap them to stay offline. These are package vars (not adapter fields)
// so the adapter struct stays owned by its own lane.
var (
	newsletterInfoFn = func(ctx context.Context, c *whatsmeow.Client, code string) (*types.NewsletterMetadata, error) {
		return c.GetNewsletterInfoWithInvite(ctx, code)
	}
	newsletterReactFn = func(ctx context.Context, c *whatsmeow.Client, jid types.JID, serverID types.MessageServerID, emoji string) error {
		return c.NewsletterSendReaction(ctx, jid, serverID, emoji, "")
	}
	groupJoinFn = func(ctx context.Context, c *whatsmeow.Client, code string) (types.JID, error) {
		return c.JoinGroupWithLink(ctx, code)
	}
)

// sanitizeNewsletterError strips net/http's *url.Error wrapper, whose Error()
// echoes the full request URL (a channel lookup may carry the invite/key in its
// query). The inner cause is preserved and re-wrapped with %w so errors.Is/As
// (context.Canceled, ...) still match while no URL or token can leak. Mirrors
// the existing redaction pattern in group_native_transport.go.
func sanitizeNewsletterError(err error) error {
	for {
		var uerr *url.Error
		if !errors.As(err, &uerr) || uerr.Err == nil {
			return err
		}
		err = uerr.Err
	}
}

// NewsletterInfoByInvite resolves a channel's public metadata from an invite
// code (v1 getchid). The command layer has already validated the code shape and
// the channel link; this maps the pinned metadata onto commands.NewsletterInfo.
func (w *waAdapter) NewsletterInfoByInvite(ctx context.Context, inviteCode string) (commands.NewsletterInfo, error) {
	if err := ctx.Err(); err != nil {
		return commands.NewsletterInfo{}, err
	}
	code := strings.TrimSpace(inviteCode)
	if code == "" || len(code) > 128 {
		return commands.NewsletterInfo{}, errors.New("wa adapter: newsletter info: invalid invite code")
	}
	if w.client == nil {
		return commands.NewsletterInfo{}, errors.New("wa adapter: newsletter info: no whatsmeow client")
	}
	meta, err := newsletterInfoFn(ctx, w.client, code)
	if err != nil {
		return commands.NewsletterInfo{}, fmt.Errorf("wa adapter: newsletter info: %w", sanitizeNewsletterError(err))
	}
	if meta == nil {
		return commands.NewsletterInfo{}, errors.New("wa adapter: newsletter info: empty response")
	}
	return commands.NewsletterInfo{
		JID:           meta.ID.String(),
		Name:          meta.ThreadMeta.Name.Text,
		Description:   meta.ThreadMeta.Description.Text,
		Subscribers:   meta.ThreadMeta.SubscriberCount,
		Verified:      meta.ThreadMeta.VerificationState == types.NewsletterVerificationStateVerified,
		InviteCode:    meta.ThreadMeta.InviteCode,
		ReactionCodes: string(meta.ThreadMeta.Settings.ReactionCodes.Value),
		CreatedAt:     meta.ThreadMeta.CreationTime.Time,
		// Handle: the pinned metadata carries no handle field; never synthesize.
	}, nil
}

// NewsletterReact reacts to one channel message (v1 rch). The JID must be a
// @newsletter address and the server id positive; an empty emoji clears.
func (w *waAdapter) NewsletterReact(ctx context.Context, newsletterJID string, serverMessageID int, emoji string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	jid, err := types.ParseJID(strings.TrimSpace(newsletterJID))
	if err != nil {
		return fmt.Errorf("wa adapter: newsletter react: parse jid: %w", err)
	}
	if jid.Server != types.NewsletterServer {
		return fmt.Errorf("wa adapter: newsletter react: %q is not a newsletter jid", jid.Server)
	}
	if serverMessageID <= 0 {
		return errors.New("wa adapter: newsletter react: server message id must be positive")
	}
	if w.client == nil {
		return errors.New("wa adapter: newsletter react: no whatsmeow client")
	}
	if err := newsletterReactFn(ctx, w.client, jid, types.MessageServerID(serverMessageID), emoji); err != nil {
		return fmt.Errorf("wa adapter: newsletter react: %w", sanitizeNewsletterError(err))
	}
	return nil
}

// JoinGroupByInvite joins the group named by a chat.whatsapp.com invite code
// (v1 masuk/join). The code shape is validated command-side; this refuses an
// empty/overlong code and returns the joined group JID so the caller can ack.
func (w *waAdapter) JoinGroupByInvite(ctx context.Context, inviteCode string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	code := strings.TrimSpace(inviteCode)
	if code == "" || len(code) > 128 {
		return "", errors.New("wa adapter: join group: invalid invite code")
	}
	if w.client == nil {
		return "", errors.New("wa adapter: join group: no whatsmeow client")
	}
	jid, err := groupJoinFn(ctx, w.client, code)
	if err != nil {
		return "", fmt.Errorf("wa adapter: join group: %w", sanitizeNewsletterError(err))
	}
	return jid.String(), nil
}

// Compile-time proof that the live adapter satisfies the seams the handlers
// type-assert; if either side drifts, the build fails here.
var (
	_ commands.NewsletterTransport = (*waAdapter)(nil)
	_ commands.GroupJoiner         = (*waAdapter)(nil)
)
