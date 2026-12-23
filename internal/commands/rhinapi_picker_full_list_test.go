package commands

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

// TestRhinAPIPickerFullListJumpCachedDetailFree proves a semantic Jump choice
// stays in the full list as a free cached entity drilldown: no provider or
// nested action runs until the detail's own action is tapped, and generated
// "Kembali" navigation is not emitted.
func TestRhinAPIPickerFullListJumpCachedDetailFree(t *testing.T) {
	sender := &pickerTestSender{}
	msgr := &pickerTestMessenger{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	router := pickerRouter(t, p)
	calls := 0
	var gotInv dispatch.NestedInvocation
	p.SetExecutor(func(_ context.Context, inv dispatch.NestedInvocation) error {
		calls++
		gotInv = inv
		return nil
	})
	pages := []RhinAPIPage{
		{Body: "UTAMA", Choices: []RhinAPIChoice{
			{Title: "Aksi", Command: "testop", RawArgs: "root"},
			{Title: "Rincian Entitas", Jump: 2},
		}},
		{Body: "DETAIL LENGKAP", Choices: []RhinAPIChoice{
			{Title: "Aksi Detail", Command: "testop", RawArgs: "detail"},
			{Title: "Kembali", Jump: 1},
		}},
	}
	if err := p.Show(context.Background(), pickerCC(userJID, userJID, msgr), "JUDUL", pages); err != nil {
		t.Fatalf("Show: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("root sends = %d, want 1", len(sender.sent))
	}
	if got := nativeBody(t, sender.sent[0].msg); got != "UTAMA" {
		t.Fatalf("root body = %q, want page 0 body only", got)
	}
	rows := pickerListRows(t, sender.sent[0].msg)
	if len(rows) != 2 || rows[0].Title != "Aksi" || rows[1].Title != "Rincian Entitas" {
		t.Fatalf("root rows = %+v, want action + semantic detail, no Kembali", rows)
	}
	if quick := pickerQuickIDs(t, sender.sent[0].msg); len(quick) != 0 {
		t.Fatalf("root quick replies = %v, want no navigation", quick)
	}
	if _, err := pickerTap(t, router, msgr, pickerEnvelope(userJID, "628222222222@s.whatsapp.net"), rows[1].ID); err == nil {
		t.Fatal("foreign actor cached detail tap must be denied")
	}
	if len(sender.sent) != 1 || calls != 0 {
		t.Fatalf("foreign detail tap sent/executed: sends=%d calls=%d", len(sender.sent), calls)
	}
	if _, err := pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), rows[1].ID); err != nil {
		t.Fatalf("cached detail tap: %v", err)
	}
	if calls != 0 {
		t.Fatalf("detail tap executed %d nested actions, want 0", calls)
	}
	if len(sender.sent) != 2 {
		t.Fatalf("detail sends = %d, want 2", len(sender.sent))
	}
	if got := nativeBody(t, sender.sent[1].msg); got != "DETAIL LENGKAP" {
		t.Fatalf("detail body = %q", got)
	}
	detailRows := pickerListRows(t, sender.sent[1].msg)
	if len(detailRows) != 1 || detailRows[0].Title != "Aksi Detail" {
		t.Fatalf("detail rows = %+v, want only action, generated Kembali omitted", detailRows)
	}
	// Detail navigation is reusable until expiry and still costs/executes nothing.
	if _, err := pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), rows[1].ID); err != nil || calls != 0 {
		t.Fatalf("repeat detail tap err=%v calls=%d, want free cached view", err, calls)
	}
	if _, err := pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), detailRows[0].ID); err != nil {
		t.Fatalf("detail action tap: %v", err)
	}
	if calls != 1 || gotInv.Command != "testop" || gotInv.RawArgs != "detail" {
		t.Fatalf("detail action calls=%d inv=%+v", calls, gotInv)
	}
	if _, err := pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), detailRows[0].ID); err == nil {
		t.Fatal("detail action token replay must fail")
	}
}

