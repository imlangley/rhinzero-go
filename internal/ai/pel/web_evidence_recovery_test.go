package pel

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

const (
	recoveryURL  = "http://93.184.216.34/a"
	recoveryURL2 = "http://93.184.216.34/b"
)

type recoveryGateway struct {
	bodies  [][]byte
	failB   bool
	longB   bool
	longAll bool
}

func newRecoveryCatalog(t *testing.T, gw *recoveryGateway) *tools.Catalog {
	t.Helper()
	client := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return &http.Response{StatusCode: http.StatusForbidden, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("denied")), Request: r}, nil
		}
		raw, _ := io.ReadAll(r.Body)
		gw.bodies = append(gw.bodies, raw)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		page := func(url string) string {
			text := "body for " + url
			if gw.longAll || (gw.longB && strings.HasSuffix(url, "/b")) {
				text = strings.Repeat("B", 30000)
			}
			return `{"title":"Page","url":"` + url + `","markdown":"` + text + `"}`
		}
		if u, ok := body["url"].(string); ok {
			if gw.failB && strings.HasSuffix(u, "/b") {
				return &http.Response{StatusCode: http.StatusBadGateway, Header: make(http.Header),
					Body: io.NopCloser(strings.NewReader(`{"markdown":"poison"}`)), Request: r}, nil
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header),
				Body: io.NopCloser(strings.NewReader(page(u))), Request: r}, nil
		}
		urls, _ := body["urls"].([]any)
		var pages []string
		for _, v := range urls {
			u, _ := v.(string)
			pages = append(pages, page(u))
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(`{"pages":[` + strings.Join(pages, ",") + `]}`)), Request: r}, nil
	})}
	return tools.NewCatalog(nil, tools.CatalogOptions{
		APIBaseURL: "http://gw.test", APIKey: "test-key", HTTPClient: client,
	})
}

func recoveryFetchArgs(urls ...string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"urls": urls})
	return raw
}

func TestAIParityWebEvidenceRecoveryForcesMissingUserURL(t *testing.T) {
	gw := &recoveryGateway{}
	catalog := newRecoveryCatalog(t, gw)
	db := testDB(t)
	var calls int
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		switch calls {
		case 1:
			return ai.ChatResponse{Model: "test", Usage: ai.TokenUsage{TotalTokens: 1},
				ToolCalls: []ai.ToolCall{{ID: "model-1", Name: "web_fetch", Arguments: recoveryFetchArgs(recoveryURL)}}}, nil
		case 2:
			return ai.ChatResponse{Model: "test", Text: "I have enough", Usage: ai.TokenUsage{TotalTokens: 1}}, nil
		default:
			return ai.ChatResponse{Model: "test", Text: "grounded answer", Usage: ai.TokenUsage{TotalTokens: 1}}, nil
		}
	})
	e := testEngine(t, p, catalog, db)
	setSourceURLs(e, recoveryURL, recoveryURL2)
	res, err := e.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", Text: "compare",
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if res.Text != "grounded answer" || res.ToolsInvoked != 2 {
		t.Fatalf("result = %+v", res)
	}
	if len(gw.bodies) != 2 {
		t.Fatalf("gateway calls = %d, want model A + forced B", len(gw.bodies))
	}
	var forced map[string]any
	if err := json.Unmarshal(gw.bodies[1], &forced); err != nil {
		t.Fatal(err)
	}
	if forced["url"] != recoveryURL2 {
		t.Fatalf("forced body = %s", gw.bodies[1])
	}
	if res.Usage.TotalTokens != 3 {
		t.Fatalf("usage = %+v, want three provider calls counted once", res.Usage)
	}
}

func TestAIParityWebEvidenceRecoveryPartialIsExplicit(t *testing.T) {
	gw := &recoveryGateway{failB: true}
	catalog := newRecoveryCatalog(t, gw)
	db := testDB(t)
	var calls int
	var synthesis ai.ChatRequest
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		switch calls {
		case 1:
			return ai.ChatResponse{Model: "test",
				ToolCalls: []ai.ToolCall{{ID: "model-1", Name: "web_fetch", Arguments: recoveryFetchArgs(recoveryURL)}}}, nil
		case 2:
			return ai.ChatResponse{Model: "test", Text: "will answer"}, nil
		default:
			synthesis = req
			return ai.ChatResponse{Model: "test", Text: "partial answer"}, nil
		}
	})
	e := testEngine(t, p, catalog, db)
	setSourceURLs(e, recoveryURL, recoveryURL2)
	res, err := e.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", Text: "compare",
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if res.Text != "partial answer" || len(gw.bodies) != 2 {
		t.Fatalf("result = %+v gateway=%d", res, len(gw.bodies))
	}
	prompt := requestText(synthesis)
	if !strings.Contains(prompt, recoveryURL2) || !strings.Contains(strings.ToLower(prompt), "not read") {
		t.Fatalf("partial recovery not explicit:\n%s", prompt)
	}
	if strings.Contains(prompt, "body for "+recoveryURL2) {
		t.Fatalf("unread page body appeared in synthesis:\n%s", prompt)
	}
}

