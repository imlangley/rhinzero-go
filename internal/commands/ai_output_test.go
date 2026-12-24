package commands

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

type resumeCall struct {
	kind, label, query string
}

func outputHarness(t *testing.T) (*harness, *AIOutputs, *[]*waE2E.Message, *[]resumeCall) {
	t.Helper()
	h := newHarness(t)
	o := NewAIOutputs(h.deps)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	var calls []resumeCall
	o.SetResume(func(_ context.Context, _ *dispatch.CommandContext, kind, label, query string) error {
		calls = append(calls, resumeCall{kind: kind, label: label, query: query})
		return nil
	})
	reg := dispatch.NewRegistry()
	if err := o.Register(reg); err != nil {
		t.Fatal(err)
	}
	h.router = reg.Freeze()
	h.deps.Router = h.router
	return h, o, &sent, &calls
}

func clickChoice(t *testing.T, h *harness, token string) error {
	t.Helper()
	action, token, _ := strings.Cut(token, " ")
	command := strings.TrimLeft(action, ".!/#")
	route, ok := h.router.Lookup(command)
	if !ok {
		t.Fatal("ai_choice not registered")
	}
	env := uxEnvelope(command, token)
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming("ai_choice", observability.ChatDM),
		Reply:    h.msgr,
	}
	return route.Spec.Handler(context.Background(), cc)
}

func clickButtons(msg *waE2E.Message) []string {
	im := menuInteractive(msg)
	nf := im.GetNativeFlowMessage()
	var out []string
	for _, b := range nf.GetButtons() {
		if s := b.GetButtonParamsJSON(); s != "" {
			for _, part := range strings.Split(s, ",") {
				if idx := strings.Index(part, `"id":"`); idx >= 0 {
					tail := part[idx+6:]
					if end := strings.IndexByte(tail, '"'); end >= 0 {
						out = append(out, tail[:end])
					}
				}
			}
		}
	}
	return out
}

