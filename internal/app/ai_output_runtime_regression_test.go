package app

// ai_output_runtime_regression_test.go — actual inbound evidence for the AI
// output surfaces the user actually receives: menu picker, generic list,
// long-answer Chat/File delivery, voice-limit refusal, the voice action child
// and smeme. Every case drives HandleInboundMessage with a scripted model tool
// call, a real handler/output builder and the lowest WA/interactive fake, then
// taps the id that was actually sent. These are evidence tests for the runtime
// wiring, not new features and not a claim of device rendering.

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/tts"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"golang.org/x/image/webp"
	"google.golang.org/protobuf/proto"
)

func outputRuntimeApp(t *testing.T) (*App, *captureReply, *bridgeMedia, *captureInteractive) {
	t.Helper()
	a, replies, media := bridgeApp(t)
	sender := &captureInteractive{}
	a.pending.cmdDeps.InteractiveSender = sender
	return a, replies, media, sender
}

// outputRuntimeButtonID reads the id a quick-reply button actually carried.
func outputRuntimeButtonID(t *testing.T, msg *waE2E.Message, index int) string {
	t.Helper()
	leaf, _ := ingest.UnwrapMessage(msg)
	buttons := leaf.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()
	if index >= len(buttons) {
		t.Fatalf("button %d missing (have %d)", index, len(buttons))
	}
	var params struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(buttons[index].GetButtonParamsJSON()), &params); err != nil {
		t.Fatalf("button params: %v", err)
	}
	if params.ID == "" {
		t.Fatal("button carried no id")
	}
	return params.ID
}

// outputRuntimeListRows reads the row ids a list message actually carried. A
// list with companion quick replies carries one extra "single_select" button
// first, so scan every native-flow button for the one with sections.
func outputRuntimeListRows(t *testing.T, msg *waE2E.Message) []string {
	t.Helper()
	ids, _ := outputRuntimeListRowsAndTitles(t, msg)
	return ids
}

func outputRuntimeListRowsAndTitles(t *testing.T, msg *waE2E.Message) (ids, titles []string) {
	t.Helper()
	leaf, _ := ingest.UnwrapMessage(msg)
	buttons := leaf.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()
	for _, button := range buttons {
		var params struct {
			Sections []struct {
				Rows []struct {
					Title string `json:"title"`
					ID    string `json:"id"`
				} `json:"rows"`
			} `json:"sections"`
		}
		if err := json.Unmarshal([]byte(button.GetButtonParamsJSON()), &params); err != nil {
			continue
		}
		for _, section := range params.Sections {
			for _, row := range section.Rows {
				ids = append(ids, row.ID)
				titles = append(titles, row.Title)
			}
		}
		if len(ids) > 0 {
			return ids, titles
		}
	}
	t.Fatalf("no list button with rows among %d buttons", len(buttons))
	return nil, nil
}

func outputRuntimeTap(a *App, id, chat, sender, msgID string) dispatch.Result {
	click := dmEvent(msgID, chat, sender, "")
	click.Message = &waE2E.Message{ButtonsResponseMessage: &waE2E.ButtonsResponseMessage{SelectedButtonID: proto.String(id)}}
	return a.HandleInboundMessage(context.Background(), click)
}

func outputRuntimeTapList(a *App, id, chat, sender, msgID string) dispatch.Result {
	click := dmEvent(msgID, chat, sender, "")
	click.Message = &waE2E.Message{ListResponseMessage: &waE2E.ListResponseMessage{
		SingleSelectReply: &waE2E.ListResponseMessage_SingleSelectReply{SelectedRowID: proto.String(id)},
	}}
	return a.HandleInboundMessage(context.Background(), click)
}

func outputRuntimeCommitted(t *testing.T, a *App, command string) int {
	t.Helper()
	n := 0
	for _, row := range passiveLedger(t, a) {
		if row.Command == command && row.Status == "committed" {
			n++
		}
	}
	return n
}

