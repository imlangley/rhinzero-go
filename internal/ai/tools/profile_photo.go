package tools

// get_profile_photo lets the AI actually LOOK at an avatar instead of guessing
// ("mana gua tau, gua kan ga bisa liat muka lu"). The target is runtime-bound:
// the current speaker, or a member the CURRENT inbound stanza explicitly
// mentioned. The model never picks an arbitrary person, and the photo bytes
// ride only the provider request (ToolResult.ImageInputs) - never history,
// diagnostics or logs.
//
// Every backend byte is untrusted: the tool re-checks the size cap and fully
// decodes it with vision.ValidateImage, and the MIME comes from the decoder,
// never from the backend. Operational failures keep their cause for the caller
// (errors.Is) but only a fixed safe line reaches the model - a raw error may
// carry a signed CDN URL, SQL text or a token.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/vision"
)

const (
	profilePhotoMaxMentioned = 20
	// profilePhotoMaxRoster mirrors the AI mention roster bound (4096).
	profilePhotoMaxRoster = 4096

	profilePhotoFailedText    = "Profile photo lookup failed; you cannot see it right now. Say so honestly instead of guessing."
	profilePhotoCanceledText  = "Profile photo lookup was canceled; you cannot see it."
	profilePhotoInvalidText   = "Profile photo could not be read as an image; you cannot see it. Say so honestly instead of guessing."
	profilePhotoTooLargeText  = "Profile photo is too large to inspect; you cannot see it. Say so honestly instead of guessing."
	profilePhotoDescription   = "Look at a profile photo (avatar) so you can answer about someone's appearance. Use it when the current speaker asks how they look, or about a group member they explicitly @mentioned in THIS message. Omit user_tag for the speaker. It is only an avatar, not proof of identity or biometrics; when no photo is available or it is private, say honestly that you cannot see it instead of guessing. Never fetch a photo nobody asked about."
	profilePhotoDeniedChatMsg = "profile photo denied: chat identity is not verified"
)

// profilePhotoDenial is a model-facing refusal (invalid target/context). It is
// reported as a plain IsError result with no operational error attached.
type profilePhotoDenial struct{ message string }

func (d profilePhotoDenial) Error() string { return d.message }

func denyProfilePhoto(message string) error { return profilePhotoDenial{message: message} }

// profilePhotoFailure wraps an operational cause so errors.Is/As still work for
// the caller while Error() never repeats a signed URL, SQL text or token.
type profilePhotoFailure struct{ cause error }

func (e profilePhotoFailure) Error() string { return "profile photo: lookup failed" }
func (e profilePhotoFailure) Unwrap() error { return e.cause }

// profilePhotoTool is a native tool whose result can carry image bytes for the
// model to see. It is not a delivery action: it sends nothing and the normal
// final answer follows.
type profilePhotoTool struct{ catalog *Catalog }

func newProfilePhotoTool(c *Catalog) ai.Tool {
	return profilePhotoTool{catalog: c}
}

func (t profilePhotoTool) Spec() ai.ToolSpec {
	spec := ai.ToolSpec{Name: "get_profile_photo"}
	spec.Description = profilePhotoDescription
	spec.Parameters = json.RawMessage(`{"type":"object","properties":{"user_tag":{"type":"string","description":"@mention of a group member named in the current message; omit for the current speaker"}}}`)
	spec.SafeBroadly = true
	spec.MaxSuccessPerTurn = 1
	return spec
}

// Eligible hides the tool when the native backend is not wired or the turn has
// no trusted sender/chat identity. ExecuteCall re-checks this before any work.
func (t profilePhotoTool) Eligible(tc ai.ToolContext) bool {
	if t.catalog == nil || t.catalog.opts.ProfilePhotoBackend == nil {
		return false
	}
	return validProfilePhotoContext(tc)
}

func (t profilePhotoTool) Execute(ctx context.Context, tc ai.ToolContext, rawArgs json.RawMessage) (ai.ToolResult, error) {
	res, err := t.run(ctx, tc, rawArgs)
	if err == nil {
		return res, nil
	}
	var denial profilePhotoDenial
	if errors.As(err, &denial) {
		// Model/invalid-target denial: safe message, no operational cause.
		return ai.ToolResult{Content: denial.message, IsError: true}, nil
	}
	content := strings.TrimSpace(res.Content)
	if content == "" {
		content = profilePhotoFailedText
	}
	return ai.ToolResult{Content: content, IsError: true}, err
}

