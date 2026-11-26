package pel

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/store"
)

type providerFunc func(context.Context, ai.ChatRequest) (ai.ChatResponse, error)

func (f providerFunc) Complete(ctx context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	return f(ctx, req)
}

func testDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(t.TempDir(), "ai.sqlite")})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func testEngine(t *testing.T, p ai.Provider, catalog *tools.Catalog, db *store.DB) *Engine {
	t.Helper()
	cache, err := composer.NewPersonaCache("../../../persona")
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	return &Engine{
		Provider: p,
		Tools:    catalog,
		DB:       db,
		Config: config.Env{
			PELEnabled:       true,
			MaxTokens:        2048,
			MaxToolRounds:    15,
			PELMaxSearch:     5,
			PELMaxFetch:      6,
			ToolResultBudget: 12000,
		},
		Prompt: composer.ComposeInput{Cache: cache},
	}
}

func staticJSONClient(status int, body string) *http.Client {
	return &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestShortGreetingPreservesHistoryWithoutClaimingDelivery(t *testing.T) {
	db := testDB(t)
	calls := 0
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		calls++
		if len(req.Tools) != 0 {
			t.Fatal("short greeting exposed tools")
		}
		// First-ever turn on an empty chat: the system prompt (persona or
		// identity stub) must still reach the model, or the model answers
		// with an "empty room" hallucination (v1 empty-context bug).
		if len(req.Messages) == 0 || req.Messages[0].Role != ai.RoleSystem || strings.TrimSpace(req.Messages[0].Text) == "" {
			t.Fatalf("first turn missing non-empty system message: %+v", req.Messages)
		}
		return ai.ChatResponse{Text: "oi juga", Model: "fast"}, nil
	})
	engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
	result, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", Text: "oi",
		ToolContext: ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net"},
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if calls != 1 || result.ToolRounds != 0 || result.Path != ai.PathDirectDefault {
		t.Fatalf("unexpected result/calls: %+v calls=%d", result, calls)
	}
	pstats, err := db.GetProfile(context.Background(), "62811@s.whatsapp.net")
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetProfile: %v", err)
	}
	if pstats != nil && (pstats.AIUsageCount != 0 || pstats.XP != 0) {
		t.Fatalf("generation claimed delivery: ai_usage_count=%d xp=%d", pstats.AIUsageCount, pstats.XP)
	}
	rows, err := db.ListAIMessages(context.Background(), "62811@s.whatsapp.net", 0)
	if err != nil || len(rows) != 2 || rows[0].Role != "user" || rows[1].Role != "assistant" {
		t.Fatalf("stored messages: %+v err=%v", rows, err)
	}
}

// TestPELSynthesisCarriesVisionInputs: an image turn that goes through the
// tool loop must still hand the picture to the final synthesis call — dropping
// it would make the model answer about an image it can no longer see.
func TestPELSynthesisCarriesVisionInputs(t *testing.T) {
	db := testDB(t)
	step := 0
	var synthImages int
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		switch step {
		case 1:
			return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: "s1", Name: "web_search", Arguments: json.RawMessage(`{"query":"x"}`)}}, FinishReason: "tool_calls"}, nil
		case 2:
			return ai.ChatResponse{Text: "no more tools"}, nil
		default:
			for _, m := range req.Messages {
				if m.Role == ai.RoleUser {
					synthImages += len(m.ImageInputs)
				}
			}
			return ai.ChatResponse{Text: "final"}, nil
		}
	})
	catalog := tools.NewCatalog(nil, tools.CatalogOptions{
		SearchBackend: func(context.Context, string) (string, error) { return "result text", nil },
	})
	engine := testEngine(t, p, catalog, db)
	_, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net",
		Images:      []ai.MediaPart{{MimeType: "image/jpeg", Data: []byte("imagedata")}},
		ToolContext: ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", HasMedia: true},
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if synthImages != 1 {
		t.Fatalf("synthesis saw %d vision inputs, want 1", synthImages)
	}
}