// TestAIOutputRuntimeMenuOffersOneInteractivePicker proves a model action_menu
// reaches the real menu handler and emits ONE complete interactive picker, not
// text plus a second bubble.
func TestAIOutputRuntimeMenuOffersOneInteractivePicker(t *testing.T) {
	a, replies, _, sender := outputRuntimeApp(t)
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_menu", `{}`))
	bridgeDispatch(t, a, dmEvent("menu-ai-1", passiveUser, passiveUser, "tampilkan menu"))

	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_menu") {
		t.Fatalf("menu action not offered: reqs=%d", len(p.reqs))
	}
	if len(sender.sent) != 1 {
		t.Fatalf("menu interactive sends = %d, want one", len(sender.sent))
	}
	if len(replies.texts) != 0 {
		t.Fatalf("menu emitted extra text bubbles: %q", replies.texts)
	}
	leaf, _ := ingest.UnwrapMessage(sender.sent[0])
	interactive := leaf.GetInteractiveMessage()
	if interactive == nil {
		t.Fatal("menu deliverable is not an interactive message")
	}
	if strings.TrimSpace(interactive.GetBody().GetText()) == "" {
		t.Fatal("menu picker body is empty")
	}
	rows := outputRuntimeListRows(t, sender.sent[0])
	if len(rows) < 2 || !strings.Contains(rows[0], ".menu ") {
		t.Fatalf("menu rows = %v, want command-backed categories", rows)
	}
	if got := passiveLedger(t, a); len(got) != 1 || got[0].Command != "rhin" || got[0].Status != "committed" {
		t.Fatalf("menu ledger=%+v; the zero-cost child must not add a lease", got)
	}
	if got := a.HandleInboundMessage(context.Background(), dmEvent("menu-ai-1", passiveUser, passiveUser, "tampilkan menu")); got != dispatch.ResultDuplicate {
		t.Fatalf("menu redelivery = %v", got)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("menu redelivery sent again: %d", len(sender.sent))
	}
}

// TestAIOutputRuntimeSendListOpaqueScopedOneShot proves a model list carries
// opaque one-shot ids, the selected row continues as the user's own text (never
// a model-supplied command), and a foreign or replayed tap has no second effect.
func TestAIOutputRuntimeSendListOpaqueScopedOneShot(t *testing.T) {
	a, replies, _, sender := outputRuntimeApp(t)
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_send_list",
		`{"msg":"pilih mau ngapain","buttonText":"Pilih","sections":[{"title":"Aksi","rows":[{"title":"Ubah mode","description":"jangan asal","id":".set mode public"},{"title":"Menu","id":"menu"}]}]}`))
	bridgeDispatch(t, a, dmEvent("list-ai-1", passiveUser, passiveUser, "kasih pilihan"))

	if len(sender.sent) != 1 || len(replies.texts) != 0 {
		t.Fatalf("list sends=%d text=%q", len(sender.sent), replies.texts)
	}
	rows := outputRuntimeListRows(t, sender.sent[0])
	if len(rows) != 2 {
		t.Fatalf("rows = %v", rows)
	}
	for _, id := range rows {
		if strings.Contains(id, ".set") || strings.Contains(id, "menu") || !strings.Contains(id, "ai_continue ") {
			t.Fatalf("model row id leaked as a command: %q", id)
		}
	}
	if got := outputRuntimeTapList(a, rows[0], passiveUser, passiveUser, "list-ai-click"); got != dispatch.ResultOK {
		t.Fatalf("list tap = %v", got)
	}
	if len(p.reqs) != 2 {
		t.Fatalf("provider completions = %d, want the continuation only", len(p.reqs))
	}
	if got := lastUserText(p.reqs[1]); !strings.Contains(got, "Ubah mode") || strings.Contains(got, ".set") || strings.Contains(got, "public") {
		t.Fatalf("continuation text = %q, want only the saved label", got)
	}
	if outputRuntimeCommitted(t, a, "set") != 0 {
		t.Fatal("model row id ran .set")
	}
	if len(replies.texts) != 1 || replies.texts[0] != p.text {
		t.Fatalf("continuation reply = %q", replies.texts)
	}
	if outputRuntimeCommitted(t, a, "ai_continue") != 1 {
		t.Fatalf("ai_continue leases = %d", outputRuntimeCommitted(t, a, "ai_continue"))
	}

	// A different funded sender can neither use nor consume the token.
	foreign := "628123123123@s.whatsapp.net"
	if _, err := a.Store.GetOrCreateProfile(context.Background(), foreign, "foreign"); err != nil {
		t.Fatalf("foreign profile: %v", err)
	}
	if err := a.Store.AddCredits(context.Background(), foreign, 10); err != nil {
		t.Fatalf("foreign credits: %v", err)
	}
	providerCalls, replyCount := len(p.reqs), len(replies.texts)
	if got := outputRuntimeTapList(a, rows[0], passiveUser, foreign, "list-ai-foreign"); got != dispatch.ResultOK {
		t.Fatalf("foreign tap = %v", got)
	}
	if len(p.reqs) != providerCalls || len(replies.texts) != replyCount+1 || !strings.Contains(replies.texts[replyCount], "ga dikenal") {
		t.Fatalf("foreign tap leaked work: provider=%d replies=%q", len(p.reqs), replies.texts)
	}
	// The consumed choice and its sibling are dead for the owner too.
	replyCount = len(replies.texts)
	if got := outputRuntimeTapList(a, rows[0], passiveUser, passiveUser, "list-ai-replay"); got != dispatch.ResultOK {
		t.Fatalf("replay tap = %v", got)
	}
	if len(p.reqs) != providerCalls || len(replies.texts) != replyCount+1 || !strings.Contains(replies.texts[replyCount], "ga dikenal") {
		t.Fatalf("replay produced a second effect: provider=%d replies=%q", len(p.reqs), replies.texts)
	}
	if got := outputRuntimeTapList(a, rows[1], passiveUser, passiveUser, "list-ai-sibling"); got != dispatch.ResultOK {
		t.Fatalf("sibling tap = %v", got)
	}
	if len(p.reqs) != providerCalls {
		t.Fatalf("sibling of a consumed choice still ran: provider=%d", len(p.reqs))
	}
}

