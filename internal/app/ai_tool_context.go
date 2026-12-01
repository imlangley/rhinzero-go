package app

// ai_tool_context.go bridges trusted app seams into AI tool callbacks and
// derives memory consent only from the current user's own direct prose.
// Nothing here derives identity from digit overlap between PN and LID.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/credits"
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

// aiGroupInfoBackend maps verified GroupLister metadata into the tools DTO.
// Missing capabilities (About status, ephemeral timer, join approval) stay
// empty rather than being invented.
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
	dto := tools.ToolGroupInfo{
		JID:         chatJID,
		Subject:     info.Subject,
		Topic:       info.Topic,
		Owner:       info.Owner,
		Created:     info.Created.UTC().Format("2006-01-02"),
		MemberCount: info.Size,
		AdminCount:  len(info.Admins),
		Admins:      append([]string(nil), info.Admins...),
		Members:     members,
		Announce:    info.Announce,
		Locked:      info.Locked,
		BotFeatures: make(map[string]bool),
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
		for _, admin := range info.Admins {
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
