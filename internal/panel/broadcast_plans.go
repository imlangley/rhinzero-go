package panel

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
)

const (
	planLate      = 30 * time.Minute // later than this, a scheduled broadcast is not sent
	planAhead     = 90 * 24 * time.Hour
	planSoonest   = time.Minute
	maxPlanName   = 60
	maxTargetList = 500
	wordSend      = "KIRIM"
)

type planView struct {
	ID      string       `json:"id"`
	Name    string       `json:"name"`
	Status  string       `json:"status"`
	AsGroup bool         `json:"groupStatus"`
	Text    string       `json:"text"`
	Mime    string       `json:"mime"`
	Targets []planTarget `json:"targets"`
	SendAt  int64        `json:"sendAt"`
	RunID   string       `json:"runId"`
	Problem string       `json:"problem"`
	At      int64        `json:"at"`
}

type planTarget struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func newID(prefix string) string { return prefix + strings.ToLower(rand.Text()) }

func (s *Server) planTargets(jids []string) []planTarget {
	out := []planTarget{}
	for _, jid := range jids {
		out = append(out, planTarget{ID: s.auth.seal(jid), Name: cmp.Or(s.groupName(jid), maskID(jid))})
	}
	return out
}

func broadcastMode(status bool) string {
	if status {
		return "status"
	}
	return "chat"
}