func TestAIParityWebEvidenceRecoveryBudgetExhausted(t *testing.T) {
	gw := &recoveryGateway{}
	catalog := newRecoveryCatalog(t, gw)
	db := testDB(t)
	var calls int
	var synthesis ai.ChatRequest
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		switch calls {
		case 1:
			return ai.ChatResponse{Model: "test",
				ToolCalls: []ai.ToolCall{{ID: "model-1", Name: "web_fetch", Arguments: recoveryFetchArgs(recoveryURL)}}}, nil
		case 2:
			return ai.ChatResponse{Model: "test", Text: "will answer"}, nil
		default:
			synthesis = req
			return ai.ChatResponse{Model: "test", Text: "budget answer"}, nil
		}
	})
	e := testEngine(t, p, catalog, db)
	setSourceURLs(e, recoveryURL, recoveryURL2)
	e.Config.PELMaxFetch = 1
	res, err := e.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", Text: "compare",
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if res.Text != "budget answer" || len(gw.bodies) != 1 {
		t.Fatalf("result = %+v gateway=%d", res, len(gw.bodies))
	}
	prompt := requestText(synthesis)
	if !strings.Contains(prompt, "budget exhausted") || !strings.Contains(prompt, recoveryURL2) {
		t.Fatalf("budget skip not explicit:\n%s", prompt)
	}
}

func TestAIParityWebEvidenceRecoveryCancelStopsForce(t *testing.T) {
	gw := &recoveryGateway{}
	catalog := newRecoveryCatalog(t, gw)
	db := testDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	var calls int
	p := providerFunc(func(_ context.Context, _ ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		if calls == 1 {
			return ai.ChatResponse{Model: "test",
				ToolCalls: []ai.ToolCall{{ID: "model-1", Name: "web_fetch", Arguments: recoveryFetchArgs(recoveryURL)}}}, nil
		}
		cancel()
		return ai.ChatResponse{Model: "test", Text: "cancel now"}, nil
	})
	e := testEngine(t, p, catalog, db)
	setSourceURLs(e, recoveryURL, recoveryURL2)
	_, err := e.RunTurn(ctx, TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", Text: "compare",
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel err = %v", err)
	}
	if len(gw.bodies) != 1 {
		t.Fatalf("gateway calls = %d, want no forced HTTP after cancel", len(gw.bodies))
	}
}

func TestAIParityWebEvidenceRecoveryNoForceWhenAllRead(t *testing.T) {
	gw := &recoveryGateway{}
	catalog := newRecoveryCatalog(t, gw)
	db := testDB(t)
	var calls int
	p := providerFunc(func(_ context.Context, _ ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		if calls == 1 {
			return ai.ChatResponse{Model: "test",
				ToolCalls: []ai.ToolCall{{ID: "model-1", Name: "web_fetch", Arguments: recoveryFetchArgs(recoveryURL, recoveryURL2)}}}, nil
		}
		return ai.ChatResponse{Model: "test", Text: "all read"}, nil
	})
	e := testEngine(t, p, catalog, db)
	setSourceURLs(e, recoveryURL, recoveryURL2)
	res, err := e.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", Text: "compare",
	})
	if err != nil || res.Text != "all read" {
		t.Fatalf("result = %+v err %v", res, err)
	}
	if len(gw.bodies) != 1 {
		t.Fatalf("gateway calls = %d, want no forced refetch", len(gw.bodies))
	}
}

func TestAIParityWebEvidenceRecoveryClampsByBudgetLeft(t *testing.T) {
	gw := &recoveryGateway{}
	catalog := newRecoveryCatalog(t, gw)
	db := testDB(t)
	var calls int
	var synthesis ai.ChatRequest
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		switch calls {
		case 1:
			return ai.ChatResponse{Model: "test",
				ToolCalls: []ai.ToolCall{{ID: "model-1", Name: "web_fetch", Arguments: recoveryFetchArgs(recoveryURL)}}}, nil
		case 2:
			return ai.ChatResponse{Model: "test", Text: "will answer"}, nil
		default:
			synthesis = req
			return ai.ChatResponse{Model: "test", Text: "budget-left answer"}, nil
		}
	})
	e := testEngine(t, p, catalog, db)
	setSourceURLs(e, recoveryURL, recoveryURL2, "http://93.184.216.34/c")
	e.Config.PELMaxFetch = 2 // model used one; only one forced URL may go
	const third = "http://93.184.216.34/c"
	res, err := e.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", Text: "compare",
	})
	if err != nil || res.Text != "budget-left answer" {
		t.Fatalf("result = %+v err %v", res, err)
	}
	if len(gw.bodies) != 2 {
		t.Fatalf("gateway calls = %d, want model A + forced B only", len(gw.bodies))
	}
	var forced map[string]any
	if err := json.Unmarshal(gw.bodies[1], &forced); err != nil {
		t.Fatal(err)
	}
	if forced["url"] != recoveryURL2 {
		t.Fatalf("forced body = %s, want only B", gw.bodies[1])
	}
	prompt := requestText(synthesis)
	if !strings.Contains(prompt, "fetch budget left (1)") || !strings.Contains(prompt, third) {
		t.Fatalf("budget-left skip not explicit:\n%s", prompt)
	}
	if strings.Contains(prompt, "body for "+third) {
		t.Fatalf("third URL body appeared despite budget:\n%s", prompt)
	}
}

