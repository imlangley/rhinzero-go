package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

func aiFullListPayload(t *testing.T, msg *waE2E.Message) (titles, ids, badges, descriptions, sectionTitles []string) {
	t.Helper()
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
	if err := json.Unmarshal([]byte(menuSectionsButton(t, msg).GetButtonParamsJSON()), &raw); err != nil {
		t.Fatal(err)
	}
	for _, sec := range raw.Sections {
		sectionTitles = append(sectionTitles, sec.Title)
		if sec.HighlightLabel != "" {
			if len(sec.Rows) != 1 {
				t.Fatalf("badge %q on multi-row section %q", sec.HighlightLabel, sec.Title)
			}
			badges = append(badges, sec.HighlightLabel)
		}
		for _, row := range sec.Rows {
			titles = append(titles, row.Title)
			descriptions = append(descriptions, row.Description)
			ids = append(ids, row.ID)
		}
	}
	return titles, ids, badges, descriptions, sectionTitles
}

// TestAIOutputFullListOver20AndDuplicateTitles proves all choices remain in one
// scrollable list with unique visible labels and original tap semantics.
func TestAIOutputFullListOver20AndDuplicateTitles(t *testing.T) {
	h, o, sent, calls := outputHarness(t)
	first := make([]aiOutputRow, 0, 13)
	first = append(first, aiOutputRow{Title: "Pilih", ID: "dup-a"}, aiOutputRow{Title: "Pilih", ID: "dup-b"})
	for i := 0; i < 11; i++ {
		first = append(first, aiOutputRow{Title: fmt.Sprintf("Opsi %02d", i), ID: fmt.Sprintf("a%d", i)})
	}
	second := make([]aiOutputRow, 0, 12)
	for i := 0; i < 12; i++ {
		second = append(second, aiOutputRow{Title: fmt.Sprintf("Opsi %02d", i), ID: fmt.Sprintf("b%d", i)})
	}
	cfg, _ := json.Marshal(aiOutputCfg{Sections: []aiOutputSection{
		{Title: "Aksi", Rows: first},
		{Title: "Lainnya", Rows: second},
	}})
	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "send_list", Msg: "pilih", Cfg: cfg}); err != nil {
		t.Fatal(err)
	}
	if len(*sent) != 1 {
		t.Fatalf("full list sends = %d, want 1", len(*sent))
	}
	titles, ids, badges, descriptions, sectionTitles := aiFullListPayload(t, (*sent)[0])
	if len(titles) != 25 || len(ids) != 25 || len(sectionTitles) != 25 {
		t.Fatalf("rows = %d ids = %d sections=%d, want 25 each", len(titles), len(ids), len(sectionTitles))
	}
	if len(badges) != 0 {
		t.Fatalf("generic rows carried badges: %v", badges)
	}
	for i, description := range descriptions {
		if i < 2 && description != "Pilih" {
			t.Fatalf("duplicate choice description %d = %q", i, description)
		}
		if description != "" && description == titles[i] {
			t.Fatalf("description %d duplicates row title %q", i, description)
		}
	}
	seen := map[string]bool{}
	for i, title := range titles {
		if strings.Contains(title, "Berikutnya") || strings.Contains(title, "Sebelumnya") || title == "Halaman" {
			t.Fatalf("navigation row leaked: %q", title)
		}
		if seen[title] {
			t.Fatalf("duplicate visible title: %q", title)
		}
		seen[title] = true
		if sectionTitles[i] == "" {
			t.Fatalf("row %q has no descriptive section", title)
		}
	}
	if err := clickChoice(t, h, ids[24]); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0].label != "Opsi 11" {
		t.Fatalf("resume = %+v, want Opsi 11", *calls)
	}
}

// TestAIOutputFullListLongTitlesStayNativeComplete proves long labels stay in
// native rows with complete descriptions and the last row keeps its own action.
func TestAIOutputFullListLongTitlesStayNativeComplete(t *testing.T) {
	h, o, sent, calls := outputHarness(t)
	rows := make([]aiOutputRow, 0, 24)
	for i := 0; i < 24; i++ {
		rows = append(rows, aiOutputRow{
			Title: fmt.Sprintf("Judul Pilihan Sangat Panjang Sekali %02d", i+1),
			ID:    fmt.Sprintf("id%d", i+1),
		})
	}
	cfg, _ := json.Marshal(aiOutputCfg{Sections: []aiOutputSection{{Title: "Aksi", Rows: rows}}})
	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "send_list", Msg: "pilih", Cfg: cfg}); err != nil {
		t.Fatal(err)
	}
	if len(*sent) != 1 || len(h.msgr.replies) != 0 {
		t.Fatalf("sends=%d text=%d, want one native list", len(*sent), len(h.msgr.replies))
	}
	titles, ids, badges, descriptions, sectionTitles := aiFullListPayload(t, (*sent)[0])
	if len(titles) != 24 || len(ids) != 24 || len(sectionTitles) != 24 || len(badges) != 0 {
		t.Fatalf("rows=%d ids=%d sections=%d badges=%v", len(titles), len(ids), len(sectionTitles), badges)
	}
	seen := map[string]bool{}
	for i, title := range titles {
		if len([]rune(title)) > aiOutputRowTitleRune || seen[title] {
			t.Fatalf("row title %q invalid/duplicate (max %d)", title, aiOutputRowTitleRune)
		}
		seen[title] = true
		if !strings.Contains(sectionTitles[i], "Aksi") {
			t.Fatalf("row heading %q lost source section", sectionTitles[i])
		}
	}
	body := menuInteractive((*sent)[0]).GetBody().GetText()
	if strings.Contains(body, "Pilihan Lengkap") {
		t.Fatalf("duplicate label legend leaked into body: %q", body)
	}
	if descriptions[23] != "Judul Pilihan Sangat Panjang Sekali 24" {
		t.Fatalf("last row description = %q, want full label", descriptions[23])
	}
	if err := clickChoice(t, h, ids[23]); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0].label != "Judul Pilihan Sangat Panjang Sekali 24" {
		t.Fatalf("resume = %+v, want full last label", *calls)
	}
}

