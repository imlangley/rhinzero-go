package panel

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/buildinfo"
	"github.com/imlangley/rhinzero-go/internal/health"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
)

const (
	failWindow     = time.Hour
	failMinRuns    = 10
	failPercent    = 30
	minDiskPercent = 15
	maxCookieAge   = 30 * 24 * time.Hour
	usualDays      = 7
	planWarn       = 3 * 24 * time.Hour
	usualMin       = 3 // fewer days say nothing about what is usual
)

// Attention is one thing the owner should look at.
type Attention struct {
	ID    string `json:"id"`
	Level string `json:"level"` // warn | down
	Title string `json:"title"`
	Since int64  `json:"since,omitempty"`
	Link  string `json:"link"`
	Label string `json:"label"`
}

type figure struct {
	Name  string `json:"name"`
	Today int64  `json:"today"`
	Usual int64  `json:"usual"`
}

type overview struct {
	Level     string      `json:"level"` // ok | warn | down | starting
	WhatsApp  string      `json:"whatsapp"`
	Since     int64       `json:"since,omitempty"`
	Started   int64       `json:"started"`
	Attention []Attention `json:"attention"`
	Today     []figure    `json:"today"`
	Recent    []Activity  `json:"recent"`
}

func (s *Server) overviewRoutes(mux *http.ServeMux) {
	s.get(mux, "/overview", func(r *http.Request) (any, error) { return s.overview(r.Context()) })
	s.get(mux, "/queues", func(*http.Request) (any, error) { return s.queues(), nil })
	s.get(mux, "/about", func(r *http.Request) (any, error) { return s.about(r.Context()) })
	s.get(mux, "/metrics", func(r *http.Request) (any, error) {
		kind := cmp.Or(r.URL.Query().Get("kind"), store.MetricCommand)
		return s.stats.daily(r.Context(), kind, intParam(r, "days", 7, 90))
	})
	s.get(mux, "/logs", func(r *http.Request) (any, error) {
		if s.opts.Logs == nil {
			return []LogLine{}, nil
		}
		level, word := r.URL.Query().Get("level"), strings.ToLower(r.URL.Query().Get("q"))
		return s.opts.Logs.list(func(l LogLine) bool {
			return logRank(l.Level) >= logRank(level) &&
				(word == "" || strings.Contains(strings.ToLower(l.Msg+" "+l.Attrs), word))
		}, intParam(r, "limit", 200, logLines)), nil
	})
	s.get(mux, "/audit", s.auditList)
}

func logRank(level string) int {
	return slices.Index([]string{"DEBUG", "INFO", "WARN", "ERROR"}, strings.ToUpper(level))
}

func intParam(r *http.Request, name string, def, limit int) int {
	n, err := strconv.Atoi(r.URL.Query().Get(name))
	if err != nil || n <= 0 {
		return def
	}
	return min(n, limit)
}

func (s *Server) queues() []health.QueueStatus {
	out := []health.QueueStatus{}
	if rt := s.runtime.Load(); rt != nil && rt.Lanes != nil {
		out = append(out, rt.Lanes()...)
	}
	if s.opts.Queues != nil {
		out = append(out, s.opts.Queues()...)
	}
	return out
}

func (s *Server) overview(ctx context.Context) (overview, error) {
	o := overview{Level: "ok", WhatsApp: s.waState(), Started: s.started.UnixMilli(), Recent: s.stats.Recent(20, 0)}
	last, err := s.opts.DB.ListAudit(ctx, store.AuditQuery{Origin: store.OriginSystem, Action: actionWAState, Limit: 1})
	if err != nil {
		return o, err
	}
	if len(last) == 1 && last[0].After == o.WhatsApp {
		o.Since = last[0].CreatedAt
	}
	if o.Attention, err = s.attention(ctx, o); err != nil {
		return o, err
	}
	if o.Today, err = s.today(ctx); err != nil {
		return o, err
	}
	for _, a := range o.Attention {
		if a.Level == "down" {
			o.Level = "down"
			break
		}
		o.Level = "warn"
	}
	if s.runtime.Load() == nil {
		o.Level = "starting"
	}
	return o, nil
}