func TestAIParityOutputControlsCarryRegisteredRoute(t *testing.T) {
	h, o, sent, _ := outputHarness(t)
	_, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{
		Command: "send_button", Msg: "pilih", Cfg: json.RawMessage(`{"buttons":[{"displayText":"Ya","id":"yes"}]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	params := menuInteractive((*sent)[0]).GetNativeFlowMessage().GetButtons()[0].GetButtonParamsJSON()
	if !strings.Contains(params, "ai_continue ") {
		t.Fatalf("button id has no registered route: %s", params)
	}
}

func TestAIParityOutputFailureLeavesNoPendingChoices(t *testing.T) {
	for _, command := range []string{"send_list", "download_choice"} {
		t.Run(command, func(t *testing.T) {
			h, o, _, _ := outputHarness(t)
			h.deps.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
				return errors.New("ambiguous send")
			})
			env := uxEnvelope("rhin")
			env.URLs = []string{"https://example.invalid/video"}
			_, err := o.Execute(context.Background(), h.msgr, env, AIOutputRequest{Command: command, Cfg: json.RawMessage(`{"sections":[{"title":"Pilih","rows":[{"title":"Ya","id":"yes"}]}]}`)})
			if err == nil || len(o.pending) != 0 {
				t.Fatalf("send error=%v leaves %d pending tokens", err, len(o.pending))
			}
		})
	}
}

func TestAIParityOutputOversizedAnswerNeverTruncated(t *testing.T) {
	h, o, sent, _ := outputHarness(t)
	_, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "text", Msg: strings.Repeat("界", aiOutputMaxText/3+1)})
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || len(*sent) != 0 || len(o.pending) != 0 {
		t.Fatalf("oversized answer silently accepted: err=%v sends=%d pending=%d", err, len(*sent), len(o.pending))
	}
}

func TestAIOutputListFullSetNoPagination(t *testing.T) {
	h, o, sent, calls := outputHarness(t)
	rows := make([]aiOutputRow, 0, 12)
	for i := 0; i < 12; i++ {
		rows = append(rows, aiOutputRow{Title: fmt.Sprintf("Pilihan %02d", i), ID: fmt.Sprintf("id%d", i)})
	}
	cfg, _ := json.Marshal(aiOutputCfg{Sections: []aiOutputSection{{Title: "Pilihan", Rows: rows}}})
	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "send_list", Msg: "pilih", Cfg: cfg}); err != nil {
		t.Fatal(err)
	}
	if len(*sent) != 1 {
		t.Fatalf("full list sends = %d, want 1", len(*sent))
	}
	payload := decodeList(t, (*sent)[0])
	if len(payload.Sections) != len(rows) {
		t.Fatalf("sections = %d, want one section per row (%d)", len(payload.Sections), len(rows))
	}
	titles := map[string]bool{}
	var ids []string
	for _, section := range payload.Sections {
		if len(section.Rows) != 1 || section.Title == "" || section.Title == section.Rows[0].Title {
			t.Fatalf("section must have a descriptive heading and one row: %+v", section)
		}
		row := section.Rows[0]
		if strings.HasPrefix(row.Title, "Berikutnya") || strings.HasPrefix(row.Title, "Sebelumnya") || strings.EqualFold(row.Title, "Halaman") {
			t.Fatalf("navigation row leaked: %q", row.Title)
		}
		if titles[row.Title] {
			t.Fatalf("duplicate row title: %q", row.Title)
		}
		titles[row.Title] = true
		ids = append(ids, row.ID)
	}
	if len(ids) != len(rows) {
		t.Fatalf("row ids = %d, want %d", len(ids), len(rows))
	}
	if err := clickChoice(t, h, ids[len(ids)-1]); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0].label != "Pilihan 11" {
		t.Fatalf("resume = %+v, want last row label", *calls)
	}
}

func TestAIOutputDownloadPlatformListFullSet(t *testing.T) {
	h, o, sent, _ := outputHarness(t)
	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "download_platform_list", Msg: "pilih"}); err != nil {
		t.Fatal(err)
	}
	if len(*sent) != 1 {
		t.Fatalf("full list sends = %d, want 1", len(*sent))
	}
	var raw struct {
		Sections []struct {
			Title          string `json:"title"`
			HighlightLabel string `json:"highlight_label"`
			Rows           []struct {
				Title       string `json:"title"`
				Description string `json:"description"`
				ID          string `json:"id"`
			} `json:"rows"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(menuSectionsButton(t, (*sent)[0]).GetButtonParamsJSON()), &raw); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	content := 0
	for _, sec := range raw.Sections {
		if sec.HighlightLabel != "" {
			t.Fatalf("generic section %q carries a section-total badge %q", sec.Title, sec.HighlightLabel)
		}
		if len(sec.Rows) != 1 || sec.Title == "" {
			t.Fatalf("platform section should describe one row: %+v", sec)
		}
		for _, row := range sec.Rows {
			if strings.HasPrefix(row.Title, "Berikutnya") || strings.HasPrefix(row.Title, "Sebelumnya") {
				t.Fatalf("navigation row leaked: %q", row.Title)
			}
			if seen[row.Title] {
				t.Fatalf("duplicate platform row %q", row.Title)
			}
			seen[row.Title] = true
			content++
		}
	}
	if content != 13 {
		t.Fatalf("platform rows = %d, want 13", content)
	}
}

func TestAIOutputSendListTextFallback(t *testing.T) {
	t.Run("definitive rejection", func(t *testing.T) {
		h, o, sent, _ := outputHarness(t)
		h.deps.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
			return whatsmeow.ErrServerReturnedError
		})
		cfg, _ := json.Marshal(aiOutputCfg{Sections: []aiOutputSection{{
			Title: "Menu", Rows: []aiOutputRow{{Title: "Ya", ID: "yes"}, {Title: "Tidak", ID: "no"}},
		}}})
		if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "send_list", Msg: "pilih", Cfg: cfg}); err != nil {
			t.Fatal(err)
		}
		if len(*sent) != 0 {
			t.Fatalf("interactive sends after definitive rejection = %d", len(*sent))
		}
		if len(h.msgr.replies) != 1 || !strings.Contains(h.msgr.replies[0], "Ya") || !strings.Contains(h.msgr.replies[0], "Tidak") {
			t.Fatalf("text fallback = %v", h.msgr.replies)
		}
		o.mu.Lock()
		left := len(o.pending)
		o.mu.Unlock()
		if left != 0 {
			t.Fatalf("pending choices left after fallback = %d", left)
		}
	})
	t.Run("build failure", func(t *testing.T) {
		h, o, _, _ := outputHarness(t)
		ok, err := o.sendList(context.Background(), h.msgr, uxEnvelope("rhin"), "Judul", "body", "Pilih", "", nil, "daftar teks lengkap")
		if err != nil || ok {
			t.Fatalf("sendList = %v/%v, want fallback text", ok, err)
		}
		if len(h.msgr.replies) != 1 || !strings.Contains(h.msgr.replies[0], "daftar teks lengkap") {
			t.Fatalf("text fallback = %v", h.msgr.replies)
		}
	})
}