// TestAIOutputRuntimeSendListFullOver20 proves a model send_list with >20
// rows across sections arrives as ONE full scrollable list, duplicate labels
// are visibly disambiguated, no navigation rows appear, and row tokens stay
// one-shot and actor-scoped through real inbound normalization.
func TestAIOutputRuntimeSendListFullOver20(t *testing.T) {
	a, replies, _, sender := outputRuntimeApp(t)
	mkRows := func(prefix string, n int) []map[string]any {
		rows := make([]map[string]any, 0, n)
		for i := 0; i < n; i++ {
			rows = append(rows, map[string]any{"title": fmt.Sprintf("%s %02d", prefix, i+1), "id": fmt.Sprintf("%s-%d", prefix, i+1)})
		}
		return rows
	}
	first := []map[string]any{
		{"title": "Sama", "id": "dup-a"},
		{"title": "Sama", "id": "dup-b"},
	}
	first = append(first, mkRows("Opsi", 7)...)
	args, err := json.Marshal(map[string]any{
		"msg": "pilih", "buttonText": "Pilih",
		"sections": []map[string]any{
			{"title": "Aksi", "rows": first},
			{"title": "Bagian Dua", "rows": mkRows("Dua", 9)},
			{"title": "Bagian Tiga", "rows": mkRows("Tiga", 7)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_send_list", string(args)))
	bridgeDispatch(t, a, dmEvent("list-full-ai", passiveUser, passiveUser, "kasih pilihan lengkap"))
	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_send_list") {
		t.Fatalf("list action not offered: reqs=%d", len(p.reqs))
	}
	if len(sender.sent) != 1 || len(replies.texts) != 0 {
		t.Fatalf("full list sends=%d text=%q", len(sender.sent), replies.texts)
	}
	rows, titles := outputRuntimeListRowsAndTitles(t, sender.sent[0])
	if len(rows) != 25 {
		t.Fatalf("rows = %d, want 25", len(rows))
	}
	seen := map[string]bool{}
	for _, title := range titles {
		if strings.Contains(title, "Berikutnya") || strings.Contains(title, "Sebelumnya") || title == "Halaman" {
			t.Fatalf("navigation row leaked: %q", title)
		}
		if seen[title] {
			t.Fatalf("duplicate visible title: %q", title)
		}
		seen[title] = true
	}
	if !seen["1. Sama"] || !seen["2. Sama"] {
		t.Fatalf("duplicate titles not visibly disambiguated: %v", titles)
	}
	leaf, _ := ingest.UnwrapMessage(sender.sent[0])
	for _, b := range leaf.GetInteractiveMessage().GetNativeFlowMessage().GetButtons() {
		if b.GetName() == "quick_reply" {
			t.Fatalf("full list carried a quick-reply navigation button: %s", b.GetButtonParamsJSON())
		}
	}

	foreign := "628123123123@s.whatsapp.net"
	if _, err := a.Store.GetOrCreateProfile(context.Background(), foreign, "foreign"); err != nil {
		t.Fatalf("foreign profile: %v", err)
	}
	if err := a.Store.AddCredits(context.Background(), foreign, 10); err != nil {
		t.Fatalf("foreign credits: %v", err)
	}
	providerCalls := len(p.reqs)
	if got := outputRuntimeTapList(a, rows[len(rows)-1], passiveUser, foreign, "list-full-foreign"); got != dispatch.ResultOK {
		t.Fatalf("foreign tap = %v", got)
	}
	if len(p.reqs) != providerCalls || !strings.Contains(replies.texts[len(replies.texts)-1], "ga dikenal") {
		t.Fatalf("foreign tap leaked work: provider=%d replies=%q", len(p.reqs), replies.texts)
	}
	if got := outputRuntimeTapList(a, rows[len(rows)-1], passiveUser, passiveUser, "list-full-owner"); got != dispatch.ResultOK {
		t.Fatalf("owner tap = %v", got)
	}
	if len(p.reqs) != providerCalls+1 || !strings.Contains(lastUserText(p.reqs[len(p.reqs)-1]), "Tiga 07") {
		t.Fatalf("owner continuation provider=%d text=%q", len(p.reqs), lastUserText(p.reqs[len(p.reqs)-1]))
	}
	repliesBefore := len(replies.texts)
	if got := outputRuntimeTapList(a, rows[0], passiveUser, passiveUser, "list-full-sibling"); got != dispatch.ResultOK {
		t.Fatalf("sibling tap = %v", got)
	}
	if len(p.reqs) != providerCalls+1 || len(replies.texts) != repliesBefore+1 || !strings.Contains(replies.texts[repliesBefore], "ga dikenal") {
		t.Fatalf("sibling of consumed choice still ran: provider=%d replies=%q", len(p.reqs), replies.texts)
	}
}

func lastUserText(req ai.ChatRequest) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == ai.RoleUser {
			return req.Messages[i].Text
		}
	}
	return ""
}

func jsonString(value string) string {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func zipEntries(data []byte) (map[string]string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(zr.File))
	for _, file := range zr.File {
		rc, err := file.Open()
		if err != nil {
			return nil, err
		}
		var buf bytes.Buffer
		_, err = buf.ReadFrom(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		out[file.Name] = buf.String()
	}
	return out, nil
}

// TestAIOutputRuntimeLongAnswerDeliveryRoundTrip proves the Chat/File offer is
// one answer per turn, Chat returns the exact long text, File returns the exact
// relative-path ZIP, cancel and foreign taps never leak the file, and every
// delivery choice is free.
func TestAIOutputRuntimeLongAnswerDeliveryRoundTrip(t *testing.T) {
	a, replies, media, sender := outputRuntimeApp(t)
	docs := &docCapture{bridgeMedia: media}
	a.pending.cmdDeps.Media = docs
	long := strings.Repeat("baris panjang\n", 260) + "```go\npackage main\n```"
	files := `[{"path":"src/main.go","content":"package main\n"},{"path":"docs/readme.md","content":"halo\n"}]`
	call := bridgeActionCall(t, "action_long_answer_delivery",
		`{"msg":`+jsonString(long)+`,"delivery":{"offer":true,"title":"jawaban","offerText":"mau gua kirim chat atau file?","fileName":"jawaban.md","files":`+files+`}}`)

	p := bridgeWireAction(t, a, call)
	newOffer := func(msgID string) [3]string {
		bridgeWireAction(t, a, call) // a fresh scripted turn; each offer is its own AI turn
		bridgeDispatch(t, a, dmEvent(msgID, passiveUser, passiveUser, "jelasin panjang"))
		return [3]string{
			outputRuntimeButtonID(t, sender.sent[len(sender.sent)-1], 0),
			outputRuntimeButtonID(t, sender.sent[len(sender.sent)-1], 1),
			outputRuntimeButtonID(t, sender.sent[len(sender.sent)-1], 2),
		}
	}
	bridgeDispatch(t, a, dmEvent("answer-ai-1", passiveUser, passiveUser, "jelasin panjang"))
	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_long_answer_delivery") {
		t.Fatalf("long answer action not offered: reqs=%d", len(p.reqs))
	}
	if len(sender.sent) != 1 || len(replies.texts) != 0 {
		t.Fatalf("offer sends=%d text=%q", len(sender.sent), replies.texts)
	}
	leaf, _ := ingest.UnwrapMessage(sender.sent[0])
	if body := leaf.GetInteractiveMessage().GetBody().GetText(); body != "mau gua kirim chat atau file?" {
		t.Fatalf("offer body = %q", body)
	}
	buttons := [3]string{
		outputRuntimeButtonID(t, sender.sent[0], 0),
		outputRuntimeButtonID(t, sender.sent[0], 1),
		outputRuntimeButtonID(t, sender.sent[0], 2),
	}
	if len(passiveLedger(t, a)) != 1 {
		t.Fatalf("offer added a lease: %+v", passiveLedger(t, a))
	}

	// File -> one ZIP with the exact relative paths and bytes.
	if got := outputRuntimeTap(a, buttons[1], passiveUser, passiveUser, "answer-file-1"); got != dispatch.ResultOK {
		t.Fatalf("file tap = %v", got)
	}
	if len(docs.docs) != 1 || docs.docs[0].mime != "application/zip" {
		t.Fatalf("docs = %+v", docs.docs)
	}
	zr, err := zipEntries(docs.docs[0].data)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"src/main.go": "package main\n", "docs/readme.md": "halo\n"}
	if len(zr) != len(want) {
		t.Fatalf("zip entries = %v", zr)
	}
	for name, content := range want {
		if zr[name] != content {
			t.Fatalf("zip %q = %q, want %q", name, zr[name], content)
		}
	}
	// Replay of the consumed offer: no second doc, one usage hint.
	if got := outputRuntimeTap(a, buttons[1], passiveUser, passiveUser, "answer-file-replay"); got != dispatch.ResultOK {
		t.Fatalf("file replay = %v", got)
	}
	if len(docs.docs) != 1 {
		t.Fatalf("file replay sent a second doc")
	}
	if !strings.Contains(replies.texts[len(replies.texts)-1], "ga dikenal") {
		t.Fatalf("file replay reply = %q", replies.texts)
	}

	// Chat -> the exact provided text, no document.
	chatID := newOffer("answer-ai-2")[0]
	if got := outputRuntimeTap(a, chatID, passiveUser, passiveUser, "answer-chat-1"); got != dispatch.ResultOK {
		t.Fatalf("chat tap = %v", got)
	}
	if len(replies.texts) == 0 || replies.texts[len(replies.texts)-1] != long {
		t.Fatalf("chat delivery not byte-exact")
	}
	if len(docs.docs) != 1 {
		t.Fatal("chat delivery also sent a document")
	}

	// Cancel -> honest cancel, no file.
	cancelID := newOffer("answer-ai-3")[2]
	if got := outputRuntimeTap(a, cancelID, passiveUser, passiveUser, "answer-cancel-1"); got != dispatch.ResultOK {
		t.Fatalf("cancel tap = %v", got)
	}
	if replies.texts[len(replies.texts)-1] != "oke, batal." || len(docs.docs) != 1 {
		t.Fatalf("cancel = %q docs=%d", replies.texts, len(docs.docs))
	}

	// Foreign actor cannot use the token and cannot consume it.
	ownerFile := newOffer("answer-ai-4")[1]
	if got := outputRuntimeTap(a, ownerFile, passiveUser, "628123123123@s.whatsapp.net", "answer-foreign"); got != dispatch.ResultOK {
		t.Fatalf("foreign tap = %v", got)
	}
	if len(docs.docs) != 1 || !strings.Contains(replies.texts[len(replies.texts)-1], "ga dikenal") {
		t.Fatalf("foreign tap leaked the answer: docs=%d replies=%q", len(docs.docs), replies.texts)
	}
	if got := outputRuntimeTap(a, ownerFile, passiveUser, passiveUser, "answer-owner"); got != dispatch.ResultOK {
		t.Fatalf("owner tap after foreign = %v", got)
	}
	if len(docs.docs) != 2 {
		t.Fatalf("foreign tap consumed the owner's token: docs=%d", len(docs.docs))
	}
	// Free delivery choices never add a lease of their own.
	if n := outputRuntimeCommitted(t, a, "ai_choice"); n != 0 {
		t.Fatalf("delivery clicks charged ai_choice %d times", n)
	}
	if len(passiveLedger(t, a)) != 4 {
		t.Fatalf("ledger rows = %d, want only the four AI turns", len(passiveLedger(t, a)))
	}
}