func TestAIParityWebEvidenceRecoveryLongPageStillRead(t *testing.T) {
	gw := &recoveryGateway{longB: true}
	catalog := newRecoveryCatalog(t, gw)
	db := testDB(t)
	var calls int
	var synthesis ai.ChatRequest
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		switch calls {
		case 1:
			return ai.ChatResponse{Model: "test",
				ToolCalls: []ai.ToolCall{{ID: "model-1", Name: "web_fetch", Arguments: recoveryFetchArgs(recoveryURL)}}}, nil
		case 2:
			return ai.ChatResponse{Model: "test", Text: "will answer"}, nil
		default:
			synthesis = req
			return ai.ChatResponse{Model: "test", Text: "long answer"}, nil
		}
	})
	e := testEngine(t, p, catalog, db)
	setSourceURLs(e, recoveryURL, recoveryURL2)
	res, err := e.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", Text: "compare",
	})
	if err != nil || res.Text != "long answer" || len(gw.bodies) != 2 {
		t.Fatalf("result = %+v err %v gateway=%d", res, err, len(gw.bodies))
	}
	prompt := requestText(synthesis)
	if strings.Contains(strings.ToLower(prompt), "not read") || strings.Contains(prompt, "forced fetch returned no readable page") {
		t.Fatalf("long but read page was reported unread:\n%s", prompt)
	}
	if !strings.Contains(prompt, strings.Repeat("B", 100)) {
		t.Fatalf("long page body did not reach synthesis:\n%s", prompt)
	}
}

func TestAIParityWebEvidenceRecoveryLongBatchNoForce(t *testing.T) {
	gw := &recoveryGateway{longAll: true}
	catalog := newRecoveryCatalog(t, gw)
	db := testDB(t)
	var calls int
	var synthesis ai.ChatRequest
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		if calls == 1 {
			return ai.ChatResponse{Model: "test",
				ToolCalls: []ai.ToolCall{{ID: "model-1", Name: "web_fetch", Arguments: recoveryFetchArgs(recoveryURL, recoveryURL2)}}}, nil
		}
		synthesis = req
		return ai.ChatResponse{Model: "test", Text: "long batch answer"}, nil
	})
	e := testEngine(t, p, catalog, db)
	setSourceURLs(e, recoveryURL, recoveryURL2)
	res, err := e.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", Text: "compare",
	})
	if err != nil || res.Text != "long batch answer" {
		t.Fatalf("result = %+v err %v", res, err)
	}
	if len(gw.bodies) != 1 {
		t.Fatalf("gateway calls = %d, want no forced refetch for read-but-large pages", len(gw.bodies))
	}
	prompt := requestText(synthesis)
	if strings.Contains(strings.ToLower(prompt), "not read") {
		t.Fatalf("large read pages reported unread:\n%s", prompt)
	}
}

func TestAIParityWebEvidenceCallerSourceURLsIgnored(t *testing.T) {
	gw := &recoveryGateway{}
	catalog := newRecoveryCatalog(t, gw)
	db := testDB(t)
	p := providerFunc(func(context.Context, ai.ChatRequest) (ai.ChatResponse, error) {
		return ai.ChatResponse{Model: "test", Text: "plain answer"}, nil
	})
	e := testEngine(t, p, catalog, db) // no Context callback
	res, err := e.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", Text: "compare",
		SourceURLs: []string{recoveryURL, recoveryURL2},
	})
	if err != nil || res.Text != "plain answer" {
		t.Fatalf("result = %+v err %v", res, err)
	}
	if len(gw.bodies) != 0 {
		t.Fatalf("caller-supplied URLs caused %d hidden gateway calls", len(gw.bodies))
	}
}

func setSourceURLs(e *Engine, urls ...string) {
	e.Context = func(context.Context, TurnRequest) (TurnContext, error) {
		return TurnContext{SourceURLs: urls}, nil
	}
}

func requestText(req ai.ChatRequest) string {
	var b strings.Builder
	for _, msg := range req.Messages {
		b.WriteString(msg.Text)
		b.WriteString("\n")
	}
	return b.String()
}
