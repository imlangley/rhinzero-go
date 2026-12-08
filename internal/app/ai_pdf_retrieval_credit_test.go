package app

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

func TestW3PDFRetrievalActualEntryCredit(t *testing.T) {
	a, _, _ := bridgeApp(t)
	pages := make([]string, 50)
	for i := range pages {
		pages[i] = "isi umum dokumen"
	}
	pages[25] = "anggaran riset terverifikasi"
	pages[49] = "anggaran riset akhir terverifikasi"
	runner := &matrixRun{pages: pages}
	a.pending.cmdDeps.DocExtractor = runner.extractor()
	a.pending.cmdDeps.DownloadMedia = matrixPDFDownloader()
	p := &scriptedMemoryProvider{text: "jawaban berdasarkan halaman relevan"}
	wireMemoryProvider(t, a, p)

	event := matrixDocEvent("w3-auto-pdf-credit", ".docask berapa anggaran riset?")
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v", got)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("provider calls = %d, want one (ranking is local)", len(p.reqs))
	}
	req := p.reqs[0]
	if len(req.Tools) != 0 {
		t.Fatal("document question offered tools")
	}
	text := req.Messages[len(req.Messages)-1].Text
	for _, want := range []string{"halaman 1-50 dari 50", "[halaman 26]", "[halaman 50]", "anggaran riset"} {
		if !strings.Contains(text, want) {
			t.Fatalf("provider input missing %q", want)
		}
	}
	if start, end := matrixRange(runner.lastPDFTextArgs()); start != 1 || end != 50 {
		t.Fatalf("scan = %d-%d, want 1-50", start, end)
	}
	rows := passiveLedger(t, a)
	if len(rows) != 1 || rows[0].Command != "docask" || rows[0].Cost != 5 || rows[0].Refunded != 0 || rows[0].Status != "committed" {
		t.Fatalf("ledger = %+v, want exactly one committed docask5", rows)
	}
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
		t.Fatalf("duplicate = %v", got)
	}
	if len(p.reqs) != 1 || len(passiveLedger(t, a)) != 1 {
		t.Fatal("duplicate repeated provider work or billing")
	}
}
