// runtime_diagnostics.go — assembles one bounded in-RAM owner snapshot from
// the tool ring, the AI scheduler and the cached readiness summary. No DB,
// HTTP, provider, log-file or history read happens here.
package app

import (
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/buildinfo"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/health"
)

// buildRuntimeDiagnostics combines the captured components into one snapshot.
// Uptime is always current (now-startedAt): a cached readiness uptime is stale
// and only ReadinessStatus/ReadinessAt describe the cached observation.
// Version/Commit prefer the immutable readiness values, then buildinfo.
func buildRuntimeDiagnostics(now, startedAt time.Time, sched *scheduler, cat *tools.Catalog, ready *health.ReadinessSnapshot) commands.RuntimeDiagnostics {
	out := commands.RuntimeDiagnostics{
		GeneratedAt: now,
		Uptime:      now.Sub(startedAt),
	}
	version, commit, _ := buildinfo.Summary()
	out.Version, out.Commit = version, commit
	if ready != nil {
		if ready.Version != "" {
			out.Version = ready.Version
		}
		if ready.Commit != "" {
			out.Commit = ready.Commit
		}
		out.ReadinessStatus = ready.Status
		out.ReadinessAt = ready.GeneratedAt
		if len(ready.Summary.FailingChecks) > 0 {
			out.FailingChecks = append([]string(nil), ready.Summary.FailingChecks...)
		}
	}
	if sched != nil {
		st := sched.status()
		out.SchedulerAvailable = true
		out.AIQueued, out.AIBusy, out.AIDropped = st.Queued, st.Busy, st.Dropped
		out.AIWorkers, out.AILimit = st.Workers, st.Limit
	}
	if cat != nil {
		out.Tools = cat.Diagnostics()
	}
	return out
}
