package panel

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/toolsupdate"
)

const siteDays = 14

var toolNames = []string{toolsupdate.ToolYTDLP, toolsupdate.ToolGalleryDL}

type toolView struct {
	Name    string `json:"name"`
	Changed int64  `json:"changed"`
}

type cookieView struct {
	Name    string `json:"name"`
	Exists  bool   `json:"exists"`
	Rows    int    `json:"rows"`
	Changed int64  `json:"changed"`
}

func (s *Server) tools() (Tools, error) {
	rt := s.runtime.Load()
	if rt == nil || rt.Tools == nil {
		return nil, errStarting
	}
	return rt.Tools, nil
}

func (s *Server) systemRoutes(mux *http.ServeMux) {
	s.storageRoutes(mux)
	ownEnv := s.path(config.EnvOverridesPath)
	s.get(mux, "/env", func(*http.Request) (any, error) { return config.EditableEnv(ownEnv) })
	s.change(mux, "PUT /env/{name}", "env.change", func(r *http.Request) (any, error) {
		var body struct {
			Value string `json:"value"`
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		n := noteOf(r)
		n.target, n.after = r.PathValue("name"), cmp.Or(strings.TrimSpace(body.Value), "ikut .env")
		before, err := config.SaveEnvOverride(ownEnv, n.target, body.Value)
		n.before = cmp.Or(before, "ikut .env")
		if errors.Is(err, config.ErrEnvValue) {
			return nil, badRequest("Setelan ini tidak bisa diisi seperti itu.")
		}
		return true, err
	})

	s.get(mux, "/downloads", func(r *http.Request) (any, error) {
		sites, err := s.stats.daily(r.Context(), store.MetricDownload, siteDays)
		if err != nil {
			return nil, err
		}
		tools := []toolView{}
		for _, name := range toolNames {
			t := toolView{Name: name}
			if info, err := os.Stat(filepath.Join(s.opts.Env.ToolBinDir, name)); err == nil {
				t.Changed = info.ModTime().UnixMilli()
			}
			tools = append(tools, t)
		}
		cookies := []cookieView{}
		for _, f := range download.CookieFiles(s.opts.Root) {
			v := cookieView{Name: f.Name, Exists: f.Exists, Rows: f.Rows}
			if f.Exists {
				v.Changed = f.Changed.UnixMilli()
			}
			cookies = append(cookies, v)
		}
		return map[string]any{"days": siteDays, "sites": sites, "tools": tools, "cookies": cookies}, nil
	})
	// Asking a program for its version starts it, so the page loads this apart.
	s.get(mux, "/tools/versions", func(r *http.Request) (any, error) {
		tools, err := s.tools()
		if err != nil {
			return nil, err
		}
		out := map[string]string{}
		for _, name := range toolNames {
			v, err := tools.Version(r.Context(), name)
			if err != nil {
				s.opts.Logger.Warn("panel_tool_version_failed", "tool", name, "err", err)
			}
			out[name] = v
		}
		return out, nil
	})
	for _, name := range toolNames {
		s.change(mux, "POST /tools/"+name+"/update", "tool.update", func(r *http.Request) (any, error) {
			tools, err := s.tools()
			if err != nil {
				return nil, err
			}
			n := noteOf(r)
			n.target = name
			res, err := tools.Update(r.Context(), name)
			if errors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}
			if err != nil {
				s.opts.Logger.Warn("panel_tool_update_failed", "tool", name, "err", err)
				return nil, &apiError{status: 502, code: "update_failed", message: "Pembaruan gagal. Versi lama masih dipakai."}
			}
			n.before, n.after = res.From, res.To
			return map[string]any{"updated": res.Updated, "version": res.To, "skipped": res.Skipped}, nil
		})
	}

	s.change(mux, "PUT /cookies/{name}", "cookie.replace", func(r *http.Request) (any, error) {
		name := r.PathValue("name")
		noteOf(r).target = name
		data, err := s.upload(r, download.MaxCookieFile)
		if err != nil {
			return nil, err
		}
		rows, err := download.SaveCookieFile(s.opts.Root, name, data)
		switch {
		case errors.Is(err, download.ErrCookieFile):
			return nil, badRequest("Itu bukan file cookie untuk situs ini. Pakai ekspor format Netscape (cookies.txt).")
		case errors.Is(err, fs.ErrNotExist):
			return nil, notFound("File cookie itu tidak dikenal.")
		}
		return map[string]int{"rows": rows}, err
	})
	s.change(mux, "DELETE /cookies/{name}", "cookie.delete", func(r *http.Request) (any, error) {
		noteOf(r).target = r.PathValue("name")
		err := download.DeleteCookieFile(s.opts.Root, r.PathValue("name"))
		if errors.Is(err, fs.ErrNotExist) {
			return nil, notFound("File cookie itu sudah tidak ada.")
		}
		return true, err
	})
}

// background runs a job that ends with the panel.
func (s *Server) background(name string, limit time.Duration, job func(ctx context.Context)) {
	s.wg.Go(func() {
		defer s.recovered(name)
		ctx, cancel := context.WithTimeout(s.life, limit)
		defer cancel()
		job(ctx)
	})
}
