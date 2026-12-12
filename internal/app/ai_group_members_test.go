package app

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/commands"
)

// fakeMemberDirLister implements GroupLister plus the optional
// GroupMemberDirectory seam the AI roster backend probes for.
type fakeMemberDirLister struct {
	commands.GroupLister
	info  commands.GroupDetail
	names []commands.GroupMemberName
	jids  []string
}

func (f fakeMemberDirLister) GroupInfo(context.Context, string, string) (commands.GroupDetail, error) {
	return f.info, nil
}

func (f fakeMemberDirLister) GroupMembers(context.Context, string) ([]string, error) {
	return f.jids, nil
}

func (f fakeMemberDirLister) GroupMemberNames(context.Context, string) ([]commands.GroupMemberName, error) {
	return f.names, nil
}

func TestAIGroupMembersBackendUsesTrustedDirectory(t *testing.T) {
	const group = "120363000000000099@g.us"
	deps := &commands.Deps{GroupLister: fakeMemberDirLister{
		info: commands.GroupDetail{JID: group, Admins: []string{"62811:4@s.whatsapp.net"}},
		names: []commands.GroupMemberName{
			{JID: "62811:4@s.whatsapp.net", Name: "Budi"},
			{JID: "999000:2@lid", AltJID: "62899:1@s.whatsapp.net", Name: "Lid User"},
		},
	}}
	out, err := (&App{}).aiGroupMembersBackend(context.Background(), deps, group)
	if err != nil {
		t.Fatalf("backend: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("roster size = %d: %+v", len(out), out)
	}
	// Device suffix stripped, PN admin flag matched, LID namespace preserved
	// with the verified alternate form passed through.
	if out[0].JID != "62811@s.whatsapp.net" || out[0].Name != "Budi" || !out[0].Admin || out[0].AltJID != "" {
		t.Fatalf("phone/admin entry = %+v", out[0])
	}
	if out[1].JID != "999000@lid" || out[1].Name != "Lid User" || out[1].Admin || out[1].AltJID != "62899@s.whatsapp.net" {
		t.Fatalf("lid entry = %+v", out[1])
	}

	// An admin recorded under the member's other form still marks that member.
	altAdmin := &commands.Deps{GroupLister: fakeMemberDirLister{
		info:  commands.GroupDetail{JID: group, Admins: []string{"62811:4@s.whatsapp.net"}},
		names: []commands.GroupMemberName{{JID: "999000@lid", AltJID: "62811@s.whatsapp.net"}},
	}}
	out, err = (&App{}).aiGroupMembersBackend(context.Background(), altAdmin, group)
	if err != nil || len(out) != 1 || !out[0].Admin {
		t.Fatalf("alt-form admin = %+v, err %v", out, err)
	}
}

func TestAIGroupMembersBackendFallbackAndWrongChat(t *testing.T) {
	const group = "120363000000000099@g.us"

	// A lister without the directory seam still yields JIDs (no invented names).
	deps := &commands.Deps{GroupLister: fakeToolGroupLister{
		info:    commands.GroupDetail{JID: group},
		members: []string{"62812:1@s.whatsapp.net"},
	}}
	out, err := (&App{}).aiGroupMembersBackend(context.Background(), deps, group)
	if err != nil {
		t.Fatalf("fallback: %v", err)
	}
	if len(out) != 1 || out[0].JID != "62812@s.whatsapp.net" || out[0].Name != "" {
		t.Fatalf("fallback roster = %+v", out)
	}

	// Metadata for another chat is refused instead of relabelled.
	wrong := &commands.Deps{GroupLister: fakeMemberDirLister{info: commands.GroupDetail{JID: "999@g.us"}}}
	if _, err := (&App{}).aiGroupMembersBackend(context.Background(), wrong, group); err == nil || !strings.Contains(err.Error(), "wrong chat") {
		t.Fatalf("wrong-chat metadata = %v", err)
	}

	// No trusted lister at all is an honest failure.
	if _, err := (&App{}).aiGroupMembersBackend(context.Background(), &commands.Deps{}, group); err == nil {
		t.Fatal("missing lister must fail")
	}
}
