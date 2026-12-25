package panel

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/skip2/go-qrcode"
)

const (
	actionRestart  = "bot.restart"
	restartWindow  = 10 * time.Minute
	restartMax     = 2 // systemd gives up after five starts in two minutes
	restartDelay   = time.Second
	stateChanges   = 30
	qrPixels       = 512
	needsOwnPhone  = "Sesi WhatsApp ini tidak bisa disambungkan lagi dari sini. Restart bot, lalu lihat statusnya."
	codeFails      = "WhatsApp belum memberi kode. Pakai QR, atau coba lagi beberapa menit lagi."
	reconnectFails = "WhatsApp belum bisa dihubungi. Bot tetap mencoba sendiri."
)

// Session is the WhatsApp connection as the panel may control it. Signing out
// is not part of it on purpose.
type Session interface {
	Reconnect() error
	// Pairing returns the link code and QR; waiting is true until linked.
	Pairing() (code, qr string, waiting bool)
	PairCode(ctx context.Context) error
}

type stateView struct {
	At    int64  `json:"at"`
	State string `json:"state"`
}

func (s *Server) session() Session {
	if s.opts.Session == nil {
		return nil
	}
	return s.opts.Session()
}

func (s *Server) controlRoutes(mux *http.ServeMux) {
	s.get(mux, "/whatsapp", func(r *http.Request) (any, error) {
		changes, err := s.opts.DB.ListAudit(r.Context(), store.AuditQuery{Origin: store.OriginSystem, Action: actionWAState, Limit: stateChanges})
		if err != nil {
			return nil, err
		}
		states := []stateView{}
		for _, c := range changes {
			states = append(states, stateView{At: c.CreatedAt, State: c.After})
		}
		number := ""
		if d, err := s.deps(); err == nil && d.BotJID != "" {
			number = maskID(d.BotJID)
		}
		code, qr, waiting := "", "", false
		if ses := s.session(); ses != nil {
			code, qr, waiting = ses.Pairing()
		}
		return map[string]any{"state": s.waState(), "number": number, "changes": states, "code": code, "qr": qr != "", "waiting": waiting, "history": s.history.Load()}, nil
	})
	mux.HandleFunc("GET /api/v1/whatsapp/qr", func(w http.ResponseWriter, r *http.Request) {
		qr := ""
		if ses := s.session(); ses != nil {
			_, qr, _ = ses.Pairing()
		}
		if qr == "" {
			s.writeError(w, r, notFound("Tidak ada QR sekarang."))
			return
		}
		png, err := qrcode.Encode(qr, qrcode.Medium, qrPixels)
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png)
	})
	s.change(mux, "POST /whatsapp/reconnect", "whatsapp.reconnect", func(*http.Request) (any, error) {
		ses := s.session()
		if ses == nil {
			return nil, errStarting
		}
		err := ses.Reconnect()
		if errors.Is(err, wa.ErrNotReconnectable) {
			return nil, conflict("needs_restart", needsOwnPhone)
		}
		if err != nil {
			s.opts.Logger.Warn("panel_reconnect_failed", "err", err)
			return nil, &apiError{status: 502, code: "whatsapp_refused", message: reconnectFails}
		}
		return true, nil
	})
	s.change(mux, "POST /whatsapp/code", "whatsapp.code", func(r *http.Request) (any, error) {
		ses := s.session()
		if ses == nil {
			return nil, errStarting
		}
		err := ses.PairCode(r.Context())
		if errors.Is(err, wa.ErrNotReconnectable) {
			return nil, conflict("already_linked", "Bot sudah tertaut, jadi tidak perlu kode.")
		}
		if err != nil {
			s.opts.Logger.Warn("panel_pair_code_failed", "err", err)
			return nil, &apiError{status: 502, code: "whatsapp_refused", message: codeFails}
		}
		return true, nil
	})
	s.change(mux, "POST /restart", actionRestart, func(r *http.Request) (any, error) {
		if s.opts.Restart == nil {
			return nil, errStarting
		}
		last, err := s.opts.DB.ListAudit(r.Context(), store.AuditQuery{Origin: store.OriginPanel, Action: actionRestart, Limit: 20})
		if err != nil {
			return nil, err
		}
		recent := 0
		for _, e := range last {
			if e.Result == store.AuditOK && time.Since(time.UnixMilli(e.CreatedAt)) < restartWindow {
				recent++
			}
		}
		if recent >= restartMax {
			return nil, conflict("too_many_restarts", "Bot sudah direstart 2 kali dalam 10 menit. Tunggu sebentar, atau lihat Log dulu.")
		}
		time.AfterFunc(restartDelay, s.opts.Restart) // after this answer is on its way
		return map[string]int64{"startedAt": s.started.UnixMilli()}, nil
	})
}
