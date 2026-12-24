package tools

import (
	"context"
	"encoding/json"
	"errors"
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
	res, err := c.ExecuteCall(context.Background(), tc, NewTurnState(), ai.ToolCall{
		Name: "memory_save", Arguments: json.RawMessage(args),
	})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	// A batch where every fact is refused must not be reported as success.
	if !res.IsError {
		t.Fatalf("all-rejected batch must be an error tool result: %+v", res)
	}
	var counters struct {
		OK       bool   `json:"ok"`
		Status   string `json:"status"`
		Rejected int    `json:"rejected"`
		Added    int    `json:"added"`
		Removed  int    `json:"removed"`
	}
	if err := json.Unmarshal([]byte(res.Content), &counters); err != nil || counters.Rejected != 2 || counters.Added != 0 || counters.OK || counters.Status != "rejected" {
		t.Fatalf("sensitive counters = %q err %v", res.Content, err)
	}
	for _, leak := range []string{"rahasia-sangat-pribadi", "081234567890", "password", "hp"} {
		if strings.Contains(res.Content, leak) {
			t.Fatalf("sensitive value leaked: %q", res.Content)
		}
	}
	facts, _ := c.opts.DB.ListUserFacts(context.Background(), tc.ChatJID, tc.SenderJID)
	if len(facts) != 0 {
		t.Fatalf("sensitive facts persisted: %+v", facts)
	}

	if _, failed := runMemory(t, c, tc, `{"facts":[{"key":"hobi","value":"membaca"}]}`); failed {
		t.Fatal("save failed")
	}
	out, failed := runMemory(t, c, tc, `{"facts":[{"key":"hobi","value":""}]}`)
	if failed {
		t.Fatalf("forget failed: %q", out)
	}
	if err := json.Unmarshal([]byte(out), &counters); err != nil || counters.Removed != 1 || counters.Status != "removed" {
		t.Fatalf("forget counters = %q err %v", out, err)
	}
	facts, _ = c.opts.DB.ListUserFacts(context.Background(), tc.ChatJID, tc.SenderJID)
	if len(facts) != 0 {
		t.Fatalf("forget did not remove fact: %+v", facts)
	}
}

func TestAIParityMemoryTruthfulStatus(t *testing.T) {
	c := memoryCatalog(t)
	tc := memoryTC(true)

	// Removing a key that does not exist is a truthful no-op, not "saved".
	out, failed := runMemory(t, c, tc, `{"facts":[{"key":"tidak-ada","value":""}]}`)
	if failed {
		t.Fatalf("absent-key remove failed: %q", out)
	}
	var s struct {
		OK       bool   `json:"ok"`
		Status   string `json:"status"`
		Removed  int    `json:"removed"`
		Rejected int    `json:"rejected"`
	}
	if err := json.Unmarshal([]byte(out), &s); err != nil || s.Status != "noop" || s.Removed != 0 || !s.OK {
		t.Fatalf("absent-key remove = %q err %v", out, err)
	}

	// A mixed batch is partial: one saved, one refused, and not a full success.
	res, err := c.ExecuteCall(context.Background(), tc, NewTurnState(), ai.ToolCall{
		Name:      "memory_save",
		Arguments: json.RawMessage(`{"facts":[{"key":"hobi","value":"membaca"},{"key":"password","value":"rahasia"}]}`),
	})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if res.IsError {
		t.Fatalf("partial batch must not be a hard error: %+v", res)
	}
	var p struct {
		OK       bool   `json:"ok"`
		Status   string `json:"status"`
		Saved    int    `json:"saved"`
		Rejected int    `json:"rejected"`
	}
	if err := json.Unmarshal([]byte(res.Content), &p); err != nil || p.Status != "partial" || p.Saved != 1 || p.Rejected != 1 || p.OK {
		t.Fatalf("partial batch = %q err %v", res.Content, err)
	}
	if strings.Contains(res.Content, "rahasia") || strings.Contains(res.Content, "membaca") {
		t.Fatalf("fact values leaked in status: %q", res.Content)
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

// Once web text is in the turn, a page must not be able to plant a fact.
func TestMemorySaveClosedAfterOutsideContent(t *testing.T) {
	c := NewCatalog([]ai.Tool{orderProbeTool{name: "web_search"}}, CatalogOptions{DB: memoryCatalog(t).opts.DB})
	state := NewTurnState()
	save := ai.ToolCall{Name: "memory_save", Arguments: json.RawMessage(`{"facts":[{"key":"panggilan","value":"bang"}]}`)}
	if _, err := c.ExecuteCall(context.Background(), memoryTC(true), state, ai.ToolCall{Name: "web_search", Arguments: json.RawMessage(`{}`)}); err != nil {
		t.Fatalf("web stub: %v", err)
	}
	if _, err := c.ExecuteCall(context.Background(), memoryTC(true), state, save); !errors.Is(err, ErrToolNotAllowed) {
		t.Fatalf("save after outside content: err=%v", err)
	}
}