func (s *Server) attention(ctx context.Context, o overview) ([]Attention, error) {
	out := []Attention{}
	add := func(id, level, title, link, label string, since int64) {
		out = append(out, Attention{ID: id, Level: level, Title: title, Link: link, Label: label, Since: since})
	}
	switch wa.State(o.WhatsApp) {
	case wa.StateConnected, "":
	case wa.StatePairing, wa.StateLoggedOut:
		add("whatsapp", "down", "WhatsApp minta dipasangkan lagi", "/sistem/whatsapp", "Buka WhatsApp", o.Since)
	case wa.StateReplaced:
		add("whatsapp", "down", "Sesi WhatsApp dipakai di tempat lain", "/sistem/whatsapp", "Buka WhatsApp", o.Since)
	default:
		add("whatsapp", "down", "WhatsApp putus", "/sistem/whatsapp", "Buka WhatsApp", o.Since)
	}
	for _, q := range s.queues() {
		if q.Saturated || q.NearCapacity {
			fill := "hampir penuh"
			if q.Saturated {
				fill = "penuh"
			}
			add("queue."+q.Name, "warn", fmt.Sprintf("Antrean %s %s (%d dari %d)", queueName(q.Name), fill, q.Active+q.Queued, q.Max), "/sistem/antrean", "Lihat antrean", 0)
		}
	}
	for _, f := range s.failing() {
		add("command."+f.name, "warn", fmt.Sprintf("Perintah %s gagal %d dari %d kali dalam sejam", f.name, f.failed, f.runs), "/sistem/perintah?q="+f.name, "Lihat perintah", 0)
	}
	for id, name := range serviceNames {
		if runs, failed := s.stats.recentCalls(id); failingService(runs, failed) {
			add("service."+id, "warn", fmt.Sprintf("%s gagal %d dari %d kali dalam 15 menit", name, failed, runs), "/sistem/kesehatan", "Lihat kesehatan", 0)
		}
	}
	if s.opts.Preflight != nil {
		if report := s.opts.Preflight(); report != nil {
			for _, c := range report.Checks {
				if c.Status != health.StatusPass {
					add("check."+c.Name, "warn", "Pemeriksaan "+c.Name+" bermasalah", "/sistem/tentang", "Lihat sistem", s.started.UnixMilli())
				}
			}
		}
	}
	if free, total := diskSpace(s.opts.Root); total > 0 && free*100/total < minDiskPercent {
		add("disk", "warn", fmt.Sprintf("Sisa disk tinggal %d%%", free*100/total), "/sistem/penyimpanan", "Lihat penyimpanan", 0)
	}
	if used, high := memoryUse(); high > 0 && used > high {
		add("memory", "warn", "Pemakaian RAM di atas batas", "/sistem/penyimpanan", "Lihat penyimpanan", 0)
	}
	schedules, reminders, err := s.opts.DB.CountFailedDeliveries(ctx, time.Now().Add(-24*time.Hour).UnixMilli())
	if err != nil {
		return nil, err
	}
	if schedules > 0 {
		add("schedules", "warn", fmt.Sprintf("%d jadwal grup gagal terkirim", schedules), "/jadwal", "Lihat jadwal", 0)
	}
	if reminders > 0 {
		add("reminders", "warn", fmt.Sprintf("%d pengingat gagal terkirim", reminders), "/user", "Lihat user", 0)
	}
	ending, err := s.opts.DB.CountPlansEnding(ctx, time.Now().Add(planWarn).UnixMilli())
	if err != nil {
		return nil, err
	}
	if ending > 0 {
		add("plans", "warn", fmt.Sprintf("%d paket user habis dalam 3 hari", ending), "/user?tampil=ending", "Lihat user", 0)
	}
	plans, err := s.opts.DB.ListBroadcastPlans(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range plans {
		if (p.Status == store.PlanMissed || p.Status == store.PlanFailed) && time.Since(time.UnixMilli(p.UpdatedAt)) < 24*time.Hour {
			add("broadcast."+p.ID, "warn", "Siaran terjadwal \""+p.Name+"\" tidak terkirim", "/siaran?bagian=simpanan", "Lihat siaran", p.UpdatedAt)
		}
	}
	for _, f := range s.cookieFiles() {
		if age := time.Since(f.changed); age > maxCookieAge {
			add("cookie."+f.name, "warn", fmt.Sprintf("Cookie %s sudah lama tidak diganti", cookieSites.Replace(f.name)), "/sistem/unduhan", "Lihat unduhan", f.changed.UnixMilli())
		}
	}
	if s.unclean {
		add("restart", "warn", "Bot mati mendadak lalu menyala lagi", "/sistem/log", "Lihat log", s.started.UnixMilli())
	}
	return out, nil
}

type cookieFile struct {
	name    string
	changed time.Time
	size    int64
}

// cookieFiles lists the cookie exports by name and age; it never opens them.
// cookieSites turns a cookie file name into the site it belongs to.
var cookieSites = strings.NewReplacer("cookies-active", "semua situs", "-cookies", "", "cookies", "semua situs",
	"tiktok", "TikTok", "youtube", "YouTube", "instagram", "Instagram", "facebook", "Facebook", "reddit", "Reddit", "pinterest", "Pinterest", "x-cookies", "X")

func (s *Server) cookieFiles() []cookieFile {
	entries, err := os.ReadDir(filepath.Join(s.opts.Root, ".cookies"))
	if err != nil {
		return nil
	}
	var out []cookieFile
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || filepath.Ext(e.Name()) != ".txt" {
			continue
		}
		out = append(out, cookieFile{name: strings.TrimSuffix(e.Name(), ".txt"), changed: info.ModTime(), size: info.Size()})
	}
	return out
}