// TestAIOutputRuntimeVoiceLimitOfferedOnlyTrustedState proves the refusal tool
// exists only while the trusted breaker is open, and that it is honest text with
// no TTS work. A model call to the ineligible tool never runs.
func TestAIOutputRuntimeVoiceLimitOfferedOnlyTrustedState(t *testing.T) {
	t.Run("trusted limit", func(t *testing.T) {
		a, replies, media, _ := outputRuntimeApp(t)
		a.aiVoice.record(passiveUser, passiveUser, tts.ErrProviderLimit, time.Now())
		p := bridgeWireAction(t, a, bridgeActionCall(t, "action_voice_limit",
			`{"msg":"lagi sariawan, pakai teks dulu ya"}`))
		bridgeDispatch(t, a, dmEvent("voice-limit-1", passiveUser, passiveUser, "balas pake voice dong"))

		if len(p.reqs) != 1 {
			t.Fatalf("provider completions = %d", len(p.reqs))
		}
		if !offeredTool(p.reqs[0], "action_voice_limit") || offeredTool(p.reqs[0], "action_voice") {
			t.Fatal("voice tools offered against the trusted limit state")
		}
		if len(replies.texts) != 1 || replies.texts[0] != "lagi sariawan, pakai teks dulu ya" {
			t.Fatalf("voice limit reply = %q", replies.texts)
		}
		if media.count(func(m *bridgeMedia) int { return m.audios }) != 0 {
			t.Fatal("voice limit sent audio")
		}
		if got := passiveLedger(t, a); len(got) != 1 || got[0].Command != "rhin" || got[0].Status != "committed" {
			t.Fatalf("voice limit ledger=%+v; no child lease was expected", got)
		}
	})
	t.Run("tool not offered without the limit", func(t *testing.T) {
		a, replies, media, _ := outputRuntimeApp(t)
		p := bridgeWireAction(t, a, bridgeActionCall(t, "action_voice_limit",
			`{"msg":"pura-pura kena limit"}`))
		bridgeDispatch(t, a, dmEvent("voice-limit-2", passiveUser, passiveUser, "balas pake voice dong"))

		if len(p.reqs) < 2 {
			t.Fatalf("provider completions = %d, want the rejected tool fed back", len(p.reqs))
		}
		if !offeredTool(p.reqs[0], "action_voice") || offeredTool(p.reqs[0], "action_voice_limit") {
			t.Fatal("voice tools offered incorrectly without the limit")
		}
		if len(replies.texts) != 1 || replies.texts[0] != "oke" {
			t.Fatalf("fallback reply = %q", replies.texts)
		}
		if media.count(func(m *bridgeMedia) int { return m.audios }) != 0 {
			t.Fatal("rejected voice_limit produced audio")
		}
		if got := passiveLedger(t, a); len(got) != 1 || got[0].Status != "committed" {
			t.Fatalf("rejected voice_limit ledger=%+v", got)
		}
	})
}

