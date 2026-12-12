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
	"github.com/imlangley/rhinzero-go/internal/credits"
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
}

// aiMentionReply resolves mention tokens against the verified roster of THIS
// chat, rewrites each authorized token to the member's primary handle and sends
// one mention bubble. handled=false (no eligible token, unverifiable roster,
// nil wiring) keeps the caller's plain ReplyText path. A send failure is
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
	var resolve func(aiMentionToken) string
	if dir, ok := lister.(commands.GroupMemberDirectory); ok {
		// The richer roster carries each member's verified PN/LID pair, so a
		// reply may name either form while the tag itself stays the primary
		// (sendable) JID.
		roster, err := dir.GroupMemberNames(ctx, env.ChatJID)
		if err != nil {
			return false, nil
		}
		members := newAIMentionMembers(roster)
		resolve = func(tok aiMentionToken) string { return resolveAIMentionMember(members, tok) }
	} else {
		members, err := lister.GroupMembers(ctx, env.ChatJID)
		if err != nil {
			// Cannot prove membership: a plain reply is honest, a guessed
			// mention is not.
			return false, nil
		}
		if len(members) > aiMentionMaxMembers {
			members = members[:aiMentionMaxMembers]
		}
		resolve = func(tok aiMentionToken) string { return resolveAIMentionJID(members, tok) }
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

// aiMentionOccurrences extracts mention candidates with their byte ranges. It
// is deliberately conservative: a token inside a code span or a quoted (>)
// line, glued to a word/email/URL character, longer than 20 digits, or followed
// by another word character is NOT a mention. That keeps "@628123" from
// matching inside a longer number and stops emails/URLs from notifying anyone.
func aiMentionOccurrences(text string) []aiMentionOccurrence {
	protected := aiMentionProtectedBytes(text)
	var out []aiMentionOccurrence
	for i := 0; i < len(text); i++ {
		if text[i] != '@' || protected[i] {
			continue
		}
		if i > 0 && aiMentionGlue(text[i-1]) {
			continue
		}
		j := i + 1
		for j < len(text) && text[j] >= '0' && text[j] <= '9' {
			j++
		}
		if n := j - i - 1; n < 5 || n > 20 {
			continue
		}
		server := ""
		end := j
		if j < len(text) && text[j] == '@' {
			k := j + 1
			for k < len(text) && ((text[k] >= 'a' && text[k] <= 'z') || text[k] == '.') {
				k++
			}
			if k > j+1 {
				server = text[j+1 : k]
				end = k
			}
		}
		if end < len(text) && aiMentionWordByte(text[end]) {
			continue
		}
		out = append(out, aiMentionOccurrence{
			start: i, end: end,
			token: aiMentionToken{user: text[i+1 : j], server: server},
		})
		i = end - 1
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

// aiMentionGlue reports a byte that binds an '@' to a preceding word, email
// local part or URL path; such an '@' never starts a mention.
func aiMentionGlue(b byte) bool {
	switch {
	case b >= '0' && b <= '9', b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z':
		return true
	}
	switch b {
	case '_', '.', '%', '+', '-', '/':
		return true
	}
	return false
}

// aiMentionWordByte reports a byte that continues a token, so a digit run next
// to it is not a whole userpart (no prefix matching inside a longer token).
func aiMentionWordByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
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
		p := credits.SplitJIDParts(m.JID)
		if p.User == "" || (p.Server != "s.whatsapp.net" && p.Server != "lid") {
			continue
		}
		forms := []string{m.JID}
		if m.AltJID != "" {
			forms = append(forms, m.AltJID)
		}
		members = append(members, aiMentionMember{primary: p.User + "@" + p.Server, forms: forms})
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
		p := credits.SplitJIDParts(member)
		switch p.Server {
		case "s.whatsapp.net", "lid":
		default:
			continue
		}
		if p.User != tok.user {
			continue
		}
		if tok.server != "" && tok.server != p.Server {
			continue
		}
		canonical := p.User + "@" + p.Server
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
	p := credits.SplitJIDParts(jid)
	if p.User == "" || (p.Server != "s.whatsapp.net" && p.Server != "lid") {
		return false
	}
	if p.User != tok.user {
		return false
	}
	return tok.server == "" || tok.server == p.Server
}

// rewriteAIMentionText replaces each eligible token: an authorized one becomes
// the primary member's "@userpart" (matching MentionedJID), an unresolved one
// becomes a neutral label so no raw number is displayed as a fake tag. Mentions
// keep the reply's own order, dedup by primary JID and stop at the ranking cap;
// text outside the token ranges is copied untouched.
func rewriteAIMentionText(text string, occurrences []aiMentionOccurrence, resolve func(aiMentionToken) string) (string, []string) {
	var b strings.Builder
	b.Grow(len(text) + 8)
	last := 0
	var mentions []string
	seen := make(map[string]struct{}, len(occurrences))
	for _, occ := range occurrences {
		b.WriteString(text[last:occ.start])
		primary := resolve(occ.token)
		user := ""
		if primary != "" {
			user = credits.SplitJIDParts(primary).User
		}
		if user == "" {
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
		b.WriteString("@" + user)
		last = occ.end
	}
	b.WriteString(text[last:])
	return b.String(), mentions
}