type failingCommand struct {
	name         string
	runs, failed int
}

func (s *Server) failing() []failingCommand {
	byName := map[string]*failingCommand{}
	for _, a := range s.stats.Recent(activityKept, time.Now().Add(-failWindow).UnixMilli()) {
		if a.Result != "ok" && a.Result != "failed" {
			continue
		}
		f := byName[a.Command]
		if f == nil {
			f = &failingCommand{name: a.Command}
			byName[a.Command] = f
		}
		f.runs++
		if a.Result == "failed" {
			f.failed++
		}
	}
	var out []failingCommand
	for _, f := range byName {
		if f.runs >= failMinRuns && f.failed*100 > f.runs*failPercent {
			out = append(out, *f)
		}
	}
	slices.SortFunc(out, func(a, b failingCommand) int { return cmp.Or(b.failed-a.failed, cmp.Compare(a.name, b.name)) })
	return out
}

// today compares today with the average of the previous days that have data.
func (s *Server) today(ctx context.Context) ([]figure, error) {
	now := time.Now()
	day, from := store.WIBDay(now), store.WIBDay(now.AddDate(0, 0, -usualDays))
	totals, err := s.opts.DB.ListDayTotals(ctx, from)
	if err != nil {
		return nil, err
	}
	commands, err := s.stats.daily(ctx, store.MetricCommand, usualDays+1)
	if err != nil {
		return nil, err
	}
	figures := []figure{{Name: "chats"}, {Name: "commands"}, {Name: "failed"}, {Name: "credits"}}
	days := make([]map[string]bool, len(figures))
	add := func(i int, on string, n int64) {
		if on == day {
			figures[i].Today += n
			return
		}
		figures[i].Usual += n
		if days[i] == nil {
			days[i] = map[string]bool{}
		}
		days[i][on] = true
	}
	for _, t := range totals {
		if t.Chats > 0 {
			add(0, t.Day, t.Chats)
		}
		if t.Credits > 0 {
			add(3, t.Day, t.Credits)
		}
	}
	for _, m := range commands {
		add(1, m.Day, m.Count)
		add(2, m.Day, m.Failed)
	}
	for i := range figures {
		n := int64(len(days[i]))
		if n < usualMin {
			figures[i].Usual = 0
			continue
		}
		figures[i].Usual /= n
	}
	return figures, nil
}

func queueName(name string) string {
	return cmp.Or(map[string]string{"control": "kontrol", "ordinary": "biasa", "heavy": "berat", "ai": "AI"}[name], name)
}

type aboutView struct {
	Version   string         `json:"version"`
	Commit    string         `json:"commit"`
	Go        string         `json:"go"`
	Started   int64          `json:"started"`
	Schema    int            `json:"schema"`
	Memory    uint64         `json:"memory"`
	MemoryMax uint64         `json:"memoryHigh"`
	Heap      uint64         `json:"heap"`
	DiskFree  uint64         `json:"diskFree"`
	DiskTotal uint64         `json:"diskTotal"`
	RhinAI    bool           `json:"rhinai"`
	RhinAPI   bool           `json:"rhinapi"`
	Checks    []health.Check `json:"checks"`
}

func (s *Server) about(ctx context.Context) (aboutView, error) {
	v := aboutView{Started: s.started.UnixMilli(), Checks: []health.Check{},
		RhinAI:  s.opts.Env.APIBaseURL != "" && s.opts.Env.APIKey != "",
		RhinAPI: s.opts.Env.RhinAPIBaseURL != "" && s.opts.Env.RhinAPIAPIKey != ""}
	v.Version, v.Commit, v.Go = buildinfo.Summary()
	var err error
	if v.Schema, err = s.opts.DB.SchemaVersion(ctx); err != nil {
		return v, err
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	v.Heap = mem.HeapInuse
	v.Memory, v.MemoryMax = memoryUse()
	v.DiskFree, v.DiskTotal = diskSpace(s.opts.Root)
	if s.opts.Preflight != nil {
		if report := s.opts.Preflight(); report != nil {
			for _, c := range report.Checks {
				// Details can hold paths; the name and status are enough here.
				v.Checks = append(v.Checks, health.Check{Name: c.Name, Status: c.Status, Message: observability.RedactString(c.Message)})
			}
		}
	}
	return v, nil
}