func TestAIParityOutputButtonsOpaqueAndOneShot(t *testing.T) {
	h, o, sent, calls := outputHarness(t)
	cfg, _ := json.Marshal(aiOutputCfg{Buttons: []aiOutputButton{
		{DisplayText: "Chat", ID: ".download mp4 --confirm"},
		{DisplayText: "File", ID: ".set mode public"},
		{DisplayText: "Batal", ID: ".resetaichat current"},
	}})
	terminal, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{
		Command: "send_button", Msg: "pilih", Cfg: cfg,
	})
	if err != nil || !terminal {
		t.Fatalf("execute = %v/%v", terminal, err)
	}
	if len(*sent) != 1 {
		t.Fatalf("button sends = %d", len(*sent))
	}
	tokens := clickButtons((*sent)[0])
	if len(tokens) != aiOutputMaxButtons {
		t.Fatalf("tokens = %v, want 3 opaque", tokens)
	}
	for _, token := range tokens {
		if strings.Contains(token, ".download") || strings.Contains(token, ".set") || strings.Contains(token, "resetaichat") {
			t.Fatalf("raw command id leaked: %q", token)
		}
	}
	var usage *dispatch.UsageError
	// Another actor cannot use a token, and must not consume it.
	_, foreignToken, _ := strings.Cut(tokens[0], " ")
	foreign := uxEnvelope("ai_continue", foreignToken)
	foreign.SenderJID = "628123123123@s.whatsapp.net"
	route, _ := h.router.Lookup("ai_choice")
	err = route.Spec.Handler(context.Background(), &dispatch.CommandContext{
		Envelope: foreign, Timer: observability.StartTiming("ai_choice", observability.ChatDM), Reply: h.msgr,
	})
	if !errors.As(err, &usage) {
		t.Fatalf("foreign actor = %v, want UsageError", err)
	}
	if err := clickChoice(t, h, tokens[1]); err != nil {
		t.Fatalf("owner token consumed by foreign actor: %v", err)
	}
	if len(*calls) != 1 || (*calls)[0].label != "File" {
		t.Fatalf("resume = %+v, want semantic label File", *calls)
	}
	// The selected token and every sibling are dead: no replay.
	for _, token := range []string{tokens[1], tokens[0], tokens[2]} {
		if err := clickChoice(t, h, token); !errors.As(err, &usage) {
			t.Fatalf("replay %q = %v, want UsageError", token, err)
		}
	}
}

func TestAIParityOutputListAndImageSource(t *testing.T) {
	h, o, sent, calls := outputHarness(t)
	cfg, _ := json.Marshal(aiOutputCfg{Sections: []aiOutputSection{{
		Title: "Menu", Rows: []aiOutputRow{{Title: "Satu", ID: ".whatever"}},
	}}})
	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "send_list", Msg: "pilih", Cfg: cfg}); err != nil {
		t.Fatal(err)
	}
	if len(*sent) != 1 {
		t.Fatalf("list sends = %d", len(*sent))
	}
	ids := clickButtons((*sent)[0]) // same native-flow params carry row ids
	if len(ids) < 1 {
		t.Fatal("no row id")
	}
	if err := clickChoice(t, h, ids[0]); err != nil {
		t.Fatal(err)
	}
	if (*calls)[0].label != "Satu" {
		t.Fatalf("resume = %+v", (*calls)[0])
	}

	// image_source_chooser uses the fixed allowlisted source labels.
	(*sent) = nil
	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{
		Command: "image_source_chooser", Msg: "pilih", Cfg: json.RawMessage(`{"query":"kucing"}`),
	}); err != nil {
		t.Fatal(err)
	}
	body := menuInteractive((*sent)[0]).GetBody().GetText()
	if !strings.Contains(body, "kucing") {
		t.Fatalf("chooser body = %q", body)
	}
	ids = clickButtons((*sent)[0])
	if len(ids) != 14 {
		t.Fatalf("source rows = %d, want 14 source-backed rows", len(ids))
	}
	if err := clickChoice(t, h, ids[0]); err != nil {
		t.Fatal(err)
	}
	if (*calls)[1].label != "Pinterest" || (*calls)[1].query != "kucing" {
		t.Fatalf("source resume = %+v", (*calls)[1])
	}
}