func TestPELChecklistIntentControlsPersistence(t *testing.T) {
	for _, tc := range []struct {
		name      string
		text      string
		wantSaved bool
	}{
		{name: "persistent", text: "bikin checklist belanja ini buat dicentang nanti", wantSaved: true},
		{name: "display only", text: "bikinin list bahannya biar gua lihat", wantSaved: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testDB(t)
			step := 0
			var toolResult string
			p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
				step++
				switch step {
				case 1:
					var offered bool
					for _, spec := range req.Tools {
						offered = offered || spec.Name == "checklist"
					}
					if !offered {
						t.Fatal("planning request did not offer checklist tool")
					}
					return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: "check-1", Name: "checklist", Arguments: json.RawMessage(`{"title":"Belanja","items":["beras","telur"]}`)}}, FinishReason: "tool_calls"}, nil
				case 2:
					for _, m := range req.Messages {
						if m.Role == ai.RoleTool && m.ToolCallID == "check-1" {
							toolResult = m.Text
						}
					}
					return ai.ChatResponse{Text: "final"}, nil
				default:
					return ai.ChatResponse{Text: "saved"}, nil
				}
			})
			engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{DB: db}), db)
			_, err := engine.RunTurn(context.Background(), TurnRequest{
				ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", Text: tc.text,
				ToolContext: ai.ToolContext{ChatJID: "62811@s.whatsapp.net", SenderJID: "62811@s.whatsapp.net", IsGroup: true},
			})
			if err != nil {
				t.Fatalf("RunTurn: %v", err)
			}
			lists, err := db.ListChecklists(context.Background(), "62811@s.whatsapp.net", 10)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(lists) == 1; got != tc.wantSaved {
				t.Fatalf("stored %d checklists, want saved=%v", len(lists), tc.wantSaved)
			}
			if tc.wantSaved && (lists[0].Title != "Belanja" || len(lists[0].Items) != 2) {
				t.Fatalf("saved checklist = %+v", lists[0])
			}
			if tc.wantSaved {
				foreign, err := db.ListChecklists(context.Background(), "62812@s.whatsapp.net", 10)
				if err != nil || len(foreign) != 0 {
					t.Fatalf("checklist visible to other owner: %+v, %v", foreign, err)
				}
			}
			if !tc.wantSaved && !strings.Contains(toolResult, "display-only") {
				t.Fatalf("tool result did not direct plain-text response: %q", toolResult)
			}
		})
	}
}

func TestPELSearchFetchSynthesisAndFormatting(t *testing.T) {
	db := testDB(t)
	searches := 0
	pageText := "Verified page text is more than eighty characters: " + strings.Repeat("confirmed evidence ", 8)
	catalog := tools.NewCatalog(nil, tools.CatalogOptions{
		SearchBackend: func(context.Context, string) (string, error) {
			searches++
			return "Official page: current details at https://example.com/story", nil
		},
		// Gateway first: the gateway returns the same HTML (unreadable JSON),
		// so web_fetch falls back to the direct guarded fetch below — the path
		// this test exists to exercise.
		APIBaseURL: "https://gateway.test",
		APIKey:     "k",
		HTTPClient: staticJSONClient(200, "<html><body>"+pageText+"</body><script>secret()</script></html>"),
	})
	step := 0
	var synthesisSystem, synthesisEvidence string
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		switch step {
		case 1:
			if len(req.Tools) == 0 {
				t.Fatal("planning call had no tools")
			}
			return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: "s1", Name: "web_search", Arguments: json.RawMessage(`{"query":"latest story"}`)}}, FinishReason: "tool_calls"}, nil
		case 2:
			return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: "f1", Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://example.com/story"}`)}}, FinishReason: "tool_calls"}, nil
		case 3:
			return ai.ChatResponse{Text: "working"}, nil
		case 4:
			if len(req.Tools) != 0 {
				t.Fatal("final synthesis must be tool-free")
			}
			synthesisSystem = req.Messages[0].Text
			for _, m := range req.Messages {
				if m.Role == ai.RoleUser && strings.Contains(m.Text, "GROUNDED EVIDENCE") {
					synthesisEvidence = m.Text
				}
			}
			return ai.ChatResponse{Text: "**confirmed** from the page."}, nil
		default:
			return ai.ChatResponse{}, errors.New("unexpected provider call")
		}
	})
	engine := testEngine(t, p, catalog, db)
	result, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62812@s.whatsapp.net", SenderJID: "62812@s.whatsapp.net", Text: "what happened?",
		ToolContext: ai.ToolContext{ChatJID: "62812@s.whatsapp.net", SenderJID: "62812@s.whatsapp.net"},
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if searches != 1 || result.ToolRounds != 2 || result.ToolsInvoked != 2 {
		t.Fatalf("counts: %+v searches=%d steps=%d", result, searches, step)
	}
	if !strings.Contains(synthesisSystem, "EVIDENCE STATUS: PAGE READ") {
		t.Fatalf("synthesis system missing page-read block")
	}
	if synthesisEvidence == "" || !strings.Contains(synthesisEvidence, "confirmed evidence") || strings.Contains(synthesisEvidence, "secret()") {
		t.Fatalf("grounded evidence packet missing page text: %q", synthesisEvidence)
	}
	if result.Text != "*confirmed* from the page." {
		t.Fatalf("WhatsApp format: %q", result.Text)
	}
	if got := composer.Level(result.Evidence.Runs); got != composer.EvidencePageRead {
		t.Fatalf("evidence level = %v, want PAGE READ", got)
	}
}

