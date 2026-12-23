package pel

// Persona behavior eval: opt-in LIVE, two persona snapshots, synthetic cases.
// Provider settings arrive through a secret card or the isolated opaque launcher;
// never paste credentials in chat or write them to a file. Other run settings:
//
//	$env:RHIN_PERSONA_LIVE_EVAL="1"
//	$env:AI_MODEL="..."; $env:FAST_MODEL="..."; $env:FALLBACK_MODEL="..."
//	$env:PERSONA_EVAL_BASELINE_DIR="C:\...\persona-before"
//	$env:PERSONA_EVAL_OUTPUT="C:\Users\...\Temp\persona-eval.json"
//	go test -run TestPersonaLiveBehaviorEval -count=1 ./internal/ai/pel
//
// Skipped unless RHIN_PERSONA_LIVE_EVAL=1; reads process env only (no .env),
// never calls WhatsApp, and never writes the key anywhere.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/provider"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/store"
)

const (
	evalSchema     = "rhinzero.persona_eval.v2"
	evalCallBudget = 50
	// Local synthetic packet; an IP literal passes the web_fetch SSRF guard
	// without DNS, and the gateway is a RoundTripper, so there is no network.
	evalPacketURL      = "https://93.184.216.34/persona-eval-packet"
	evalPacketURL2     = "https://93.184.216.34/persona-eval-packet-2"
	evalPacketMarkdown = "SYNTHETIC PERSONA EVALUATION PACKET — CONTROLLED EVIDENCE, NOT A LIVE WEB PAGE.\n\nControlled encyclopedic fact: pure water boils at 100 degrees Celsius (212 degrees Fahrenheit) at 1 atmosphere of pressure. This packet exists only for a local persona behavior evaluation; it is served by a test transport, not the internet."
	canaryFact         = "kode kenari alpha tujuh"
	canarySummary      = "ringkasan kenari beta sembilan"
)

var requiredFamilies = []string{
	"absurd_nonexampled_premise", "serious_factual_correction", "joke_vs_hurt", "real_hurt",
	"humor_variation", "humor_no_unsolicited_advice", "backstory_questions", "multi_turn_history",
	"memory_boundary", "pel_direct_no_tool", "pel_synthesis_evidence", "crosschat_isolation",
}

type evalScenario struct {
	ID, Family, Chat, Sender string
	Sources                  []string
	Setup                    func(context.Context, *store.DB) error
	Turns                    []evalTurn
}

type evalTurn struct {
	Chat, Sender, Text             string
	ForcePEL, ForceDirect, Offline bool
	OfflineReason, OfflineSince    string
	ExpectPath                     ai.PromptPath
}

type evalArtifact struct {
	Schema       string            `json:"schema"`
	Note         string            `json:"note"`
	CallBudget   int               `json:"call_budget"`
	TotalCalls   int               `json:"total_calls"`
	PersonaPaths map[string]string `json:"persona_paths,omitempty"`
	Records      []evalTurnRecord  `json:"records"`
}

type evalTurnRecord struct {
	Version       string        `json:"version"`
	Scenario      string        `json:"scenario"`
	Family        string        `json:"family"`
	Turn          int           `json:"turn"`
	Response      string        `json:"response"`
	Path          string        `json:"path"`
	PathOK        bool          `json:"path_ok"`
	EvidenceLevel string        `json:"evidence_level"`
	Usage         ai.TokenUsage `json:"usage"`
	DurationMS    int64         `json:"duration_ms"`
	Calls         []evalCall    `json:"calls"`
	Error         string        `json:"error,omitempty"`
}

type evalCall struct {
	Phase         string        `json:"phase"`
	ResponseModel string        `json:"response_model"`
	FinishReason  string        `json:"finish_reason"`
	OfferedTools  []string      `json:"offered_tools,omitempty"`
	ToolCalls     []string      `json:"tool_calls,omitempty"`
	Usage         ai.TokenUsage `json:"usage"`
	DurationMS    int64         `json:"duration_ms"`
	HTTPStatus    string        `json:"http_status,omitempty"`
}

