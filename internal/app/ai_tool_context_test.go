package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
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
	if info.Description != "" || info.EphemeralH != 0 || info.JoinApproval {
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
