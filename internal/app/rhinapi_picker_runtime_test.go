package app

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

func rhinAPIPickerRuntimeClient(t *testing.T, status int, calls *int) *rhinapi.Client {
	t.Helper()
	c, err := rhinapi.New("http://rhinapi.test:8090", "synthetic-picker-key", &http.Client{
		Transport: sourceURLRoundTrip(func(r *http.Request) (*http.Response, error) {
			(*calls)++
			if r.Method != http.MethodGet || r.URL.Path != "/v1/games/quiz" || r.URL.Query().Get("type") == "" {
				t.Errorf("quiz request = %s %s", r.Method, r.URL.Redacted())
			}
			body := `{"data":{"question":"Sebutkan kata sandi fiksi di fixture ini.","answers":["jawaban-sintetis"]},"meta":{"provider":"synthetic","attempts":1}}`
			if status != http.StatusOK {
				body = `{"error":{"code":"upstream_unavailable","retryable":true,"outcome_unknown":true}}`
			}
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func rhinAPIPickerRuntimeNetCost(t *testing.T, a *App) int64 {
	t.Helper()
	var net int64
	for _, row := range passiveLedger(t, a) {
		if row.Command == "rhinapi_pick" || row.Command == "jawab" || row.Command == "batalkuis" {
			t.Fatalf("free operation created a lease: %+v", row)
		}
		net += row.Cost - row.Refunded
	}
	return net
}

// Uses the ids actually sent in native payloads, through inbound normalization,
// the real dispatcher and SQLite ledger; it does not call the picker handler.
func TestRhinAPIPickerRuntimeFullListScopedActionAndCredits(t *testing.T) {
	a, replies, _, sender := outputRuntimeApp(t)
	nativeSeedUser(t, a, passiveUser)
	calls := 0
	a.pending.cmdDeps.RhinAPI = rhinAPIPickerRuntimeClient(t, http.StatusOK, &calls)
	if got := a.HandleInboundMessage(context.Background(), dmEvent("picker-menu", passiveUser, passiveUser, ".kuis")); got != dispatch.ResultOK {
		t.Fatalf("menu = %v", got)
	}
	if calls != 0 || len(sender.sent) != 1 || len(replies.texts) != 0 || rhinAPIPickerRuntimeNetCost(t, a) != 0 {
		t.Fatalf("menu calls=%d interactive=%d text=%q", calls, len(sender.sent), replies.texts)
	}
	rows := outputRuntimeListRows(t, sender.sent[0])
	if len(rows) < 11 {
		t.Fatalf("full quiz menu rows = %d, want >10 in one list", len(rows))
	}
	for _, id := range rows {
		if !strings.HasPrefix(id, ".rhinapi_pick ") || strings.Contains(id, "jawaban-sintetis") {
			t.Fatalf("row not opaque: %q", id)
		}
	}
	row := rows[len(rows)-1]
	foreign := "628123123123@s.whatsapp.net"
	nativeSeedUser(t, a, foreign)
	if got := outputRuntimeTapList(a, row, passiveUser, foreign, "picker-foreign"); got != dispatch.ResultOK {
		t.Fatalf("foreign tap = %v", got)
	}
	if calls != 0 || rhinAPIPickerRuntimeNetCost(t, a) != 0 {
		t.Fatal("foreign tap consumed work or credit")
	}
	before := len(replies.texts)
	if got := outputRuntimeTapList(a, row, passiveUser, passiveUser, "picker-start"); got != dispatch.ResultOK {
		t.Fatalf("start tap = %v", got)
	}
	if calls != 1 || len(replies.texts) != before+1 || rhinAPIPickerRuntimeNetCost(t, a) != 1 {
		t.Fatalf("start calls=%d replies=%q ledger=%+v", calls, replies.texts, passiveLedger(t, a))
	}
	if strings.Contains(replies.texts[before], "jawaban-sintetis") {
		t.Fatal("quiz prompt leaked the answer")
	}
	if got := outputRuntimeTapList(a, row, passiveUser, passiveUser, "picker-start"); got != dispatch.ResultDuplicate {
		t.Fatalf("same-frame redelivery = %v", got)
	}
	if got := outputRuntimeTapList(a, row, passiveUser, passiveUser, "picker-replay"); got != dispatch.ResultOK {
		t.Fatalf("consumed-token tap = %v", got)
	}
	if calls != 1 || rhinAPIPickerRuntimeNetCost(t, a) != 1 {
		t.Fatal("consumed action ran or charged twice")
	}
	if got := a.HandleInboundMessage(context.Background(), dmEvent("picker-answer", passiveUser, passiveUser, ".jawab jawaban-sintetis")); got != dispatch.ResultOK {
		t.Fatalf("answer = %v", got)
	}
	if calls != 1 || rhinAPIPickerRuntimeNetCost(t, a) != 1 {
		t.Fatal("answer fetched or charged")
	}
}

func TestRhinAPIPickerRuntimeFailedActionIsNeverReplayed(t *testing.T) {
	a, _, _, sender := outputRuntimeApp(t)
	nativeSeedUser(t, a, passiveUser)
	calls := 0
	a.pending.cmdDeps.RhinAPI = rhinAPIPickerRuntimeClient(t, http.StatusServiceUnavailable, &calls)
	if got := a.HandleInboundMessage(context.Background(), dmEvent("picker-fail-menu", passiveUser, passiveUser, ".kuis")); got != dispatch.ResultOK {
		t.Fatalf("menu = %v", got)
	}
	row := outputRuntimeListRows(t, sender.sent[0])[0]
	if got := outputRuntimeTapList(a, row, passiveUser, passiveUser, "picker-fail"); got != dispatch.ResultFailed {
		t.Fatalf("failed action = %v", got)
	}
	rows := len(passiveLedger(t, a))
	if got := outputRuntimeTapList(a, row, passiveUser, passiveUser, "picker-fail"); got != dispatch.ResultDuplicate {
		t.Fatalf("failed action redelivery = %v", got)
	}
	if got := outputRuntimeTapList(a, row, passiveUser, passiveUser, "picker-fail-new-frame"); got != dispatch.ResultOK {
		t.Fatalf("consumed action = %v", got)
	}
	if calls != 1 || len(passiveLedger(t, a)) != rows || rhinAPIPickerRuntimeNetCost(t, a) != 0 {
		t.Fatalf("failure replay/credit: calls=%d ledger=%+v", calls, passiveLedger(t, a))
	}
}
