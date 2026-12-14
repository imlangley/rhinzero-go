package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/vision"
)

const photoChat = "1203630@g.us"

// profilePhotoPNG is a genuinely encoded image, so the tool's shared
// vision.ValidateImage path is exercised instead of a magic-byte stub.
func profilePhotoPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatalf("png: %v", err)
	}
	return buf.Bytes()
}

// photoCatalog wires the native tool to a fake native transport and a trusted
// roster. The roster is the only source of PN/LID pairing; mentions come from
// the ToolContext the runtime fills. The backend deliberately claims a WRONG
// MIME so the test proves the decoder's format is authoritative.
func photoCatalog(t *testing.T, data []byte, ok bool) (*Catalog, *string) {
	t.Helper()
	c := NewCatalog(nil, CatalogOptions{})
	var got string
	c.opts.ProfilePhotoBackend = func(_ context.Context, jid string) ([]byte, string, bool, error) {
		got = jid
		return data, "image/jpeg", ok, nil
	}
	c.opts.GroupMembersBackend = func(context.Context, string) ([]ToolGroupMember, error) {
		return []ToolGroupMember{
			{JID: "62812@s.whatsapp.net", AltJID: "777@lid", Name: "Siti"},
			{JID: "62813@s.whatsapp.net", Name: "Budi"},
		}, nil
	}
	return c, &got
}

func TestProfilePhotoToolRegisteredAndSingleShot(t *testing.T) {
	c, _ := photoCatalog(t, profilePhotoPNG(t), true)
	tool, ok := c.Get("get_profile_photo")
	if !ok {
		t.Fatal("get_profile_photo missing from catalog")
	}
	spec := tool.Spec()
	if spec.MaxSuccessPerTurn != 1 || !spec.SafeBroadly {
		t.Fatalf("spec = %+v, want safe single-success tool", spec)
	}
	offered := false
	for _, s := range c.AvailableTools(ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"}) {
		if s.Name == "get_profile_photo" {
			offered = true
		}
	}
	if !offered {
		t.Fatal("tool not offered in a private chat with a wired backend")
	}
}

func TestProfilePhotoHiddenWithoutBackendOrTrustedChat(t *testing.T) {
	const sender = "62811@s.whatsapp.net"
	c := NewCatalog(nil, CatalogOptions{})
	if _, ok := c.Get("get_profile_photo"); !ok {
		t.Fatal("tool must stay registered")
	}
	offered := func(c *Catalog, tc ai.ToolContext) bool {
		for _, s := range c.AvailableTools(tc) {
			if s.Name == "get_profile_photo" {
				return true
			}
		}
		return false
	}
	if offered(c, ai.ToolContext{ChatJID: sender, SenderJID: sender}) {
		t.Fatal("tool offered without a native backend")
	}
	if _, err := c.ExecuteCall(context.Background(), ai.ToolContext{ChatJID: sender, SenderJID: sender},
		NewTurnState(), ai.ToolCall{Name: "get_profile_photo", Arguments: []byte(`{}`)}); !errors.Is(err, ErrToolNotAllowed) {
		t.Fatalf("absent backend err = %v, want ErrToolNotAllowed", err)
	}

	// A wired backend still cannot be offered for a foreign DM chat or a group
	// turn whose chat is not a group JID.
	c2, _ := photoCatalog(t, profilePhotoPNG(t), true)
	if offered(c2, ai.ToolContext{ChatJID: "999@s.whatsapp.net", SenderJID: sender}) {
		t.Fatal("foreign DM chat was offered the tool")
	}
	if offered(c2, ai.ToolContext{ChatJID: sender, SenderJID: sender, IsGroup: true}) {
		t.Fatal("group turn with a non-group chat was offered the tool")
	}
}

