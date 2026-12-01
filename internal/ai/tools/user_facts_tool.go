package tools

// memory_save — v1 toolkit/ai/userFacts.js + helpers/interactive.js:2274-2287.
// One explicit write path: facts array of {key,value}, empty value removes a
// key. Consent comes ONLY from ToolContext.MemoryConsent set by the parent from
// direct current-user prose; group turns are denied entirely and no private
// fact value is ever echoed back or logged.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/store"
)

const memoryArgsMaxByte = 16 << 10

type memoryFact struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type memoryArgs struct {
	Facts []memoryFact `json:"facts"`
}

func newUserFactsTool(c *Catalog) ai.Tool {
	return webTool{
		catalog:     c,
		name:        "memory_save",
		description: "Save or remove explicit personal facts the CURRENT user just stated in direct chat, e.g. preferred nickname, hobby, city, work, food/drink preference. Input: {\"facts\":[{\"key\":string,\"value\":string}]}. Empty value removes that key. Never store phone numbers, addresses, secrets or third-party/inferred facts; do not call without the user's explicit request to remember.",
		parameters: json.RawMessage(`{"type":"object","properties":{
			"facts":{"type":"array","items":{"type":"object","properties":{"key":{"type":"string"},"value":{"type":"string"}},"required":["key","value"]}}
		},"required":["facts"]}`),
		run: func(ctx context.Context, c *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			if len(rawArgs) > memoryArgsMaxByte {
				return "", fmt.Errorf("invalid arguments: too large")
			}
			if !tc.MemoryConsent {
				return "", fmt.Errorf("memory unavailable: no explicit consent")
			}
			if tc.IsGroup || strings.HasSuffix(tc.ChatJID, "@g.us") {
				return "", fmt.Errorf("memory unavailable: private facts are DM-only")
			}
			if tc.ChatJID == "" || tc.SenderJID == "" || tc.ChatJID != tc.SenderJID {
				return "", fmt.Errorf("memory unavailable: invalid private scope")
			}
			if err := ctx.Err(); err != nil {
				return "", fmt.Errorf("tools: %w", err)
			}
			if c.opts.DB == nil {
				return "", fmt.Errorf("memory unavailable: store not configured")
			}
			var args memoryArgs
			if err := decodeChatArgs(rawArgs, &args); err != nil {
				return "", err
			}
			if len(args.Facts) == 0 || len(args.Facts) > store.MaxIncomingUserFacts {
				return "", fmt.Errorf("invalid arguments: facts out of range")
			}
			facts := make([]store.UserFact, 0, len(args.Facts))
			for _, f := range args.Facts {
				facts = append(facts, store.UserFact{Key: f.Key, Value: f.Value})
			}
			update, err := c.opts.DB.UpsertUserFacts(ctx, tc.ChatJID, tc.SenderJID, facts)
			if err != nil {
				return "", fmt.Errorf("memory save failed: %w", err)
			}
			out, _ := json.Marshal(map[string]any{
				"ok": true, "saved": update.Added + update.Updated, "added": update.Added,
				"updated": update.Updated, "removed": update.Removed, "rejected": update.Rejected,
				"total": len(facts),
			})
			return string(out), nil
		},
	}
}