// TestAIOutputRuntimeVoiceActionReachesTTSFamily proves the model voice action
// dispatches the real .voice child (configured AI voice) and that an unusable
// provider is one honest hint with a full refund, never audio, never a replay.
// The happy path with a real fake provider lives in
// TestAIOutputRuntimeVoiceActionSendsOpusPTT.
func TestAIOutputRuntimeVoiceActionReachesTTSFamily(t *testing.T) {
	a, replies, media, _ := outputRuntimeApp(t)
	// The harness has no RhinAPI client; legacy xterm keys must not unlock
	// speech. This case pins the config-shaped usage outcome; the Opus happy
	// path is covered separately.
	a.pending.cmdDeps.RhinAPI = nil
	a.Env.XTermAPIKey = "legacy-key"
	a.Env.XTermAPIURL = "https://legacy.invalid"
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_voice",
		`{"msg":"halo, apa kabar"}`))
	bridgeDispatch(t, a, dmEvent("voice-ai-1", passiveUser, passiveUser, "balas pake suara"))

	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_voice") {
		t.Fatalf("voice action not offered: reqs=%d", len(p.reqs))
	}
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "fitur suara belum aktif") {
		t.Fatalf("voice usage hint = %q", replies.texts)
	}
	if media.count(func(m *bridgeMedia) int { return m.audios }) != 0 {
		t.Fatal("unconfigured TTS sent audio")
	}
	ledger := passiveLedger(t, a)
	if len(ledger) != 2 || ledger[0].Status != "refunded" || ledger[1].Command != "voice" || ledger[1].Status != "refunded" {
		t.Fatalf("voice usage ledger=%+v, want both leases refunded", ledger)
	}
	if a.aiVoice.blocked(passiveUser, passiveUser, time.Now()) {
		t.Fatal("a config usage error opened the transient voice breaker")
	}
	if got := a.HandleInboundMessage(context.Background(), dmEvent("voice-ai-1", passiveUser, passiveUser, "balas pake suara")); got != dispatch.ResultDuplicate {
		t.Fatalf("voice redelivery = %v", got)
	}
	if len(p.reqs) != 1 || media.count(func(m *bridgeMedia) int { return m.audios }) != 0 {
		t.Fatalf("voice redelivery replayed: provider=%d audio=%d", len(p.reqs), media.count(func(m *bridgeMedia) int { return m.audios }))
	}
}

