package app

import (
	"context"
	"fmt"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/botlabel"
	"github.com/imlangley/rhinzero-go/internal/buildinfo"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// newBotLabels binds the About and group-tag service to the live client and the
// fast model.
func newBotLabels(db *store.DB, cfg *config.Manager, engine *pel.Engine, svc *wa.Service, lister commands.GroupLister) *botlabel.Service {
	s := &botlabel.Service{
		DB: db,
		SetAbout: func(ctx context.Context, text string) error {
			return wa.SetAbout(ctx, svc.Client(), text)
		},
		SetTag: func(ctx context.Context, groupJID, text string) error {
			jid, err := types.ParseJID(groupJID)
			if err != nil || jid.Server != types.GroupServer {
				return fmt.Errorf("app: tag target is not a group")
			}
			msg, extra := memberTagMessage(text, time.Now())
			_, err = svc.Sender().SendProto(ctx, jid, msg, extra)
			return err
		},
		Joined: func(ctx context.Context) ([]string, error) {
			groups, err := lister.ListGroups(ctx)
			jids := make([]string, 0, len(groups))
			for _, g := range groups {
				if !g.IsCommunity {
					jids = append(jids, g.JID)
				}
			}
			return jids, err
		},
		Offline: func() bool { return cfg != nil && cfg.Snapshot().Cfg.Offline != nil },
	}
	if _, commit, _ := buildinfo.Summary(); commit != "unknown" {
		s.Build = commit
	}
	if engine != nil && engine.Provider != nil {
		s.Write = func(ctx context.Context, instruction string) (string, error) {
			return writeAbout(ctx, engine, instruction)
		}
	}
	return s
}

// memberTagMessage is the bot's own tag in one group; an empty text clears it.
// whatsmeow has no helper, so the shape follows Baileys' updateMemberLabel.
func memberTagMessage(text string, now time.Time) (*waE2E.Message, *whatsmeow.SendRequestExtra) {
	return &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type:        waE2E.ProtocolMessage_GROUP_MEMBER_LABEL_CHANGE.Enum(),
		MemberLabel: &waE2E.MemberLabel{Label: proto.String(text), LabelTimestamp: proto.Int64(now.Unix())},
	}}, &whatsmeow.SendRequestExtra{AdditionalNodes: &[]waBinary.Node{{
		Tag:   "meta",
		Attrs: waBinary.Attrs{"tag_reason": "user_update", "appdata": "member_tag"},
	}}}
}

func writeAbout(ctx context.Context, e *pel.Engine, instruction string) (string, error) {
	messages := []ai.Message{{Role: ai.RoleUser, Text: instruction}}
	if e.Prompt.Cache != nil {
		if soul := composer.RenderTokens(e.Prompt.Cache.Core(), nil); soul != "" {
			messages = append([]ai.Message{{Role: ai.RoleSystem, Text: soul}}, messages...)
		}
	}
	resp, err := e.Provider.Complete(ctx, ai.ChatRequest{Tier: ai.TierFast, MaxAttempts: 1, Messages: messages, MaxTokens: 1200})
	if err != nil {
		return "", fmt.Errorf("app: about text: %w", err)
	}
	return pel.SanitizeFinalReply(resp.Text), nil
}
