package app

import (
	"strings"
	"testing"
)

func TestUX3HidetagKnowledgeIsNotPermission(t *testing.T) {
	a, _ := e2eApp(t)
	for _, r := range a.Router.Routes() {
		if !r.Spec.Hidden && len(r.Spec.Usage) == 0 {
			t.Errorf("missing public tutorial: %s", r.Spec.Name)
		}
	}
	route, ok := a.Router.Lookup("hidetag")
	if !ok || route.Spec.Name != "tagall" || !route.Spec.AdminOnly || !route.Spec.GroupOnly {
		t.Fatal("lost real route or permission")
	}
	for _, acc := range []capabilityAccess{{}, {isGroup: true}, {isGroup: true, adminKnown: true}, {isGroup: true, adminKnown: true, isAdmin: true}} {
		g := buildCapabilityGuide(a.Router.Routes(), "!", "bisa hidetag ga?", acc)
		if !strings.Contains(g, "!hidetag <pesan>") || !strings.Contains(g, "tanpa menampilkan daftar nama") || strings.Contains(g, "!setplan") || strings.Contains(g, "!ai_confirm") {
			t.Errorf("missing public tutorial or leaked private route for %+v", acc)
		}
		if strings.Contains(g, "hanya untuk penjelasan") == capabilityAllowed(route.Spec, acc) {
			t.Errorf("wrong guide scope %+v", acc)
		}
	}
}

// In a private chat every public group command stays known to the model, and a
// question in plain words finds the usage without naming the command.
func TestGuideKnowsGroupCommandsInPrivateChat(t *testing.T) {
	a, _ := e2eApp(t)
	g := buildCapabilityGuide(a.Router.Routes(), ".", "gimana cara atur pesan sambutan?", capabilityAccess{})
	for _, r := range a.Router.Routes() {
		if s := r.Spec; !s.Hidden && !s.OwnerOnly && !s.PrivateOnly && !strings.Contains(g, "."+s.Name) {
			t.Errorf("guide never names .%s", s.Name)
		}
	}
	if !strings.Contains(g, ".setwelcome <jenis> [teks]") {
		t.Error("the setwelcome usage is missing from the guide")
	}
	if len(g) > capabilityGuideBudget {
		t.Errorf("guide = %d bytes, over the %d budget", len(g), capabilityGuideBudget)
	}
}

func TestUX3HidetagDirectQuestionPrompt(t *testing.T) {
	a, replies, _, _ := outputRuntimeApp(t)
	p := wirePassive(t, a, "Fitur ini hanya untuk admin grup.", false)
	bridgeDispatch(t, a, dmEvent("ux3-guide-dm", passiveUser, passiveUser, "bagaimana cara pakai hidetag?"))
	if len(p.reqs) != 1 || len(replies.texts) != 1 {
		t.Fatal("expected one how-to turn")
	}
	sys := capabilitySystemPrompt(p.reqs[0])
	for _, want := range []string{".hidetag <pesan>", "hanya untuk penjelasan", "admin grup", "Only tools listed this turn are callable"} {
		if !strings.Contains(sys, want) {
			t.Errorf("missing prompt instruction %q", want)
		}
	}
	if offeredTool(p.reqs[0], "action_hidetag") {
		t.Fatal("DM explanation must not authorize a group action")
	}
}
