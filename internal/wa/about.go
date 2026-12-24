package wa

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

// updateTextStatusQuery is WhatsApp Web's About mutation, as in whatsmeow.
const updateTextStatusQuery = "9152604461510864"

// SetAbout changes the account's About; an empty text clears it. whatsmeow's
// SetStatusMessage refuses every client that registers as macOS, as this bot
// does, only because it cannot decode the argo reply format. This sends the
// same query and only looks for the result word in an argo reply.
func SetAbout(ctx context.Context, client *whatsmeow.Client, text string) error {
	if client == nil {
		return whatsmeow.ErrNotConnected
	}
	payload, err := aboutPayload(text)
	if err != nil {
		return err
	}
	resp, err := client.DangerousInternals().SendIQ(ctx, whatsmeow.DangerousInfoQuery{ //nolint:staticcheck // SA1019: no public call reaches this query on macOS clients
		Namespace: "w:mex",
		Type:      "get",
		To:        types.ServerJID,
		Content:   []waBinary.Node{{Tag: "query", Attrs: waBinary.Attrs{"query_id": updateTextStatusQuery}, Content: payload}},
	})
	if err != nil {
		return fmt.Errorf("wa: set about: %w", err)
	}
	return aboutReply(resp)
}

// aboutPayload uses -1 for "until changed" and null to clear, like WhatsApp Web.
func aboutPayload(text string) ([]byte, error) {
	input := map[string]any{"text": text, "ephemeral_duration_sec": -1}
	if text == "" {
		input = map[string]any{"text": nil, "ephemeral_duration_sec": 0}
	}
	payload, err := json.Marshal(map[string]any{"variables": map[string]any{"input": input}})
	if err != nil {
		return nil, fmt.Errorf("wa: about payload: %w", err)
	}
	return payload, nil
}

// aboutReply accepts only an explicit success. Argo keeps strings as plain
// bytes, so the result word is readable without decoding the rest.
func aboutReply(resp *waBinary.Node) error {
	result, ok := resp.GetOptionalChildByTag("result")
	if !ok {
		return errors.New("wa: about reply has no result")
	}
	content, _ := result.Content.([]byte)
	if result.AttrGetter().OptionalString("format") == "argo" {
		if !bytes.Contains(content, []byte("SUCCESS")) {
			return fmt.Errorf("wa: about reply without success: %.80q", content)
		}
		return nil
	}
	var reply struct {
		Data struct {
			Update struct {
				Result string `json:"result"`
			} `json:"xwa2_update_text_status"`
		} `json:"data"`
		Errors types.GraphQLErrors `json:"errors"`
	}
	if err := json.Unmarshal(content, &reply); err != nil {
		return fmt.Errorf("wa: about reply: %w", err)
	}
	if len(reply.Errors) > 0 {
		return fmt.Errorf("wa: about refused: %w", reply.Errors)
	}
	if reply.Data.Update.Result != "SUCCESS" {
		return fmt.Errorf("wa: about refused: result %q", reply.Data.Update.Result)
	}
	return nil
}
