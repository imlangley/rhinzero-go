// group_extra_cmds.go - native group read-only utilities that need the live
// WhatsApp adapter: profile photos (.getpp/.getppgc) and invite-link preview
// (.inviteinfo). This is a NEW file so the active group_cmds.go lane stays
// untouched; the parent owns registration order.
//
// .upswgc / .swgroup / .swgc (v1 group.js:1404) are intentionally NOT
// registered here; their upload-and-wrap transport is owned by the shared
// GroupStatusSender seam. The pin has a generic proto sender but differs from
// Node's media stanza attributes, so device rendering remains unverified.
package commands

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

// GroupNativeTransport is the narrow live-WhatsApp surface these utilities need
// beyond GroupLister. waAdapter implements it in
// internal/app/group_native_transport.go; handlers reach it by type-asserting
// the existing Deps.GroupLister field, so this lane adds no Deps field.
type GroupNativeTransport interface {
	// ProfilePhoto fetches jid's profile photo as bounded, fully-decoded image
	// bytes. ok=false with a nil error means "no photo" (not set or hidden).
	ProfilePhoto(ctx context.Context, jid string) (data []byte, mime string, ok bool, err error)
	// InviteInfo resolves invite-link metadata WITHOUT joining the group.
	InviteInfo(ctx context.Context, code string) (GroupInviteDetail, error)
}

// GroupInviteDetail is the public invite-preview subset. It carries only
// group-level public fields; no participant phone numbers or raw names.
type GroupInviteDetail struct {
	JID, Subject, Topic, Owner string
	Created                    time.Time
	Size                       int
	Announce, Locked           bool
}

const (
	// maxInviteCodeLen bounds the invite code taken from the link. WhatsApp
	// codes are ~22 chars; 64 is conservative headroom, and anything longer is
	// refused before it reaches the client.
	maxInviteCodeLen = 64
	// waTextCapRunes is WhatsApp's text-body ceiling. It is the hard bound for
	// anything this file renders.
	waTextCapRunes = 65536
	// inviteSubjectRuneCap / inviteTopicRuneCap keep the card readable and far
	// below waTextCapRunes, so a giant group subject/topic can never produce a
	// huge message or push the link line out of the truncated tail.
	inviteSubjectRuneCap = 512
	inviteTopicRuneCap   = 4096
)

// inviteLinkRe accepts only a chat.whatsapp.com invite link (optionally with a
// scheme/query). The host is anchored, so a code can never be extracted from an
// unrelated URL; the query is matched only to be discarded - it is never
// printed back.
var inviteLinkRe = regexp.MustCompile(`^(?:https?://)?chat\.whatsapp\.com/([A-Za-z0-9_-]+)(?:\?\S*)?$`)

