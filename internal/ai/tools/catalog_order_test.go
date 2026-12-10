package tools

// The model sees tools in catalog order. Map iteration order is random, so an
// unsorted catalog makes the offered list (and its prompt text) churn between
// turns. Both List and AvailableTools must return tools sorted by name.
// Sortedness is asserted directly; comparing two runs would be probabilistic.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

type orderProbeTool struct{ name string }

func (o orderProbeTool) Spec() ai.ToolSpec { return ai.ToolSpec{Name: o.name} }
func (o orderProbeTool) Execute(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
	return ai.ToolResult{}, nil
}

func orderProbeCatalog(t *testing.T) *Catalog {
	t.Helper()
	var extra []ai.Tool
	for _, name := range []string{
		"zzz_probe", "aaa_probe", "mmm_probe", "kkk_probe", "bbb_probe",
		"yyy_probe", "ccc_probe", "xxx_probe", "ddd_probe", "www_probe",
	} {
		extra = append(extra, orderProbeTool{name: name})
	}
	return NewCatalog(extra, CatalogOptions{})
}

func assertSortedByName(t *testing.T, label string, names []string) {
	t.Helper()
	if len(names) < 2 {
		t.Fatalf("%s returned %d tools, need several to check order", label, len(names))
	}
	for i := 1; i < len(names); i++ {
		if names[i-1] >= names[i] {
			t.Fatalf("%s not sorted by name at %d: %q >= %q\nall: %v",
				label, i, names[i-1], names[i], names)
		}
	}
}

func TestAvailableToolsSortedByName(t *testing.T) {
	c := orderProbeCatalog(t)
	tc := ai.ToolContext{
		IsOwner: true, IsAdmin: true, HasMedia: true, MemoryConsent: true,
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net",
	}
	specs := c.AvailableTools(tc)
	names := make([]string, 0, len(specs))
	for _, s := range specs {
		names = append(names, s.Name)
	}
	assertSortedByName(t, "AvailableTools", names)
}

func TestListSortedByName(t *testing.T) {
	c := orderProbeCatalog(t)
	list := c.List()
	names := make([]string, 0, len(list))
	for _, tool := range list {
		names = append(names, tool.Spec().Name)
	}
	assertSortedByName(t, "List", names)
}
