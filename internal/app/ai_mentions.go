// ai_mentions.go — turns @<userpart> tokens in one AI group reply into native
// WhatsApp mentions without inventing identities. Resolved JIDs come only from
// the verified roster of the chat the reply is going to, and the SENT TEXT is
// rewritten so every tag body matches its MentionedJID (a phone-form token
// becomes the member's primary handle, never a raw number that cannot tag).
package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

const (
	// aiMentionMaxTokens covers every ranking slot the leaderboard may return
	// (limit 1-25), so a full top-25 answer can tag everyone it names.
	aiMentionMaxTokens  = 25
	aiMentionMaxMembers = 4096
	// aiMentionUnverified replaces an @digits token that cannot be proven a
	// current member, so an unresolved number never masquerades as a tag.
	aiMentionUnverified = "anggota tidak terverifikasi"
)

// aiMentionToken is one extracted mention. server is empty for a bare userpart.
type aiMentionToken struct {
	user   string
	server string
}

// aiMentionOccurrence is one eligible token with the exact byte range it owns in
// the reply body, so the sent text can be rewritten to match MentionedJID.
type aiMentionOccurrence struct {
	start, end int
	token      aiMentionToken
	passive    bool
}

// aiMentionReply resolves mention tokens against the verified roster of THIS
// chat, rewrites each authorized token to the member's primary handle and sends
// one mention bubble. A masked handle ("@6281****89") is never a tag: it becomes
// one neutral label, alone or beside a real mention, with or without a roster.
// handled=false (no eligible token, nil wiring) keeps the caller's plain
// ReplyText path. When the roster cannot be read nothing is tagged, but the
// reply still goes out once with its mention-like tokens neutralized: a raw or
// masked number must not reach the group looking like a tag. A send failure is
// returned so the caller never replays an ambiguous send.
func (a *App) aiMentionReply(ctx context.Context, env ingest.Envelope, text string) (bool, error) {
	if !env.IsGroup || env.ChatJID == "" {
		return false, nil
	}
	occurrences := aiMentionOccurrences(text)
	if len(occurrences) == 0 {
		return false, nil
	}
	a.mu.Lock()
	wiring := a.pending
	a.mu.Unlock()
	if wiring == nil || wiring.cmdDeps == nil || wiring.cmdDeps.GroupLister == nil {
		return false, nil
	}
	lister := wiring.cmdDeps.GroupLister
	resolve, verified := aiMentionResolver(ctx, lister, env.ChatJID)
	if !verified {
		// No roster: nothing may be tagged, so every span resolves to nothing and
		// the rewrite neutralizes it instead of leaving a fake tag behind.
		resolve = func(aiMentionToken) string { return "" }
	}
	outText, mentions := rewriteAIMentionText(text, occurrences, resolve)
	if outText == text && len(mentions) == 0 {
		return false, nil
	}
	if err := lister.SendMentions(ctx, env.ChatJID, env.MessageID, env.SenderJID, outText, mentions); err != nil {
		return false, fmt.Errorf("ai mention reply: %w", err)
	}
	return true, nil
}

// aiMentionResolver binds one token to the verified roster of THIS chat.
// verified=false means no roster could be read, so nothing may be tagged.
func aiMentionResolver(ctx context.Context, lister commands.GroupLister, chatJID string) (func(aiMentionToken) string, bool) {
	if dir, ok := lister.(commands.GroupMemberDirectory); ok {
		// The richer roster carries each member's verified PN/LID pair, so a
		// reply may name either form while the tag itself stays the primary
		// (sendable) JID.
		roster, err := dir.GroupMemberNames(ctx, chatJID)
		if err != nil {
			return nil, false
		}
		members := newAIMentionMembers(roster)
		return func(tok aiMentionToken) string { return resolveAIMentionMember(members, tok) }, true
	}
	members, err := lister.GroupMembers(ctx, chatJID)
	if err != nil {
		// Cannot prove membership: a plain reply is honest, a guessed
		// mention is not.
		return nil, false
	}
	if len(members) > aiMentionMaxMembers {
		members = members[:aiMentionMaxMembers]
	}
	return func(tok aiMentionToken) string { return resolveAIMentionJID(members, tok) }, true
}

// aiMentionOccurrences maps the shared scanner's spans to the AI mention policy:
// a bare "@<5-20 digits>" or an explicit personal JID, never glued to '%' (a
// URL-encoded separator) and never inside a code span or quoted (>) line. A
// masked handle keeps its mask range so the rewrite neutralizes the whole token
// as one label. Code, URLs and emails are already excluded by the shared
// scanner; no identity is guessed here.
func aiMentionOccurrences(text string) []aiMentionOccurrence {
	protected := aiMentionProtectedBytes(text)
	var out []aiMentionOccurrence
	for _, sp := range mention.Spans(text) {
		if !sp.At || protected[sp.Start] {
			continue
		}
		// The AI only tags digit userparts: a name is text, not a handle.
		if strings.Trim(sp.User, "0123456789") != "" {
			continue
		}
		if !sp.Masked && (len(sp.User) < 5 || len(sp.User) > 20) {
			continue
		}
		if sp.Start > 0 && text[sp.Start-1] == '%' {
			continue
		}
		// A device suffix from the model is not evidence of a taggable identity.
		passive := sp.Masked || strings.ContainsRune(text[sp.Start:sp.End], ':')
		out = append(out, aiMentionOccurrence{
			start: sp.Start, end: sp.End, passive: passive,
			token: aiMentionToken{user: sp.User, server: sp.Server},
		})
	}
	return out
}

