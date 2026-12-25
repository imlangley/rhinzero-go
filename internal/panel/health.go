package panel

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
)

const (
	sampleEvery   = 5 * time.Minute
	alertAgain    = 24 * time.Hour // the same trouble is not told twice sooner
	alertBound    = 20 * time.Second
	alertLines    = 6
	dropWorth     = 5 * time.Minute // a shorter WhatsApp drop is not worth a message
	serviceWindow = 15 * time.Minute
	serviceMin    = 5
	servicePart   = 60 // percent
	serviceKept   = 400
	actionAlert   = "alert"
)

// serviceNames are the outside services whose calls are counted.
var serviceNames = map[string]string{"rhinai": "RhinAI", "rhinapi": "RhinAPI"}

type serviceCall struct {
	at   time.Time
	name string
	ok   bool
}

type serviceView struct {
	Name    string `json:"name"`
	Set     bool   `json:"set"`
	State   string `json:"state"` // ok | failing | quiet
	Today   int64  `json:"today"`
	Failed  int64  `json:"failed"`
	Average int64  `json:"averageMs"`
}

// recentCalls counts one service's calls in the last quarter of an hour.
func (c *Recorder) recentCalls(name string) (runs, failed int) {
	since := c.now().Add(-serviceWindow)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, call := range c.calls.newest(func(s serviceCall) bool { return s.name == name && s.at.After(since) }, serviceKept) {
		runs++
		if !call.ok {
			failed++
		}
	}
	return runs, failed
}

func failingService(runs, failed int) bool {
	return runs >= serviceMin && failed*100 >= runs*servicePart
}

func (s *Server) services(ctx context.Context) ([]serviceView, error) {
	today, err := s.stats.daily(ctx, store.MetricService, 1)
	if err != nil {
		return nil, err
	}
	env := s.opts.Env
	set := map[string]bool{"rhinai": env.APIBaseURL != "" && env.APIKey != "", "rhinapi": env.RhinAPIBaseURL != "" && env.RhinAPIAPIKey != ""}
	out := []serviceView{}
	for id, name := range serviceNames {
		v := serviceView{Name: name, Set: set[id], State: "quiet"}
		if runs, failed := s.stats.recentCalls(id); runs > 0 {
			v.State = "ok"
			if failingService(runs, failed) {
				v.State = "failing"
			}
		}
		for _, m := range today {
			if m.Name == id {
				v.Today, v.Failed, v.Average = v.Today+m.Count, v.Failed+m.Failed, v.Average+m.TotalMS
			}
		}
		if v.Today > 0 {
			v.Average /= v.Today
		}
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b serviceView) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

func (s *Server) healthRoutes(mux *http.ServeMux) {
	s.get(mux, "/health-history", func(r *http.Request) (any, error) {
		hours := intParam(r, "hours", 24, int(store.HealthRetention/time.Hour))
		// About a hundred points, however long the period is.
		step := max(sampleEvery, time.Duration(hours)*time.Hour/96)
		samples, err := s.opts.DB.ListHealthSamples(r.Context(), time.Now().Add(-time.Duration(hours)*time.Hour).UnixMilli(), step.Milliseconds())
		if err != nil {
			return nil, err
		}
		services, err := s.services(r.Context())
		if err != nil {
			return nil, err
		}
		memory, high := memoryUse()
		free, total := diskSpace(s.opts.Root)
		return map[string]any{"samples": samples, "stepMs": step.Milliseconds(), "services": services,
			"memory": memory, "memoryHigh": high, "diskFree": free, "diskTotal": total}, nil
	})
}

func (s *Server) sample(ctx context.Context, now time.Time) error {
	memory, _ := memoryUse()
	free, _ := diskSpace(s.opts.Root)
	h := store.HealthSample{At: now.UnixMilli(), Memory: int64(memory), DiskFree: int64(free), Online: wa.State(s.waState()) == wa.StateConnected} //nolint:gosec // sizes of one machine
	for _, q := range s.queues() {
		h.Waiting += int64(q.Queued)
	}
	return s.opts.DB.AddHealthSample(ctx, h)
}

// alerts remembers what was wrong a minute ago, so a blip tells nobody.
type alerts struct {
	seen    map[string]bool // present at the last check
	told    map[string]bool // told and not gone since
	offline time.Time       // when WhatsApp dropped, zero while connected
}

func (s *Server) alertsOn() bool {
	if s.opts.TellOwner == nil || s.runtime.Load() == nil {
		return false
	}
	if s.opts.Config == nil {
		return true
	}
	on := s.opts.Config.Snapshot().Cfg.OwnerAlerts
	return on == nil || *on
}

// checkAlerts tells the owner in WhatsApp about new trouble. A message that
// cannot be sent is tried again at the next check.
func (s *Server) checkAlerts(ctx context.Context, a *alerts, now time.Time) error {
	if !s.alertsOn() {
		*a = alerts{}
		return nil
	}
	state := s.waState()
	if wa.State(state) != wa.StateConnected {
		if a.offline.IsZero() {
			a.offline = now
		}
		return nil
	}
	list, err := s.attention(ctx, overview{WhatsApp: state})
	if err != nil {
		return err
	}
	seen, told := map[string]bool{}, map[string]bool{}
	var fresh []Attention
	for _, item := range list {
		seen[item.ID] = true
		if a.told[item.ID] {
			told[item.ID] = true
			continue
		}
		if !a.seen[item.ID] {
			continue
		}
		last, err := s.lastAudit(ctx, actionAlert, item.ID)
		if err != nil {
			return err
		}
		if now.Sub(last) < alertAgain {
			told[item.ID] = true
			continue
		}
		fresh = append(fresh, item)
	}
	a.seen, a.told = seen, told
	var lines []string
	if down := now.Sub(a.offline); !a.offline.IsZero() && down >= dropWorth {
		lines = append(lines, fmt.Sprintf("WhatsApp sempat putus %d menit, sekarang sudah tersambung lagi", int(down.Minutes())))
	}
	for _, item := range fresh {
		lines = append(lines, item.Title)
	}
	if len(lines) == 0 {
		a.offline = time.Time{}
		return nil
	}
	if extra := len(lines) - alertLines; extra > 0 {
		lines = append(lines[:alertLines], fmt.Sprintf("dan %d lagi", extra))
	}
	ctx, cancel := context.WithTimeout(ctx, alertBound)
	defer cancel()
	// Marked before sending: a message that may have arrived is not repeated.
	for _, item := range fresh {
		a.told[item.ID] = true
		if err := s.opts.DB.AppendAudit(ctx, store.AuditEntry{Origin: store.OriginSystem, Action: actionAlert, Target: item.ID, After: item.Title}); err != nil {
			return err
		}
	}
	a.offline = time.Time{}
	return s.opts.TellOwner(ctx, "Ada yang perlu dilihat di bot:\n\n- "+strings.Join(lines, "\n- ")+"\n\nRinciannya ada di panel. Peringatan ini bisa dimatikan di Sistem, Kesehatan.")
}
