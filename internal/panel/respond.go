package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/store"
	"go.mau.fi/whatsmeow"
)

const (
	maxBody       = 1 << 20
	writeDeadline = 30 * time.Second
	slotWait      = 10 * time.Second
	// confirmHeader carries the word the owner typed for an R3 action.
	confirmHeader = "X-Confirm"
	idemHeader    = "Idempotency-Key"
)

// apiError is a failure whose message is ready to show.
type apiError struct {
	status        int
	code, message string
	// unknown marks an effect that may have happened; it is never repeated.
	unknown bool
}

func (e *apiError) Error() string { return e.code + ": " + e.message }

func badRequest(msg string) error { return &apiError{status: 400, code: "bad_request", message: msg} }
func notFound(msg string) error   { return &apiError{status: 404, code: "not_found", message: msg} }
func conflict(code, msg string) error {
	return &apiError{status: 409, code: code, message: msg}
}

var errStarting = &apiError{status: 503, code: "starting", message: "Bot masih mulai. Coba lagi sebentar."}
var errOffline = &apiError{status: 503, code: "whatsapp_offline", message: "WhatsApp sedang tidak tersambung, jadi aksi ini belum bisa dijalankan."}

func asAPIError(err error) *apiError {
	var api *apiError
	switch {
	case errors.As(err, &api):
		return api
	case errors.Is(err, store.ErrNotFound):
		return &apiError{status: 404, code: "not_found", message: "Data tidak ditemukan."}
	case errors.Is(err, store.ErrInvalidTarget), errors.Is(err, store.ErrInvalidAmount):
		return &apiError{status: 400, code: "bad_request", message: "Nilai yang dikirim tidak bisa dipakai."}
	case errors.Is(err, store.ErrInsufficientCredits):
		return &apiError{status: 400, code: "low_balance", message: "Kredit tetapnya tidak sebanyak itu."}
	case errors.Is(err, config.ErrConfigChanged):
		return &apiError{status: 409, code: "changed", message: "Setelan sudah berubah dari tempat lain. Muat ulang dulu."}
	case errors.Is(err, whatsmeow.ErrNotConnected):
		return errOffline
	case errors.Is(err, context.DeadlineExceeded):
		return &apiError{status: 504, code: "timeout", message: "Terlalu lama, jadi hasilnya tidak pasti. Periksa dulu sebelum mengulang.", unknown: true}
	}
	return nil
}

// publicMessage is the sentence the owner may read for err.
func publicMessage(err error) string {
	if api := asAPIError(err); api != nil {
		return api.message
	}
	return "Gagal disimpan. Rinciannya ada di Log."
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	raw, err := json.Marshal(body)
	if err != nil {
		status, raw = 500, []byte(`{"error":{"code":"internal","message":"Jawaban gagal disusun."}}`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// explain turns err into what the browser may know; the rest goes to the log.
func (s *Server) explain(r *http.Request, err error) *apiError {
	api := asAPIError(err)
	if api == nil && errors.Is(err, context.Canceled) {
		return &apiError{status: 499, code: "closed", message: "Halaman sudah ditutup."} // nobody reads it
	}
	if api == nil {
		s.opts.Logger.Error("panel_request_failed", "route", r.Pattern, "err", err)
		api = &apiError{status: 500, code: "internal", message: "Ada yang gagal di server. Rinciannya ada di Log."}
	}
	return api
}

func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	writeAPIError(w, s.explain(r, err))
}

func writeAPIError(w http.ResponseWriter, api *apiError) {
	writeJSON(w, api.status, map[string]any{"error": map[string]string{"code": api.code, "message": api.message}})
}

// decode reads one bounded JSON object and rejects unknown fields.
func decode(r *http.Request, into any) error {
	d := json.NewDecoder(io.LimitReader(r.Body, maxBody))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		return badRequest("Data yang dikirim tidak terbaca.")
	}
	return nil
}

type handlerFunc func(r *http.Request) (any, error)

// note collects what a change did, for the change log.
type note struct {
	target, before, after string
	// stored means the store already logged the change in its transaction.
	stored bool
}

type noteKey struct{}

func noteOf(r *http.Request) *note {
	if n, ok := r.Context().Value(noteKey{}).(*note); ok {
		return n
	}
	return &note{}
}

type sessionKey struct{}

func sessionOf(r *http.Request) store.PanelSession {
	sess, _ := r.Context().Value(sessionKey{}).(store.PanelSession)
	return sess
}

func (s *Server) get(mux *http.ServeMux, pattern string, h handlerFunc) {
	mux.HandleFunc("GET /api/v1"+pattern, func(w http.ResponseWriter, r *http.Request) {
		data, err := h(r)
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": data})
	})
}

// change registers a mutation. confirm is the word an irreversible action (R3)
// needs; "" is for the rest.
func (s *Server) change(mux *http.ServeMux, pattern, action, confirm string, h handlerFunc) {
	method, path, _ := strings.Cut(pattern, " ")
	mux.HandleFunc(method+" /api/v1"+path, func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get(idemHeader)
		if len(key) < 8 || len(key) > 100 {
			s.writeError(w, r, badRequest("Nomor aksi tidak ada. Muat ulang halaman."))
			return
		}
		if confirm != "" {
			if r.Header.Get(confirmHeader) != confirm {
				s.writeError(w, r, &apiError{status: 400, code: "confirm_word", message: "Ketik " + confirm + " untuk melanjutkan."})
				return
			}
			if time.Since(time.UnixMilli(sessionOf(r).ConfirmedAt)) > confirmWindow {
				s.writeError(w, r, &apiError{status: 403, code: "confirm_password", message: "Masukkan password lagi untuk aksi ini."})
				return
			}
		}
		// The session is part of the key, so one browser can never replay
		// another's answer.
		s.replays.do(w, sessionOf(r).TokenHash+"\x00"+r.Method+r.URL.Path+"\x00"+key, func(w http.ResponseWriter) {
			n := &note{}
			// A closed tab must not leave a change half logged.
			// A slow line or a slow job needs longer than a normal request.
			_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(changeTimeout))
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(changeTimeout + writeDeadline))
			ctx := context.WithValue(context.WithoutCancel(r.Context()), noteKey{}, n)
			ctx, cancel := context.WithTimeout(ctx, changeTimeout)
			defer cancel()
			ctx = store.WithAuditOrigin(ctx, store.OriginPanel, key)
			data, err := h(r.WithContext(ctx))
			entry := store.AuditEntry{Action: action, Target: n.target, Before: n.before, After: n.after}
			if err != nil {
				api := s.explain(r, err)
				writeAPIError(w, api)
				entry.Result = store.AuditFailed
				if api.unknown {
					entry.Result = store.AuditUnknown
				}
				entry.After = strings.TrimSpace(n.after + " " + api.message)
				s.logChange(ctx, entry)
				return
			}
			if !n.stored {
				s.logChange(ctx, entry)
			}
			writeJSON(w, http.StatusOK, map[string]any{"data": data})
		})
	})
}

