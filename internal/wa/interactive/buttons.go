// Package interactive provides production builders for WhatsApp native-flow
// single-select lists, plus the <biz>/<bot> stanza nodes that ride along via
// whatsmeow.SendRequestExtra.AdditionalNodes. Only the list surface is wired
// (the .menu path); buttons/carousel builders were removed as genuinely
// unused — reintroduce them with their caller, not speculatively.
//
// List construction proven by the M0.4 spike (spikes/interactive-proto,
// commit 62129bb) and matched to v1 toolkit/ui/nativeSelectList.js: the payload
// is a view-once interactiveMessage whose oneof is a nativeFlowMessage.
package interactive

import (
	"encoding/json"
	"fmt"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// ListRow is one selectable row in a list section. The JSON tags are the v1
// native-flow row shape ({title, description?, id}); RowID maps to "id".
type ListRow struct {
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	RowID       string `json:"id"`
}

// ListSection is one collapsible section of rows ({title, rows}).
type ListSection struct {
	Title string    `json:"title"`
	Rows  []ListRow `json:"rows"`
}

// nativeListButtonParams is the single_select buttonParamsJSON payload.
type nativeListButtonParams struct {
	Title    string        `json:"title"`
	Sections []ListSection `json:"sections"`
}

// nativeListMessageParams is the messageParamsJSON payload (bottom_sheet).
type nativeListMessageParams struct {
	BottomSheet nativeListBottomSheet `json:"bottom_sheet"`
}

type nativeListBottomSheet struct {
	InThreadButtonsLimit int    `json:"in_thread_buttons_limit"`
	DividerIndices       []int  `json:"divider_indices"`
	ListTitle            string `json:"list_title"`
	ButtonTitle          string `json:"button_title"`
}

// BuildListMessage builds the v1 native single-select list envelope:
// viewOnceMessage → message → interactiveMessage(header/body/footer) with a
// nativeFlowMessage carrying one single_select button plus bottom_sheet params.
func BuildListMessage(title, description, buttonText, footer string, sections []ListSection) (*waE2E.Message, error) {
	if buttonText == "" {
		buttonText = "Menu"
	}
	if len(sections) == 0 {
		return nil, fmt.Errorf("interactive: at least one section is required")
	}
	// Copy rows so generated ids never mutate the caller's slices.
	normalized := make([]ListSection, 0, len(sections))
	for i, sec := range sections {
		if len(sec.Rows) == 0 {
			return nil, fmt.Errorf("interactive: section %q has no rows", sec.Title)
		}
		rows := make([]ListRow, 0, len(sec.Rows))
		for j, row := range sec.Rows {
			if row.RowID == "" {
				row.RowID = fmt.Sprintf("row_%d_%d", i, j)
			}
			rows = append(rows, row)
		}
		normalized = append(normalized, ListSection{Title: sec.Title, Rows: rows})
	}

	buttonParams, err := json.Marshal(nativeListButtonParams{
		Title:    buttonText,
		Sections: normalized,
	})
	if err != nil {
		return nil, fmt.Errorf("interactive: marshal button params: %w", err)
	}
	messageParams, err := json.Marshal(nativeListMessageParams{
		BottomSheet: nativeListBottomSheet{
			InThreadButtonsLimit: 2,
			DividerIndices:       []int{1, 2, 3, 999},
			ListTitle:            buttonText,
			ButtonTitle:          buttonText,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("interactive: marshal message params: %w", err)
	}

	interactiveMsg := &waE2E.InteractiveMessage{
		Header: &waE2E.InteractiveMessage_Header{
			Title:              proto.String(title),
			HasMediaAttachment: proto.Bool(false),
		},
		Body: &waE2E.InteractiveMessage_Body{Text: proto.String(description)},
		InteractiveMessage: &waE2E.InteractiveMessage_NativeFlowMessage_{
			NativeFlowMessage: &waE2E.InteractiveMessage_NativeFlowMessage{
				Buttons: []*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{{
					Name:             proto.String("single_select"),
					ButtonParamsJSON: proto.String(string(buttonParams)),
				}},
				MessageParamsJSON: proto.String(string(messageParams)),
			},
		},
	}
	if footer != "" {
		interactiveMsg.Footer = &waE2E.InteractiveMessage_Footer{Text: proto.String(footer)}
	}
	return &waE2E.Message{
		ViewOnceMessage: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{InteractiveMessage: interactiveMsg},
		},
	}, nil
}
