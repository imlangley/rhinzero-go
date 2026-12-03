package app

// ai_tool_context.go bridges trusted app seams into AI tool callbacks and
// derives memory consent only from the current user's own direct prose.
// Nothing here derives identity from digit overlap between PN and LID: the one
// equivalence used is the PN/LID pair the current stanza itself carries for
// the current chat, and only for the sender that stanza authenticated.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
)

var (
	memorySaveVerbRE = regexp.MustCompile(`(?i)\b(ingat|inget|simpan|catat|save|remember|lupain|lupakan|forget)\b`)
	memorySelfRE     = regexp.MustCompile(`(?i)\b(aku|gue|gua|saya|diriku|panggil|panggilan|nama|hobi|preferensi|favorit|suka|tinggal|kerja|makanan|minuman|umur|ultah|ulang tahun)\b`)
	memoryOtherRE    = regexp.MustCompile(`(?i)\b(dia|mereka|orang|teman|temen|sahabat|keluarga|istri|suami|anak|kamu|kalian)\b`)
	memoryNegateRE   = regexp.MustCompile(`(?i)\b(jangan|jngn|jgn|don'?t|tidak|nggak|enggak|gak|ga|usah|batal|cancel)\b`)
	memoryAskRE      = regexp.MustCompile(`(?i)\b(siapa|apa|apakah|kapan|dimana|di mana|gimana|bagaimana|berapa|kenapa|mengapa|which|what|who|when|where|how)\b`)
	// Third-party provenance means the quoted words are not the user's own
	// explicit memory request.
	memoryUntrustedRE = regexp.MustCompile(`(?i)(^\s*>|\b(kutipan|dikutip|quote|quoted|kata orang|katanya|menurut|dari\s+(web|dokumen|pdf|link|situs|internet)|copy|paste)\b)`)
)

// explicitMemoryProse reports only an affirmative, self-scoped memory request
// in the CURRENT user's own direct message. source must be env.RawText for
// plain prose or env.RawArgs for a command, never req.Text, a quoted/media/
// document transcript, model output or any combined context.
func explicitMemoryProse(source string) bool {
	s := strings.TrimSpace(source)
	if s == "" || len(s) > 4096 || strings.ContainsAny(s, "?？") {
		return false
	}
	if memoryAskRE.MatchString(s) || memoryNegateRE.MatchString(s) || memoryUntrustedRE.MatchString(s) {
		return false
	}
	if !memorySaveVerbRE.MatchString(s) {
		return false
	}
	if memoryOtherRE.MatchString(s) {
		return false
	}
	return memorySelfRE.MatchString(s) || strings.Contains(strings.ToLower(s), " ini")
}

func canonicalToolJID(raw string) string {
	return credits.CanonicalUserJID(strings.TrimSpace(raw))
}

// trustedViewerForms returns the current frame's verified PN/LID pair, but only
// for exactly this chat and this viewer. A stale, foreign or partial frame
// grants nothing: the pair exists solely because WhatsApp authenticated this
// sender on this stanza.
func trustedViewerForms(ctx context.Context, chatJID, viewerJID string) (pn, lid string, ok bool) {
	env, found := dispatch.ReplyEnvelope(ctx)
	if !found || !env.IsGroup {
		return "", "", false
	}
	pn = canonicalToolJID(env.SenderJID)
	lid = canonicalToolJID(env.SenderLID)
	if canonicalToolJID(env.ChatJID) != canonicalToolJID(chatJID) ||
		pn != canonicalToolJID(viewerJID) || pn == "" || lid == "" || pn == lid {
		return "", "", false
	}
	if !strings.HasSuffix(pn, "@s.whatsapp.net") || !strings.HasSuffix(lid, "@lid") {
		return "", "", false
	}
	return pn, lid, true
}

// collapseViewerForms rewrites the viewer's own alternate form to the phone
// form inside one roster, once. Group lists are distinct people, so this
// replaces instead of appending (broadcast/count/admin/mutation consumers must
// never see the same person twice). Without the pair present, the list is
// returned untouched.
func collapseViewerForms(list []string, pn, lid string) []string {
	present := false
	for _, raw := range list {
		if canonicalToolJID(raw) == lid {
			present = true
			break
		}
	}
	if !present {
		return list
	}
	out := make([]string, 0, len(list))
	seen := make(map[string]struct{}, len(list))
	for _, raw := range list {
		c := canonicalToolJID(raw)
		if c == "" {
			continue
		}
		if c == lid {
			c = pn
		}
		if _, dup := seen[c]; dup {
			continue
		}
		seen[c] = struct{}{}
		out = append(out, c)
	}
	return out
}

