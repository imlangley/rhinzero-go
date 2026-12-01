package tools

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/store"
)

func checklistCatalog(t *testing.T, extra ...ai.Tool) *Catalog {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(t.TempDir(), "app.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewCatalog(extra, CatalogOptions{DB: db})
}

// bridgedChecklist stands in for the command bridge's action_checklist tool.
type bridgedChecklist struct{}

func (bridgedChecklist) Spec() ai.ToolSpec {
	return ai.ToolSpec{Name: "action_checklist", SafeBroadly: true}
}
func (bridgedChecklist) Execute(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
	return ai.ToolResult{Content: "bridged"}, nil
}

func offeredChecklist(c *Catalog) []string {
	var out []string
	for _, s := range c.AvailableTools(ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"}) {
		if s.Name == "checklist" || s.Name == "action_checklist" {
			out = append(out, s.Name)
		}
	}
	return out
}

func runChecklist(t *testing.T, c *Catalog, text string) (string, int) {
	t.Helper()
	tc := ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", UserText: text}
	res, _ := c.ExecuteCall(context.Background(), tc, NewTurnState(), ai.ToolCall{
		Name: "checklist", Arguments: json.RawMessage(`{"title":"Belanja","items":["beras"]}`),
	})
	lists, err := c.opts.DB.ListChecklists(context.Background(), tc.SenderJID, 10)
	if err != nil {
		t.Fatal(err)
	}
	return res.Content, len(lists)
}

// TestChecklistSingleLiveExposure: the bridged catalog offers exactly one
// checklist mutation tool; the native one is only for catalogs without it.
func TestChecklistSingleLiveExposure(t *testing.T) {
	bridged := checklistCatalog(t, bridgedChecklist{})
	if got := offeredChecklist(bridged); len(got) != 1 || got[0] != "action_checklist" {
		t.Fatalf("bridged catalog offers %v, want [action_checklist]", got)
	}
	if _, ok := bridged.Get("checklist"); ok {
		t.Fatal("bridged catalog still registers the native checklist tool")
	}

	native := checklistCatalog(t)
	if got := offeredChecklist(native); len(got) != 1 || got[0] != "checklist" {
		t.Fatalf("non-bridge catalog offers %v, want [checklist]", got)
	}
}

// TestChecklistNativeHonorsSharedNonPersistence: the retained native write uses
// the shared trusted-text predicate, including the empty text.
func TestChecklistNativeHonorsSharedNonPersistence(t *testing.T) {
	c := checklistCatalog(t)
	for _, text := range []string{
		"bikin checklist belanja, jangan disimpan dulu",
		"bikin checklist belanja, jangan simpan",
		"bikin checklist belanja, jangan simpen",
		"bikin checklist belanja, tidak disimpan",
		"bikin checklist belanja, ga disimpan",
		"bikin checklist belanja, gak usah simpan",
		"bikinin list bahannya biar gua lihat",
		"",
	} {
		content, saved := runChecklist(t, c, text)
		if saved != 0 {
			t.Fatalf("text %q persisted %d checklists", text, saved)
		}
		if !strings.Contains(content, "display-only") {
			t.Fatalf("text %q content = %q, want display-only", text, content)
		}
	}

	if _, saved := runChecklist(t, c, "simpan checklist belanja: beras"); saved != 1 {
		t.Fatalf("persistent text saved %d checklists, want 1", saved)
	}
}
