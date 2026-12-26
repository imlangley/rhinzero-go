// newsletter_transport_test.go - focused, offline tests for the live newsletter
// and group-join transport. No whatsmeow socket: the three client calls go
// through package-level seams which are swapped here, so validation, mapping,
// redaction and cancellation are exercised directly. The nil-client guard
// proves no panic when the transport is absent.
package app

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

// swapNewsletterSeams replaces the three client seams for one test.
func swapNewsletterSeams(t *testing.T,
	info func(context.Context, *whatsmeow.Client, string) (*types.NewsletterMetadata, error),
	react func(context.Context, *whatsmeow.Client, types.JID, types.MessageServerID, string) error,
	join func(context.Context, *whatsmeow.Client, string) (types.JID, error),
) {
	t.Helper()
	prevInfo, prevReact, prevJoin := newsletterInfoFn, newsletterReactFn, groupJoinFn
	if info != nil {
		newsletterInfoFn = info
	}
	if react != nil {
		newsletterReactFn = react
	}
	if join != nil {
		groupJoinFn = join
	}
	t.Cleanup(func() {
		newsletterInfoFn, newsletterReactFn, groupJoinFn = prevInfo, prevReact, prevJoin
	})
}

// nilInfo / nilReact / nilJoin are seams that fail loudly if ever called.
func nilInfo(context.Context, *whatsmeow.Client, string) (*types.NewsletterMetadata, error) {
	panic("newsletter info seam must not be called")
}

func nilReact(context.Context, *whatsmeow.Client, types.JID, types.MessageServerID, string) error {
	panic("newsletter react seam must not be called")
}

func nilJoin(context.Context, *whatsmeow.Client, string) (types.JID, error) {
	panic("group join seam must not be called")
}

func TestNewsletterNilClientErrors(t *testing.T) {
	w := &waAdapter{} // no client
	if _, err := w.NewsletterInfoByInvite(context.Background(), "Code1"); err == nil {
		t.Fatal("info: want error when client is nil")
	}
	if err := w.NewsletterReact(context.Background(), "12036@newsletter", 1, "🔥"); err == nil {
		t.Fatal("react: want error when client is nil")
	}
	if _, err := w.JoinGroupByInvite(context.Background(), "Code1"); err == nil {
		t.Fatal("join: want error when client is nil")
	}
}

// A canceled context is refused BEFORE the client seam runs.
func TestNewsletterCanceledContextSkipsClient(t *testing.T) {
	swapNewsletterSeams(t, nilInfo, nilReact, nilJoin)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := &waAdapter{client: &whatsmeow.Client{}}
	if _, err := w.NewsletterInfoByInvite(ctx, "Code1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("info: want context.Canceled, got %v", err)
	}
	if err := w.NewsletterReact(ctx, "12036@newsletter", 1, "🔥"); !errors.Is(err, context.Canceled) {
		t.Fatalf("react: want context.Canceled, got %v", err)
	}
	if _, err := w.JoinGroupByInvite(ctx, "Code1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("join: want context.Canceled, got %v", err)
	}
}

func TestNewsletterInfoInviteCodeValidation(t *testing.T) {
	w := &waAdapter{client: &whatsmeow.Client{}}
	swapNewsletterSeams(t, nilInfo, nilReact, nilJoin)
	if _, err := w.NewsletterInfoByInvite(context.Background(), "  "); err == nil {
		t.Fatal("empty invite code accepted")
	}
	if _, err := w.NewsletterInfoByInvite(context.Background(), strings.Repeat("a", 129)); err == nil {
		t.Fatal("overlong invite code accepted")
	}
}

func TestNewsletterReactValidatesNamespaceAndID(t *testing.T) {
	w := &waAdapter{client: &whatsmeow.Client{}}
	swapNewsletterSeams(t, nilInfo, nilReact, nilJoin)
	ctx := context.Background()
	if err := w.NewsletterReact(ctx, "12345@s.whatsapp.net", 1, "🔥"); err == nil {
		t.Fatal("non-newsletter JID accepted")
	}
	if err := w.NewsletterReact(ctx, "garbage", 1, "🔥"); err == nil {
		t.Fatal("unparsable JID accepted")
	}
	if err := w.NewsletterReact(ctx, "12036@newsletter", 0, "🔥"); err == nil {
		t.Fatal("zero server id accepted")
	}
	if err := w.NewsletterReact(ctx, "12036@newsletter", -5, "🔥"); err == nil {
		t.Fatal("negative server id accepted")
	}
}

