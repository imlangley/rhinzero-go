package pel

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// liveNameEngine builds an engine whose Prompt carries stale names captured at
// wiring, backed by a real config manager so a reload is observable per turn.
func liveNameEngine(t *testing.T, db *store.DB) (*Engine, *config.Manager) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	seed := &config.FileConfig{BotName: "StaleBot", BotNickname: "stalnick", OwnerName: "StaleOwner"}
	if err := config.SaveFileAtomic(path, seed); err != nil {
		t.Fatalf("save config: %v", err)
	}
	loaded, _, err := config.LoadFileWithRecovery(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	mgr := config.NewManager(path, loaded)

	engine := testEngine(t, &captureProvider{text: "ok"}, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
	engine.ConfigMgr = mgr
	engine.Prompt = composer.ComposeInput{
		Cache:       testCache(t),
		BotFullName: "StaleBot", BotNickname: "stalnick", OwnerName: "StaleOwner",
	}
	return engine, mgr
}

// TestEngineLiveNameReloadPerTurn: a config reload (the `.set logic` write)
// changes the names on the NEXT turn without a restart, and the shared base
// prompt is never mutated. v1 promptBuilder.js:353-355 reads config per turn.
func TestEngineLiveNameReloadPerTurn(t *testing.T) {
	db := testDB(t)
	engine, mgr := liveNameEngine(t, db)
	p := &captureProvider{text: "ok"}
	engine.Provider = p

	run := func(text string) string {
		if _, err := engine.RunTurn(context.Background(), TurnRequest{
			ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", Text: text,
			ToolContext: ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"},
		}); err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		return p.req.Messages[0].Text
	}

	if sys := run("jelasin black hole singkat"); strings.Contains(sys, "Rhinzu") {
		t.Fatalf("pre-reload prompt unexpectedly carried the new name:\n%s", sys)
	}
	if err := mgr.Update(func(fc *config.FileConfig) error {
		fc.BotName = "Rhinzu"
		fc.BotNickname = "zu"
		fc.OwnerName = "Langley"
		return nil
	}); err != nil {
		t.Fatalf("reload config: %v", err)
	}
	sys := run("jelasin black hole singkat")
	for _, want := range []string{"Rhinzu", "zu", "Langley"} {
		if !strings.Contains(sys, want) {
			t.Errorf("post-reload prompt missing live name %q:\n%s", want, sys)
		}
	}
	// The shared base prompt must be untouched: no per-turn bleed.
	if engine.Prompt.BotFullName != "StaleBot" || engine.Prompt.BotNickname != "stalnick" || engine.Prompt.OwnerName != "StaleOwner" {
		t.Errorf("shared base prompt mutated: %+v", engine.Prompt)
	}
}

// TestEngineBotFullNameFallbackOrder pins v1's precedence: botname wins over
// botfullname, and an empty botname falls back to botfullname.
func TestEngineBotFullNameFallbackOrder(t *testing.T) {
	db := testDB(t)
	engine, mgr := liveNameEngine(t, db)
	engine.Prompt = composer.ComposeInput{Cache: testCache(t)}

	if err := mgr.Update(func(fc *config.FileConfig) error {
		fc.BotName = "PrimaryName"
		fc.BotFullName = "FallbackName"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := engine.PromptWithLiveNames().BotFullName; got != "PrimaryName" {
		t.Errorf("botname precedence: got %q, want PrimaryName", got)
	}
	if err := mgr.Update(func(fc *config.FileConfig) error {
		fc.BotName = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := engine.PromptWithLiveNames().BotFullName; got != "FallbackName" {
		t.Errorf("botfullname fallback: got %q, want FallbackName", got)
	}
}

// TestEngineNilConfigMgrKeepsBase proves the nil manager is a safe no-op: the
// captured base names stand (no panic, no wipe).
func TestEngineNilConfigMgrKeepsBase(t *testing.T) {
	engine := &Engine{Prompt: composer.ComposeInput{BotFullName: "Base", BotNickname: "b", OwnerName: "O"}}
	got := engine.PromptWithLiveNames()
	if got.BotFullName != "Base" || got.BotNickname != "b" || got.OwnerName != "O" {
		t.Fatalf("nil manager altered base names: %+v", got)
	}
}

func TestEngineClearedNamesUseDefaultsOnEveryPath(t *testing.T) {
	engine, mgr := liveNameEngine(t, testDB(t))
	engine.Prompt.Cache = nil
	if err := mgr.Update(func(fc *config.FileConfig) error {
		fc.BotName, fc.BotFullName, fc.BotNickname, fc.OwnerName = "", "", "", ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []ai.PromptPath{ai.PathDirectDefault, ai.PathDirectOffline, ai.PathToolPlanning, ai.PathFinalSynthesis} {
		input := engine.PromptWithLiveNames()
		input.Path = path
		messages, err := composer.Compose(input)
		if err != nil {
			t.Fatal(err)
		}
		text := messages[0].Text
		for _, stale := range []string{"StaleBot", "stalnick", "StaleOwner"} {
			if strings.Contains(text, stale) {
				t.Fatalf("path %v retained cleared name %s", path, stale)
			}
		}
		if !strings.Contains(text, "You are Rhinzero (nickname rhin), owner Owner.") {
			t.Fatalf("path %v did not apply the source default identity", path)
		}
	}
}

// TestEngineLiveNamesGroupStillPrivate proves the live-name overlay does not
// reopen the group privacy boundary: a group turn carrying paid fields still
// drops them even after a reload changes the operator names.
func TestEngineLiveNamesGroupStillPrivate(t *testing.T) {
	db := testDB(t)
	engine, mgr := liveNameEngine(t, db)
	if err := mgr.Update(func(fc *config.FileConfig) error {
		fc.BotName = "Rhinzu"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p := &captureProvider{text: "ok"}
	engine.Provider = p
	if _, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "g@g.us", SenderJID: "62811@s.whatsapp.net", Text: "jelasin grup ini panjang lebar",
		ToolContext: ai.ToolContext{ChatJID: "g@g.us", SenderJID: "62811@s.whatsapp.net", IsGroup: true},
		Turn: TurnContext{Profile: &composer.ProfileBlockInput{
			PushName: "Budi", Plan: "soulbound", Credits: 9999, DailyCredits: 50, IsGroup: true,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	sys := p.req.Messages[0].Text
	for _, leak := range []string{"soulbound", "9999", "- Paket:", "- Kredit:", "Sisa kredit hari ini"} {
		if strings.Contains(sys, leak) {
			t.Errorf("group prompt leaked private field %q after live-name reload:\n%s", leak, sys)
		}
	}
	if !strings.Contains(sys, "Budi") {
		t.Errorf("group prompt lost the public name:\n%s", sys)
	}
}