// RegisterGroupExtraCommands registers .getpp, .getppgc and .inviteinfo. The
// parent calls it after RegisterAll; focus tests prove no route collision.
func RegisterGroupExtraCommands(reg *dispatch.Registry, deps *Deps) error {
	specs := []dispatch.RouteSpec{
		{Name: "getpp", Category: "group",
			Description: "Ambil foto profil orang (tag atau reply)",
			Handler:     deps.getProfilePhotoCmd()},
		{Name: "getppgc", Category: "group", GroupOnly: true,
			Description: "Ambil foto profil grup",
			Handler:     deps.getGroupProfilePhotoCmd()},
		{Name: "inviteinfo", Category: "group",
			Description: "Info grup dari link undangan",
			Handler:     deps.inviteInfoCmd()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// groupNativeOf resolves the live transport from the already-wired GroupLister.
func groupNativeOf(d *Deps) GroupNativeTransport {
	if d == nil || d.GroupLister == nil {
		return nil
	}
	tr, _ := d.GroupLister.(GroupNativeTransport)
	return tr
}

// groupPhotoTarget resolves the requested target in v1 getMentions order:
// explicit mention first, then the quoted participant (phone form preferred,
// LID left opaque) - never a digit-derived identity. The returned string keeps
// its ORIGINAL provenance; validation happens in personalTarget.
func groupPhotoTarget(cc *dispatch.CommandContext) string {
	env := cc.Envelope
	for _, m := range env.MentionedJIDs {
		if m = strings.TrimSpace(m); m != "" {
			return m
		}
	}
	if env.Quoted != nil {
		// The stanza-paired phone form is used only when it really is a phone
		// JID; otherwise the original quoted participant is fed through
		// unchanged (provenance preserved, never reconstructed from LID digits).
		if alt := strings.TrimSpace(env.QuotedParticipantAlt); alt != "" {
			if _, isPN, ok := personalTarget(alt); ok && isPN {
				return alt
			}
		}
		if p := strings.TrimSpace(env.Quoted.Participant); p != "" {
			return p
		}
	}
	return ""
}

// personalTarget validates one getpp target against the ONLY namespaces a
// personal profile photo can live in, and returns its canonical,
// device-stripped form plus whether it is a phone-number JID.
//
// Accepted: "<digits>@s.whatsapp.net" (device suffix stripped) and "<opaque>@lid"
// (kept opaque - LID digits are never treated as a phone number).
// Rejected: @g.us, @broadcast, @newsletter, any other/unknown server, empty
// user, and anything without an explicit server. No digit-based inference.
func personalTarget(raw string) (canonical string, isPN bool, ok bool) {
	p := credits.SplitJIDParts(strings.TrimSpace(raw))
	if p.User == "" {
		return "", false, false
	}
	switch p.Server {
	case "s.whatsapp.net":
		for _, r := range p.User {
			if (r < '0' || r > '9') && !strings.ContainsRune("+ -()", r) {
				return "", false, false
			}
		}
		digits := credits.NormalizePhoneDigits(p.User)
		if digits == "" {
			return "", false, false
		}
		return digits + "@s.whatsapp.net", true, true
	case "lid":
		if strings.ContainsAny(p.User, "@:/\\ \t\r\n") {
			return "", false, false
		}
		return p.User + "@lid", false, true
	default:
		return "", false, false
	}
}

// getProfilePhotoCmd targets a mentioned/quoted user (v1 group.js:309).
func (d *Deps) getProfilePhotoCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		target := groupPhotoTarget(cc)
		if target == "" {
			return &dispatch.UsageError{Message: "tag atau reply orangnya dulu ya"}
		}
		canonical, _, ok := personalTarget(target)
		if !ok {
			return &dispatch.UsageError{Message: "cuma bisa ambil foto profil orang (bukan grup/saluran)"}
		}
		// Everything below this line may reach the network, so every
		// configuration gap is answered BEFORE the fetch.
		if d.Media == nil {
			return &dispatch.UsageError{Message: "pengiriman media belum siap"}
		}
		native := groupNativeOf(d)
		if native == nil {
			return &dispatch.UsageError{Message: "fitur foto profil belum siap - butuh koneksi WA aktif"}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		data, _, ok, err := native.ProfilePhoto(ctx, canonical)
		if err != nil {
			return fmt.Errorf("getpp: %w", err)
		}
		if !ok || len(data) == 0 {
			return &dispatch.UsageError{Message: "gabisa, dia ga pake foto profil"}
		}
		env := cc.Envelope
		if err := d.Media.SendImage(ctx, env.ChatJID, "", "", data); err != nil {
			return fmt.Errorf("getpp send: %w", err)
		}
		return nil
	}
}

// getGroupProfilePhotoCmd targets the invoking group (v1 group.js:330). The
// GroupOnly route guard already rejects DMs; this check is defense in depth.
func (d *Deps) getGroupProfilePhotoCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		env := cc.Envelope
		if !env.IsGroup || !strings.HasSuffix(env.ChatJID, "@g.us") {
			return &dispatch.UsageError{Message: "command ini cuma buat di grup"}
		}
		if d.Media == nil {
			return &dispatch.UsageError{Message: "pengiriman media belum siap"}
		}
		native := groupNativeOf(d)
		if native == nil {
			return &dispatch.UsageError{Message: "fitur foto profil belum siap - butuh koneksi WA aktif"}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		data, _, ok, err := native.ProfilePhoto(ctx, env.ChatJID)
		if err != nil {
			return fmt.Errorf("getppgc: %w", err)
		}
		if !ok || len(data) == 0 {
			return &dispatch.UsageError{Message: "gabisa, group ga punya foto profil"}
		}
		if err := d.Media.SendImage(ctx, env.ChatJID, "", "", data); err != nil {
			return fmt.Errorf("getppgc send: %w", err)
		}
		return nil
	}
}

// inviteInfoCmd previews a group from a chat.whatsapp.com link (v1
// group.js:1127). The link is validated and the code bounded BEFORE any client
// call; the query string is discarded and never rendered.
func (d *Deps) inviteInfoCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		env := cc.Envelope
		m := inviteLinkRe.FindStringSubmatch(strings.TrimSpace(env.RawArgs))
		if m == nil {
			return &dispatch.UsageError{Message: "kirim link grup yang valid: https://chat.whatsapp.com/..."}
		}
		code := m[1]
		if len(code) > maxInviteCodeLen {
			return &dispatch.UsageError{Message: "kode link grup kepanjangan, cek lagi ya"}
		}
		// Cancelled / unreplyable / unconfigured are all answered before the
		// client call.
		if cc.Reply == nil {
			return &dispatch.UsageError{Message: "info grup belum siap - balasan belum terpasang"}
		}
		native := groupNativeOf(d)
		if native == nil {
			return &dispatch.UsageError{Message: "info grup belum siap - butuh koneksi WA aktif"}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		det, err := native.InviteInfo(ctx, code)
		if err != nil {
			return fmt.Errorf("inviteinfo: %w", err)
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, renderInviteInfo(det, code))
	}
}