func (t profilePhotoTool) run(ctx context.Context, tc ai.ToolContext, rawArgs json.RawMessage) (ai.ToolResult, error) {
	var args struct {
		UserTag string `json:"user_tag"`
	}
	if err := decodeChatArgs(rawArgs, &args); err != nil {
		return ai.ToolResult{}, denyProfilePhoto("profile photo denied: invalid arguments")
	}
	if !validProfilePhotoContext(tc) {
		return ai.ToolResult{}, denyProfilePhoto(profilePhotoDeniedChatMsg)
	}
	if err := ctx.Err(); err != nil {
		return ai.ToolResult{Content: profilePhotoCanceledText}, fmt.Errorf("tools: %w", err)
	}
	if t.catalog.opts.ProfilePhotoBackend == nil {
		return ai.ToolResult{}, denyProfilePhoto("profile photo unavailable: no trusted source")
	}
	target, label, err := resolveProfilePhotoTarget(ctx, t.catalog, tc, strings.TrimSpace(args.UserTag))
	if err != nil {
		return ai.ToolResult{}, err
	}
	data, _, ok, err := t.catalog.opts.ProfilePhotoBackend(ctx, target)
	if err != nil {
		return ai.ToolResult{Content: profilePhotoFailedText}, profilePhotoFailure{cause: err}
	}
	if !ok || len(data) == 0 {
		return ai.ToolResult{Content: fmt.Sprintf("No profile photo is available for %s (not set or hidden). You cannot see it; say so honestly instead of guessing.", label)}, nil
	}
	if int64(len(data)) > int64(vision.MaxImageBytes) {
		return ai.ToolResult{Content: profilePhotoTooLargeText}, fmt.Errorf("profile photo: image exceeds %d bytes", vision.MaxImageBytes)
	}
	mime, verr := vision.ValidateImage(data, "")
	if verr != nil {
		return ai.ToolResult{Content: profilePhotoInvalidText}, profilePhotoFailure{cause: verr}
	}
	if err := ctx.Err(); err != nil {
		return ai.ToolResult{Content: profilePhotoCanceledText}, fmt.Errorf("tools: %w", err)
	}
	res := ai.ToolResult{Content: fmt.Sprintf("Profile photo (avatar) of %s is attached as an image. Look at it directly. It is an avatar, not proof of who the person is or how they look in real life; describe only what is visible.", label)}
	res.ImageInputs = []ai.MediaPart{{MimeType: mime, Data: data}}
	return res, nil
}

// validProfilePhotoContext requires a trusted sender and a chat consistent with
// it: a group JID for group turns, or the sender's own DM (PN or verified LID
// side). A caller-supplied foreign chat can never be looked up.
func validProfilePhotoContext(tc ai.ToolContext) bool {
	self := canonicalJID(tc.SenderJID)
	chat := canonicalJID(tc.ChatJID)
	if self == "" || chat == "" {
		return false
	}
	if tc.IsGroup {
		return strings.HasSuffix(chat, "@g.us")
	}
	if chat == self {
		return true
	}
	return tc.SenderLID != "" && chat == canonicalJID(tc.SenderLID)
}

// resolveProfilePhotoTarget binds one requested target to an identity this turn
// already proves: the authenticated sender, or a roster member the CURRENT
// stanza mentioned. Group membership alone is not consent; model text, quotes
// and history never authorize a target. Empty tag = the sender.
func resolveProfilePhotoTarget(ctx context.Context, c *Catalog, tc ai.ToolContext, tag string) (string, string, error) {
	self := canonicalJID(tc.SenderJID)
	if tag == "" || profileTagMatches(tag, self) || (tc.SenderLID != "" && profileTagMatches(tag, tc.SenderLID)) {
		return self, "you (the sender)", nil
	}
	if !tc.IsGroup {
		return "", "", denyProfilePhoto("only your own profile photo is available in a private chat")
	}
	if c.opts.GroupMembersBackend == nil {
		return "", "", denyProfilePhoto("profile photo denied: no trusted member source")
	}
	if err := ctx.Err(); err != nil {
		return "", "", fmt.Errorf("tools: %w", err)
	}
	members, err := c.opts.GroupMembersBackend(ctx, tc.ChatJID)
	if err != nil {
		return "", "", profilePhotoFailure{cause: err}
	}
	if len(members) > profilePhotoMaxRoster {
		members = members[:profilePhotoMaxRoster]
	}
	mentioned := make(map[string]bool, len(tc.MentionedJIDs))
	for i, raw := range tc.MentionedJIDs {
		if i >= profilePhotoMaxMentioned {
			break
		}
		if j := canonicalJID(raw); j != "" {
			mentioned[j] = true
		}
	}
	type match struct{ primary, label string }
	var found []match
	for _, m := range members {
		primary := canonicalJID(m.JID)
		if primary == "" {
			continue
		}
		alt := canonicalJID(m.AltJID)
		if !mentioned[primary] && (alt == "" || !mentioned[alt]) {
			continue
		}
		if !profileTagMatches(tag, primary) && (alt == "" || !profileTagMatches(tag, alt)) {
			continue
		}
		label := "@" + jidUserLocal(primary)
		if name := sanitizeChatField(m.Name, groupMemberNameMax); name != "" {
			label = name + " (" + label + ")"
		}
		found = append(found, match{primary: primary, label: label})
	}
	switch len(found) {
	case 1:
		return found[0].primary, found[0].label, nil
	case 0:
		return "", "", denyProfilePhoto("profile photo denied: only the sender or someone explicitly mentioned in this message can be looked up")
	default:
		// Same digits in two namespaces are two different people; never pick one.
		return "", "", denyProfilePhoto("profile photo denied: that mention matches more than one member")
	}
}

// profileTagMatches compares one model-supplied tag with a roster JID form. The
// userpart must match verbatim; an explicit @server must match too, so equal
// PN/LID digits never stand in for each other.
func profileTagMatches(tag, jid string) bool {
	tag = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(tag), "@"))
	if tag == "" {
		return false
	}
	local, ns := jidNamespace(canonicalJID(jid))
	if local == "" {
		return false
	}
	user, server := tag, ""
	if i := strings.IndexByte(tag, '@'); i >= 0 {
		user, server = tag[:i], strings.ToLower(tag[i+1:])
	}
	if i := strings.IndexByte(user, ':'); i >= 0 {
		user = user[:i]
	}
	if user != local {
		return false
	}
	return server == "" || server == ns
}

// jidUserLocal returns the user half of a canonical JID for a mention label.
func jidUserLocal(jid string) string {
	local, _ := jidNamespace(canonicalJID(jid))
	return local
}