func (s *Server) planRoutes(mux *http.ServeMux) {
	db := s.opts.DB
	s.get(mux, "/broadcast-plans", func(r *http.Request) (any, error) {
		if _, err := s.groupList(r.Context()); err != nil && asAPIError(err) == nil {
			return nil, err
		}
		plans, err := db.ListBroadcastPlans(r.Context())
		if err != nil {
			return nil, err
		}
		out := []planView{}
		for _, p := range plans {
			out = append(out, planView{ID: p.ID, Name: p.Name, Status: p.Status, AsGroup: p.Mode == broadcastMode(true), Text: p.Text, Mime: p.Mime,
				Targets: s.planTargets(p.Targets), SendAt: p.SendAt, RunID: p.RunID, Problem: p.Problem, At: p.UpdatedAt})
		}
		return out, nil
	})
	s.file(mux, "/broadcast-plans/{id}/media", func(r *http.Request) (string, []byte, error) {
		p, err := db.GetBroadcastPlan(r.Context(), r.PathValue("id"))
		if err == nil && len(p.Media) == 0 {
			err = store.ErrNotFound
		}
		return p.Mime, p.Media, err
	})
	for _, route := range []struct{ path, word string }{{"/broadcast-plans", ""}, {"/broadcast-plans/large", wordSend}} {
		s.change(mux, "POST "+route.path, "broadcast.plan", route.word, func(r *http.Request) (any, error) { return s.savePlan(r, route.word != "") })
	}
	s.change(mux, "DELETE /broadcast-plans/{id}", "broadcast.plan_delete", "", func(r *http.Request) (any, error) {
		p, err := db.GetBroadcastPlan(r.Context(), r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		noteOf(r).target = p.Name
		return true, db.DeleteBroadcastPlan(r.Context(), p.ID)
	})

	s.get(mux, "/target-lists", func(r *http.Request) (any, error) {
		lists, err := db.ListTargetLists(r.Context())
		if err != nil {
			return nil, err
		}
		out := []map[string]any{}
		for _, l := range lists {
			out = append(out, map[string]any{"id": l.ID, "name": l.Name, "targets": s.planTargets(l.Targets)})
		}
		return out, nil
	})
	s.change(mux, "POST /target-lists", "broadcast.list", "", func(r *http.Request) (any, error) {
		var body struct {
			Name    string   `json:"name"`
			Targets []string `json:"targets"`
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		name, err := planName(body.Name)
		if err != nil {
			return nil, err
		}
		targets, err := s.openGroups(body.Targets)
		if err != nil {
			return nil, err
		}
		if len(targets) == 0 {
			return nil, badRequest("Pilih grupnya dulu.")
		}
		noteOf(r).target, noteOf(r).after = name, fmt.Sprintf("%d grup", len(targets))
		return true, db.SaveTargetList(r.Context(), store.TargetList{ID: newID("l"), Name: name, Targets: targets})
	})
	s.change(mux, "DELETE /target-lists/{id}", "broadcast.list_delete", "", func(r *http.Request) (any, error) {
		return true, db.DeleteTargetList(r.Context(), r.PathValue("id"))
	})
}

func planName(raw string) (string, error) {
	name := strings.Join(strings.Fields(raw), " ")
	if name == "" || utf8.RuneCountInString(name) > maxPlanName {
		return "", badRequest(fmt.Sprintf("Namanya harus 1 sampai %d huruf.", maxPlanName))
	}
	return name, nil
}

func (s *Server) openGroups(ids []string) ([]string, error) {
	if len(ids) > maxTargetList {
		return nil, badRequest(fmt.Sprintf("Paling banyak %d grup.", maxTargetList))
	}
	var out []string
	for _, id := range ids {
		jid, ok := s.auth.open(id)
		if !ok || !strings.HasSuffix(jid, "@g.us") {
			return nil, badRequest("Salah satu grup tidak dikenal. Muat ulang halaman.")
		}
		if !slices.Contains(out, jid) {
			out = append(out, jid)
		}
	}
	return out, nil
}

// broadcastBody is the form every broadcast route takes.
type broadcastBody struct {
	Status  bool     `json:"status"`
	Text    string   `json:"text"`
	Media   string   `json:"media"` // an uploaded file, or the plan that holds it
	Targets []string `json:"targets"`
	Plan    string   `json:"plan"` // the saved plan this replaces
	Name    string   `json:"name"`
	SendAt  int64    `json:"sendAt"` // 0 keeps it as a draft
}

// broadcastRequest turns the form into a request with its file read.
func (s *Server) broadcastRequest(ctx context.Context, body broadcastBody) (commands.BroadcastRequest, error) {
	req := commands.BroadcastRequest{Status: body.Status, Text: body.Text}
	var err error
	if body.Plan != "" {
		if _, err := s.opts.DB.GetBroadcastPlan(ctx, body.Plan); err != nil {
			return req, err
		}
	}
	if req.Targets, err = s.openGroups(body.Targets); err != nil || body.Media == "" {
		return req, err
	}
	s.draftMu.Lock()
	draft := s.draft
	s.draftMu.Unlock()
	if draft != nil && draft.id == body.Media && time.Since(draft.at) <= draftFresh {
		req.Mime = draft.mime
		if req.Media, err = os.ReadFile(draft.path); err != nil {
			return req, fmt.Errorf("panel: broadcast media: %w", err)
		}
		return req, nil
	}
	p, err := s.opts.DB.GetBroadcastPlan(ctx, body.Media)
	if errors.Is(err, store.ErrNotFound) || (err == nil && len(p.Media) == 0) {
		return req, badRequest("Medianya sudah tidak tersimpan. Pilih lagi filenya.")
	}
	req.Media, req.Mime = p.Media, p.Mime
	return req, err
}

// savePlan stores a draft, or a broadcast that is sent at its time.
func (s *Server) savePlan(r *http.Request, large bool) (any, error) {
	d, err := s.deps()
	if err != nil {
		return nil, err
	}
	var body broadcastBody
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	name, err := planName(body.Name)
	if err != nil {
		return nil, err
	}
	req, err := s.broadcastRequest(r.Context(), body)
	if err != nil {
		return nil, err
	}
	if len(body.Text) > maxBody/4 {
		return nil, badRequest("Teksnya terlalu panjang.")
	}
	p := store.BroadcastPlan{ID: cmp.Or(body.Plan, newID("b")), Name: name, Mode: broadcastMode(body.Status), Text: body.Text, Mime: req.Mime, Media: req.Media,
		Targets: req.Targets, Status: store.PlanDraft}
	if body.SendAt > 0 {
		at := time.UnixMilli(body.SendAt)
		if time.Until(at) < planSoonest || time.Until(at) > planAhead {
			return nil, badRequest("Pilih waktu antara 1 menit dan 90 hari dari sekarang.")
		}
		b, err := d.PlanBroadcast(r.Context(), req)
		if err != nil {
			return nil, settingFailure(err)
		}
		_, limit := d.BroadcastQuota()
		switch {
		case b.Targets() == 0:
			return nil, badRequest("Pilih grup tujuannya dulu.")
		case b.Targets() > limit:
			return nil, badRequest(fmt.Sprintf("Satu siaran paling banyak %d grup per jam.", limit))
		case b.Large() && !large:
			return nil, badRequest("Tujuannya lebih dari 50 grup, jadi perlu ketik " + wordSend + ".")
		}
		p.Status, p.SendAt = store.PlanScheduled, body.SendAt
	}
	noteOf(r).target, noteOf(r).after = name, "draf"
	if p.SendAt > 0 {
		noteOf(r).after = fmt.Sprintf("%d grup, %s WIB", len(p.Targets), time.UnixMilli(p.SendAt).In(store.WIB).Format("02/01 15.04"))
	}
	err = s.opts.DB.SaveBroadcastPlan(r.Context(), p)
	if errors.Is(err, store.ErrPlansFull) {
		return nil, conflict("full", fmt.Sprintf("Sudah ada %d draf dan jadwal. Hapus salah satu dulu.", store.MaxBroadcastPlans))
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, conflict("sending", "Siaran itu sedang dikirim, jadi tidak bisa diubah.")
	}
	return map[string]string{"id": p.ID}, err
}

// keepSent holds the content of a sent broadcast for a week, so the groups
// that failed can get it again.
func (s *Server) keepSent(ctx context.Context, body broadcastBody, req commands.BroadcastRequest, runID string) {
	name := cmp.Or(strings.Join(strings.Fields(body.Name), " "), "Siaran "+time.Now().In(store.WIB).Format("02/01 15.04"))
	err := s.opts.DB.SaveBroadcastPlan(ctx, store.BroadcastPlan{ID: cmp.Or(body.Plan, newID("b")), Name: name, Mode: broadcastMode(body.Status), Text: body.Text,
		Mime: req.Mime, Media: req.Media, Targets: req.Targets, Status: store.PlanSent, RunID: runID})
	if err != nil {
		s.opts.Logger.Warn("panel_broadcast_keep_failed", "err", err)
	}
}

// sendDue starts the next scheduled broadcast whose time has come. One that is
// too late is closed instead of surprising people hours later.
func (s *Server) sendDue(ctx context.Context, now time.Time) error {
	d, err := s.deps()
	if err != nil {
		return nil //nolint:nilerr // still starting
	}
	plans, err := s.opts.DB.ListBroadcastPlans(ctx)
	if err != nil {
		return err
	}
	due := slices.DeleteFunc(plans, func(p store.BroadcastPlan) bool { return p.Status != store.PlanScheduled || p.SendAt > now.UnixMilli() })
	slices.SortFunc(due, func(a, b store.BroadcastPlan) int { return cmp.Compare(a.SendAt, b.SendAt) })
	for _, p := range due {
		if now.Sub(time.UnixMilli(p.SendAt)) > planLate {
			if err := s.opts.DB.ClosePlan(ctx, p.ID, store.PlanMissed, "", "Bot atau WhatsApp tidak siap waktu jadwalnya, jadi tidak dikirim."); err != nil {
				return err
			}
			continue
		}
		if wa.State(s.waState()) != wa.StateConnected || len(d.BroadcastRunning()) > 0 || !s.sending.CompareAndSwap(false, true) {
			return nil // tried again in a minute
		}
		return s.startPlan(ctx, d, p.ID, now)
	}
	return nil
}

func (s *Server) startPlan(ctx context.Context, d *commands.Deps, id string, now time.Time) error {
	started := false
	defer func() {
		if !started {
			s.sending.Store(false)
		}
	}()
	taken, err := s.opts.DB.ClaimBroadcastPlan(ctx, id, now.UnixMilli())
	if err != nil || !taken {
		return err
	}
	fail := func(err error) error {
		problem := "Tidak bisa dikirim. Rinciannya ada di Log."
		if api := asAPIError(settingFailure(err)); api != nil {
			problem = api.message
		}
		s.opts.Logger.Warn("panel_plan_failed", "err", err)
		return s.opts.DB.ClosePlan(ctx, id, store.PlanFailed, "", problem)
	}
	p, err := s.opts.DB.GetBroadcastPlan(ctx, id)
	if err != nil {
		return fail(err)
	}
	b, err := d.PlanBroadcast(ctx, commands.BroadcastRequest{SkipGone: true, Status: p.Mode == broadcastMode(true), Text: p.Text, Media: p.Media, Mime: p.Mime, Targets: p.Targets})
	if err != nil {
		return fail(err)
	}
	runID, err := b.Prepare(ctx)
	if err != nil {
		return fail(err)
	}
	problem := ""
	if b.Skipped > 0 {
		problem = fmt.Sprintf("%d grup dilewati karena bot sudah tidak di sana.", b.Skipped)
	}
	// Closed before the first message, so a crash can never send it twice.
	if err := s.opts.DB.ClosePlan(ctx, id, store.PlanSent, runID, problem); err != nil {
		return err
	}
	audit := store.AuditEntry{Origin: store.OriginSystem, Action: "broadcast.send", Target: p.Name, After: fmt.Sprintf("%d grup", b.Targets())}
	if err := s.opts.DB.AppendAudit(ctx, audit); err != nil {
		s.opts.Logger.Warn("panel_audit_failed", "err", err)
	}
	started = true
	s.deliver(b, "")
	return nil
}

// deliver sends a prepared broadcast in the background; the caller holds
// sending.
func (s *Server) deliver(b *commands.Broadcast, media string) {
	s.background("broadcast", broadcastBound, func(ctx context.Context) {
		defer s.sending.Store(false)
		if media != "" {
			defer s.dropDraft(media)
		}
		if err := b.Send(ctx); err != nil {
			s.opts.Logger.Error("panel_broadcast_failed", "err", err)
		}
	})
}
