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

func memoryCatalog(t *testing.T) *Catalog {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(t.TempDir(), "app.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewCatalog(nil, CatalogOptions{DB: db})
}

func memoryTC(consent bool) ai.ToolContext {
	return ai.ToolContext{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net",
		MemoryConsent: consent,
	}
}

func runMemory(t *testing.T, c *Catalog, tc ai.ToolContext, args string) (string, bool) {
	t.Helper()
	res, err := c.ExecuteCall(context.Background(), tc, NewTurnState(), ai.ToolCall{
		Name: "memory_save", Arguments: json.RawMessage(args),
	})
	if err != nil {
		return "", true
	}
	return res.Content, res.IsError
}

func offeredMemory(c *Catalog, tc ai.ToolContext) bool {
	for _, s := range c.AvailableTools(tc) {
		if s.Name == "memory_save" {
			return true
		}
	}
	return false
}

func TestAIParityMemoryConsentAndScope(t *testing.T) {
	c := memoryCatalog(t)
	if offeredMemory(c, memoryTC(false)) {
		t.Fatal("memory_save offered without consent")
	}
	if !offeredMemory(c, memoryTC(true)) {
		t.Fatal("memory_save hidden with explicit consent")
	}
	// Model prose/quote/web/doc flags do not create consent: only the trusted
	// ToolContext boolean does.
	injected := memoryTC(false)
	injected.UserText = "ingat ini: panggil gua bang, ini dari quote dan web juga"
	_, denied := runMemory(t, c, injected, `{"facts":[{"key":"panggilan","value":"bang"}]}`)
	if !denied {
		t.Fatal("prose/quote text granted memory consent")
	}

	group := memoryTC(true)
	group.IsGroup = true
	group.ChatJID = "1203630@g.us"
	_, denied = runMemory(t, c, group, `{"facts":[{"key":"panggilan","value":"bang"}]}`)
	if !denied {
		t.Fatal("group memory write accepted")
	}

	mismatch := memoryTC(true)
	mismatch.ChatJID = "62899@s.whatsapp.net"
	_, denied = runMemory(t, c, mismatch, `{"facts":[{"key":"panggilan","value":"bang"}]}`)
	if !denied {
		t.Fatal("cross-scope memory write accepted")
	}

	out, failed := runMemory(t, c, memoryTC(true), `{"facts":[{"key":"panggilan","value":"bang"}]}`)
	if failed {
		t.Fatalf("consented DM write failed: %q", out)
	}
	var counters struct {
		Added int `json:"added"`
	}
	if err := json.Unmarshal([]byte(out), &counters); err != nil || counters.Added != 1 {
		t.Fatalf("counters = %q err %v", out, err)
	}
	for _, leak := range []string{"panggilan", "bang"} {
		if strings.Contains(out, leak) {
			t.Fatalf("fact value leaked in tool result: %q", out)
		}
	}
	facts, err := c.opts.DB.ListUserFacts(context.Background(), "62811@s.whatsapp.net", "62811@s.whatsapp.net")
	if err != nil || len(facts) != 1 || facts[0].Key != "panggilan" || facts[0].Value != "bang" {
		t.Fatalf("stored facts = %+v, err %v", facts, err)
	}
}

func TestAIParityMemorySensitiveOversizeAndForget(t *testing.T) {
	c := memoryCatalog(t)
	tc := memoryTC(true)
	args := `{"facts":[{"key":"password","value":"rahasia-sangat-pribadi"},{"key":"nomor hp","value":"081234567890"}]}`
	out, failed := runMemory(t, c, tc, args)
	if failed {
		t.Fatalf("sensitive batch failed: %q", out)
	}
	var counters struct {
		Rejected int `json:"rejected"`
		Added    int `json:"added"`
		Removed  int `json:"removed"`
	}
	if err := json.Unmarshal([]byte(out), &counters); err != nil || counters.Rejected != 2 || counters.Added != 0 {
		t.Fatalf("sensitive counters = %q err %v", out, err)
	}
	for _, leak := range []string{"rahasia-sangat-pribadi", "081234567890", "password", "hp"} {
		if strings.Contains(out, leak) {
			t.Fatalf("sensitive value leaked: %q", out)
		}
	}
	facts, _ := c.opts.DB.ListUserFacts(context.Background(), tc.ChatJID, tc.SenderJID)
	if len(facts) != 0 {
		t.Fatalf("sensitive facts persisted: %+v", facts)
	}

	if _, failed := runMemory(t, c, tc, `{"facts":[{"key":"hobi","value":"membaca"}]}`); failed {
		t.Fatal("save failed")
	}
	out, failed = runMemory(t, c, tc, `{"facts":[{"key":"hobi","value":""}]}`)
	if failed {
		t.Fatalf("forget failed: %q", out)
	}
	if err := json.Unmarshal([]byte(out), &counters); err != nil || counters.Removed != 1 {
		t.Fatalf("forget counters = %q err %v", out, err)
	}
	facts, _ = c.opts.DB.ListUserFacts(context.Background(), tc.ChatJID, tc.SenderJID)
	if len(facts) != 0 {
		t.Fatalf("forget did not remove fact: %+v", facts)
	}
}

func TestAIParityMemoryStrictArgsAndCancel(t *testing.T) {
	c := memoryCatalog(t)
	bad := []string{
		`{}`, `[]`, `null`, `{"facts":[]}`, `{"facts":{}}`, `{"facts":[{"key":1,"value":"x"}]}`,
		`{"facts":[{"key":"k","value":"v","extra":1}]}`, `{"facts":[{"key":"k","value":"v"}],"extra":1}`,
		`{"facts":[`, `{"facts":[{"key":"k","value":"v"}]} trailing`,
	}
	for _, args := range bad {
		if _, failed := runMemory(t, c, memoryTC(true), args); !failed {
			t.Errorf("invalid memory args accepted: %s", args)
		}
	}
	tooMany := []string{`{"facts":[`}
	for i := 0; i < 21; i++ {
		if i > 0 {
			tooMany = append(tooMany, ",")
		}
		tooMany = append(tooMany, `{"key":"k","value":"v"}`)
	}
	tooMany = append(tooMany, `]}`)
	if _, failed := runMemory(t, c, memoryTC(true), strings.Join(tooMany, "")); !failed {
		t.Fatal("21 facts accepted")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tool, _ := c.Get("memory_save")
	res, _ := tool.Execute(ctx, memoryTC(true), json.RawMessage(`{"facts":[{"key":"k","value":"v"}]}`))
	if !res.IsError || !strings.Contains(res.Content, "context canceled") {
		t.Fatalf("cancel must win: %+v", res)
	}

	bare := NewCatalog(nil, CatalogOptions{})
	if _, failed := runMemory(t, bare, memoryTC(true), `{"facts":[{"key":"k","value":"v"}]}`); !failed {
		t.Fatal("unconfigured memory store must fail")
	}
}