// TestRhinAPIPickerExplicitDetail20HeadlinesSingleFullList covers the designer
// contract: one overview body + 20 long headline choices, each opening a cached
// full-detail view for free; the full list stays native, labels are complete in
// row descriptions, and a detail's action is still paid/one-shot.
func TestRhinAPIPickerExplicitDetail20HeadlinesSingleFullList(t *testing.T) {
	sender := &pickerTestSender{}
	msgr := &pickerTestMessenger{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	router := pickerRouter(t, p)
	calls := 0
	p.SetExecutor(func(context.Context, dispatch.NestedInvocation) error {
		calls++
		return nil
	})
	choices := make([]RhinAPIChoice, 20)
	for i := range choices {
		headline := fmt.Sprintf("Headline Berita Paling Panjang Nomor %02d", i+1)
		choices[i] = RhinAPIChoice{
			Title: headline, Description: headline,
			Detail: &RhinAPIDetail{
				Body: fmt.Sprintf("DETAIL ARTIKEL %02d\n%s", i+1, strings.Repeat("isi detail ", 40)),
				Choices: []RhinAPIChoice{{
					Title: "Buka Aksi", Command: "testop", RawArgs: fmt.Sprintf("article-%d", i+1),
				}},
			},
		}
	}
	if err := p.Offer(context.Background(), pickerCC(userJID, userJID, msgr), "Berita", "Pilih headline untuk melihat detail.", choices); err != nil {
		t.Fatalf("Offer: %v", err)
	}
	if len(sender.sent) != 1 || len(msgr.replies) != 0 {
		t.Fatalf("full list sends=%d text=%d, want one native list", len(sender.sent), len(msgr.replies))
	}
	rows := pickerListRows(t, sender.sent[0].msg)
	if len(rows) != 20 {
		t.Fatalf("rows = %d, want 20", len(rows))
	}
	seen := map[string]bool{}
	for i, row := range rows {
		if row.Badge != "" {
			t.Fatalf("generic choice row %q carries badge %q", row.Title, row.Badge)
		}
		if row.Title == "" || len([]rune(row.Title)) > rhinapiPickRowTitle || seen[row.Title] {
			t.Fatalf("row title %q invalid/duplicate (max %d)", row.Title, rhinapiPickRowTitle)
		}
		seen[row.Title] = true
		if !strings.Contains(row.Description, "Berita") || row.SecTitle == "" {
			t.Fatalf("row %d payload lost detail label/section: %+v", i, row)
		}
	}
	if strings.Contains(nativeBody(t, sender.sent[0].msg), "Pilihan Lengkap") {
		t.Fatal("duplicate body legend present")
	}
	if got := rows[len(rows)-1].Description; !strings.Contains(got, "Headline Berita Paling Panjang Nomor 20") {
		t.Fatalf("last row description = %q", got)
	}
	if quick := pickerQuickIDs(t, sender.sent[0].msg); len(quick) != 0 {
		t.Fatalf("full list quick replies = %v, want no nav", quick)
	}
	if _, err := pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), rows[len(rows)-1].ID); err != nil {
		t.Fatalf("last headline detail tap: %v", err)
	}
	if calls != 0 || len(sender.sent) != 2 {
		t.Fatalf("detail tap calls=%d sends=%d, want free cached detail", calls, len(sender.sent))
	}
	detailBody := nativeBody(t, sender.sent[1].msg)
	expectedDetail := strings.TrimSpace(fmt.Sprintf("DETAIL ARTIKEL %02d\n%s", 20, strings.Repeat("isi detail ", 40)))
	if detailBody != expectedDetail {
		t.Fatalf("detail body incomplete: got=%q want=%q", detailBody, expectedDetail)
	}
	detailRows := pickerListRows(t, sender.sent[1].msg)
	if len(detailRows) != 1 || detailRows[0].Title != "Buka Aksi" {
		t.Fatalf("detail rows = %+v", detailRows)
	}
	if _, err := pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), detailRows[0].ID); err != nil {
		t.Fatalf("detail action tap: %v", err)
	}
	if calls != 1 {
		t.Fatalf("detail action calls = %d, want 1", calls)
	}
}