func TestProfilePhotoSelfReturnsValidatedImagePart(t *testing.T) {
	pic := profilePhotoPNG(t)
	c, got := photoCatalog(t, pic, true)
	const sender = "62811@s.whatsapp.net"
	res, err := runContextTool(t, c, "get_profile_photo", ai.ToolContext{ChatJID: sender, SenderJID: sender}, `{}`)
	if err != nil || res.IsError {
		t.Fatalf("self photo = %+v err=%v", res, err)
	}
	if *got != sender {
		t.Fatalf("backend target = %q, want the sender", *got)
	}
	if len(res.ImageInputs) != 1 || !bytes.Equal(res.ImageInputs[0].Data, pic) || res.ImageInputs[0].MimeType != "image/png" {
		t.Fatalf("image inputs = %+v, want the exact bytes with the DECODED mime", res.ImageInputs)
	}
	if !strings.Contains(res.Content, "you (the sender)") {
		t.Fatalf("content = %q, want safe provenance text", res.Content)
	}
}

func TestProfilePhotoSelfTagGroupSkipsRoster(t *testing.T) {
	pic := profilePhotoPNG(t)
	c, got := photoCatalog(t, pic, true)
	rosterCalls := 0
	c.opts.GroupMembersBackend = func(context.Context, string) ([]ToolGroupMember, error) {
		rosterCalls++
		return nil, errors.New("roster must not be read for a self tag")
	}
	const sender = "62811@s.whatsapp.net"
	tc := ai.ToolContext{ChatJID: photoChat, SenderJID: sender, IsGroup: true}
	res, err := runContextTool(t, c, "get_profile_photo", tc, `{"user_tag":"@62811"}`)
	if err != nil || res.IsError || *got != sender {
		t.Fatalf("self tag = %+v err=%v target=%q", res, err, *got)
	}
	if rosterCalls != 0 {
		t.Fatalf("roster read %d times for a self tag", rosterCalls)
	}
}

func TestProfilePhotoMissingIsHonestSuccess(t *testing.T) {
	c, got := photoCatalog(t, nil, false)
	const sender = "62811@s.whatsapp.net"
	res, err := runContextTool(t, c, "get_profile_photo", ai.ToolContext{ChatJID: sender, SenderJID: sender}, `{}`)
	if err != nil || res.IsError {
		t.Fatalf("missing photo = %+v err=%v, want ordinary success", res, err)
	}
	if len(res.ImageInputs) != 0 {
		t.Fatalf("missing photo produced images: %+v", res.ImageInputs)
	}
	if !strings.Contains(res.Content, "No profile photo") {
		t.Fatalf("content = %q, want an honest cannot-see line", res.Content)
	}
	if *got != sender {
		t.Fatalf("backend target = %q", *got)
	}
}

func TestProfilePhotoMalformedAndOvercapAreErrorsWithoutImage(t *testing.T) {
	const sender = "62811@s.whatsapp.net"
	cases := []struct {
		name string
		data []byte
	}{
		{"malformed", []byte("not-a-real-image-payload")},
		{"overcap", make([]byte, vision.MaxImageBytes+1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := photoCatalog(t, tc.data, true)
			res, err := runContextTool(t, c, "get_profile_photo",
				ai.ToolContext{ChatJID: sender, SenderJID: sender}, `{}`)
			if err == nil || !res.IsError || len(res.ImageInputs) != 0 {
				t.Fatalf("unusable bytes = %+v err=%v, want an error result with no image", res, err)
			}
			if strings.Contains(res.Content, "not-a-real-image-payload") {
				t.Fatalf("content echoed raw bytes: %q", res.Content)
			}
		})
	}
}