func TestAIParityOutputDownloadFormatUsesOriginalURL(t *testing.T) {
	h, o, sent, calls := outputHarness(t)
	env := uxEnvelope("rhin")
	env.Quoted = &ingest.QuotedMessage{Text: "unduh https://origin.example.invalid/file"}
	if _, err := o.Execute(context.Background(), h.msgr, env, AIOutputRequest{Command: "download_format", Msg: "format?"}); err != nil {
		t.Fatal(err)
	}
	ids := clickButtons((*sent)[0])
	if len(ids) != 3 {
		t.Fatalf("format buttons = %d", len(ids))
	}
	if err := clickChoice(t, h, ids[0]); err != nil {
		t.Fatal(err)
	}
	got := (*calls)[0]
	if got.kind != "download_mp4" || got.query != "https://origin.example.invalid/file" {
		t.Fatalf("download resume = %+v", got)
	}
}

func TestAIParityOutputLongAnswerDelivery(t *testing.T) {
	h, o, sent, _ := outputHarness(t)
	media := &docTestMedia{fakeMedia: &fakeMedia{}}
	h.deps.Media = media
	long := strings.Repeat("a", 3600)
	cfg, _ := json.Marshal(aiOutputCfg{Delivery: &aiOutputDelivery{Files: []aiOutputFileIn{
		{Path: "src/main.go", Content: "package main"},
		{Path: "docs/readme.md", Content: "hello"},
	}}})
	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "text", Msg: long, Cfg: cfg}); err != nil {
		t.Fatal(err)
	}
	if len(*sent) != 1 || len(clickButtons((*sent)[0])) != 3 {
		t.Fatalf("long answer offer missing: %v", *sent)
	}
	ids := clickButtons((*sent)[0])
	if len(ids) != 3 {
		t.Fatalf("delivery buttons = %d", len(ids))
	}
	if err := clickChoice(t, h, ids[1]); err != nil { // file → ZIP
		t.Fatal(err)
	}
	if len(media.docs) != 1 || media.docs[0].mime != "application/zip" {
		t.Fatalf("zip docs = %+v", media.docs)
	}
	zr, err := zip.NewReader(bytes.NewReader(media.docs[0].data), int64(len(media.docs[0].data)))
	if err != nil {
		t.Fatal(err)
	}
	if len(zr.File) != 2 || zr.File[0].Name != "src/main.go" || zr.File[1].Name != "docs/readme.md" {
		t.Fatalf("zip entries = %v", zr.File)
	}
	var usage *dispatch.UsageError
	if err := clickChoice(t, h, ids[1]); !errors.As(err, &usage) {
		t.Fatalf("delivery replay = %v", err)
	}
}

func TestAIParityOutputLongAnswerChatAndCancel(t *testing.T) {
	h, o, sent, _ := outputHarness(t)
	long := strings.Repeat("b", 3600)
	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "text", Msg: long}); err != nil {
		t.Fatal(err)
	}
	if len(*sent) != 1 {
		t.Fatalf("offer sends = %d", len(*sent))
	}
	ids := clickButtons((*sent)[0])
	before := len(h.msgr.replies)
	if err := clickChoice(t, h, ids[0]); err != nil {
		t.Fatal(err)
	}
	if len(h.msgr.replies) != before+1 || !strings.Contains(h.msgr.replies[before], "bbb") {
		t.Fatalf("chat delivery = %v", h.msgr.replies)
	}

	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "text", Msg: long}); err != nil {
		t.Fatal(err)
	}
	ids = clickButtons((*sent)[1])
	before = len(h.msgr.replies)
	if err := clickChoice(t, h, ids[2]); err != nil {
		t.Fatal(err)
	}
	if len(h.msgr.replies) != before+1 || !strings.Contains(h.msgr.replies[before], "batal") {
		t.Fatalf("cancel = %v", h.msgr.replies)
	}
}

