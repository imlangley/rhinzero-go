// pack_picker_test.go — the `.pack` native single-select picker: builder shape,
// pagination bounds and the pre-send text fallback. The emitted row ids are the
// only source of truth for taps; nothing here asserts a string convention alone.
package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

var errAmbiguousSend = errors.New("ambiguous send boom")

// fakePackInteractive is the live shape: one transport that delivers both the
// picker (adapter SendInteractive) and the built pack.
type fakePackInteractive struct {
	fakePackTransport
	pickers []*waE2E.Message
	err     error
}

func (f *fakePackInteractive) SendInteractive(_ context.Context, _ string, msg *waE2E.Message) error {
	if f.err != nil {
		return f.err
	}
	f.pickers = append(f.pickers, msg)
	return nil
}

type pickerRow struct{ Title, ID, Badge, Section, Description string }

// packPickerRows decodes the rows the real builder put into the single_select
// button params, plus the body text, from the emitted proto.
func packPickerRows(t *testing.T, msg *waE2E.Message) (string, []pickerRow) {
	t.Helper()
	leaf, _ := ingest.UnwrapMessage(msg)
	body := leaf.GetInteractiveMessage().GetBody().GetText()
	var params struct {
		Sections []struct {
			Title string `json:"title"`
			Badge string `json:"highlight_label"`
			Rows  []struct {
				Title       string `json:"title"`
				Description string `json:"description"`
				ID          string `json:"id"`
			} `json:"rows"`
		} `json:"sections"`
	}
	found := false
	for _, b := range leaf.GetInteractiveMessage().GetNativeFlowMessage().GetButtons() {
		if !strings.Contains(b.GetButtonParamsJSON(), `"sections"`) {
			continue
		}
		if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &params); err != nil {
			t.Fatalf("decode button params: %v", err)
		}
		found = true
	}
	if !found {
		t.Fatal("emitted picker has no single_select sections button")
	}
	rows := make([]pickerRow, 0)
	for _, sec := range params.Sections {
		for _, row := range sec.Rows {
			rows = append(rows, pickerRow{Title: row.Title, ID: row.ID, Badge: sec.Badge, Section: sec.Title, Description: row.Description})
		}
	}
	return body, rows
}

// TestPackListEmitsNativePickerOnce: `.pack` is one interactive picker with the
// invoking prefix in the row id, and no text preamble/second bubble.
func TestPackListEmitsNativePickerOnce(t *testing.T) {
	tr := &fakePackInteractive{}
	h := newPackHarness(t, tr)
	h.seed(t, 3)
	h.invokeOK(t)

	if len(tr.pickers) != 1 {
		t.Fatalf("interactive sends = %d, want exactly 1", len(tr.pickers))
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("text fallback fired alongside the picker: %v", h.msgr.replies)
	}
	body, rows := packPickerRows(t, tr.pickers[0])
	if len(rows) != 1 || rows[0].ID != ".pack send 1" {
		t.Fatalf("rows = %+v, want the one chat pack as .pack send 1", rows)
	}
	if rows[0].Badge != "✦ 3 Stiker" || strings.Contains(rows[0].Title, "3 stiker") || rows[0].Section == rows[0].Title {
		t.Fatalf("count is not exclusive to the correct row badge: %+v", rows[0])
	}
	if !strings.Contains(body, "1 paket") || !strings.Contains(body, "3 stiker") {
		t.Fatalf("body %q missing pool count/status", body)
	}
}

// TestPackPickerRowTapSendsActualBundle takes the emitted id, routes it like a
// tap, and requires exactly one real pack transport call - no sequential
// sticker fallback and no extra picker.
func TestPackPickerRowTapSendsActualBundle(t *testing.T) {
	tr := &fakePackInteractive{}
	h := newPackHarness(t, tr)
	h.seed(t, 2)
	h.invokeOK(t)

	_, rows := packPickerRows(t, tr.pickers[0])
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	id := strings.TrimPrefix(rows[0].ID, ".")
	fields := strings.Fields(id)
	if len(fields) < 3 || fields[0] != "pack" {
		t.Fatalf("row id %q is not an invocable pack command", rows[0].ID)
	}
	h.invokeOK(t, fields[1:]...)

	if len(tr.pickers) != 1 {
		t.Fatalf("tap re-emitted a picker: %d interactive sends", len(tr.pickers))
	}
	if len(tr.sent) != 1 || tr.sent[0] != 1 {
		t.Fatalf("pack sends = %v, want exactly pack 1", tr.sent)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("tap produced a text bubble: %v", h.msgr.replies)
	}
}

