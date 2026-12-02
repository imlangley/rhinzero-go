// ai_mentions.go — turns @<userpart> tokens in one AI group reply into native
// WhatsApp mentions without inventing identities. Resolved JIDs come only from
// the verified roster of the chat the reply is going to.
package app

import (
	"context"
	"fmt"
	"regexp"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

const (
	aiMentionMaxTokens  = 20
	aiMentionMaxMembers = 4096
)

// aiMentionTokenPattern matches "@" followed by a phone/LID userpart, plus an
// optional explicit "@server" tail so a typed full JID stays namespace-bound.
var aiMentionTokenPattern = regexp.MustCompile(`@([0-9]{5,20})(?:@([a-z.]+))?`)

// aiMentionToken is one extracted mention. server is empty for a bare userpart.
type aiMentionToken struct {
	user   string
	server string
}

// aiMentionReply resolves mention tokens against the verified roster of THIS
// chat and sends one mention bubble. handled=false (no token, unverifiable
// roster, nil wiring) keeps the caller's plain ReplyText path. A send failure
// is returned so the caller never replays an ambiguous send.
func (a *App) aiMentionReply(ctx context.Context, env ingest.Envelope, text string) (bool, error) {
	if !env.IsGroup || env.ChatJID == "" {
		return false, nil
	}
	tokens := aiMentionTokens(text)
	if len(tokens) == 0 {
		return false, nil
	}
	a.mu.Lock()
	wiring := a.pending
	a.mu.Unlock()
	if wiring == nil || wiring.cmdDeps == nil || wiring.cmdDeps.GroupLister == nil {
		return false, nil
	}
	lister := wiring.cmdDeps.GroupLister
	members, err := lister.GroupMembers(ctx, env.ChatJID)
	if err != nil {
		// Cannot prove membership: a plain reply is honest, a guessed mention
		// is not.
		return false, nil
	}
	mentions := resolveAIMentions(tokens, members)
	if len(mentions) == 0 {
		return false, nil
	}
	if err := lister.SendMentions(ctx, env.ChatJID, env.MessageID, env.SenderJID, text, mentions); err != nil {
		return false, fmt.Errorf("ai mention reply: %w", err)
	}
	return true, nil
}

// aiMentionTokens extracts distinct tokens in scan order, capped so a long
// reply never becomes an unbounded roster scan.
func aiMentionTokens(text string) []aiMentionToken {
	matches := aiMentionTokenPattern.FindAllStringSubmatch(text, aiMentionMaxTokens)
	out := make([]aiMentionToken, 0, len(matches))
	seen := make(map[aiMentionToken]struct{}, len(matches))
	for _, m := range matches {
		tok := aiMentionToken{user: m[1], server: m[2]}
		if _, dup := seen[tok]; dup {
			continue
		}
		seen[tok] = struct{}{}
		out = append(out, tok)
	}
	return out
}

// resolveAIMentions maps tokens to member JIDs by exact userpart match. Only
// entries already in the verified roster are returned; a token never builds a
// JID. A token with an explicit server must match that namespace, so equal
// PN/LID digits never stand in for each other.
func resolveAIMentions(tokens []aiMentionToken, members []string) []string {
	if len(members) > aiMentionMaxMembers {
		members = members[:aiMentionMaxMembers]
	}
	var out []string
	seen := make(map[string]struct{}, len(members))
	for _, member := range members {
		p := credits.SplitJIDParts(member)
		switch p.Server {
		case "s.whatsapp.net", "lid":
		default:
			continue
		}
		matched := false
		for _, tok := range tokens {
			if p.User != tok.user {
				continue
			}
			if tok.server != "" && tok.server != p.Server {
				continue
			}
			matched = true
			break
		}
		if !matched {
			continue
		}
		canonical := p.User + "@" + p.Server
		if _, dup := seen[canonical]; dup {
			continue
		}
		seen[canonical] = struct{}{}
		out = append(out, canonical)
	}
	return out
}
