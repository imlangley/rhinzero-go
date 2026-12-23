package commands

import (
	"context"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func (d *Deps) replyResultLinks(ctx context.Context, cc *dispatch.CommandContext, title, body string, links []interactive.CTA) error {
	// A URL action has no callback. Do not allocate a picker session for it.
	links, _ = rhinapiFreezeCTAs(links)
	if len(links) == 0 || len(links) > rhinapiPickMaxChoices {
		return &dispatch.UsageError{Message: "tautannya belum bisa gua tampilkan dengan aman. coba lagi nanti ya."}
	}
	body = strings.TrimSpace(strings.TrimPrefix(body, uiBold(title)))
	if body == "" {
		body = "Pilih tautan untuk melihat selengkapnya."
	}
	msg, err := interactive.BuildNativeFlowActions(title, body, "", nil, links)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cc.MarkNoRetry()
	if d != nil && d.InteractiveSender != nil {
		err = d.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg)
	} else {
		err = cc.Reply.Send(ctx, cc.Envelope.ChatJID, msg)
	}
	if err != nil {
		return err
	}
	cc.MarkEffect()
	return nil
}

func (d *Deps) replyResultChoices(ctx context.Context, cc *dispatch.CommandContext, title, body string, choices []RhinAPIChoice) error {
	p := d.RhinAPIPicker
	// Tokens must be stored in the same live picker that handles the tap.
	if p == nil {
		return &dispatch.UsageError{Message: "pilihannya belum siap. coba lagi nanti ya."}
	}
	return p.Show(ctx, cc, title, []RhinAPIPage{{Body: body, Choices: choices}})
}

// Only cached read-only details can be shown without user consent or refetch.
func (d *Deps) replyRecords(ctx context.Context, cc *dispatch.CommandContext, title, kind string, choices []RhinAPIChoice, fallback string) error {
	if len(choices) == 0 || d.RhinAPIPicker == nil || d.InteractiveSender == nil {
		return replyText(ctx, cc, fallback)
	}
	pages := resultPages(title, choices)
	pages[0].Kind = kind
	return d.RhinAPIPicker.Show(ctx, cc, title, pages)
}

// The preview is already fetched and validated. Never download it again or
// send a second message after an ambiguous transport result.
func (d *Deps) replyPreview(ctx context.Context, cc *dispatch.CommandContext, title, caption string, image []byte, links []interactive.CTA) error {
	env := cc.Envelope
	if len(links) > 0 && d.InteractiveSender != nil {
		body := strings.TrimSpace(strings.TrimPrefix(caption, uiBold(title)))
		if body == "" {
			body = "Buka tautan untuk melihat selengkapnya."
		}
		msg, err := interactive.BuildNativeFlowActions(title, body, "", nil, links)
		if err != nil {
			return err
		}
		if prep, ok := d.Media.(menuHeaderPreparer); ok && len(image) > 0 {
			leaf, err := prep.PrepareMediaLeaf(ctx, "image", image)
			if err == nil && leaf.GetImageMessage() != nil {
				h := msg.GetInteractiveMessage().GetHeader()
				h.HasMediaAttachment = proto.Bool(true)
				h.Media = &waE2E.InteractiveMessage_Header_ImageMessage{ImageMessage: leaf.GetImageMessage()}
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		cc.MarkNoRetry()
		if err := d.InteractiveSender.SendInteractive(ctx, env.ChatJID, msg); err != nil {
			return err
		}
		cc.MarkEffect()
		return nil
	}
	if len(image) == 0 {
		return replyText(ctx, cc, caption)
	}
	cc.MarkNoRetry()
	if err := d.Media.SendImage(ctx, env.ChatJID, env.MessageID, caption, image); err != nil {
		return err
	}
	cc.MarkEffect()
	return nil
}