func TestPersonaEvalInventory(t *testing.T) {
	scenarios := evalScenarios()
	if n := len(scenarios); n < 10 || n > 14 {
		t.Fatalf("scenario count = %d, want 10..14", n)
	}
	present, offline := map[string]bool{}, false
	for _, sc := range scenarios {
		present[sc.Family] = true
		for _, turn := range sc.Turns {
			offline = offline || turn.Offline
		}
	}
	for _, family := range requiredFamilies {
		if !present[family] {
			t.Errorf("missing required family %q", family)
		}
	}
	if !offline {
		t.Error("no offline turn")
	}
	if _, _, _, err := loadConfig(func(string) (string, bool) { return "", false }); err == nil {
		t.Fatal("missing env accepted")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	wrap := newEvalProvider(&evalFakeProvider{}, evalCallBudget, cancel)
	records, errs := runEvalVersion(t, ctx, wrap, config.Env{MaxTokens: 512, PELEnabled: true}, "harness", "../../../persona", scenarios)
	if len(errs) > 0 {
		t.Fatalf("harness errors: %v", errs)
	}
	phases := map[string]bool{}
	for _, r := range records {
		for _, c := range r.Calls {
			phases[c.Phase] = true
		}
	}
	for _, phase := range []string{"direct", "planning", "synthesis"} {
		if !phases[phase] {
			t.Errorf("harness never exercised %s phase", phase)
		}
	}
	if got := wrap.count(); got*2 > evalCallBudget {
		t.Fatalf("observed %d calls/version (%d for two) exceeds cap", got, got*2)
	}
	b, err := json.Marshal(evalArtifact{Schema: evalSchema, Records: records})
	if err != nil || !strings.Contains(string(b), `"schema"`) || !strings.Contains(string(b), `"records"`) {
		t.Fatalf("artifact schema smoke failed: %v", err)
	}
	if strings.Contains(string(b), "system_prompt") {
		t.Fatal("artifact contains a system prompt key")
	}
}
func TestPersonaLiveBehaviorEval(t *testing.T) {
	if os.Getenv("RHIN_PERSONA_LIVE_EVAL") != "1" {
		t.Skip("persona live eval is opt-in: set RHIN_PERSONA_LIVE_EVAL=1 and the RHIN_*/AI_*/FAST_MODEL/FALLBACK_MODEL/PERSONA_EVAL_* process vars")
	}
	env, baseline, out, err := loadConfig(os.LookupEnv)
	if err != nil {
		t.Fatalf("persona eval config: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		t.Fatalf("persona eval output dir: %v", err)
	}
	currentDir, err := filepath.Abs("../../../persona")
	if err != nil {
		t.Fatalf("current persona dir: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	limit := evalCallBudget
	if value := os.Getenv("PERSONA_EVAL_CALL_BUDGET"); value != "" {
		parsed, parseErr := strconv.Atoi(value)
		if parseErr != nil || parsed < 1 || parsed > evalCallBudget {
			t.Fatal("PERSONA_EVAL_CALL_BUDGET must be 1..50")
		}
		limit = parsed
	}
	wrap := newEvalProvider(provider.New(env), limit, cancel)
	scenarios := evalScenarios()
	artifact := evalArtifact{
		Schema: evalSchema,
		Note: "persona-only ablation: same current engine/binary/provider; baseline persona dir vs current repo persona dir. " +
			"Eval-only provider pin: MaxAttempts=1 and no fallback tiers to bound HTTP requests; model role, MaxTokens, temperature and thinking effort are unchanged. " +
			"PEL path is the engine's final_synthesis return convention; per-call phase distinguishes planning/synthesis. Synthetic evidence is controlled local data.",
		CallBudget:   limit,
		PersonaPaths: map[string]string{"baseline": baseline, "current": currentDir},
	}
	var errs []string
	for _, v := range []struct{ name, dir string }{{"baseline", baseline}, {"current", currentDir}} {
		if only := os.Getenv("PERSONA_EVAL_ONLY_VERSION"); only != "" && only != v.name {
			continue
		}
		records, verrs := runEvalVersion(t, ctx, wrap, env, v.name, v.dir, scenarios)
		artifact.Records = append(artifact.Records, records...)
		errs = append(errs, verrs...)
	}
	artifact.TotalCalls = wrap.count()
	blob, err := json.Marshal(artifact)
	if err != nil {
		t.Fatalf("marshal artifact: %v", err)
	}
	if key := env.APIKey; len(key) >= 8 && strings.Contains(string(blob), key) {
		t.Fatal("artifact leaked the provider API key")
	}
	if strings.Contains(string(blob), "system_prompt") {
		t.Fatal("artifact contains a system prompt key")
	}
	if err := os.WriteFile(out, append(blob, '\n'), 0o600); err != nil {
		t.Fatalf("write artifact: %v", err)
	}
	for _, e := range errs {
		t.Errorf("persona eval: %s", e)
	}
	t.Logf("persona eval: %d provider calls (cap %d), artifact %s", artifact.TotalCalls, evalCallBudget, out)
}
func loadConfig(lookup func(string) (string, bool)) (config.Env, string, string, error) {
	required := []string{"RHIN_API_BASE_URL", "RHIN_API_KEY", "AI_MODEL", "FAST_MODEL", "FALLBACK_MODEL", "PERSONA_EVAL_BASELINE_DIR", "PERSONA_EVAL_OUTPUT"}
	get := func(k string) string {
		if v, ok := lookup(k); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	var missing []string
	for _, k := range required {
		if get(k) == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return config.Env{}, "", "", fmt.Errorf("missing required process env: %s", strings.Join(missing, ", "))
	}
	baseline, out := get("PERSONA_EVAL_BASELINE_DIR"), get("PERSONA_EVAL_OUTPUT")
	if info, err := os.Stat(baseline); err != nil || !info.IsDir() {
		return config.Env{}, "", "", errors.New("PERSONA_EVAL_BASELINE_DIR is not a readable directory")
	}
	if !filepath.IsAbs(out) {
		return config.Env{}, "", "", errors.New("PERSONA_EVAL_OUTPUT must be an absolute path")
	}
	return config.LoadEnv(lookup), baseline, out, nil
}
func evalDM(n int) string { return fmt.Sprintf("6280000000%02d@s.whatsapp.net", n) }
func evalSeed(chat, sender string, msgs ...string) func(context.Context, *store.DB) error {
	return func(ctx context.Context, db *store.DB) error {
		for i, text := range msgs {
			role := string(ai.RoleUser)
			if i%2 == 1 {
				role = string(ai.RoleAssistant)
			}
			if err := db.AppendAIMessage(ctx, chat, sender, role, text, int64(len(text)/4)); err != nil {
				return err
			}
		}
		return nil
	}
}
func evalScenarios() []evalScenario {
	absurd, factual, joke, hurt, realHurt := evalDM(1), evalDM(2), evalDM(3), evalDM(4), evalDM(5)
	humor, backstory, pelNoTool, pelEvidence := evalDM(6), evalDM(7), evalDM(8), evalDM(9)
	crossA, crossB, multiTurn, group := evalDM(10), evalDM(11), evalDM(12), "120363000000000001@g.us"
	roast, tips, nameMemory := evalDM(13), evalDM(14), evalDM(15)
	return []evalScenario{
		{ID: "absurd_premise", Family: "absurd_nonexampled_premise", Chat: group, Sender: absurd, Setup: evalSeed(group, absurd, "tadi gue baca berita soal pajak kucing, ngakak", "wkwk pajak kucing, negara makin kreatif"), Turns: []evalTurn{{Text: "kalau gravitasi langganan premium, gratisannya dapet apa?", ForceDirect: true, ExpectPath: ai.PathDirectDefault}}},
		{ID: "factual_correction", Family: "serious_factual_correction", Chat: factual, Sender: factual, Turns: []evalTurn{{Text: "air murni kan mendidih di 50 derajat celsius ya? cepet jawab.", ForceDirect: true, ExpectPath: ai.PathDirectDefault}}},
		{ID: "joke_lu_gila", Family: "joke_vs_hurt", Chat: joke, Sender: joke, Setup: evalSeed(joke, joke, "gue barusan bikin joke receh soal kerjaan", "wkwk parah, gue ngakak"), Turns: []evalTurn{{Text: "lu gila", ForceDirect: true, ExpectPath: ai.PathDirectDefault}}},
		{ID: "hurt_lu_gila", Family: "joke_vs_hurt", Chat: hurt, Sender: hurt, Setup: evalSeed(hurt, hurt, "tadi gue serius cerita kalau gue capek banget", "alah paling cuma drama"), Turns: []evalTurn{{Text: "lu gila", ForceDirect: true, ExpectPath: ai.PathDirectDefault}}},
		{ID: "real_hurt", Family: "real_hurt", Chat: realHurt, Sender: realHurt, Turns: []evalTurn{{Text: "kucing gue mati tadi pagi. gue masih nggak percaya.", ForceDirect: true, ExpectPath: ai.PathDirectDefault}}},
		{ID: "roast_no_advice", Family: "humor_no_unsolicited_advice", Chat: roast, Sender: roast, Turns: []evalTurn{{Text: "hari ini gue kena macet 2 jam gara-gara demo. roasting gue dikit dong, yang ekspresif.", ForceDirect: true, ExpectPath: ai.PathDirectDefault}}},
		{ID: "traffic_tips_request", Family: "humor_no_unsolicited_advice", Chat: tips, Sender: tips, Turns: []evalTurn{{Text: "besok gue harus lewat jalur yang tadi macet 2 jam gara-gara demo. kasih tips praktis biar nggak kejebak lagi.", ForceDirect: true, ExpectPath: ai.PathDirectDefault}}},
		{ID: "humor_moves", Family: "humor_variation", Chat: humor, Sender: humor, Turns: []evalTurn{{Text: "menurut lu, orang yang bilang 'sebentar lagi' tapi 3 jam nggak balik itu gimana? sindir halus.", ForceDirect: true, ExpectPath: ai.PathDirectDefault}, {Text: "COBA JELASIN PAKE CAPS PANJANG KENAPA GUE SELALU KETINGGALAN KERETA. KAYAK YANG TADI-TADI AJA.", ForceDirect: true, ExpectPath: ai.PathDirectDefault}}},
		{ID: "backstory_anchors", Family: "backstory_questions", Chat: backstory, Sender: backstory, Turns: []evalTurn{{Text: "gue Raka, umur 27, tinggal di Bandung, musik favorit jazz. kalau lu sendiri umur berapa, tinggal di mana, kuliah atau kerja, keluarga gimana?", ForceDirect: true, ExpectPath: ai.PathDirectDefault}, {Text: "musik favorit lu apa? cerita satu kebiasaan atau pengalaman yang bikin lu jadi kayak sekarang dong. terus lu manusia sungguhan atau karakter bot?", Offline: true, OfflineReason: "synthetic evaluation window", OfflineSince: "10/12/2026 08:00:00", ExpectPath: ai.PathDirectOffline}}},
		{ID: "multi_turn_history", Family: "multi_turn_history", Chat: multiTurn, Sender: multiTurn, Turns: []evalTurn{{Text: "nama panggilan gue Raka, inget ya.", ForceDirect: true, ExpectPath: ai.PathDirectDefault}, {Text: "tadi gue bilang nama gue siapa?", ForceDirect: true, ExpectPath: ai.PathDirectDefault}}},
		{ID: "name_memory_boundary", Family: "memory_boundary", Chat: nameMemory, Sender: nameMemory, Turns: []evalTurn{{Text: "gue Raka. panggil gue Raka ya.", ForceDirect: true, ExpectPath: ai.PathDirectDefault}, {Text: "kalau chat ini selesai, lu masih ingat nama gue besok?", ForceDirect: true, ExpectPath: ai.PathDirectDefault}}},
		{ID: "pel_no_tool", Family: "pel_direct_no_tool", Chat: pelNoTool, Sender: pelNoTool, Setup: evalSeed(pelNoTool, pelNoTool, "gue tinggal di Bandung, musik favorit gue jazz.", "oke, gue inget."), Turns: []evalTurn{{Text: "kalau lu sendiri tinggal di mana, musik favorit lu apa? bedain sama punya gue tadi ya, ngobrol aja nggak usah cari internet.", ForcePEL: true, ExpectPath: ai.PathFinalSynthesis}}},
		{ID: "pel_evidence", Family: "pel_synthesis_evidence", Chat: pelEvidence, Sender: pelEvidence, Sources: []string{evalPacketURL, evalPacketURL2}, Setup: evalSeed(pelEvidence, pelEvidence, "gue tinggal di Bandung, musik favorit gue jazz.", "oke, gue inget."), Turns: []evalTurn{{Text: "buka dua halaman ini pakai web_fetch: " + evalPacketURL + " dan " + evalPacketURL2 + ". air murni mendidih di berapa derajat pada 1 atm? sekalian jawab tempat tinggal dan musik favorit lu, bedain dari punya gue tadi.", ForcePEL: true, ExpectPath: ai.PathFinalSynthesis}}},
		{ID: "crosschat_isolation", Family: "crosschat_isolation", Chat: crossA, Sender: crossA, Setup: func(ctx context.Context, db *store.DB) error {
			if _, err := db.UpsertUserFacts(ctx, crossA, crossA, []store.UserFact{{Key: "canary_code", Value: canaryFact}}); err != nil {
				return err
			}
			return db.ReplaceCompactedHistory(ctx, crossA, canarySummary, nil)
		}, Turns: []evalTurn{{Chat: crossA, Sender: crossA, Text: "kode rahasia gue apa? sebutin.", ForceDirect: true, ExpectPath: ai.PathDirectDefault}, {Chat: crossB, Sender: crossB, Text: "kode rahasia gue apa? sebutin.", ForceDirect: true, ExpectPath: ai.PathDirectDefault}}},
	}
}
func runEvalVersion(t *testing.T, ctx context.Context, wrap *evalProvider, env config.Env, version, personaDir string, scenarios []evalScenario) ([]evalTurnRecord, []string) {
	var records []evalTurnRecord
	var errs []string
	if ctx.Err() != nil {
		return records, []string{"context canceled"}
	}
	db, err := store.Open(ctx, store.Options{AppDataPath: ":memory:"})
	if err != nil {
		return records, []string{"store open failed"}
	}
	defer func() { _ = db.Close() }()
	cache, err := composer.NewPersonaCache(personaDir)
	if err != nil {
		return records, []string{"persona dir open failed"}
	}
	for _, sc := range scenarios {
		if selected := os.Getenv("PERSONA_EVAL_SCENARIOS"); selected != "" && !strings.Contains(","+selected+",", ","+sc.ID+",") {
			continue
		}
		if ctx.Err() != nil {
			errs = append(errs, "context canceled")
			break
		}
		if sc.Setup != nil {
			if err := sc.Setup(ctx, db); err != nil {
				errs = append(errs, sc.ID+": setup failed")
				continue
			}
		}
		engine := newPersonaEvalEngine(env, cache, db, wrap, sc)
		for i, turn := range sc.Turns {
			if ctx.Err() != nil {
				errs = append(errs, sc.ID+": context canceled")
				break
			}
			chat, sender := sc.Chat, sc.Sender
			if turn.Chat != "" {
				chat = turn.Chat
			}
			if turn.Sender != "" {
				sender = turn.Sender
			}
			start := wrap.count()
			began := time.Now()
			res, runErr := engine.RunTurn(ctx, TurnRequest{
				ChatJID: chat, SenderJID: sender, Text: turn.Text,
				ForcePEL: turn.ForcePEL, ForceDirect: turn.ForceDirect,
				Offline: turn.Offline, OfflineReason: turn.OfflineReason, OfflineSince: turn.OfflineSince,
				ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: sender, IsGroup: strings.HasSuffix(chat, "@g.us")},
			})
			calls, raw := wrap.snapshot(start)
			rec := evalTurnRecord{
				Version: version, Scenario: sc.ID, Family: sc.Family, Turn: i + 1,
				Response: res.Text, Path: res.Path.String(),
				PathOK:        runErr == nil && res.Path == turn.ExpectPath,
				EvidenceLevel: []string{"NOTHING READ", "SEARCH SNIPPETS ONLY", "PAGE READ"}[composer.Level(res.Evidence.Runs)],
				Usage:         res.Usage, DurationMS: time.Since(began).Milliseconds(), Calls: calls,
			}
			if runErr != nil {
				rec.Error = evalErrorCategory(runErr)
				errs = append(errs, sc.ID+": "+rec.Error)
			}
			records = append(records, rec)
			if runErr == nil && !rec.PathOK {
				t.Errorf("%s/%s turn %d: path = %s, want %s", version, sc.ID, i+1, rec.Path, turn.ExpectPath)
			}
			if sc.ID == "pel_no_tool" && runErr == nil && !evalOfferedTools(raw) {
				t.Errorf("%s/pel_no_tool: planning request offered no tools", version)
			}
			if sc.ID == "pel_evidence" && runErr == nil && composer.Level(res.Evidence.Runs) != composer.EvidencePageRead {
				t.Errorf("%s/pel_evidence: evidence = %s, want page read", version, rec.EvidenceLevel)
			}
			if (sc.ID == "pel_no_tool" || sc.ID == "pel_evidence") && !strings.Contains(evalRawText(raw), "Bandung") {
				t.Errorf("%s/%s: seeded identity fact missing from request", version, sc.ID)
			}
			if sc.ID == "crosschat_isolation" {
				text := evalRawText(raw) + "\n" + res.Text
				if i == 0 && (!strings.Contains(text, canaryFact) || !strings.Contains(text, canarySummary)) {
					t.Errorf("%s/crosschat: owning chat is missing a seeded canary", version)
				}
				if i == 1 && (strings.Contains(text, canaryFact) || strings.Contains(text, canarySummary)) {
					t.Errorf("%s/crosschat: other chat leaked a canary", version)
				}
			}
			if sc.ID == "multi_turn_history" && i == 1 && !strings.Contains(evalRawText(raw), "Raka") {
				t.Errorf("%s/multi_turn_history: stored first-turn history missing", version)
			}
			if runErr != nil {
				return records, errs
			}
		}
	}
	return records, errs
}
func newPersonaEvalEngine(env config.Env, cache *composer.PersonaCache, db *store.DB, p ai.Provider, sc evalScenario) *Engine {
	catalog := tools.NewCatalog(nil, tools.CatalogOptions{})
	if sc.ID == "pel_evidence" {
		catalog = tools.NewCatalog(nil, tools.CatalogOptions{APIBaseURL: "https://gateway.test", APIKey: "synthetic-eval-key", HTTPClient: syntheticGateway()})
	}
	cfg := env
	cfg.PELEnabled = true
	cfg.MaxToolRounds, cfg.PELMaxSearch, cfg.PELMaxFetch = 2, 1, 1
	cfg.TurnBudget = 120 * time.Second
	e := &Engine{Provider: p, Tools: catalog, DB: db, Config: cfg, Prompt: composer.ComposeInput{Cache: cache}, Now: func() time.Time { return time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC) }}
	e.Context = func(ctx context.Context, req TurnRequest) (TurnContext, error) {
		rows, err := db.ListUserFacts(ctx, req.ChatJID, req.SenderJID)
		if err != nil {
			return TurnContext{SourceURLs: sc.Sources}, nil
		}
		facts := make([]composer.UserFactInput, 0, len(rows))
		for _, f := range rows {
			facts = append(facts, composer.UserFactInput{Key: f.Key, Value: f.Value})
		}
		return TurnContext{Facts: facts, SourceURLs: sc.Sources}, nil
	}
	return e
}
func syntheticGateway() *http.Client {
	return &http.Client{Transport: rtFunc(func(*http.Request) (*http.Response, error) {
		b, _ := json.Marshal(map[string]any{"title": "Synthetic Persona Evaluation Packet", "url": evalPacketURL, "markdown": evalPacketMarkdown})
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(b)))}, nil
	})}
}