// audioSpecCapture records every spec the real waAdapter hands to the shared
// media funnel, so the AI voice assertion is on the actual outbound payload.
type audioSpecCapture struct {
	mu    sync.Mutex
	specs []wapkg.MediaSpec
}

func (c *audioSpecCapture) fn(_ context.Context, _ types.JID, spec wapkg.MediaSpec) (wapkg.SendResult, error) {
	c.mu.Lock()
	c.specs = append(c.specs, spec)
	c.mu.Unlock()
	return wapkg.SendResult{}, nil
}

func (c *audioSpecCapture) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.specs)
}

// appVoiceMP3 encodes a real short MP3 with ffmpeg, the provider payload the AI
// voice path must transcode. Missing encoder/ffprobe skips honestly.
func appVoiceMP3(t *testing.T) []byte {
	t.Helper()
	for _, bin := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s unavailable; real AI voice transcode not proven", bin)
		}
	}
	path := filepath.Join(t.TempDir(), "voice.mp3")
	cmd := exec.Command("ffmpeg", "-hide_banner", "-nostdin", "-y", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=0.4",
		"-c:a", "libmp3lame", "-b:a", "64k", "-f", "mp3", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("mp3 fixture unavailable: %v (%s)", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read mp3 fixture: %v", err)
	}
	return data
}

