// ai_diag.go — owner-only, private-only .aidiag text card. Read-only: it
// renders one bounded in-RAM snapshot handed over by Deps.Diagnostics and
// never probes the provider, WhatsApp, the DB, the log or a file. Unknown
// metrics say "belum diamati", never an inferred healthy state.
package commands

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/buildinfo"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

// RuntimeDiagnostics is the bounded, already-safe snapshot the app assembles
// from the tool ring, AI scheduler and cached readiness summary. It carries no
// args/results/errors/URLs/JIDs; every field is optional and an empty value
// means "not observed", not healthy.
type RuntimeDiagnostics struct {
	GeneratedAt        time.Time
	Version            string
	Commit             string
	Uptime             time.Duration
	SchedulerAvailable bool
	AIQueued           int
	AIBusy             int
	AIDropped          int
	AIWorkers          int
	AILimit            int
	Tools              []tools.ToolDiagnostic
	ReadinessStatus    string
	ReadinessAt        string
	FailingChecks      []string
}

// Render bounds: one card cannot be inflated by a hostile snapshot and the
// whole reply stays small. Only the latest rows are shown; the rest are
// counted, never silently dropped.
const (
	diagMaxTools  = 8
	diagMaxChecks = 8
	diagMaxName   = 40
	diagMaxCheck  = 40
	diagMaxSimple = 64
)

// diagStatuses is the fixed status vocabulary the tool ring may store. Any
// other value is rendered as "unknown", never echoed.
var diagStatuses = map[string]struct{}{
	"ok": {}, "error": {}, "denied": {}, "duplicate": {},
	"capped": {}, "invalid_args": {}, "unknown": {},
}

// diagCleanToken bounds one token and rejects anything outside a conservative
// allowlist (letters, digits, underscore, dash, dot, plus). A hostile name or
// check that carries separators, URLs, JIDs or control text collapses to the
// fallback instead of reaching the card.
func diagCleanToken(s string, max int, fallback string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return fallback
	}
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' || r == '+'
		if !ok {
			return fallback
		}
	}
	return boundRunes(s, max)
}

// diagWIB renders a diagnostic timestamp on the operator's WIB clock (fixed
// +7, no DST) to the minute. Runtime keeps storing UTC.
func diagWIB(t time.Time) string {
	return uiDate(t.UTC().Format(time.RFC3339))
}

// diagCleanWIB parses a cached RFC3339 stamp and renders it in WIB. A missing
// or unparseable value stays "belum diamati": the stored runtime string is
// never echoed, rewritten or guessed.
func diagCleanWIB(s string) string {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	if err != nil {
		return "belum diamati"
	}
	return diagWIB(t)
}

// diagCleanStatus maps a stored status onto the fixed vocabulary.
func diagCleanStatus(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if _, ok := diagStatuses[s]; ok {
		return s
	}
	return "unknown"
}

func (oe *operatorExtra) aiDiagCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		if cc == nil || cc.Reply == nil {
			return &dispatch.UsageError{Message: "jalur balasannya belum siap, coba lagi bentar ya."}
		}
		// Canceled admission: read no snapshot and send no card.
		if err := ctx.Err(); err != nil {
			return err
		}
		var startedAt time.Time
		wired := oe != nil && oe.deps != nil && oe.deps.Diagnostics != nil
		if oe != nil && oe.deps != nil {
			startedAt = oe.deps.StartedAt
		}
		var snap RuntimeDiagnostics
		if wired {
			snap = oe.deps.Diagnostics()
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return replyText(ctx, cc, renderAIDiag(snap, wired, startedAt))
	}
}