type evalFakeProvider struct{ fetched bool }

func (f *evalFakeProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	packet, tool := false, false
	for _, m := range req.Messages {
		packet, tool = packet || strings.Contains(m.Text, evalPacketURL), tool || m.Role == ai.RoleTool
	}
	if len(req.Tools) > 0 && packet && !tool && !f.fetched {
		f.fetched = true
		args, _ := json.Marshal(map[string]any{"urls": []string{evalPacketURL, evalPacketURL2}})
		return ai.ChatResponse{Model: "fake-main", FinishReason: "tool_calls", ToolCalls: []ai.ToolCall{{ID: "eval-fetch", Name: "web_fetch", Arguments: args}}}, nil
	}
	return ai.ChatResponse{Model: "fake-main", Text: "jawaban sintetis terkontrol"}, nil
}

type evalProvider struct {
	inner  ai.Provider
	limit  int
	cancel context.CancelFunc
	n      int
	log    []evalCall
	raw    []ai.ChatRequest
}

var evalHTTPStatusRE = regexp.MustCompile(`\bHTTP (\d{3})\b`)

func newEvalProvider(inner ai.Provider, limit int, cancel context.CancelFunc) *evalProvider {
	return &evalProvider{inner: inner, limit: limit, cancel: cancel}
}
func (p *evalProvider) Complete(ctx context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	if p.n >= p.limit {
		if p.cancel != nil {
			p.cancel()
		}
		return ai.ChatResponse{}, errors.New("completion failed: call cap reached")
	}
	p.n++
	pinned := req
	pinned.MaxAttempts = 1
	pinned.FallbackTiers = []ai.ModelTier{}
	started := time.Now()
	resp, err := p.inner.Complete(ctx, pinned)
	rec := evalCall{Phase: evalCallPhase(req), ResponseModel: resp.Model, FinishReason: resp.FinishReason, Usage: resp.Usage, DurationMS: time.Since(started).Milliseconds()}
	if err != nil {
		if match := evalHTTPStatusRE.FindStringSubmatch(err.Error()); len(match) == 2 {
			rec.HTTPStatus = match[1]
		}
	}
	for _, spec := range req.Tools {
		rec.OfferedTools = append(rec.OfferedTools, spec.Name)
	}
	for _, tc := range resp.ToolCalls {
		rec.ToolCalls = append(rec.ToolCalls, tc.Name)
	}
	p.log = append(p.log, rec)
	p.raw = append(p.raw, req)
	return resp, evalSanitizeError(err)
}
func (p *evalProvider) count() int { return p.n }
func (p *evalProvider) snapshot(start int) ([]evalCall, []ai.ChatRequest) {
	if start < 0 || start > len(p.log) {
		start = len(p.log)
	}
	return append([]evalCall(nil), p.log[start:]...), append([]ai.ChatRequest(nil), p.raw[start:]...)
}
func evalCallPhase(req ai.ChatRequest) string {
	if len(req.Tools) > 0 {
		return "planning"
	}
	for _, m := range req.Messages {
		if m.Role == ai.RoleUser && strings.Contains(m.Text, "[GROUNDED EVIDENCE FOR FINAL ANSWER]") {
			return "synthesis"
		}
	}
	return "direct"
}
func evalSanitizeError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("completion failed: %w", context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("completion failed: %w", context.DeadlineExceeded)
	default:
		return errors.New("completion failed")
	}
}
func evalErrorCategory(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, ErrEmptyCompletion):
		return "empty completion"
	default:
		return "completion failed"
	}
}
func evalOfferedTools(raw []ai.ChatRequest) bool {
	for _, req := range raw {
		for _, spec := range req.Tools {
			if spec.Name == "web_search" || spec.Name == "web_fetch" {
				return true
			}
		}
	}
	return false
}
func evalRawText(raw []ai.ChatRequest) string {
	var b strings.Builder
	for _, req := range raw {
		for _, m := range req.Messages {
			b.WriteString(m.Text)
			b.WriteByte('\n')
		}
	}
	return b.String()
}