// aiMentionProtectedBytes marks code spans (backtick-delimited) and quoted
// lines as untouchable: a quoted/other person's text must not start notifying.
func aiMentionProtectedBytes(text string) []bool {
	protected := make([]bool, len(text))
	inCode := false
	for i := 0; i < len(text); i++ {
		if text[i] == '`' {
			inCode = !inCode
			protected[i] = true
			continue
		}
		protected[i] = inCode
	}
	for start := 0; start < len(text); {
		end := strings.IndexByte(text[start:], '\n')
		if end < 0 {
			end = len(text)
		} else {
			end += start
		}
		if strings.HasPrefix(strings.TrimLeft(text[start:end], " \t"), ">") {
			for i := start; i < end; i++ {
				protected[i] = true
			}
		}
		start = end + 1
	}
	return protected
}

// aiMentionMember is one roster member: its primary (sendable) JID plus every
// verified form a reply token may name.
type aiMentionMember struct {
	primary string
	forms   []string
}

func newAIMentionMembers(roster []commands.GroupMemberName) []aiMentionMember {
	if len(roster) > aiMentionMaxMembers {
		roster = roster[:aiMentionMaxMembers]
	}
	members := make([]aiMentionMember, 0, len(roster))
	for _, m := range roster {
		primary := mention.Canonical(m.JID)
		if primary == "" {
			continue
		}
		forms := []string{m.JID}
		if m.AltJID != "" {
			forms = append(forms, m.AltJID)
		}
		members = append(members, aiMentionMember{primary: primary, forms: forms})
	}
	return members
}

// resolveAIMentionMember maps one token to a member's primary JID. A token that
// names two different members (an unpaired PN and LID with the same digits) is
// ambiguous and resolves to nothing, so it never notifies both.
func resolveAIMentionMember(members []aiMentionMember, tok aiMentionToken) string {
	match := ""
	for _, m := range members {
		hit := false
		for _, form := range m.forms {
			if aiMentionTokenMatches(tok, form) {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		if match != "" && match != m.primary {
			return ""
		}
		match = m.primary
	}
	return match
}

// resolveAIMentionJID is the plain-roster fallback resolver: exact userpart and
// namespace match, ambiguity refused. The member's own form is already the
// primary, so no namespace rewrite is invented here.
func resolveAIMentionJID(members []string, tok aiMentionToken) string {
	match := ""
	for _, member := range members {
		if !aiMentionTokenMatches(tok, member) {
			continue
		}
		canonical := mention.Canonical(member)
		if match != "" && match != canonical {
			return ""
		}
		match = canonical
	}
	return match
}

// aiMentionTokenMatches reports whether one token names this exact roster form.
// The userpart must match verbatim; an explicit server must match too.
func aiMentionTokenMatches(tok aiMentionToken, jid string) bool {
	canonical := mention.Canonical(jid)
	if canonical == "" {
		return false
	}
	user, server, _ := strings.Cut(canonical, "@")
	if user != tok.user {
		return false
	}
	return tok.server == "" || tok.server == server
}

// rewriteAIMentionText replaces each eligible token: an authorized one becomes
// the primary member's "@userpart" (matching MentionedJID), an unresolved or
// masked one becomes a neutral label so no raw or masked number is displayed as
// a fake tag. Mentions keep the reply's own order, dedup by primary JID and stop
// at the ranking cap; text outside the token ranges is copied untouched.
func rewriteAIMentionText(text string, occurrences []aiMentionOccurrence, resolve func(aiMentionToken) string) (string, []string) {
	var b strings.Builder
	b.Grow(len(text) + 8)
	last := 0
	var mentions []string
	seen := make(map[string]struct{}, len(occurrences))
	for _, occ := range occurrences {
		b.WriteString(text[last:occ.start])
		var primary string
		if !occ.passive {
			primary = resolve(occ.token)
		}
		token := mention.Token(primary)
		if token == "" {
			b.WriteString(aiMentionUnverified)
			last = occ.end
			continue
		}
		if _, dup := seen[primary]; !dup {
			if len(mentions) >= aiMentionMaxTokens {
				b.WriteString(aiMentionUnverified)
				last = occ.end
				continue
			}
			seen[primary] = struct{}{}
			mentions = append(mentions, primary)
		}
		b.WriteString(token)
		last = occ.end
	}
	b.WriteString(text[last:])
	return b.String(), mentions
}