// aiGroupInfoBackend maps verified GroupLister metadata into the tools DTO.
// The ephemeral timer (seconds) and parsed join-approval state come from the
// same GroupInfo read; About status has no trusted provider and stays empty.
func (a *App) aiGroupInfoBackend(ctx context.Context, deps *commands.Deps, chatJID, viewerJID string) (tools.ToolGroupInfo, error) {
	if deps == nil || deps.GroupLister == nil {
		return tools.ToolGroupInfo{}, fmt.Errorf("group info unavailable: no trusted lister")
	}
	info, err := deps.GroupLister.GroupInfo(ctx, chatJID, viewerJID)
	if err != nil {
		return tools.ToolGroupInfo{}, fmt.Errorf("group info unavailable: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return tools.ToolGroupInfo{}, fmt.Errorf("tools: %w", err)
	}
	if info.JID != chatJID {
		return tools.ToolGroupInfo{}, fmt.Errorf("group info mismatch: wrong chat")
	}
	members, err := deps.GroupLister.GroupMembers(ctx, chatJID)
	if err != nil {
		return tools.ToolGroupInfo{}, fmt.Errorf("group info unavailable: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return tools.ToolGroupInfo{}, fmt.Errorf("tools: %w", err)
	}
	// The roster and admin list carry one namespace form per participant. When
	// this stanza proves the viewer's PN/LID pair and the roster holds the LID
	// side, answer with the PN form so viewer checks and role checks resolve
	// without adding a second entry for the same person.
	admins := info.Admins
	if pn, lid, paired := trustedViewerForms(ctx, chatJID, viewerJID); paired {
		members = collapseViewerForms(members, pn, lid)
		admins = collapseViewerForms(admins, pn, lid)
	}
	dto := tools.ToolGroupInfo{
		JID:          chatJID,
		Subject:      info.Subject,
		Topic:        info.Topic,
		Description:  info.Topic,
		Owner:        info.Owner,
		Created:      info.Created.UTC().Format("2006-01-02"),
		MemberCount:  info.Size,
		AdminCount:   len(admins),
		Admins:       append([]string(nil), admins...),
		Members:      members,
		Announce:     info.Announce,
		Locked:       info.Locked,
		EphemeralH:   int(info.EphemeralSeconds / 3600),
		JoinApproval: info.JoinApproval,
		BotFeatures:  make(map[string]bool),
	}
	if dto.MemberCount <= 0 {
		dto.MemberCount = len(members)
	}
	if a.Store == nil {
		return dto, nil
	}
	settings, err := a.Store.GetGroupSettings(ctx, chatJID)
	switch {
	case err == nil:
		dto.BotFeatures["antilink"] = settings.AntilinkMode != ""
		dto.BotFeatures["antitoxic"] = settings.AntitoxicEnabled
		dto.BotFeatures["welcome"] = settings.WelcomeEnabled
	case ctx.Err() != nil:
		return tools.ToolGroupInfo{}, fmt.Errorf("tools: %w", ctx.Err())
	case !errors.Is(err, store.ErrNotFound):
		return tools.ToolGroupInfo{}, fmt.Errorf("group info unavailable: %w", err)
	}
	features, err := a.Store.GetGroupFeatures(ctx, chatJID)
	switch {
	case err == nil:
		globalGroup := false
		if a.ConfigMgr != nil {
			globalGroup = a.ConfigMgr.Snapshot().Cfg.AIInteractive.Group
		}
		dto.BotFeatures["ai_interactive"] = features.AIInteractiveEnabled(globalGroup)
	case ctx.Err() != nil:
		return tools.ToolGroupInfo{}, fmt.Errorf("tools: %w", ctx.Err())
	case !errors.Is(err, store.ErrNotFound):
		return tools.ToolGroupInfo{}, fmt.Errorf("group info unavailable: %w", err)
	}
	return dto, nil
}

// aiGroupMembersBackend maps the trusted roster into the tools DTO for
// get_group_members. Names come from the optional GroupMemberDirectory; a
// lister without it still yields JIDs (no invented names). Admins come from
// GroupInfo. Device suffixes are normalized by canonicalToolJID; the PN/LID
// namespace is preserved, never derived from matching digits.
func (a *App) aiGroupMembersBackend(ctx context.Context, deps *commands.Deps, groupJID string) ([]tools.ToolGroupMember, error) {
	if deps == nil || deps.GroupLister == nil {
		return nil, fmt.Errorf("group members unavailable: no trusted lister")
	}
	info, err := deps.GroupLister.GroupInfo(ctx, groupJID, "")
	if err != nil {
		return nil, fmt.Errorf("group members unavailable: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("tools: %w", err)
	}
	if canonicalToolJID(info.JID) != canonicalToolJID(groupJID) {
		return nil, fmt.Errorf("group members mismatch: wrong chat")
	}
	admins := make(map[string]bool, len(info.Admins))
	for _, raw := range info.Admins {
		if c := canonicalToolJID(raw); c != "" {
			admins[c] = true
		}
	}
	var names []commands.GroupMemberName
	if dir, ok := deps.GroupLister.(commands.GroupMemberDirectory); ok {
		names, err = dir.GroupMemberNames(ctx, groupJID)
	} else {
		var jids []string
		jids, err = deps.GroupLister.GroupMembers(ctx, groupJID)
		for _, j := range jids {
			names = append(names, commands.GroupMemberName{JID: j})
		}
	}
	if err != nil {
		return nil, fmt.Errorf("group members unavailable: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("tools: %w", err)
	}
	out := make([]tools.ToolGroupMember, 0, len(names))
	for _, m := range names {
		jid := canonicalToolJID(m.JID)
		if jid == "" {
			continue
		}
		out = append(out, tools.ToolGroupMember{JID: jid, Name: m.Name, Admin: admins[jid]})
	}
	return out, nil
}

// aiUserInfoBackend returns only chat-local, verified profile fields. Group
// targets must be current members; DM lookups are self-only. About has no
// trusted provider, so it stays empty.
func (a *App) aiUserInfoBackend(ctx context.Context, deps *commands.Deps, chatJID, viewerJID, targetJID string, isGroup bool) (tools.ToolUserInfo, error) {
	target := canonicalToolJID(targetJID)
	viewer := canonicalToolJID(viewerJID)
	if target == "" || viewer == "" {
		return tools.ToolUserInfo{Reason: "invalid_identity"}, nil
	}
	role := "member"
	if isGroup {
		if deps == nil || deps.GroupLister == nil {
			return tools.ToolUserInfo{Reason: "no_trusted_member_source"}, nil
		}
		members, err := deps.GroupLister.GroupMembers(ctx, chatJID)
		if err != nil {
			return tools.ToolUserInfo{}, fmt.Errorf("user info unavailable: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return tools.ToolUserInfo{}, fmt.Errorf("tools: %w", err)
		}
		pn, lid, paired := trustedViewerForms(ctx, chatJID, viewerJID)
		if paired {
			members = collapseViewerForms(members, pn, lid)
		}
		found := false
		for _, member := range members {
			if canonicalToolJID(member) == target {
				found = true
				break
			}
		}
		if !found {
			return tools.ToolUserInfo{Reason: "not_a_group_member"}, nil
		}
		info, err := deps.GroupLister.GroupInfo(ctx, chatJID, viewerJID)
		if err != nil {
			return tools.ToolUserInfo{}, fmt.Errorf("user info unavailable: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return tools.ToolUserInfo{}, fmt.Errorf("tools: %w", err)
		}
		if info.JID != chatJID {
			return tools.ToolUserInfo{Reason: "wrong_group"}, nil
		}
		admins := info.Admins
		if paired {
			admins = collapseViewerForms(admins, pn, lid)
		}
		for _, admin := range admins {
			if canonicalToolJID(admin) == target {
				role = "admin"
				break
			}
		}
	} else if target != viewer || chatJID != viewerJID {
		return tools.ToolUserInfo{Reason: "dm_self_only"}, nil
	}
	name := ""
	if a.Store != nil {
		profile, err := a.Store.GetProfile(ctx, target)
		switch {
		case err == nil:
			name = profile.PushName
		case ctx.Err() != nil:
			return tools.ToolUserInfo{}, fmt.Errorf("tools: %w", ctx.Err())
		case !errors.Is(err, store.ErrNotFound):
			return tools.ToolUserInfo{}, fmt.Errorf("user info unavailable: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return tools.ToolUserInfo{}, fmt.Errorf("tools: %w", err)
	}
	return tools.ToolUserInfo{Allowed: true, JID: target, Name: name, Role: role}, nil
}