func TestProfilePhotoBackendFailureKeepsCauseWithoutLeakingIt(t *testing.T) {
	secretURL := "https://cdn.example/avatar?token=SECRET123"
	cause := errors.New("signed fetch failed")
	c := NewCatalog(nil, CatalogOptions{})
	c.opts.ProfilePhotoBackend = func(context.Context, string) ([]byte, string, bool, error) {
		return nil, "", false, fmt.Errorf("fetch %s: %w", secretURL, cause)
	}
	const sender = "62811@s.whatsapp.net"
	res, err := runContextTool(t, c, "get_profile_photo", ai.ToolContext{ChatJID: sender, SenderJID: sender}, `{}`)
	if !errors.Is(err, cause) {
		t.Fatalf("err = %v, want the backend cause preserved", err)
	}
	if !res.IsError || len(res.ImageInputs) != 0 {
		t.Fatalf("failure = %+v, want an error result with no image", res)
	}
	for _, leak := range []string{"cdn.example", "SECRET123", "signed fetch failed"} {
		if strings.Contains(res.Content, leak) {
			t.Fatalf("model content leaked %q: %q", leak, res.Content)
		}
	}
	for _, leak := range []string{"cdn.example", "SECRET123"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("operational error leaked %q: %q", leak, err.Error())
		}
	}
}

func TestProfilePhotoMentionedTargetResolvesPrimary(t *testing.T) {
	c, got := photoCatalog(t, profilePhotoPNG(t), true)
	tc := ai.ToolContext{ChatJID: photoChat, SenderJID: "62811@s.whatsapp.net", IsGroup: true, MentionedJIDs: []string{"777@lid"}}
	// The model may name either verified form; the sendable primary is used.
	for _, tag := range []string{"@777", "777@lid", "@62812", "62812@s.whatsapp.net"} {
		res, err := runContextTool(t, c, "get_profile_photo", tc, `{"user_tag":"`+tag+`"}`)
		if err != nil || res.IsError {
			t.Fatalf("tag %q = %+v err=%v", tag, res, err)
		}
		if *got != "62812@s.whatsapp.net" {
			t.Fatalf("tag %q target = %q, want the roster primary", tag, *got)
		}
		if !strings.Contains(res.Content, "Siti") || len(res.ImageInputs) != 1 {
			t.Fatalf("tag %q content=%q images=%d", tag, res.Content, len(res.ImageInputs))
		}
	}
}

// TestProfilePhotoLabelUsesCanonicalToken proves the model-facing label carries
// the canonical handle: a device-suffixed primary is stripped, and a nameless
// member still gets a usable @token instead of an empty label.
func TestProfilePhotoLabelUsesCanonicalToken(t *testing.T) {
	c, got := photoCatalog(t, profilePhotoPNG(t), true)
	c.opts.GroupMembersBackend = func(context.Context, string) ([]ToolGroupMember, error) {
		return []ToolGroupMember{{JID: "62812:4@s.whatsapp.net", AltJID: "777@lid"}}, nil
	}
	tc := ai.ToolContext{ChatJID: photoChat, SenderJID: "62811@s.whatsapp.net", IsGroup: true, MentionedJIDs: []string{"777@lid"}}
	res, err := runContextTool(t, c, "get_profile_photo", tc, `{"user_tag":"@62812"}`)
	if err != nil || res.IsError {
		t.Fatalf("photo = %+v err=%v", res, err)
	}
	if *got != "62812@s.whatsapp.net" {
		t.Fatalf("target = %q, want the canonical primary", *got)
	}
	if !strings.Contains(res.Content, "@62812") || strings.Contains(res.Content, "62812:4") {
		t.Fatalf("label = %q, want the canonical handle", res.Content)
	}
}

// TestProfilePhotoMentionCapCountsRawEntries proves the 20-entry cap applies to
// the raw stanza list BEFORE dedup: padding with duplicates cannot smuggle a
// 21st mentioned person past the cap.
func TestProfilePhotoMentionCapCountsRawEntries(t *testing.T) {
	c, got := photoCatalog(t, profilePhotoPNG(t), true)
	c.opts.GroupMembersBackend = func(context.Context, string) ([]ToolGroupMember, error) {
		return []ToolGroupMember{
			{JID: "62812@s.whatsapp.net", AltJID: "777@lid"},
			{JID: "62813@s.whatsapp.net", AltJID: "888@lid"},
		}, nil
	}
	mentions := make([]string, 0, profilePhotoMaxMentioned+1)
	for i := 0; i < profilePhotoMaxMentioned; i++ {
		mentions = append(mentions, "777@lid")
	}
	mentions = append(mentions, "888@lid")
	tc := ai.ToolContext{ChatJID: photoChat, SenderJID: "62811@s.whatsapp.net", IsGroup: true, MentionedJIDs: mentions}
	res, err := runContextTool(t, c, "get_profile_photo", tc, `{"user_tag":"@62813"}`)
	if err != nil || !res.IsError {
		t.Fatalf("padded cap = %+v err=%v, want a denial", res, err)
	}
	if *got != "" {
		t.Fatalf("backend called for a mention beyond the raw cap: %q", *got)
	}
}