// renderAIDiag builds the three-card report from a bounded snapshot. wired is
// false when the runtime never attached Diagnostics: version/commit/uptime may
// still come from buildinfo/StartedAt, but every observed metric stays unknown.
func renderAIDiag(snap RuntimeDiagnostics, wired bool, startedAt time.Time) string {
	version, commit, _ := buildinfo.Summary()
	uptime := "belum diamati"
	if !startedAt.IsZero() {
		uptime = formatDuration(time.Since(startedAt))
	}
	scheduler := "belum diamati"
	aiRow := "belum diamati"
	workerRow := "belum diamati"
	readiness := "belum diamati"
	readinessAt := "belum diamati"
	takenAt := ""
	if wired {
		if v := diagCleanToken(snap.Version, diagMaxSimple, ""); v != "" {
			version = v
		}
		if c := diagCleanToken(snap.Commit, diagMaxSimple, ""); c != "" {
			commit = c
		}
		if snap.Uptime > 0 {
			uptime = formatDuration(snap.Uptime)
		}
		if !snap.GeneratedAt.IsZero() {
			takenAt = diagWIB(snap.GeneratedAt)
		}
		if snap.SchedulerAvailable {
			scheduler = "aktif"
			aiRow = fmt.Sprintf("%d/%d/%d", snap.AIQueued, snap.AIBusy, snap.AIDropped)
			workerRow = fmt.Sprintf("%d/%d", snap.AIWorkers, snap.AILimit)
		}
		if s := diagCleanToken(snap.ReadinessStatus, diagMaxSimple, ""); s != "" {
			switch s {
			case "degraded":
				readiness = "Terganggu"
			case "ok", "ready":
				readiness = "Siap"
			case "not_ready", "unready":
				readiness = "Belum siap"
			default:
				readiness = "Belum diketahui"
			}
		}
		readinessAt = diagCleanWIB(snap.ReadinessAt)
	}
	if version == "" {
		version = "belum diamati"
	}
	if commit == "" {
		commit = "belum diamati"
	}

	summaryRows := []string{
		uiFact("versi", version),
		uiFact("commit", commit),
		uiFact("Lama aktif", uptime),
	}
	if takenAt != "" {
		summaryRows = append(summaryRows, uiFact("Diambil", takenAt))
	}
	summaryRows = append(summaryRows,
		uiFact("antrean", scheduler),
		uiFact("AI (antre/aktif/terlewat)", aiRow),
		uiFact("pekerja/batas", workerRow),
	)
	if wired && snap.SchedulerAvailable {
		summaryRows = append(summaryRows, uiFact("terlewat sejak nyala", fmt.Sprintf("%d", snap.AIDropped)))
	}
	summary := uiCard("Kondisi AI", summaryRows...)

	checkRows := make([]string, 0, diagMaxChecks)
	if wired {
		for i, c := range snap.FailingChecks {
			if i >= diagMaxChecks {
				break
			}
			checkRows = append(checkRows, uiItem(diagCleanToken(c, diagMaxCheck, "unknown")))
		}
	}
	if len(checkRows) == 0 {
		checkRows = append(checkRows, uiFact("yang bermasalah", "belum kelihatan"))
	}
	readinessCard := uiCard("Kesiapan",
		uiFact("status", readiness),
		uiFact("dicek", readinessAt),
		uiFact("batas layanan", "belum kelihatan"),
	)
	readinessCard = uiJoin(readinessCard, uiCard("Pemeriksaan Lanjutan", checkRows...))

	toolRows := make([]string, 0, diagMaxTools)
	total := 0
	if wired {
		total = len(snap.Tools)
		for i, t := range snap.Tools {
			if i >= diagMaxTools {
				break
			}
			status := map[string]string{
				"ok": "beres", "error": "belum berhasil", "denied": "ga diizinkan",
				"duplicate": "terlewat", "capped": "dibatasi", "invalid_args": "input ga cocok",
				"unknown": "belum diketahui",
			}[diagCleanStatus(t.Status)]
			row := fmt.Sprintf("%s · %s · %dms",
				diagCleanToken(t.Name, diagMaxName, "unknown"), status, t.DurationMS)
			if t.Truncated {
				row += " · ringkasan dipotong"
			}
			toolRows = append(toolRows, uiItem(row))
		}
	}
	if len(toolRows) == 0 {
		toolRows = append(toolRows, uiFact("aktivitas", "belum kelihatan"))
	}
	toolsCard := uiCard("Aktivitas Terakhir", toolRows...)

	cards := []string{summary, readinessCard, toolsCard}
	if total > diagMaxTools {
		cards = append(cards, uiNote(fmt.Sprintf("Menampilkan %d dari %d aktivitas terakhir.", diagMaxTools, total)))
	}
	if !wired {
		cards = append(cards, uiNote("info kondisi bot belum tersedia nih."))
	}
	return uiJoin(cards...)
}
