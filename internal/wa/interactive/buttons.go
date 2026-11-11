// Package interactive provides production builders for WhatsApp native-flow
// single-select lists, plus the <biz>/<bot> stanza nodes that ride along via
// whatsmeow.SendRequestExtra.AdditionalNodes. Only the list surface is wired
// (the .menu path); buttons/carousel builders were removed as genuinely
// unused — reintroduce them with their caller, not speculatively.
//
// List construction proven by the M0.4 spike (spikes/interactive-proto,
// commit 62129bb), which showed these constructs serialize through
// whatsmeow's generated protos.
package interactive

import (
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