func TestProfilePhotoForeignTargetsDeniedBeforeBackend(t *testing.T) {
	c, got := photoCatalog(t, profilePhotoPNG(t), true)
	cases := []struct {
		name string
		tc   ai.ToolContext
		args string
	}{
		{"unmentioned group member", ai.ToolContext{ChatJID: photoChat, SenderJID: "62811@s.whatsapp.net", IsGroup: true, MentionedJIDs: []string{"777@lid"}}, `{"user_tag":"@62813"}`},
		{"no mention at all", ai.ToolContext{ChatJID: photoChat, SenderJID: "62811@s.whatsapp.net", IsGroup: true}, `{"user_tag":"@62812"}`},
		{"private chat third party", ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"}, `{"user_tag":"@62813"}`},
		{"same digits wrong namespace", ai.ToolContext{ChatJID: photoChat, SenderJID: "62811@s.whatsapp.net", IsGroup: true, MentionedJIDs: []string{"777@lid"}}, `{"user_tag":"777@s.whatsapp.net"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			*got = ""
			res, err := runContextTool(t, c, "get_profile_photo", tc.tc, tc.args)
			if err != nil {
				t.Fatalf("denial must not be an operational error: %v", err)
			}
			if !res.IsError || len(res.ImageInputs) != 0 {
				t.Fatalf("denial = %+v, want an error result with no image", res)
			}
			if *got != "" {
				t.Fatalf("backend called for denied target %q", *got)
			}
		})
	}
}

func TestProfilePhotoCanceledBeforeBackend(t *testing.T) {
	c, got := photoCatalog(t, profilePhotoPNG(t), true)
	const sender = "62811@s.whatsapp.net"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := c.ExecuteCall(ctx, ai.ToolContext{ChatJID: sender, SenderJID: sender}, NewTurnState(),
		ai.ToolCall{Name: "get_profile_photo", Arguments: []byte(`{}`)})
	if !errors.Is(err, context.Canceled) || !res.IsError || len(res.ImageInputs) != 0 {
		t.Fatalf("canceled = %+v err=%v, want an error result with the canceled cause", res, err)
	}
	if *got != "" {
		t.Fatalf("backend called after cancellation: %q", *got)
	}
}

func TestProfilePhotoAmbiguousMentionDenied(t *testing.T) {
	c := NewCatalog(nil, CatalogOptions{})
	called := false
	c.opts.ProfilePhotoBackend = func(context.Context, string) ([]byte, string, bool, error) {
		called = true
		return profilePhotoPNG(t), "image/png", true, nil
	}
	// Two different people whose PN/LID digits collide.
	c.opts.GroupMembersBackend = func(context.Context, string) ([]ToolGroupMember, error) {
		return []ToolGroupMember{
			{JID: "62812@s.whatsapp.net", AltJID: "555@lid"},
			{JID: "555@lid"},
		}, nil
	}
	tc := ai.ToolContext{ChatJID: photoChat, SenderJID: "62811@s.whatsapp.net", IsGroup: true, MentionedJIDs: []string{"555@lid"}}
	res, err := runContextTool(t, c, "get_profile_photo", tc, `{"user_tag":"@555"}`)
	if err != nil || !res.IsError || called {
		t.Fatalf("ambiguous = %+v err=%v backendCalled=%v, want a denial before fetch", res, err, called)
	}
}