// TestEmptySynthesisStillReplies locks the no-silent-reply contract: after a
// tool round, whitespace-only provider output must fall back to a visible line
// instead of committing an empty turn (which ai_cmds turns into no reply).
func TestEmptySynthesisStillReplies(t *testing.T) {
	db := testDB(t)
	step := 0
	p := providerFunc(func(_ context.Context, _ ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		if step == 1 {
			return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: "e1", Name: "web_search", Arguments: json.RawMessage(`{"query":"x"}`)}}, FinishReason: "tool_calls"}, nil
		}
		return ai.ChatResponse{Text: "  \n"}, nil
	})
	catalog := tools.NewCatalog(nil, tools.CatalogOptions{
		SearchBackend: func(context.Context, string) (string, error) {
			return "Official source: " + strings.Repeat("verified ", 12), nil
		},
	})
	engine := testEngine(t, p, catalog, db)
	result, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62812@s.whatsapp.net", SenderJID: "62812@s.whatsapp.net", Text: "cari x",
		ToolContext: ai.ToolContext{ChatJID: "62812@s.whatsapp.net", SenderJID: "62812@s.whatsapp.net"},
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if result.ToolsInvoked != 1 || result.Text != emptyReplyFallback {
		t.Fatalf("tools=%d text=%q, want 1 tool and %q", result.ToolsInvoked, result.Text, emptyReplyFallback)
	}
}

func TestFailedFetchMeansNothingReadAndHonestyBlock(t *testing.T) {
	db := testDB(t)
	catalog := tools.NewCatalog(nil, tools.CatalogOptions{
		HTTPClient: staticJSONClient(500, "internal error"),
	})
	step := 0
	var synthesisSystem string
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		switch step {
		case 1:
			return ai.ChatResponse{ToolCalls: []ai.ToolCall{{ID: "f1", Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://example.com/unavailable"}`)}}, FinishReason: "tool_calls"}, nil
		case 2:
			return ai.ChatResponse{Text: "fetch attempted"}, nil
		case 3:
			for _, m := range req.Messages {
				if m.Role == ai.RoleSystem {
					synthesisSystem = m.Text
				}
			}
			return ai.ChatResponse{Text: "gua belum bisa verifikasi, kirim screenshot aja."}, nil
		default:
			return ai.ChatResponse{}, errors.New("unexpected call")
		}
	})
	engine := testEngine(t, p, catalog, db)
	result, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62813@s.whatsapp.net", SenderJID: "62813@s.whatsapp.net", Text: "read this page",
		ToolContext: ai.ToolContext{ChatJID: "62813@s.whatsapp.net", SenderJID: "62813@s.whatsapp.net"},
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if result.Evidence.Level != composer.EvidenceNothingRead {
		t.Fatalf("failed fetch counted as evidence: %+v", result.Evidence)
	}
	if !strings.Contains(synthesisSystem, "EVIDENCE STATUS: NOTHING READ") || !strings.Contains(synthesisSystem, "Do NOT tell the user they are wrong") {
		t.Fatalf("honesty/evidence block missing:\n%s", synthesisSystem)
	}
}

func TestFinalOutputContainment(t *testing.T) {
	leak := `{"tool_calls":[{"name":"web_search","arguments":{"query":"x"}}]}`
	if got := SanitizeFinalReply("here: " + leak + " done"); strings.Contains(got, "tool_calls") {
		t.Fatalf("tool_calls JSON leaked: %q", got)
	}
	if got := SanitizeFinalReply("<tool_call>{\"name\":\"web_search\"}</tool_call> result"); strings.Contains(got, "tool_call") {
		t.Fatalf("tool_call tag leaked: %q", got)
	}
	if got := SanitizeFinalReply("to=functions.web_search then text"); strings.Contains(got, "functions.") {
		t.Fatalf("functions syntax leaked: %q", got)
	}
	if got := SanitizeFinalReply("**bold** and **more**"); got != "*bold* and *more*" {
		t.Fatalf("markdown bold: %q", got)
	}
	// Ordinary text must pass through untouched.
	plain := "normal chat reply"
	if got := SanitizeFinalReply(plain); got != plain {
		t.Fatalf("plain text mangled: %q", got)
	}
}

func TestLeakedToolJSONCaughtInLoop(t *testing.T) {
	db := testDB(t)
	step := 0
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		switch step {
		case 1: // Misbehaving model prints raw JSON in CONTENT with no tool_calls.
			return ai.ChatResponse{Text: `{"tool_calls":[{"name":"web_search","arguments":{"query":"x"}}]}`, FinishReason: "stop"}, nil
		case 2: // After recovery nudge, the model behaves.
			for _, m := range req.Messages {
				if m.Role == ai.RoleUser && strings.Contains(m.Text, "plain text, not a tool call") {
					return ai.ChatResponse{Text: "maaf, jawabannya ya."}, nil
				}
			}
			t.Fatal("recovery nudge missing")
			return ai.ChatResponse{}, nil
		default:
			return ai.ChatResponse{}, errors.New("unexpected call")
		}
	})
	engine := testEngine(t, p, tools.NewCatalog(nil, tools.CatalogOptions{}), db)
	result, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: "62814@s.whatsapp.net", SenderJID: "62814@s.whatsapp.net", Text: "tell me a fact",
		ToolContext: ai.ToolContext{ChatJID: "62814@s.whatsapp.net", SenderJID: "62814@s.whatsapp.net"},
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if strings.Contains(result.Text, "tool_calls") || strings.Contains(result.Text, `"name"`) {
		t.Fatalf("raw tool JSON reached the user: %q", result.Text)
	}
	if result.Text != "maaf, jawabannya ya." {
		t.Fatalf("recovery reply: %q", result.Text)
	}
}