const changeTimeout = 2 * time.Minute

func (s *Server) logChange(ctx context.Context, e store.AuditEntry) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.opts.DB.AppendAudit(ctx, e); err != nil {
		s.opts.Logger.Error("panel_audit_failed", "action", e.Action, "err", err)
	}
}

// viewed records that private content was opened. Without the record the
// content is not sent.
func (s *Server) viewed(r *http.Request, action, target string) error {
	return s.opts.DB.AppendAudit(r.Context(), store.AuditEntry{Origin: store.OriginPanel, Action: "view." + action, Target: target})
}

// guard is the outer wall: only the allowed Tailscale user or, when opened by
// IP, a device in the tailnet, on the known host,
// from this site, gets any answer at all.
func (s *Server) guard(next http.Handler) http.Handler {
	csrf := http.NewCrossOriginProtection()
	csrf.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.writeError(w, r, &apiError{status: 403, code: "cross_site", message: "Permintaan dari situs lain ditolak."})
	}))
	inner := csrf.Handler(next)
	slots := make(chan struct{}, 32)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler {
					panic(p)
				}
				s.opts.Logger.Error("panel_panic", "route", r.Pattern, "panic", p, "stack", string(debug.Stack()))
				s.writeError(w, r, errors.New("panic"))
			}
		}()
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; font-src 'self'; connect-src 'self'; manifest-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if !s.auth.direct {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		h.Set("Cache-Control", "no-store")
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(writeDeadline))
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(writeDeadline))

		if !strings.EqualFold(r.Host, s.host()) {
			s.writeError(w, r, &apiError{status: 421, code: "wrong_host", message: "Alamat panel tidak dikenal."})
			return
		}
		if _, ok := s.auth.allowedUser(r); !ok {
			s.writeError(w, r, &apiError{status: 403, code: "not_allowed", message: "Akun atau perangkat Tailscale ini tidak diizinkan."})
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-time.After(slotWait): // a page of sticker pictures asks for many at once
			s.writeError(w, r, &apiError{status: 429, code: "busy", message: "Terlalu banyak permintaan sekaligus."})
			return
		}
		inner.ServeHTTP(w, r)
	})
}

// signedIn lets only a live session through.
func (s *Server) signedIn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login, _ := s.auth.allowedUser(r)
		sess, err := s.auth.session(r, login, time.Now())
		if errors.Is(err, store.ErrNotFound) {
			s.writeError(w, r, &apiError{status: 401, code: "signed_out", message: "Sesi habis. Masuk lagi."})
			return
		}
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, sess)))
	})
}

// replayCache answers a repeated change with its first answer, so a double tap
// or a retry after a lost connection runs once.
type replayCache struct {
	mu      sync.Mutex
	entries map[string]*replayEntry
}

type replayEntry struct {
	done   chan struct{}
	at     time.Time
	status int
	body   []byte
}

const (
	replayTTL = 10 * time.Minute
	replayMax = 256
)

func newReplayCache() *replayCache { return &replayCache{entries: map[string]*replayEntry{}} }

func (c *replayCache) do(w http.ResponseWriter, key string, run func(http.ResponseWriter)) {
	c.mu.Lock()
	if e, ok := c.entries[key]; ok {
		c.mu.Unlock()
		<-e.done
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(e.status)
		_, _ = w.Write(e.body)
		return
	}
	now := time.Now()
	for k, e := range c.entries {
		if e.finished() && (now.Sub(e.at) > replayTTL || len(c.entries) >= replayMax) {
			delete(c.entries, k)
		}
	}
	e := &replayEntry{done: make(chan struct{}), at: now, status: 500,
		body: []byte(`{"error":{"code":"internal","message":"Ada yang gagal di server. Rinciannya ada di Log."}}`)}
	c.entries[key] = e
	c.mu.Unlock()
	defer close(e.done)
	rec := &recording{ResponseWriter: w}
	run(rec)
	e.status, e.body = rec.status, rec.body.Bytes()
}

func (e *replayEntry) finished() bool {
	select {
	case <-e.done:
		return true
	default:
		return false
	}
}

type recording struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (r *recording) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *recording) Write(p []byte) (int, error) {
	r.body.Write(p)
	return r.ResponseWriter.Write(p)
}

func (r *recording) Unwrap() http.ResponseWriter { return r.ResponseWriter }