// A successful info lookup maps the pinned metadata and never fabricates a
// handle (the pin has no such field).
func TestNewsletterInfoMapsMetadata(t *testing.T) {
	created := time.Date(2024, 3, 2, 10, 30, 0, 0, time.UTC)
	var gotCode string
	swapNewsletterSeams(t, func(_ context.Context, _ *whatsmeow.Client, code string) (*types.NewsletterMetadata, error) {
		gotCode = code
		meta := &types.NewsletterMetadata{
			ID: types.NewJID("1203600000", types.NewsletterServer),
			ThreadMeta: types.NewsletterThreadMetadata{
				Name:              types.NewsletterText{Text: "Saluran Uji"},
				Description:       types.NewsletterText{Text: "deskripsi"},
				SubscriberCount:   42,
				VerificationState: types.NewsletterVerificationStateVerified,
				InviteCode:        "AbC_-9",
			},
		}
		meta.ThreadMeta.CreationTime.Time = created
		return meta, nil
	}, nilReact, nilJoin)

	w := &waAdapter{client: &whatsmeow.Client{}}
	info, err := w.NewsletterInfoByInvite(context.Background(), " AbC_-9 ")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotCode != "AbC_-9" {
		t.Fatalf("seam got code %q, want trimmed", gotCode)
	}
	if info.JID != "1203600000@newsletter" || info.Name != "Saluran Uji" || info.Description != "deskripsi" {
		t.Fatalf("bad projection: %+v", info)
	}
	if info.Subscribers != 42 || !info.Verified || info.InviteCode != "AbC_-9" {
		t.Fatalf("metrics wrong: %+v", info)
	}
	if !info.CreatedAt.Equal(created) {
		t.Fatalf("created = %v, want %v", info.CreatedAt, created)
	}
	if info.Handle != "" {
		t.Fatalf("handle must stay empty (no pinned field), got %q", info.Handle)
	}
}

// A nil metadata response is a truthful error, not a zero-valued success.
func TestNewsletterInfoEmptyResponseErrors(t *testing.T) {
	swapNewsletterSeams(t, func(context.Context, *whatsmeow.Client, string) (*types.NewsletterMetadata, error) {
		return nil, nil
	}, nilReact, nilJoin)
	w := &waAdapter{client: &whatsmeow.Client{}}
	if _, err := w.NewsletterInfoByInvite(context.Background(), "Code1"); err == nil {
		t.Fatal("empty response accepted as success")
	}
}

// A signed/invite-bearing URL inside a net/url error must never reach the
// surfaced error, while the cause survives errors.Is.
func TestSanitizeNewsletterErrorStripsURLKeepsCause(t *testing.T) {
	sentinel := errors.New("boom")
	signed := "https://whatsapp.com/channel/SECRETINVITE?token=SECRETTOKEN"
	wrapped := &url.Error{Op: "Get", URL: signed, Err: sentinel}

	sanitized := aitools.SanitizeURLError(wrapped)
	if strings.Contains(sanitized.Error(), "SECRETTOKEN") || strings.Contains(sanitized.Error(), "SECRETINVITE") {
		t.Fatalf("URL leaked: %v", sanitized)
	}
	if !errors.Is(sanitized, sentinel) {
		t.Fatalf("cause lost: %v", sanitized)
	}

	// Through the actual transport path too.
	swapNewsletterSeams(t, func(context.Context, *whatsmeow.Client, string) (*types.NewsletterMetadata, error) {
		return nil, wrapped
	}, nilReact, nilJoin)
	w := &waAdapter{client: &whatsmeow.Client{}}
	_, err := w.NewsletterInfoByInvite(context.Background(), "Code1")
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "SECRETTOKEN") {
		t.Fatalf("token leaked through the transport path: %v", err)
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("cause lost through the transport path: %v", err)
	}
}

func TestNewsletterReactPassesValidatedArgs(t *testing.T) {
	var gotJID types.JID
	var gotID types.MessageServerID
	var gotEmoji string
	swapNewsletterSeams(t, nilInfo, func(_ context.Context, _ *whatsmeow.Client, jid types.JID, id types.MessageServerID, emoji string) error {
		gotJID, gotID, gotEmoji = jid, id, emoji
		return nil
	}, nilJoin)
	w := &waAdapter{client: &whatsmeow.Client{}}
	if err := w.NewsletterReact(context.Background(), "12036@newsletter", 777, "🔥"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotJID.Server != types.NewsletterServer || gotID != 777 || gotEmoji != "🔥" {
		t.Fatalf("seam got %v/%d/%q", gotJID, gotID, gotEmoji)
	}
}

func TestJoinGroupByInviteValidatesAndReturnsJID(t *testing.T) {
	w := &waAdapter{client: &whatsmeow.Client{}}
	swapNewsletterSeams(t, nilInfo, nilReact, nilJoin)
	if _, err := w.JoinGroupByInvite(context.Background(), "   "); err == nil {
		t.Fatal("empty code accepted")
	}
	if _, err := w.JoinGroupByInvite(context.Background(), strings.Repeat("a", 129)); err == nil {
		t.Fatal("overlong code accepted")
	}

	joined := types.NewJID("120363000000000099", types.GroupServer)
	var gotCode string
	swapNewsletterSeams(t, nilInfo, nilReact, func(_ context.Context, _ *whatsmeow.Client, code string) (types.JID, error) {
		gotCode = code
		return joined, nil
	})
	jid, err := w.JoinGroupByInvite(context.Background(), " INVITE123 ")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if jid != joined.String() || gotCode != "INVITE123" {
		t.Fatalf("join got %q (code %q), want %q", jid, gotCode, joined.String())
	}
}

// waAdapter must satisfy the command seams the handlers type-assert (also
// asserted in production code; this keeps the intent visible next to the tests).
var (
	_ commands.NewsletterTransport = (*waAdapter)(nil)
	_ commands.GroupJoiner         = (*waAdapter)(nil)
)
