package panel

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

type aiChatView struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Detail     string `json:"detail"`
	Messages   int64  `json:"messages"`
	Tokens     int64  `json:"tokens"`
	LastAt     int64  `json:"lastAt"`
	Summarised bool   `json:"summarised"`
}

type toolRun struct {
	Name   string    `json:"name"`
	Status string    `json:"status"`
	Millis int64     `json:"ms"`
	At     time.Time `json:"at"`
}

type modelView struct {
	Role  string `json:"role"`
	Model string `json:"model"`
}

func (s *Server) aiRoutes(mux *http.ServeMux) {
	s.get(mux, "/ai", func(r *http.Request) (any, error) {
		d, err := s.deps()
		if err != nil {
			return nil, err
		}
		env := s.opts.Env
		models := []modelView{}
		for _, m := range []modelView{{"Utama", env.Model}, {"Cepat", env.FastModel}, {"Cadangan", env.FallbackModel}, {"Gambar masuk", env.VisionModel},
			{"Buat dan ubah gambar", env.ImageEditModel}, {"Pencarian", env.SearchModel}, {"Pencarian cadangan", env.SearchFallbackModel},
			{"Pencarian orang", env.PersonSearchModel}, {"Baca halaman web", env.WebFetchModel}} {
			if m.Model != "" {
				models = append(models, m)
			}
		}
		tools := []toolRun{}
		if d.Diagnostics != nil {
			for _, t := range d.Diagnostics().Tools {
				tools = append(tools, toolRun{Name: t.Name, Status: t.Status, Millis: t.DurationMS, At: t.At})
			}
		}
		usage, err := s.stats.daily(r.Context(), store.MetricAIModel, intParam(r, "days", 7, 90))
		if err != nil {
			return nil, err
		}
		guards := []string{}
		if d.Config != nil {
			if g := d.Config.Snapshot().Cfg.PrivateAutoAIGuard; g != nil {
				for _, c := range g.Categories {
					guards = append(guards, c.Reason)
				}
			}
		}
		if usage == nil {
			usage = []store.DailyMetric{}
		}
		return map[string]any{"models": models, "tools": tools, "usage": usage, "guards": guards, "configured": env.APIBaseURL != ""}, nil
	})
	s.get(mux, "/ai/chats", func(r *http.Request) (any, error) {
		groups := r.URL.Query().Get("kind") == "group"
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		list, total, err := s.opts.DB.ListAIChats(r.Context(), groups, pageSize, offset)
		if err != nil {
			return nil, err
		}
		if groups {
			_, _ = s.groupList(r.Context()) // names only; the list works without them
		}
		out := make([]aiChatView, 0, len(list))
		for _, c := range list {
			v := aiChatView{ID: s.auth.seal(c.JID), Name: c.Name, Detail: maskID(c.JID), Messages: c.Messages, Tokens: c.Tokens, LastAt: c.LastAt, Summarised: c.Summarised}
			if groups {
				v.Name = s.groupName(c.JID)
			}
			out = append(out, v)
		}
		return map[string]any{"list": out, "total": total}, nil
	})
	s.change(mux, "DELETE /ai/chats/{id}", "ai.reset", "", func(r *http.Request) (any, error) {
		d, err := s.deps()
		if err != nil {
			return nil, err
		}
		jid, ok := s.auth.open(r.PathValue("id"))
		if !ok || !strings.Contains(jid, "@") {
			return nil, notFound("Chat itu tidak ditemukan.")
		}
		noteOf(r).target = jid
		if d.RunAIReset == nil {
			return nil, errOffline
		}
		return true, d.RunAIReset(r.Context(), jid)
	})
	s.change(mux, "POST /ai/reset", "ai.reset_all", "RESET", func(r *http.Request) (any, error) {
		d, err := s.deps()
		if err != nil {
			return nil, err
		}
		var body struct {
			Kind string `json:"kind"`
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		if body.Kind != "private" && body.Kind != "group" {
			return nil, badRequest("Pilih chat pribadi atau grup.")
		}
		total, done, err := d.ResetAIChats(r.Context(), body.Kind == "group")
		n := noteOf(r)
		n.target, n.after = body.Kind, strconv.Itoa(done)+" dari "+strconv.Itoa(total)+" chat"
		if err != nil && done == 0 {
			return nil, settingFailure(err)
		}
		return map[string]int{"total": total, "done": done}, nil
	})
}