// TestAIOutputRuntimeVoiceActionSendsOpusPTT proves the inbound voice action
// reaches the configured AI voice (cfg.ai_voice), transcodes the provider MP3
// and hands the real waAdapter a valid Ogg/Opus PTT payload once. The captured
// spec is what internal/wa validateMedia accepts for PTT (audioMime); duplicate
// delivery must not send again.
func TestAIOutputRuntimeVoiceActionSendsOpusPTT(t *testing.T) {
	mp3 := appVoiceMP3(t)
	a, replies, _, _ := outputRuntimeApp(t)
	capture := &audioSpecCapture{}
	a.pending.cmdDeps.Media = &waAdapter{sendMedia: capture.fn}
	var req *http.Request
	api, err := rhinapi.New("http://rhinapi.test:8090", "synthetic-rhinapi-key", &http.Client{Transport: sourceURLRoundTrip(func(r *http.Request) (*http.Response, error) {
		req = r
		h := make(http.Header)
		h.Set("Content-Type", "audio/mpeg")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     h,
			Request:    r,
			Body:       io.NopCloser(bytes.NewReader(mp3)),
		}, nil
	})})
	if err != nil {
		t.Fatalf("rhinapi.New: %v", err)
	}
	a.pending.cmdDeps.RhinAPI = api
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Cfg.AIVoice = "jokowi"
		return nil
	}); err != nil {
		t.Fatalf("seed AI voice: %v", err)
	}

	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_voice", `{"msg":"halo, apa kabar"}`))
	bridgeDispatch(t, a, dmEvent("voice-opus-1", passiveUser, passiveUser, "balas pake suara"))
	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_voice") {
		t.Fatalf("voice action not offered: reqs=%d", len(p.reqs))
	}
	if len(replies.texts) != 0 {
		t.Fatalf("voice action emitted text: %q", replies.texts)
	}
	if capture.count() != 1 {
		t.Fatalf("audio sends = %d, want one", capture.count())
	}
	spec := capture.specs[0]
	if spec.Kind != wapkg.MediaKindAudio || !spec.PTT || spec.MimeType != "audio/ogg; codecs=opus" {
		t.Fatalf("spec = {kind:%v ptt:%v mime:%q}, want an Ogg/Opus PTT", spec.Kind, spec.PTT, spec.MimeType)
	}
	if !bytes.HasPrefix(spec.Data, []byte("OggS")) || !bytes.Contains(spec.Data, []byte("OpusHead")) {
		t.Fatal("adapter received non-Opus bytes for a PTT voice note")
	}
	if bytes.Equal(spec.Data, mp3) {
		t.Fatal("provider MP3 reached the adapter unconverted")
	}
	if spec.Quote == nil || spec.Quote.ID != "voice-opus-1" {
		t.Fatalf("quote = %+v, want the inbound command quote", spec.Quote)
	}
	if req == nil || req.URL.Path != "/v1/ai/tts" {
		t.Fatalf("RhinAPI request = %v, want GET /v1/ai/tts", req)
	}
	q := req.URL.Query()
	if q.Get("voice") != "jokowi" || q.Get("text") != "halo, apa kabar" ||
		q.Get("speed") != "0.9" || q.Get("pitch") != "0" || q.Get("format") != "mp3" || q.Has("key") {
		t.Fatalf("RhinAPI query = %v, want cfg.ai_voice explicit params", q)
	}
	if auth := req.Header.Get("Authorization"); auth != "Bearer synthetic-rhinapi-key" {
		t.Fatalf("Authorization = %q, want RhinAPI bearer", auth)
	}
	ledger := passiveLedger(t, a)
	if len(ledger) != 2 || ledger[0].Command != "rhin" || ledger[1].Command != "voice" ||
		ledger[0].Status != "committed" || ledger[1].Status != "committed" || ledger[1].Cost != 8 {
		t.Fatalf("voice ledger=%+v", ledger)
	}
	if got := a.HandleInboundMessage(context.Background(), dmEvent("voice-opus-1", passiveUser, passiveUser, "balas pake suara")); got != dispatch.ResultDuplicate {
		t.Fatalf("voice redelivery = %v", got)
	}
	if capture.count() != 1 {
		t.Fatalf("voice redelivery sent again: %d", capture.count())
	}
}

