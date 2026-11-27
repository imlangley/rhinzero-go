package app

import (
	"context"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

func TestPublicSettingChangesLiveDispatch(t *testing.T) {
	a, reply := e2eApp(t)
	const owner = "628900000111@s.whatsapp.net"
	const user = "628100000111@s.whatsapp.net"
	if err := a.ConfigMgr.Update(func(c *config.FileConfig) error {
		c.Owner = []string{owner}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, sender, text string
		result           dispatch.Result
	}{
		{"public-off", owner, ".set public off", dispatch.ResultOK},
		{"public-blocked", user, ".about", dispatch.ResultGuardRejected},
		{"public-owner", owner, ".about", dispatch.ResultOK},
		{"public-on", owner, ".set public on", dispatch.ResultOK},
		{"public-allowed", user, ".about", dispatch.ResultOK},
	} {
		if got := a.HandleInboundMessage(context.Background(), dmEvent(tc.id, tc.sender, tc.sender, tc.text)); got != tc.result {
			t.Fatalf("%s result = %v, want %v", tc.id, got, tc.result)
		}
	}
	if len(reply.texts) != 5 || !a.ConfigMgr.Snapshot().Cfg.Public {
		t.Fatal("public toggle did not reach the live dispatcher")
	}
}

func TestBootEngineNamesReadLiveManager(t *testing.T) {
	a, _ := e2eApp(t)
	engine := a.pending.cmdDeps.AI
	if engine.ConfigMgr != a.ConfigMgr {
		t.Fatal("boot engine is missing the live config manager")
	}
	if err := a.ConfigMgr.Update(func(c *config.FileConfig) error {
		c.BotName = "LiveFixtureName"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if engine.PromptWithLiveNames().BotFullName != "LiveFixtureName" {
		t.Fatal("boot engine retained a stale identity after config update")
	}
}