// TestAIOutputFullListOverResourceCapFailsWholeBeforeSend proves a list over
// the existing pending-choice cap fails honestly and never sends partial rows.
func TestAIOutputFullListOverResourceCapFailsWholeBeforeSend(t *testing.T) {
	h, o, sent, _ := outputHarness(t)
	rows := make([]aiOutputRow, 0, aiOutputMaxChoices+1)
	for i := 0; i <= aiOutputMaxChoices; i++ {
		rows = append(rows, aiOutputRow{Title: fmt.Sprintf("Opsi %02d", i), ID: fmt.Sprintf("id%d", i)})
	}
	cfg, _ := json.Marshal(aiOutputCfg{Sections: []aiOutputSection{{Title: "Aksi", Rows: rows}}})
	var usage *dispatch.UsageError
	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "send_list", Msg: "pilih", Cfg: cfg}); !errors.As(err, &usage) {
		t.Fatalf("oversize list = %v, want UsageError", err)
	}
	if len(*sent) != 0 || len(h.msgr.replies) != 0 {
		t.Fatalf("oversize list sent something: interactive=%d text=%d", len(*sent), len(h.msgr.replies))
	}
	o.mu.Lock()
	left := len(o.pending)
	o.mu.Unlock()
	if left != 0 {
		t.Fatalf("oversize list left %d pending choices", left)
	}
}

// TestAIOutputFullListScopedOneShotAndNoReplay proves a full-list row token is
// chat+actor scoped, one-shot, and an ambiguous send has no text replay.
func TestAIOutputFullListScopedOneShotAndNoReplay(t *testing.T) {
	h, o, sent, calls := outputHarness(t)
	cfg, _ := json.Marshal(aiOutputCfg{Sections: []aiOutputSection{{Title: "Aksi", Rows: []aiOutputRow{
		{Title: "Satu", ID: "1"}, {Title: "Dua", ID: "2"},
	}}}})
	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "send_list", Msg: "pilih", Cfg: cfg}); err != nil {
		t.Fatal(err)
	}
	_, ids, _, _, _ := aiFullListPayload(t, (*sent)[0])
	if len(ids) != 2 {
		t.Fatalf("ids = %v", ids)
	}
	action, token, _ := strings.Cut(ids[0], " ")
	command := strings.TrimLeft(action, ".!/#")
	foreign := uxEnvelope(command, token)
	foreign.SenderJID = "628123123123@s.whatsapp.net"
	route, ok := h.router.Lookup(command)
	if !ok {
		t.Fatal("choice route missing")
	}
	var usage *dispatch.UsageError
	err := route.Spec.Handler(context.Background(), &dispatch.CommandContext{
		Envelope: foreign, Timer: observability.StartTiming(command, observability.ChatDM), Reply: h.msgr,
	})
	if !errors.As(err, &usage) {
		t.Fatalf("foreign tap = %v, want UsageError", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("foreign tap resumed %d times", len(*calls))
	}
	if err := clickChoice(t, h, ids[1]); err != nil {
		t.Fatalf("owner row after foreign tap: %v", err)
	}
	if len(*calls) != 1 || (*calls)[0].label != "Dua" {
		t.Fatalf("resume = %+v, want Dua", *calls)
	}
	for _, id := range ids {
		if err := clickChoice(t, h, id); !errors.As(err, &usage) {
			t.Fatalf("replay %q = %v, want UsageError", id, err)
		}
	}

	// Cancellation before send creates no state and sends nothing.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	beforeSent, beforeReplies := len(*sent), len(h.msgr.replies)
	if _, err := o.Execute(canceled, h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "send_list", Msg: "pilih", Cfg: cfg}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled list = %v, want context.Canceled", err)
	}
	if len(*sent) != beforeSent || len(h.msgr.replies) != beforeReplies {
		t.Fatal("canceled list sent something")
	}

	// Ambiguous send keeps the cause and never falls back to text.
	ambiguous := errors.New("ambiguous send")
	sends := 0
	h.deps.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
		sends++
		return ambiguous
	})
	beforeReplies = len(h.msgr.replies)
	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "send_list", Msg: "pilih", Cfg: cfg}); !errors.Is(err, ambiguous) {
		t.Fatalf("ambiguous list = %v, want cause", err)
	}
	if sends != 1 || len(h.msgr.replies) != beforeReplies {
		t.Fatalf("ambiguous send sends=%d newReplies=%d", sends, len(h.msgr.replies)-beforeReplies)
	}
	o.mu.Lock()
	left := len(o.pending)
	o.mu.Unlock()
	if left != 0 {
		t.Fatalf("ambiguous send left %d pending choices", left)
	}
}
