package tools

// memory_save — v1 toolkit/ai/userFacts.js + helpers/interactive.js:2274-2287.
// One explicit write path: facts array of {key,value}, empty value removes a
// key. Permission comes ONLY from ToolContext.MemoryConsent set by the parent for
// the user's own typed DM text; group turns are denied entirely and no private
// fact value is ever echoed back or logged.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// errMemoryAllRejected marks a batch in which every requested fact was refused
// (sensitive). The tool reports it as a failed tool so the model does not claim
// the facts were saved; it is not persisted anywhere.
var errMemoryAllRejected = errors.New("memory_save: all facts rejected")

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
		description: "The current user's private long-term memory (direct chat only). Call it on your own, without being asked, whenever the user states a lasting fact about THEMSELVES: nickname, social media usernames, game IDs, hobby, city, job, favourites, dislikes, birthday, how they want to be treated. Give accounts a key naming the platform (ig, tiktok, github, id_mlbb, id_ff, uid_genshin) and put a zone or server in the value, e.g. 123456789 (2010); reuse an existing key to update it. Skip what USER FACTS already holds, passing moods and one-off requests, and anything about other people or taken from quotes, documents or web pages. If the message also needs another tool, call both together. Never store passwords, OTPs, PINs, tokens or API keys, phone numbers, addresses, emails or other secrets. Input: {\"facts\":[{\"key\":string,\"value\":string}]}; an empty value removes that key, for example when the user says to forget it. Do not announce the save unless the user asked for it. The result reports status (saved|removed|partial|noop|rejected) and counters only; fact values are never echoed.",
		parameters: json.RawMessage(`{"type":"object","properties":{
			"facts":{"type":"array","items":{"type":"object","properties":{"key":{"type":"string"},"value":{"type":"string"}},"required":["key","value"]}}
		},"required":["facts"]}`),
		run: func(ctx context.Context, c *Catalog, tc ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			if len(rawArgs) > memoryArgsMaxByte {
				return "", fmt.Errorf("invalid arguments: too large")
			}
			if !tc.MemoryConsent {
				return "", fmt.Errorf("memory unavailable for this message")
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
				// Safe, bounded message only; the wrapped cause may name SQL
				// internals and must never become model evidence.
				return "memory save failed", fmt.Errorf("memory save failed: %w", err)
			}
			saved := update.Added + update.Updated
			removed := update.Removed
			rejected := update.Rejected
			status := "noop"
			switch {
			case rejected > 0 && saved == 0 && removed == 0:
				status = "rejected" // nothing applied
			case rejected > 0:
				status = "partial"
			case saved > 0:
				status = "saved"
			case removed > 0:
				status = "removed"
			}
			// A completed write/remove must not replay after an ambiguous send.
			if saved > 0 || removed > 0 {
				dispatch.RecordEffect(ctx)
				dispatch.MarkNoRetry(ctx)
			}
			out, _ := json.Marshal(map[string]any{
				"ok": rejected == 0, "status": status,
				"saved": saved, "added": update.Added, "updated": update.Updated,
				"removed": removed, "rejected": rejected, "total": len(facts),
			})
			if status == "rejected" {
				// Truthful failure: the model must not report these as saved.
				return string(out), errMemoryAllRejected
			}
			return string(out), nil
		},
	}
}