// TestPackPickerFullListNeverOmitsRows: every pack appears exactly once in ONE
// native list section, in order, with no page/navigation rows or aggregate
// highlight badge (a highlight renders on the first row only).
func TestPackPickerFullListNeverOmitsRows(t *testing.T) {
	all := make([]pack.PackInfo, 0, 20)
	for i := 1; i <= 20; i++ {
		all = append(all, pack.PackInfo{Number: i, Name: strings.Repeat("p", 30) + "!", Total: i, Animated: i % 2})
	}
	msg := buildPackPicker(".", all, packListBody(all, "."))
	if msg == nil {
		t.Fatal("full pack picker built nothing")
	}
	_, rows := packPickerRows(t, msg)
	seen := make([]int, 0, len(all))
	for _, row := range rows {
		if strings.HasPrefix(row.ID, ".pack list ") || strings.HasPrefix(row.Title, "Berikutnya") || strings.HasPrefix(row.Title, "Sebelumnya") {
			t.Fatalf("pack picker emitted a page/navigation row: %+v", row)
		}
		if !strings.HasPrefix(row.ID, ".pack send ") {
			continue
		}
		var n int
		if _, err := fmt.Sscanf(row.ID, ".pack send %d", &n); err != nil {
			t.Fatalf("row id %q: %v", row.ID, err)
		}
		seen = append(seen, n)
		if len([]rune(row.Title)) > 24 {
			t.Fatalf("row title %q over the 24-codepoint bound", row.Title)
		}
		if row.Badge != fmt.Sprintf("✦ %d Stiker", n) || !strings.HasPrefix(row.Description, all[n-1].Name) || !strings.Contains(row.Section+row.Description, packContents(all[n-1])) || row.Section == "" || strings.Contains(row.Section, row.Title) {
			t.Fatalf("pack %d lost full label, count or animation metadata: %+v", n, row)
		}
	}
	if len(seen) != len(all) {
		t.Fatalf("full-list rows = %v, want all %d packs exactly once", seen, len(all))
	}
	for i, n := range seen {
		if n != i+1 {
			t.Fatalf("full-list order = %v, want 1..%d", seen, len(all))
		}
	}
	if body := packListBody(all, "."); strings.Contains(strings.ToLower(body), "halaman") {
		t.Fatalf("pack body kept page copy: %q", body)
	}
}

// TestPackListLegacyPageArgIsNoOp keeps old `.pack list <n>` page args harmless:
// the handler still emits one complete picker with the same rows/ids and no
// page copy.
func TestPackListLegacyPageArgIsNoOp(t *testing.T) {
	tr := &fakePackInteractive{}
	h := newPackHarness(t, tr)
	h.seed(t, 2)
	h.invokeOK(t)
	_, plainRows := packPickerRows(t, tr.pickers[0])

	h.invokeOK(t, "list", "2")
	if len(tr.pickers) != 2 {
		t.Fatalf("page-arg invocation sent %d pickers, want 1", len(tr.pickers)-1)
	}
	_, pageRows := packPickerRows(t, tr.pickers[1])
	if len(pageRows) != len(plainRows) || pageRows[0] != plainRows[0] {
		t.Fatalf("page-arg rows = %+v, want the same full list %+v", pageRows, plainRows)
	}
	if body, _ := packPickerRows(t, tr.pickers[1]); strings.Contains(strings.ToLower(body), "halaman") {
		t.Fatalf("page-arg body kept page copy: %q", body)
	}
}

// TestPackListFallsBackToTextBeforeSend: a transport without the interactive
// surface still gets the complete truthful text list.
func TestPackListFallsBackToTextBeforeSend(t *testing.T) {
	h := newPackHarness(t, &fakePackTransport{})
	h.seed(t, 2)
	h.invokeOK(t)
	if len(h.msgr.replies) != 1 || !strings.Contains(h.msgr.replies[0], ".pack send 1") {
		t.Fatalf("text fallback = %v", h.msgr.replies)
	}
}

// TestPackListAmbiguousInteractiveErrorIsNotReplayed: a non-definitive send
// error keeps its cause and must not be followed by a text replay.
func TestPackListAmbiguousInteractiveErrorIsNotReplayed(t *testing.T) {
	tr := &fakePackInteractive{err: errAmbiguousSend}
	h := newPackHarness(t, tr)
	h.seed(t, 1)
	if err := h.invoke(t); !errors.Is(err, errAmbiguousSend) {
		t.Fatalf("interactive send lost its cause: %v", err)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("ambiguous send replayed as text: %v", h.msgr.replies)
	}
}

func TestPackListRejectedInteractiveErrorIsNotReplayed(t *testing.T) {
	tr := &fakePackInteractive{err: whatsmeow.ErrServerReturnedError}
	h := newPackHarness(t, tr)
	h.seed(t, 1)
	if err := h.invoke(t); !errors.Is(err, whatsmeow.ErrServerReturnedError) {
		t.Fatalf("interactive send lost its cause: %v", err)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("send attempt replayed as text: %v", h.msgr.replies)
	}
}
