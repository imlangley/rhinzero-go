package panel

import (
	"errors"
	"net/http"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

const (
	actionLogin       = "panel.login"
	actionLoginFailed = "panel.login_failed"
	actionLogout      = "panel.logout"
)

type passwordBody struct {
	Password string `json:"password"`
}

// verify checks the password and logs a failure with who tried.
func (s *Server) verify(r *http.Request, login string) error {
	var body passwordBody
	if err := decode(r, &body); err != nil {
		return err
	}
	err := s.auth.check(body.Password, time.Now())
	if err == nil {
		return nil
	}
	s.logChange(r.Context(), store.AuditEntry{Origin: store.OriginPanel, Action: actionLoginFailed, Target: login,
		After: deviceName(r.UserAgent()), Result: store.AuditFailed})
	if errors.Is(err, errTooManyLogins) {
		return &apiError{status: 429, code: "too_many", message: "Terlalu banyak salah. Coba lagi 15 menit lagi."}
	}
	return &apiError{status: 401, code: "wrong_password", message: "Password salah."}
}

func (s *Server) signIn(w http.ResponseWriter, r *http.Request) {
	login, _ := s.auth.allowedUser(r)
	if err := s.verify(r, login); err != nil {
		s.writeError(w, r, err)
		return
	}
	token, err := newToken()
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	now, device := time.Now(), deviceName(r.UserAgent())
	sess := store.PanelSession{TokenHash: tokenHash(token), AuthTag: s.auth.tag, Login: login, Device: device,
		CreatedAt: now.UnixMilli(), LastSeenAt: now.UnixMilli(), ConfirmedAt: now.UnixMilli()}
	if err := s.opts.DB.CreatePanelSession(r.Context(), sess); err != nil {
		s.writeError(w, r, err)
		return
	}
	s.logChange(r.Context(), store.AuditEntry{Origin: store.OriginPanel, Action: actionLogin, Target: login, After: device})
	if s.opts.OnSignIn != nil {
		s.opts.OnSignIn(device)
	}
	http.SetCookie(w, s.auth.sessionCookie(token, int(store.PanelSessionMax.Seconds())))
	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]string{"device": device}})
}

type sessionView struct {
	ID       string `json:"id"`
	Device   string `json:"device"`
	Created  int64  `json:"created"`
	LastSeen int64  `json:"lastSeen"`
	Current  bool   `json:"current"`
}

func (s *Server) sessionRoutes(mux *http.ServeMux) {
	s.get(mux, "/session", func(r *http.Request) (any, error) {
		sess := sessionOf(r)
		return map[string]any{"login": sess.Login, "device": sess.Device}, nil
	})
	s.get(mux, "/sessions", func(r *http.Request) (any, error) {
		list, err := s.opts.DB.ListPanelSessions(r.Context(), s.auth.tag, time.Now())
		if err != nil {
			return nil, err
		}
		out := make([]sessionView, 0, len(list))
		for _, one := range list {
			out = append(out, sessionView{ID: s.auth.seal(one.TokenHash), Device: one.Device, Created: one.CreatedAt,
				LastSeen: one.LastSeenAt, Current: one.TokenHash == sessionOf(r).TokenHash})
		}
		return out, nil
	})
	mux.HandleFunc("POST /api/v1/session/confirm", func(w http.ResponseWriter, r *http.Request) {
		sess := sessionOf(r)
		if err := s.verify(r, sess.Login); err != nil {
			s.writeError(w, r, err)
			return
		}
		if err := s.opts.DB.TouchPanelSession(r.Context(), sess.TokenHash, time.Now(), true); err != nil {
			s.writeError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": true})
	})
	mux.HandleFunc("DELETE /api/v1/session", func(w http.ResponseWriter, r *http.Request) {
		sess := sessionOf(r)
		if err := s.opts.DB.DeletePanelSession(r.Context(), sess.TokenHash); err != nil {
			s.writeError(w, r, err)
			return
		}
		s.logChange(r.Context(), store.AuditEntry{Origin: store.OriginPanel, Action: actionLogout, Target: sess.Login, After: sess.Device})
		http.SetCookie(w, s.auth.sessionCookie("", -1))
		writeJSON(w, http.StatusOK, map[string]any{"data": true})
	})
	s.change(mux, "DELETE /sessions/{id}", actionLogout, "", func(r *http.Request) (any, error) {
		n := noteOf(r)
		n.target = sessionOf(r).Login
		if r.PathValue("id") == "all" {
			n.after = "semua perangkat"
			return true, s.opts.DB.DeletePanelSession(r.Context(), "")
		}
		hash, ok := s.auth.open(r.PathValue("id"))
		if !ok || hash == "" {
			return nil, notFound("Perangkat itu tidak ditemukan.")
		}
		return true, s.opts.DB.DeletePanelSession(r.Context(), hash)
	})
}