// docCapture keeps the document the AI answer delivery actually sent.
type outputRuntimeDoc struct {
	name, mime string
	data       []byte
}

type docCapture struct {
	*bridgeMedia
	mu   sync.Mutex
	docs []outputRuntimeDoc
}

func (d *docCapture) SendDocument(ctx context.Context, chatJID, quotedID, fileName, mime string, data []byte) error {
	d.mu.Lock()
	d.docs = append(d.docs, outputRuntimeDoc{name: fileName, mime: mime, data: append([]byte(nil), data...)})
	d.mu.Unlock()
	return d.bridgeMedia.SendDocument(ctx, chatJID, quotedID, fileName, mime, data)
}

// memeCapture keeps the produced WebP bytes so the drawn top|bottom captions
// can be checked on the real sticker the handler sent.
type memeCapture struct {
	*bridgeMedia
	mu    sync.Mutex
	webps [][]byte
}

func (m *memeCapture) SendSticker(ctx context.Context, chatJID, quotedID string, data []byte) error {
	m.mu.Lock()
	m.webps = append(m.webps, append([]byte(nil), data...))
	m.mu.Unlock()
	return m.bridgeMedia.SendSticker(ctx, chatJID, quotedID, data)
}

// TestAIOutputRuntimeSmemeRendersTopBottomSticker proves a model smeme on an
// attached image reaches the real meme handler and that "atas|bawah" draws in
// both caption bands of the sticker it sends.
func TestAIOutputRuntimeSmemeRendersTopBottomSticker(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable; smeme webp encode not proven")
	}
	a, replies, media, _ := outputRuntimeApp(t)
	meme := &memeCapture{bridgeMedia: media}
	a.pending.cmdDeps.Media = meme
	a.pending.cmdDeps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		var buf bytes.Buffer
		source := image.NewRGBA(image.Rect(0, 0, 512, 512))
		for y := 0; y < 512; y++ {
			for x := 0; x < 512; x++ {
				source.SetRGBA(x, y, color.RGBA{R: 128, G: 128, B: 128, A: 255})
			}
		}
		if err := png.Encode(&buf, source); err != nil {
			t.Fatalf("source png: %v", err)
		}
		return buf.Bytes(), "image/png", nil
	}
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_smeme", `{"msg":"jadi","text":"ATAS|BAWAH"}`))
	bridgeDispatch(t, a, bridgeImageEvent("smeme-ai-1", passiveUser, passiveUser, "bikin meme"))

	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_smeme") {
		t.Fatalf("smeme not offered: reqs=%d", len(p.reqs))
	}
	if len(replies.texts) != 0 {
		t.Fatalf("smeme emitted text: %q", replies.texts)
	}
	if len(meme.webps) != 1 {
		t.Fatalf("stickers sent = %d", len(meme.webps))
	}
	img, err := webp.Decode(bytes.NewReader(meme.webps[0]))
	if err != nil {
		t.Fatalf("decode sticker: %v", err)
	}
	bounds := img.Bounds()
	top := brightPixels(img, bounds.Min.X, bounds.Min.Y, bounds.Max.X, bounds.Min.Y+bounds.Dy()/4)
	bottom := brightPixels(img, bounds.Min.X, bounds.Max.Y-bounds.Dy()/4, bounds.Max.X, bounds.Max.Y)
	if top == 0 || bottom == 0 {
		t.Fatalf("meme captions missing: top bright=%d bottom bright=%d", top, bottom)
	}
	if got := passiveLedger(t, a); len(got) != 2 || got[1].Command != "smeme" || got[1].Cost != 1 || got[1].Status != "committed" {
		t.Fatalf("smeme ledger=%+v, want the additive child lease", got)
	}
	if got := a.HandleInboundMessage(context.Background(), bridgeImageEvent("smeme-ai-1", passiveUser, passiveUser, "bikin meme")); got != dispatch.ResultDuplicate {
		t.Fatalf("smeme redelivery = %v", got)
	}
	if len(meme.webps) != 1 {
		t.Fatalf("smeme redelivery sent again: %d", len(meme.webps))
	}
}

func brightPixels(img image.Image, x0, y0, x1, y1 int) int {
	n := 0
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			r, g, b, a := img.At(x, y).RGBA()
			if r > 0xCCCC && g > 0xCCCC && b > 0xCCCC && a > 0xCCCC {
				n++
			}
		}
	}
	return n
}
