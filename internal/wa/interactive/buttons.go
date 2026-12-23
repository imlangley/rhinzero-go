// Package interactive provides the production builders for the WhatsApp
// native-flow menu payloads plus the <biz>/<bot> stanza nodes that ride along
// via whatsmeow.SendRequestExtra.AdditionalNodes.
//
// Two envelopes are supported, both v1 shapes:
//   - BuildNativeFlowQuickReplies: bare InteractiveMessage+NativeFlowMessage
//     (v1 sendContent path) carrying quick-reply actions.
//   - BuildListMessage: the v1 wrapped single-select list
//     (viewOnceMessage > interactiveMessage) that GitHub PR #12 shipped; the
//     .menu path uses BuildListMessageWithActions so route-backed buttons can
//     ride the same envelope.
package interactive

import (
	"encoding/json"
	"fmt"
	"strings"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// ListRow is one selectable row in a native-flow list.
type ListRow struct {
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	RowID       string `json:"id"`
}

// ListSection groups rows. WhatsApp renders HighlightLabel on the FIRST row,
// not the section heading: use one-row sections for row-specific count/value
// badges. Empty omits the badge; list totals belong in the message body.
type ListSection struct {
	Title          string    `json:"title"`
	HighlightLabel string    `json:"highlight_label,omitempty"`
	Rows           []ListRow `json:"rows"`
}

// QuickReply is a command-backed native-flow action. ID is parsed by the
// normal inbound command router, so callers must only use registered commands.
type QuickReply struct {
	Title string
	ID    string
}

// CTA is a URL-backed native-flow button (v1 cta_url). Both fields are
// required; the URL comes from bot config, never from a hardcoded default.
type CTA struct {
	Text string
	URL  string
}

// ── bare native-flow builders (v1 sendContent path) ────────────────────────

// bodyWithoutHeading drops a bold first line that only repeats the header, so
// one card used as both text and native message never shows its title twice.
func bodyWithoutHeading(header, body string) string {
	first, rest, ok := strings.Cut(strings.TrimSpace(body), "\n")
	rest = strings.TrimSpace(rest)
	heading := strings.Trim(strings.TrimSpace(first), "*")
	if !ok || rest == "" || header == "" || !strings.HasPrefix(first, "*") || !strings.EqualFold(heading, strings.TrimSpace(header)) {
		return body
	}
	return rest
}

// BuildNativeFlowQuickReplies builds a native-flow message containing only
// registered command actions; callers decide which routes are available.
func BuildNativeFlowQuickReplies(header, body, footer string, buttons []QuickReply) (*waE2E.Message, error) {
	if len(buttons) == 0 {
		return nil, fmt.Errorf("interactive: at least one quick reply is required")
	}
	nativeButtons, err := quickReplyButtons(buttons)
	if err != nil {
		return nil, err
	}
	im := &waE2E.InteractiveMessage{
		Header: &waE2E.InteractiveMessage_Header{Title: proto.String(header)},
		Body:   &waE2E.InteractiveMessage_Body{Text: proto.String(bodyWithoutHeading(header, body))},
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

// ── wrapped single-select list envelope (GitHub PR #12, 4bbbd25/7b19e3f) ───

type nativeListButtonParams struct {
	Title    string        `json:"title"`
	Sections []ListSection `json:"sections"`
}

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
// viewOnceMessage -> message -> interactiveMessage(header/body/footer) with a
// nativeFlowMessage carrying one single_select button plus bottom_sheet params.
// Rows are normalized into a copy so generated ids never mutate the caller.
// The optional sheetTitle overrides the picker's own heading (buttonParamsJSON
// "title"); without it the button text is used, matching the bare builders.
func BuildListMessage(title, description, buttonText, footer string, sections []ListSection, sheetTitle ...string) (*waE2E.Message, error) {
	msg, err := buildListEnvelope(title, description, buttonText, footer, sections, sheetTitle...)
	if err != nil {
		return nil, err
	}
	return msg, nil
}

// BuildNativeFlowActions builds a bare native-flow message carrying quick
// replies and/or URL CTAs (for pages with no selectable list rows).
func BuildNativeFlowActions(header, body, footer string, buttons []QuickReply, ctas []CTA) (*waE2E.Message, error) {
	if len(buttons) == 0 && len(ctas) == 0 {
		return nil, fmt.Errorf("interactive: at least one action is required")
	}
	nativeButtons, err := quickReplyButtons(buttons)
	if err != nil {
		return nil, err
	}
	for _, cta := range ctas {
		if cta.Text == "" || cta.URL == "" {
			return nil, fmt.Errorf("interactive: cta text and url are required")
		}
		params, err := json.Marshal(map[string]string{
			"display_text": cta.Text, "url": cta.URL, "merchant_url": cta.URL,
		})
		if err != nil {
			return nil, fmt.Errorf("interactive: marshal cta: %w", err)
		}
		nativeButtons = append(nativeButtons, &waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{
			Name: proto.String("cta_url"), ButtonParamsJSON: proto.String(string(params)),
		})
	}
	im := &waE2E.InteractiveMessage{
		Header: &waE2E.InteractiveMessage_Header{Title: proto.String(header)},
		Body:   &waE2E.InteractiveMessage_Body{Text: proto.String(bodyWithoutHeading(header, body))},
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

// BuildListMessageWithActions is BuildListMessage plus native-flow actions:
// route-backed quick replies and URL CTAs. When any extra button is present a
// has_multiple_buttons companion single_select is prepended (v1
// others.js:400-404), so the client opens the full button sheet instead of
// rendering a lone picker.
func BuildListMessageWithActions(title, description, buttonText, footer string, sections []ListSection, quickReplies []QuickReply, ctas []CTA, sheetTitle ...string) (*waE2E.Message, error) {
	msg, err := buildListEnvelope(title, description, buttonText, footer, sections, sheetTitle...)
	if err != nil {
		return nil, err
	}
	return appendActions(msg, quickReplies, ctas)
}

// ListHeaderMedia is an upload-prepared media leaf for the picker header.
// Exactly one field may be set; a nil struct means a text-only header. Setting
// more than one is rejected rather than silently choosing one.
type ListHeaderMedia struct {
	Image    *waE2E.ImageMessage
	Video    *waE2E.VideoMessage
	Document *waE2E.DocumentMessage
	Product  *waE2E.ProductMessage
}

// BuildListMessageWithHeader is BuildListMessage plus an embedded header media
// leaf (v1 interactiveMessage header image/video/document, others.js default
// menu branches). The leaf must already be prepared/uploaded by the caller's
// media seam; this builder never invents URLs or keys.
func BuildListMessageWithHeader(title, description, buttonText, footer string, media ListHeaderMedia, sections []ListSection, quickReplies []QuickReply, ctas []CTA, sheetTitle ...string) (*waE2E.Message, error) {
	msg, err := buildListEnvelopeWithHeader(title, description, buttonText, footer, sections, &media, sheetTitle...)
	if err != nil {
		return nil, err
	}
	return appendActions(msg, quickReplies, ctas)
}

func buildListEnvelope(title, description, buttonText, footer string, sections []ListSection, sheetTitle ...string) (*waE2E.Message, error) {
	return buildListEnvelopeWithHeader(title, description, buttonText, footer, sections, nil, sheetTitle...)
}

func buildListEnvelopeWithHeader(title, description, buttonText, footer string, sections []ListSection, media *ListHeaderMedia, sheetTitle ...string) (*waE2E.Message, error) {
	if buttonText == "" {
		buttonText = "Menu"
	}
	sheet := buttonText
	if len(sheetTitle) > 0 && sheetTitle[0] != "" {
		sheet = sheetTitle[0]
	}
	if len(sections) == 0 {
		return nil, fmt.Errorf("interactive: at least one section is required")
	}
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
		normalized = append(normalized, ListSection{Title: sec.Title, HighlightLabel: sec.HighlightLabel, Rows: rows})
	}
	buttonParams, err := json.Marshal(nativeListButtonParams{Title: sheet, Sections: normalized})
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
		Body: &waE2E.InteractiveMessage_Body{Text: proto.String(bodyWithoutHeading(title, description))},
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
	if media != nil {
		fields := 0
		for _, set := range []bool{media.Image != nil, media.Video != nil, media.Document != nil, media.Product != nil} {
			if set {
				fields++
			}
		}
		if fields > 1 {
			return nil, fmt.Errorf("interactive: header media is ambiguous (set exactly one of image/video/document/product)")
		}
		switch {
		case media.Image != nil:
			interactiveMsg.Header.Media = &waE2E.InteractiveMessage_Header_ImageMessage{ImageMessage: media.Image}
			interactiveMsg.Header.HasMediaAttachment = proto.Bool(true)
		case media.Video != nil:
			interactiveMsg.Header.Media = &waE2E.InteractiveMessage_Header_VideoMessage{VideoMessage: media.Video}
			interactiveMsg.Header.HasMediaAttachment = proto.Bool(true)
		case media.Document != nil:
			interactiveMsg.Header.Media = &waE2E.InteractiveMessage_Header_DocumentMessage{DocumentMessage: media.Document}
			interactiveMsg.Header.HasMediaAttachment = proto.Bool(true)
		case media.Product != nil:
			interactiveMsg.Header.Media = &waE2E.InteractiveMessage_Header_ProductMessage{ProductMessage: media.Product}
			interactiveMsg.Header.HasMediaAttachment = proto.Bool(true)
		}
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

// appendActions appends quick replies then CTAs to a native-flow message's
// button list, prepending the has_multiple_buttons companion when needed.
func appendActions(msg *waE2E.Message, quickReplies []QuickReply, ctas []CTA) (*waE2E.Message, error) {
	native := msg.GetInteractiveMessage().GetNativeFlowMessage()
	if native == nil {
		// BuildListMessage wraps the interactive message in a view-once
		// envelope, so the leaf lives one level down.
		native = msg.GetViewOnceMessage().GetMessage().GetInteractiveMessage().GetNativeFlowMessage()
	}
	if native == nil {
		return nil, fmt.Errorf("interactive: message has no native flow")
	}
	if len(quickReplies) == 0 && len(ctas) == 0 {
		return msg, nil
	}
	companion, err := json.Marshal(map[string]bool{"has_multiple_buttons": true})
	if err != nil {
		return nil, fmt.Errorf("interactive: marshal companion: %w", err)
	}
	buttons := []*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{{
		Name: proto.String("single_select"), ButtonParamsJSON: proto.String(string(companion)),
	}}
	buttons = append(buttons, native.Buttons...)
	qbs, err := quickReplyButtons(quickReplies)
	if err != nil {
		return nil, err
	}
	buttons = append(buttons, qbs...)
	for _, cta := range ctas {
		if cta.Text == "" || cta.URL == "" {
			return nil, fmt.Errorf("interactive: cta text and url are required")
		}
		params, err := json.Marshal(map[string]string{
			"display_text": cta.Text, "url": cta.URL, "merchant_url": cta.URL,
		})
		if err != nil {
			return nil, fmt.Errorf("interactive: marshal cta: %w", err)
		}
		buttons = append(buttons, &waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{
			Name: proto.String("cta_url"), ButtonParamsJSON: proto.String(string(params)),
		})
	}
	native.Buttons = buttons
	return msg, nil
}

func quickReplyButtons(buttons []QuickReply) ([]*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton, error) {
	native := make([]*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton, 0, len(buttons))
	for _, button := range buttons {
		if button.Title == "" || button.ID == "" {
			return nil, fmt.Errorf("interactive: quick reply title and id are required")
		}
		params, err := json.Marshal(map[string]string{"display_text": button.Title, "id": button.ID})
		if err != nil {
			return nil, fmt.Errorf("interactive: marshal quick reply: %w", err)
		}
		native = append(native, &waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{
			Name: proto.String("quick_reply"), ButtonParamsJSON: proto.String(string(params)),
		})
	}
	return native, nil
}
