// Package interactive provides production builders for WhatsApp native-flow
// buttons, single-select lists, and multi-card carousels, plus the <biz>/<bot>
// stanza nodes that ride along via whatsmeow.SendRequestExtra.AdditionalNodes.
//
// Promoted from the M0.4 spike (spikes/interactive-proto, commit 62129bb),
// which proved these constructs serialize through whatsmeow's generated protos.
package interactive

import (
	"fmt"
	"strings"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// Button is one native-flow reply button (quick_reply), URL button (cta_url)
// or copy-code button (cta_copy).
type Button struct {
	Text string // display text
	ID   string // callback id (quick_reply) / default in params JSON
	URL  string // cta_url target
	Copy string // cta_copy code
}

// Name resolves the native-flow button name for this button kind.
func (b Button) name() string {
	switch {
	case b.URL != "":
		return "cta_url"
	case b.Copy != "":
		return "cta_copy"
	default:
		return "quick_reply"
	}
}

// paramsJSON builds the buttonParamsJson string.
func (b Button) paramsJSON() string {
	text := b.Text
	if text == "" {
		text = "Button"
	}
	id := b.ID
	if id == "" {
		id = fmt.Sprintf("btn_%s", strings.ReplaceAll(text, " ", "_"))
	}
	switch b.name() {
	case "cta_url":
		return fmt.Sprintf(`{"display_text":%q,"id":%q,"url":%q}`, text, id, b.URL)
	case "cta_copy":
		return fmt.Sprintf(`{"display_text":%q,"id":%q,"copy_code":%q}`, text, id, b.Copy)
	default:
		return fmt.Sprintf(`{"display_text":%q,"id":%q}`, text, id)
	}
}

func flowButton(b Button) *waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton {
	params := b.paramsJSON()
	return &waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{
		Name:             proto.String(b.name()),
		ButtonParamsJSON: proto.String(params),
	}
}

// BuildButtonsMessage builds a native-flow interactive message with
// reply/URL/copy buttons (v1 sendNativeFlow subset).
func BuildButtonsMessage(title, body, footer string, buttons []Button) (*waE2E.Message, error) {
	if len(buttons) == 0 {
		return nil, fmt.Errorf("interactive: at least one button is required")
	}
	if len(buttons) > 3 {
		return nil, fmt.Errorf("interactive: WhatsApp allows at most 3 buttons, got %d", len(buttons))
	}
	flow := &waE2E.InteractiveMessage_NativeFlowMessage{
		Buttons:        make([]*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton, 0, len(buttons)),
		MessageVersion: proto.Int32(1),
	}
	for _, b := range buttons {
		flow.Buttons = append(flow.Buttons, flowButton(b))
	}
	msg := &waE2E.InteractiveMessage{InteractiveMessage: &waE2E.InteractiveMessage_NativeFlowMessage_{
		NativeFlowMessage: flow,
	}}
	if title != "" {
		msg.Header = &waE2E.InteractiveMessage_Header{Title: proto.String(title)}
	}
	if body != "" {
		msg.Body = &waE2E.InteractiveMessage_Body{Text: proto.String(body)}
	}
	if footer != "" {
		msg.Footer = &waE2E.InteractiveMessage_Footer{Text: proto.String(footer)}
	}
	return &waE2E.Message{InteractiveMessage: msg}, nil
}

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

// BuildListMessage builds a single-select list message
// (waE2E.ListMessage_SINGLE_SELECT — the spike proved the enum is
// ListMessage_SINGLE_SELECT, not ListMessage_LIST).
func BuildListMessage(title, description, buttonText, footer string, sections []ListSection) (*waE2E.Message, error) {
	if buttonText == "" {
		buttonText = "Menu"
	}
	if len(sections) == 0 {
		return nil, fmt.Errorf("interactive: at least one section is required")
	}
	pbSections := make([]*waE2E.ListMessage_Section, 0, len(sections))
	for i, sec := range sections {
		if len(sec.Rows) == 0 {
			return nil, fmt.Errorf("interactive: section %q has no rows", sec.Title)
		}
		rows := make([]*waE2E.ListMessage_Row, 0, len(sec.Rows))
		for j, row := range sec.Rows {
			rowID := row.RowID
			if rowID == "" {
				rowID = fmt.Sprintf("row_%d_%d", i, j)
			}
			pbRows := &waE2E.ListMessage_Row{
				RowID: proto.String(rowID),
				Title: proto.String(row.Title),
			}
			if row.Description != "" {
				pbRows.Description = proto.String(row.Description)
			}
			rows = append(rows, pbRows)
		}
		pbSections = append(pbSections, &waE2E.ListMessage_Section{
			Title: proto.String(sec.Title),
			Rows:  rows,
		})
	}
	list := &waE2E.ListMessage{
		Title:       proto.String(title),
		Description: proto.String(description),
		ButtonText:  proto.String(buttonText),
		ListType:    waE2E.ListMessage_SINGLE_SELECT.Enum(),
		Sections:    pbSections,
	}
	if footer != "" {
		list.FooterText = proto.String(footer)
	}
	return &waE2E.Message{ListMessage: list}, nil
}

// Card is one carousel card: header (title or image ref), body text, and one
// button. Media-bearing cards go through the media upload path in M4.
type Card struct {
	Title  string
	Body   string
	Button Button
}

// BuildCarouselMessage builds a multi-card carousel (v1 buildCarouselMessage).
func BuildCarouselMessage(body, footer string, cards []Card) (*waE2E.Message, error) {
	if len(cards) == 0 {
		return nil, fmt.Errorf("interactive: at least one card is required")
	}
	pbCards := make([]*waE2E.InteractiveMessage, 0, len(cards))
	for i, card := range cards {
		buttons := []Button{card.Button}
		if card.Button.Text == "" && card.Button.URL == "" && card.Button.Copy == "" {
			buttons = []Button{{Text: "Open", ID: fmt.Sprintf("card_%d", i)}}
		}
		flow := &waE2E.InteractiveMessage_NativeFlowMessage{
			Buttons:        []*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{flowButton(buttons[0])},
			MessageVersion: proto.Int32(1),
		}
		inner := &waE2E.InteractiveMessage{
			InteractiveMessage: &waE2E.InteractiveMessage_NativeFlowMessage_{
				NativeFlowMessage: flow,
			},
		}
		if card.Title != "" {
			inner.Header = &waE2E.InteractiveMessage_Header{Title: proto.String(card.Title)}
		}
		if card.Body != "" {
			inner.Body = &waE2E.InteractiveMessage_Body{Text: proto.String(card.Body)}
		}
		pbCards = append(pbCards, inner)
	}
	msg := &waE2E.InteractiveMessage{
		Body: &waE2E.InteractiveMessage_Body{Text: proto.String(body)},
		InteractiveMessage: &waE2E.InteractiveMessage_CarouselMessage_{
			CarouselMessage: &waE2E.InteractiveMessage_CarouselMessage{
				Cards:          pbCards,
				MessageVersion: proto.Int32(1),
			},
		},
	}
	if footer != "" {
		msg.Footer = &waE2E.InteractiveMessage_Footer{Text: proto.String(footer)}
	}
	return &waE2E.Message{InteractiveMessage: msg}, nil
}
