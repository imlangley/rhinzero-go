// group_details_cmds.go — `.setname` / `.setdesc` group metadata mutations.
//
// Routes are GroupOnly + AdminOnly + BotAdminRequired (v1 group.js:153-167
// groupUpdateSubject/Description, AI registry setname/setdesc at
// aiToolRegistry.js:536-544). The target is ALWAYS the current chat from the
// trusted envelope; no argument can name another group. Text is preserved
// exactly but bounded and control-free. Effect is recorded only after the host
// accepted the mutation, before the success reply.

package commands

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

const (
	maxGroupNameRunes        = 100
	maxGroupDescriptionRunes = 512
)

// groupDetailsTransportOf keeps the optional capability on the existing
// GroupsTransport value, so Deps needs no new field and old fakes stay valid.
func groupDetailsTransportOf(d *Deps) GroupDetailsTransport {
	if d == nil || d.GroupsTransport == nil {
		return nil
	}
	tr, _ := d.GroupsTransport.(GroupDetailsTransport)
	return tr
}

func validGroupDetailText(text string, maxRunes int) bool {
	if strings.TrimSpace(text) == "" || !utf8.ValidString(text) || utf8.RuneCountInString(text) > maxRunes {
		return false
	}
	for _, r := range text {
		if r == 0 || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func (d *Deps) setGroupDetailsCmd(description bool) dispatch.HandlerFunc {
	kind, cmd, maxRunes := "nama", "setname", maxGroupNameRunes
	if description {
		kind, cmd, maxRunes = "deskripsi", "setdesc", maxGroupDescriptionRunes
	}
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		tr := groupDetailsTransportOf(d)
		if tr == nil {
			return &dispatch.UsageError{Message: "adapter grup belum siap - ubah " + kind + " butuh koneksi WA aktif"}
		}
		if cc == nil || cc.Reply == nil {
			return &dispatch.UsageError{Message: "reply channel belum siap, coba lagi sebentar."}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		text := cc.Envelope.RawArgs
		if !validGroupDetailText(text, maxRunes) {
			prefix := cc.Envelope.Prefix
			if prefix == "" {
				prefix = "."
			}
			return &dispatch.UsageError{Message: fmt.Sprintf(
				"kirim %s grup baru: `%s%s <%s>` (maksimal %d karakter, tanpa karakter kontrol)",
				kind, prefix, cmd, kind, maxRunes)}
		}
		var err error
		if description {
			err = tr.GroupSetDescription(ctx, cc.Envelope.ChatJID, text)
		} else {
			err = tr.GroupSetName(ctx, cc.Envelope.ChatJID, text)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", cmd, err)
		}
		// Effect is recorded only after the host accepted the mutation; a later
		// reply failure must not make the frame replayable.
		cc.MarkEffect()
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
			" "+kind+" grup berhasil diubah")
	}
}
