package wa

import (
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
// same query and, on an argo reply, reads the About back instead.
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
	argo, err := aboutReply(resp)
	if err != nil || !argo {
		return err
	}
	if client.Store == nil || client.Store.ID == nil {
		return whatsmeow.ErrNotLoggedIn
	}
	own := client.Store.ID.ToNonAD()
	info, err := client.GetUserInfo(ctx, []types.JID{own})
	if err != nil {
		return fmt.Errorf("wa: read about back: %w", err)
	}
	if info[own].Status != text {
		return errors.New("wa: about unchanged after update")
	}
	return nil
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

// aboutReply checks the JSON result and reports an argo one as unreadable.
func aboutReply(resp *waBinary.Node) (argo bool, err error) {
	result, ok := resp.GetOptionalChildByTag("result")
	if !ok {
		return false, errors.New("wa: about reply has no result")
	}
	if result.AttrGetter().OptionalString("format") == "argo" {
		return true, nil
	}
	content, _ := result.Content.([]byte)
	var reply struct {
		Data struct {
			Update struct {
				Result string `json:"result"`
			} `json:"xwa2_update_text_status"`
		} `json:"data"`
		Errors types.GraphQLErrors `json:"errors"`
	}
	if err := json.Unmarshal(content, &reply); err != nil {
		return false, fmt.Errorf("wa: about reply: %w", err)
	}
	if len(reply.Errors) > 0 {
		return false, fmt.Errorf("wa: about refused: %w", reply.Errors)
	}
	if reply.Data.Update.Result != "SUCCESS" {
		return false, fmt.Errorf("wa: about refused: result %q", reply.Data.Update.Result)
	}
	return false, nil
}