// TestRhinAPIPickerLegacyLongMultiPageBoundedAndCachedDetail proves ordinary
// multi-page bodies over the old joined-body limit remain complete: the root
// body is a concise overview plus full-choice rows and cached body chunks; no
// page is dropped and tapping a cached chunk costs/executes nothing.
func TestRhinAPIPickerLegacyLongMultiPageBoundedAndCachedDetail(t *testing.T) {
	sender := &pickerTestSender{}
	msgr := &pickerTestMessenger{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	router := pickerRouter(t, p)
	calls := 0
	p.SetExecutor(func(context.Context, dispatch.NestedInvocation) error {
		calls++
		return nil
	})
	pages := make([]RhinAPIPage, 4)
	for i := range pages {
		body := uiCard("Hasil", fmt.Sprintf("%d. Headline %d", i+1, i+1), strings.Repeat("detail panjang ", 220))
		pages[i] = RhinAPIPage{
			Body: body,
			Choices: []RhinAPIChoice{{
				Title: fmt.Sprintf("Aksi %d", i+1), Command: "testop", RawArgs: fmt.Sprintf("arg-%d", i+1),
			}},
		}
	}
	if err := p.Show(context.Background(), pickerCC(userJID, userJID, msgr), "Hasil", pages); err != nil {
		t.Fatalf("Show: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("root sends = %d, want 1", len(sender.sent))
	}
	rootBody := nativeBody(t, sender.sent[0].msg)
	if len([]rune(rootBody)) > rhinapiPickMaxBody {
		t.Fatalf("root body = %d runes, want bounded", len([]rune(rootBody)))
	}
	detailNeedle := strings.TrimSpace(strings.Repeat("detail panjang ", 220))
	if strings.Contains(rootBody, detailNeedle) {
		t.Fatal("root body joined full overflow details instead of cached details")
	}
	rows := pickerListRows(t, sender.sent[0].msg)
	var actionRows, detailRows []pickerListRow
	for _, row := range rows {
		if row.SecTitle == "" || strings.EqualFold(row.SecTitle, row.Title) {
			t.Fatalf("picker heading %q repeats or misses row %q", row.SecTitle, row.Title)
		}
		if strings.HasPrefix(row.Title, "Aksi ") {
			actionRows = append(actionRows, row)
		} else {
			detailRows = append(detailRows, row)
		}
	}
	if len(actionRows) != 4 || len(detailRows) != 4 {
		t.Fatalf("root rows action=%d detail=%d, want 4/4", len(actionRows), len(detailRows))
	}
	if _, err := pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), detailRows[3].ID); err != nil {
		t.Fatalf("cached chunk tap: %v", err)
	}
	if calls != 0 {
		t.Fatalf("cached chunk tap executed %d actions", calls)
	}
	if len(msgr.replies) == 0 || msgr.replies[len(msgr.replies)-1] != pages[3].Body {
		t.Fatalf("cached chunk body lost content: got=%q want=%q", msgr.replies, pages[3].Body)
	}
	if _, err := pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), actionRows[3].ID); err != nil {
		t.Fatalf("action tap: %v", err)
	}
	if calls != 1 {
		t.Fatalf("action calls = %d, want 1", calls)
	}
}

// TestRhinAPIPickerLongDuplicateTitlesStayNative proves long shared-prefix and
// duplicate labels keep the native list (not a text downgrade): ordinal +
// clamp rows stay distinct <=24, and the full labels are in the grouped body.
func TestRhinAPIPickerLongDuplicateTitlesStayNative(t *testing.T) {
	sender := &pickerTestSender{}
	msgr := &pickerTestMessenger{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	router := pickerRouter(t, p)
	lastArgs := ""
	p.SetExecutor(func(_ context.Context, inv dispatch.NestedInvocation) error {
		lastArgs = inv.RawArgs
		return nil
	})
	choices := make([]RhinAPIChoice, 24)
	for i := range choices {
		choices[i] = RhinAPIChoice{
			Title:       fmt.Sprintf("Judul Pilihan Sangat Panjang Sekali %02d", i+1),
			Description: fmt.Sprintf("Judul Pilihan Sangat Panjang Sekali %02d", i+1),
			Command:     "testop", RawArgs: fmt.Sprintf("arg-%d", i+1),
		}
	}
	if err := p.Offer(context.Background(), pickerCC(userJID, userJID, msgr), "JUDUL", "BODY", choices); err != nil {
		t.Fatalf("Offer: %v", err)
	}
	if len(sender.sent) != 1 || len(msgr.replies) != 0 {
		t.Fatalf("sends=%d text=%d, want native full list", len(sender.sent), len(msgr.replies))
	}
	rows := pickerListRows(t, sender.sent[0].msg)
	if len(rows) != len(choices) {
		t.Fatalf("rows = %d, want %d", len(rows), len(choices))
	}
	seen := map[string]bool{}
	for i, row := range rows {
		if row.Title == "" || seen[row.Title] {
			t.Fatalf("row title %q invalid/duplicate", row.Title)
		}
		seen[row.Title] = true
		if row.SecTitle == "" || strings.Contains(row.SecTitle, row.Title) || strings.Contains(row.Description, row.SecTitle) {
			t.Fatalf("row %d has no descriptive section", i)
		}
		if row.Description != choices[i].Description {
			t.Fatalf("row %d full description = %q", i, row.Description)
		}
	}
	if body := nativeBody(t, sender.sent[0].msg); strings.Contains(body, "Pilihan Lengkap") {
		t.Fatalf("duplicate body legend present: %q", body)
	}
	if _, err := pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), rows[23].ID); err != nil {
		t.Fatalf("last row tap: %v", err)
	}
	if lastArgs != "arg-24" {
		t.Fatalf("last row action args = %q, want arg-24", lastArgs)
	}
}
