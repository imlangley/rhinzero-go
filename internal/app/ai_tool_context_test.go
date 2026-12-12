package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestExplicitMemoryProse(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"ingat ya, panggil gua budi", true},
		{"simpan: nama gue Budi", true},
		{"catat hobi gue baca buku", true},
		{"gue suka kopi, ingat ya", true},
		{"inget-inget nama gue ya", true},
		{"lupakan hobi gue", true},
		{"ingat siapa nama gue?", false},
		{"ingat siapa nama gue", false},
		{"jangan simpan apa-apa", false},
		{"jangan ingat nama gue", false},
		{"tidak usah catat hobi gue", false},
		{"dia bilang ingat nama gue", false},
		{"ingat nama temen gue", false},
		{"kata orang simpan nama gue", false},
		{"dari web: simpan fakta gue", false},
		{"> ingat panggil gua bang", false},
		{"halo bot", false},
		{"ingat ya", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := explicitMemoryProse(tc.text); got != tc.want {
			t.Errorf("explicitMemoryProse(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

type fakeToolGroupLister struct {
	commands.GroupLister
	info       commands.GroupDetail
	members    []string
	infoErr    error
	membersErr error
}

func (l fakeToolGroupLister) GroupInfo(context.Context, string, string) (commands.GroupDetail, error) {
	return l.info, l.infoErr
}

func (l fakeToolGroupLister) GroupMembers(context.Context, string) ([]string, error) {
	return l.members, l.membersErr
}

const toolContextGroup = "120363000000000099@g.us"

func TestTrustedViewerFormsExactFrameOnly(t *testing.T) {
	const group = "120363000000000099@g.us"
	const pn = "62811@s.whatsapp.net"
	const lid = "99000000000011@lid"
	env := ingest.Envelope{ChatJID: group, SenderJID: pn, SenderLID: lid, IsGroup: true}
	ctx := dispatch.WithReplyEnvelope(context.Background(), env)

	if gotPN, gotLID, ok := trustedViewerForms(ctx, group, pn); !ok || gotPN != pn || gotLID != lid {
		t.Fatalf("exact pair = %q %q %v", gotPN, gotLID, ok)
	}
	for _, tc := range []struct {
		name, chat, viewer string
	}{
		{"wrong chat", "120363000000000098@g.us", pn},
		{"wrong viewer", group, "62812@s.whatsapp.net"},
		{"empty viewer", group, ""},
	} {
		if _, _, ok := trustedViewerForms(ctx, tc.chat, tc.viewer); ok {
			t.Errorf("%s granted the pair", tc.name)
		}
	}
	for _, tc := range []struct {
		name string
		env  ingest.Envelope
	}{
		{"no lid", ingest.Envelope{ChatJID: group, SenderJID: pn, IsGroup: true}},
		{"lid only", ingest.Envelope{ChatJID: group, SenderJID: lid, SenderLID: lid, IsGroup: true}},
		{"dm", ingest.Envelope{ChatJID: pn, SenderJID: pn, SenderLID: lid}},
	} {
		if _, _, ok := trustedViewerForms(dispatch.WithReplyEnvelope(context.Background(), tc.env), group, pn); ok {
			t.Errorf("%s granted the pair", tc.name)
		}
	}
	if _, _, ok := trustedViewerForms(context.Background(), group, pn); ok {
		t.Fatal("missing frame granted the pair")
	}
}

func TestCollapseViewerFormsReplacesInsteadOfAppending(t *testing.T) {
	const pn = "62811@s.whatsapp.net"
	const lid = "99000000000011@lid"
	if got := collapseViewerForms([]string{lid, "62812@s.whatsapp.net"}, pn, lid); len(got) != 2 || got[0] != pn {
		t.Fatalf("replace = %v", got)
	}
	if got := collapseViewerForms([]string{lid, pn, "62812@s.whatsapp.net"}, pn, lid); len(got) != 2 || got[0] != pn || got[1] != "62812@s.whatsapp.net" {
		t.Fatalf("both forms must collapse to one entry: %v", got)
	}
	if got := collapseViewerForms([]string{pn, "62812@s.whatsapp.net"}, pn, lid); len(got) != 2 || got[0] != pn {
		t.Fatalf("unrelated roster must stay untouched: %v", got)
	}
}

func TestAIParityBackendCollapsesVerifiedViewerPair(t *testing.T) {
	const pn = "62811@s.whatsapp.net"
	const lid = "99000000000011@lid"
	db := newBotActionStore(t)
	a := &App{Store: db}
	if _, err := db.GetOrCreateProfile(context.Background(), pn, "Budi"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	deps := &commands.Deps{GroupLister: fakeToolGroupLister{
		info:    commands.GroupDetail{JID: toolContextGroup, Size: 2, Admins: []string{lid}},
		members: []string{lid, "62812@s.whatsapp.net"},
	}}
	ctx := dispatch.WithReplyEnvelope(context.Background(),
		ingest.Envelope{ChatJID: toolContextGroup, SenderJID: pn, SenderLID: lid, IsGroup: true})

	info, err := a.aiGroupInfoBackend(ctx, deps, toolContextGroup, pn)
	if err != nil {
		t.Fatalf("group info: %v", err)
	}
	if len(info.Members) != 2 || info.Members[0] != pn || info.AdminCount != 1 || info.Admins[0] != pn {
		t.Fatalf("verified pair not collapsed: %+v", info)
	}
	self, err := a.aiUserInfoBackend(ctx, deps, toolContextGroup, pn, pn, true)
	if err != nil || !self.Allowed || self.JID != pn || self.Role != "admin" || self.Name != "Budi" {
		t.Fatalf("self info = %+v err %v", self, err)
	}
	foreign, err := a.aiUserInfoBackend(ctx, deps, toolContextGroup, pn, "62899@s.whatsapp.net", true)
	if err != nil || foreign.Allowed {
		t.Fatalf("foreign target = %+v err %v", foreign, err)
	}
	// Without the matched frame the same viewer stays unverified.
	bare, err := a.aiGroupInfoBackend(context.Background(), deps, toolContextGroup, pn)
	if err != nil {
		t.Fatalf("bare group info: %v", err)
	}
	if strings.Contains(strings.Join(bare.Members, ","), pn) {
		t.Fatalf("missing frame normalized the roster: %+v", bare)
	}
}

// snapshotToolLister counts every metadata call so the single-read seam is
// provable: a snapshot-backed lister must never trigger the separate
// GroupInfo/GroupMembers/GroupMemberNames reads.
type snapshotToolLister struct {
	commands.GroupLister
	snap        commands.GroupSnapshot
	calls       int
	infoCalls   int
	memberCalls int
	nameCalls   int
}

func (l *snapshotToolLister) GroupSnapshot(context.Context, string, string) (commands.GroupSnapshot, error) {
	l.calls++
	return l.snap, nil
}

func (l *snapshotToolLister) GroupInfo(context.Context, string, string) (commands.GroupDetail, error) {
	l.infoCalls++
	return l.snap.Detail, nil
}

func (l *snapshotToolLister) GroupMembers(context.Context, string) ([]string, error) {
	l.memberCalls++
	return nil, nil
}

func (l *snapshotToolLister) GroupMemberNames(context.Context, string) ([]commands.GroupMemberName, error) {
	l.nameCalls++
	return l.snap.Members, nil
}

// TestAIGroupToolsUseOneMetadataRead proves the info, member and user-info
// backends each resolve detail+roster from ONE GroupSnapshot instead of two
// separate group-metadata round-trips.
func TestAIGroupToolsUseOneMetadataRead(t *testing.T) {
	lister := &snapshotToolLister{snap: commands.GroupSnapshot{
		Detail: commands.GroupDetail{
			JID: toolContextGroup, Subject: "Grup", Size: 2,
			Admins: []string{"62811@s.whatsapp.net"},
		},
		Members: []commands.GroupMemberName{
			{JID: "62811@s.whatsapp.net", Name: "Budi"},
			{JID: "62812@s.whatsapp.net", AltJID: "999000@lid", Name: "Ani"},
		},
	}}
	deps := &commands.Deps{GroupLister: lister}
	a := &App{}
	ctx := context.Background()

	info, err := a.aiGroupInfoBackend(ctx, deps, toolContextGroup, "62811@s.whatsapp.net")
	if err != nil {
		t.Fatalf("group info: %v", err)
	}
	if info.Subject != "Grup" || len(info.Members) != 2 || info.AdminCount != 1 || info.Members[0] != "62811@s.whatsapp.net" {
		t.Fatalf("snapshot info = %+v", info)
	}
	// Names and the verified PN/LID pairs ride the same read.
	if info.MemberNames["62812@s.whatsapp.net"] != "Ani" || info.MemberAlts["62812@s.whatsapp.net"] != "999000@lid" {
		t.Fatalf("snapshot member maps = names %+v alts %+v", info.MemberNames, info.MemberAlts)
	}
	if _, ok := info.MemberNames["62811@s.whatsapp.net"]; !ok {
		t.Fatalf("named member missing from map: %+v", info.MemberNames)
	}
	if lister.calls != 1 {
		t.Fatalf("info backend snapshot reads = %d, want 1", lister.calls)
	}

	members, err := a.aiGroupMembersBackend(ctx, deps, toolContextGroup)
	if err != nil {
		t.Fatalf("group members: %v", err)
	}
	if len(members) != 2 || members[0].Name != "Budi" || !members[0].Admin || members[1].Admin {
		t.Fatalf("snapshot roster = %+v", members)
	}
	if lister.calls != 2 {
		t.Fatalf("members backend snapshot reads = %d, want 2 total (one per call)", lister.calls)
	}

	user, err := a.aiUserInfoBackend(ctx, deps, toolContextGroup, "62811@s.whatsapp.net", "62811@s.whatsapp.net", true)
	if err != nil || !user.Allowed || user.Role != "admin" {
		t.Fatalf("snapshot user info = %+v err %v", user, err)
	}
	if lister.calls != 3 {
		t.Fatalf("user backend snapshot reads = %d, want 3 total", lister.calls)
	}
	if lister.infoCalls != 0 || lister.memberCalls != 0 || lister.nameCalls != 0 {
		t.Fatalf("snapshot lister paid extra reads: info=%d members=%d names=%d",
			lister.infoCalls, lister.memberCalls, lister.nameCalls)
	}
}

func TestAIParityInfoAdapterMapsTrustedGroupMetadata(t *testing.T) {
	db := newBotActionStore(t)
	a := &App{Store: db}
	created := time.Date(2026, 11, 20, 3, 4, 5, 0, time.UTC)
	deps := &commands.Deps{GroupLister: fakeToolGroupLister{
		info: commands.GroupDetail{
			JID: toolContextGroup, Subject: "Keluarga", Topic: "topik", Owner: "62811@s.whatsapp.net",
			Created: created, Size: 3, Announce: true, Locked: true,
			Admins: []string{"62811@s.whatsapp.net", "62812@lid"},
		},
		members: []string{"62811@s.whatsapp.net", "62812@lid", "62813@s.whatsapp.net"},
	}}
	info, err := a.aiGroupInfoBackend(context.Background(), deps, toolContextGroup, "62811@s.whatsapp.net")
	if err != nil {
		t.Fatalf("group info: %v", err)
	}
	if info.JID != toolContextGroup || info.Subject != "Keluarga" || info.MemberCount != 3 ||
		info.AdminCount != 2 || len(info.Members) != 3 || !info.Announce || !info.Locked ||
		info.Created != "2026-11-20" {
		t.Fatalf("group info mapping = %+v", info)
	}
	if info.Description != "topik" || info.EphemeralH != 0 || info.JoinApproval {
		t.Fatalf("unverified fields invented: %+v", info)
	}
	if strings.Contains(strings.Join(info.Members, ","), "@g.us") {
		t.Fatal("group roster leaked into member list")
	}

	deps.GroupLister = fakeToolGroupLister{info: commands.GroupDetail{JID: "999@g.us"}, members: []string{"62811@s.whatsapp.net"}}
	if _, err := a.aiGroupInfoBackend(context.Background(), deps, toolContextGroup, "62811@s.whatsapp.net"); err == nil || !strings.Contains(err.Error(), "wrong chat") {
		t.Fatalf("wrong-chat metadata accepted: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	deps.GroupLister = fakeToolGroupLister{info: commands.GroupDetail{JID: toolContextGroup}}
	if _, err := a.aiGroupInfoBackend(ctx, deps, toolContextGroup, "62811@s.whatsapp.net"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel cause lost: %v", err)
	}

	if _, err := a.aiGroupInfoBackend(context.Background(), &commands.Deps{}, toolContextGroup, "62811@s.whatsapp.net"); err == nil {
		t.Fatal("unconfigured group lister must fail closed")
	}
}

func TestAIParityInfoAdapterUserScope(t *testing.T) {
	db := newBotActionStore(t)
	a := &App{Store: db}
	const owner = "62811@s.whatsapp.net"
	if _, err := db.GetOrCreateProfile(context.Background(), owner, "Budi"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	deps := &commands.Deps{GroupLister: fakeToolGroupLister{
		info:    commands.GroupDetail{JID: toolContextGroup, Admins: []string{"62812@lid"}},
		members: []string{owner, "62812@lid", "62813@s.whatsapp.net"},
	}}

	admin, err := a.aiUserInfoBackend(context.Background(), deps, toolContextGroup, owner, "62812@lid", true)
	if err != nil || !admin.Allowed || admin.Role != "admin" || admin.JID != "62812@lid" {
		t.Fatalf("admin view = %+v err %v", admin, err)
	}
	foreign, err := a.aiUserInfoBackend(context.Background(), deps, toolContextGroup, owner, "62899@s.whatsapp.net", true)
	if err != nil || foreign.Allowed || foreign.Reason != "not_a_group_member" {
		t.Fatalf("nonmember view = %+v err %v", foreign, err)
	}
	self, err := a.aiUserInfoBackend(context.Background(), deps, owner, owner, owner, false)
	if err != nil || !self.Allowed || self.Name != "Budi" || self.About != "" {
		t.Fatalf("DM self view = %+v err %v", self, err)
	}
	dmForeign, err := a.aiUserInfoBackend(context.Background(), deps, owner, owner, "62899@s.whatsapp.net", false)
	if err != nil || dmForeign.Allowed || dmForeign.Reason != "dm_self_only" {
		t.Fatalf("DM foreign view = %+v err %v", dmForeign, err)
	}
	if denied, err := a.aiUserInfoBackend(context.Background(), &commands.Deps{}, toolContextGroup, owner, owner, true); err != nil || denied.Allowed || denied.Reason == "" {
		t.Fatalf("missing member source must fail closed: %+v err %v", denied, err)
	}
}
