// Package interactive provides the production builder for the WhatsApp
// native-flow `.menu` payload (InteractiveMessage + NativeFlowMessage), plus
// the <biz>/<bot> stanza nodes that ride along via
// whatsmeow.SendRequestExtra.AdditionalNodes. BuildListMessage (bare
// ListMessage) was removed: .menu never sends it and it had no caller — a
// builder comes back with its caller, not speculatively.
//
// On the group err-479 report: bare ListMessage was the observed failing send
// (production log), and v1 sends `.menu` as an interactiveMessage native_flow
// (others.js default menuOption), so that is the v2 shape too. That the err was
// caused by bare-ListMessage rejection in a LID-addressed group is a hypothesis
// from third-party reports, NOT proven here; what is proven is that the v2 menu
// now mirrors the v1 wire shape. Wrapping is per-builder in v1
// (connection/carousel.js:210-213 defaults to viewOnce), not universal.
//
// List construction proven by the M0.4 spike (spikes/interactive-proto,
// commit 62129bb), which showed these constructs serialize through
// whatsmeow's generated protos.
package interactive

import (
	"encoding/json"
	"fmt"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// ListRow is one selectable row in a list section.
type ListRow struct {
	Title       string
	Description string
	RowID       string
}

// ListSection is one collapsible section of rows.
type ListSection struct {
	Title string
	Rows  []ListRow
}

// QuickReply is a command-backed native-flow action. ID is parsed by the
// normal inbound command router, so callers must only use registered commands.
type QuickReply struct {
	Title string
	ID    string
}

// BuildNativeFlowMenu builds a native-flow interactive message
// (InteractiveMessage + NativeFlowMessage with a single_select button) —
// the v1 `.menu` shape (others.js default menuOption). paramsJSON mirrors
// others.js:441-449:
// {"title":"All Menu","sections":[{title, highlight_label?, rows:[{title,
// description?, id}]}]}.
//
// The message is built bare here, matching v1's bare listMessage
// (connection/carousel.js:245) and the .menu sendContent path; v1's generic
// sendNativeFlow defaults to a viewOnce wrapper (carousel.js:210-213), which
// nodes.go handles identically because classification unwraps first.
func BuildNativeFlowMenu(header, body, footer string, sections []ListSection) (*waE2E.Message, error) {
	if len(sections) == 0 {
		return nil, fmt.Errorf("interactive: at least one section is required")
	}
	type nfRow struct {
		Title       string `json:"title"`
		Description string `json:"description,omitempty"`
		ID          string `json:"id"`
	}
	type nfSection struct {
		Title          string  `json:"title"`
		HighlightLabel string  `json:"highlight_label,omitempty"`
		Rows           []nfRow `json:"rows"`
	}
	nfSections := make([]nfSection, 0, len(sections))
	for i, sec := range sections {
		if len(sec.Rows) == 0 {
			return nil, fmt.Errorf("interactive: section %q has no rows", sec.Title)
		}
		rows := make([]nfRow, 0, len(sec.Rows))
		for j, row := range sec.Rows {
			id := row.RowID
			if id == "" {
				id = fmt.Sprintf("row_%d_%d", i, j)
			}
			rows = append(rows, nfRow{Title: row.Title, Description: row.Description, ID: id})
		}
		nfSections = append(nfSections, nfSection{Title: sec.Title, Rows: rows})
	}
	params, err := json.Marshal(map[string]any{"title": "All Menu", "sections": nfSections})
	if err != nil {
		return nil, fmt.Errorf("interactive: marshal params: %w", err)
	}
	im := &waE2E.InteractiveMessage{
		Header: &waE2E.InteractiveMessage_Header{Title: proto.String(header)},
		Body:   &waE2E.InteractiveMessage_Body{Text: proto.String(body)},
		InteractiveMessage: &waE2E.InteractiveMessage_NativeFlowMessage_{
			NativeFlowMessage: &waE2E.InteractiveMessage_NativeFlowMessage{
				Buttons: []*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{
					{Name: proto.String("single_select"), ButtonParamsJSON: proto.String(string(params))},
				},
				MessageVersion: proto.Int32(1),
			},
		},
	}
	if footer != "" {
		im.Footer = &waE2E.InteractiveMessage_Footer{Text: proto.String(footer)}
	}
	return &waE2E.Message{InteractiveMessage: im}, nil
}

// BuildNativeFlowMenuWithQuickReplies adds route-backed quick-reply actions to
// the category list. Callers supply only commands present in their router.
func BuildNativeFlowMenuWithQuickReplies(header, body, footer string, sections []ListSection, quickReplies []QuickReply) (*waE2E.Message, error) {
	msg, err := BuildNativeFlowMenu(header, body, footer, sections)
	if err != nil {
		return nil, err
	}
	if len(quickReplies) == 0 {
		return msg, nil
	}
	extra, err := BuildNativeFlowQuickReplies(header, body, footer, quickReplies)
	if err != nil {
		return nil, err
	}
	buttons := msg.GetInteractiveMessage().GetNativeFlowMessage().Buttons
	buttons = append(buttons, extra.GetInteractiveMessage().GetNativeFlowMessage().Buttons...)
	msg.GetInteractiveMessage().GetNativeFlowMessage().Buttons = buttons
	return msg, nil
}

// BuildNativeFlowQuickReplies builds a native-flow message containing only
// registered command actions; callers decide which routes are available.
func BuildNativeFlowQuickReplies(header, body, footer string, buttons []QuickReply) (*waE2E.Message, error) {
	if len(buttons) == 0 {
		return nil, fmt.Errorf("interactive: at least one quick reply is required")
	}
	nativeButtons := make([]*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton, 0, len(buttons))
	for _, button := range buttons {
		if button.Title == "" || button.ID == "" {
			return nil, fmt.Errorf("interactive: quick reply title and id are required")
		}
		params, err := json.Marshal(map[string]string{"display_text": button.Title, "id": button.ID})
		if err != nil {
			return nil, fmt.Errorf("interactive: marshal quick reply: %w", err)
		}
		nativeButtons = append(nativeButtons, &waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{
			Name: proto.String("quick_reply"), ButtonParamsJSON: proto.String(string(params)),
		})
	}
	im := &waE2E.InteractiveMessage{
		Header: &waE2E.InteractiveMessage_Header{Title: proto.String(header)},
		Body:   &waE2E.InteractiveMessage_Body{Text: proto.String(body)},
		InteractiveMessage: &waE2E.InteractiveMessage_NativeFlowMessage_{
			NativeFlowMessage: &waE2E.InteractiveMessage_NativeFlowMessage{
				Buttons: nativeButtons, MessageVersion: proto.Int32(1),
			},
		},
	}
	if footer != "" {
		im.Footer = &waE2E.InteractiveMessage_Footer{Text: proto.String(footer)}
	}
	return &waE2E.Message{InteractiveMessage: im}, nil
}