// inviteOwnerLabel renders the creator without ever presenting an opaque LID as
// a phone number. A phone JID shows its digits; a LID is labelled as such; an
// unknown/missing/group-shaped value shows "-" rather than a guess.
func inviteOwnerLabel(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "-"
	}
	if canonical, isPN, ok := personalTarget(raw); ok {
		user := credits.SplitJIDParts(canonical).User
		if isPN {
			return "@" + user
		}
		return "@" + user + " (LID)"
	}
	return "-"
}

// boundRunes truncates s to at most max runes, marking the cut. It never splits
// a UTF-8 sequence.
func boundRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	const marker = "..."
	if max <= len([]rune(marker)) {
		return string(r[:max]) // no room for a marker: hard cut inside the cap
	}
	return string(r[:max-len([]rune(marker))]) + marker
}

// renderInviteInfo renders the public group fields of an invite preview. Every
// free-text field is bounded, and the whole card is clamped to WhatsApp's text
// ceiling.
func renderInviteInfo(det GroupInviteDetail, code string) string {
	created := "-"
	if !det.Created.IsZero() {
		created = det.Created.Format("2006-01-02 15:04")
	}
	desc := strings.TrimSpace(det.Topic)
	if desc == "" {
		desc = "Tidak ada deskripsi"
	}
	var b strings.Builder
	b.WriteString("*Info Grup (undangan)*\n")
	fmt.Fprintf(&b, "- Nama: %s\n", boundRunes(subjectOr(det.Subject, "Tanpa Subjek"), inviteSubjectRuneCap))
	fmt.Fprintf(&b, "- ID: %s\n", det.JID)
	fmt.Fprintf(&b, "- Dibuat: %s\n", created)
	fmt.Fprintf(&b, "- Pembuat: %s\n", inviteOwnerLabel(det.Owner))
	fmt.Fprintf(&b, "- Anggota: %d\n", det.Size)
	fmt.Fprintf(&b, "- Pengumuman: %s\n", yesNo(det.Announce))
	fmt.Fprintf(&b, "- Terkunci: %s\n", yesNo(det.Locked))
	fmt.Fprintf(&b, "- Deskripsi: %s\n", boundRunes(desc, inviteTopicRuneCap))
	fmt.Fprintf(&b, "- Link: https://chat.whatsapp.com/%s", code)
	return boundRunes(b.String(), waTextCapRunes)
}