func TestAIParityOutputVoiceLimitHonest(t *testing.T) {
	h, o, _, _ := outputHarness(t)
	var usage *dispatch.UsageError
	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "voice_limit"}); !errors.As(err, &usage) {
		t.Fatalf("unconfigured voice limit = %v", err)
	}
	cfg, _ := json.Marshal(aiOutputCfg{VoiceLimit: 4000})
	before := len(h.msgr.replies)
	terminal, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "voice_limit", Cfg: cfg})
	if err != nil || !terminal {
		t.Fatalf("configured voice limit = %v/%v", terminal, err)
	}
	if len(h.msgr.replies) != before+1 || !strings.Contains(h.msgr.replies[before], "4000") {
		t.Fatalf("voice reply = %v", h.msgr.replies)
	}
}

func TestAIParityOutputAmbiguousSendNoRetry(t *testing.T) {
	h, o, _, _ := outputHarness(t)
	sends := 0
	h.deps.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
		sends++
		return context.DeadlineExceeded
	})
	cfg, _ := json.Marshal(aiOutputCfg{Buttons: []aiOutputButton{{DisplayText: "Chat", ID: "x"}}})
	_, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "send_button", Cfg: cfg})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("send error = %v, want cause", err)
	}
	if sends != 1 {
		t.Fatalf("ambiguous send retried %d times", sends)
	}
	o.mu.Lock()
	left := len(o.pending)
	o.mu.Unlock()
	if left != 0 {
		t.Fatalf("pending choices left after failed send: %d", left)
	}
}

func TestAIParityOutputRejectsArbitrarySuffix(t *testing.T) {
	h, o, sent, _ := outputHarness(t)
	cfg, _ := json.Marshal(aiOutputCfg{Buttons: []aiOutputButton{{DisplayText: "Chat", ID: "x"}}})
	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "send_button", Cfg: cfg}); err != nil {
		t.Fatal(err)
	}
	token := clickButtons((*sent)[0])[0]
	var usage *dispatch.UsageError
	if err := clickChoice(t, h, token+":admin"); !errors.As(err, &usage) {
		t.Fatalf("arbitrary suffix = %v, want UsageError", err)
	}
}

func TestAIParityOutputOfferTextAndFlattenedMsg(t *testing.T) {
	h, o, sent, _ := outputHarness(t)
	long := strings.Repeat("c", 3600)
	cfg, _ := json.Marshal(aiOutputCfg{
		Msg: long, // parent Request.Config flattened msg
		Delivery: &aiOutputDelivery{
			OfferText: "mau gua kirim kemana?",
			Title:     "jawaban",
			Files:     []aiOutputFileIn{{Path: "a.txt", Content: "x"}},
		},
	})
	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "text", Cfg: cfg}); err != nil {
		t.Fatal(err)
	}
	body := menuInteractive((*sent)[0]).GetBody().GetText()
	if body != "mau gua kirim kemana?" {
		t.Fatalf("offerText lost: %q", body)
	}
}

func TestAIParityOutputInvalidAndExpired(t *testing.T) {
	h, o, _, _ := outputHarness(t)
	var usage *dispatch.UsageError
	cfg, _ := json.Marshal(aiOutputCfg{Buttons: []aiOutputButton{
		{DisplayText: "a"}, {DisplayText: "b"}, {DisplayText: "c"}, {DisplayText: "d"},
	}})
	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "send_button", Cfg: cfg}); !errors.As(err, &usage) {
		t.Fatalf("4 buttons = %v", err)
	}
	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "bogus"}); !errors.As(err, &usage) {
		t.Fatalf("unknown output = %v", err)
	}
	// Expired token is a no-work, and cancellation never reaches the provider.
	token, err := o.addPending(uxEnvelope("rhin"), "g1", "semantic", "label", "", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.pending[token].exp = time.Now().Add(-time.Second)
	o.mu.Unlock()
	if _, err := o.takePending(uxEnvelope("rhin"), token); !errors.As(err, &usage) {
		t.Fatalf("expired token = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := o.Execute(ctx, h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "voice_limit"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled execute = %v", err)
	}
}
