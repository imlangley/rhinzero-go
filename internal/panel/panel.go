// Package panel serves the owner's private web panel. It runs inside the bot,
// listens on 127.0.0.1 behind Tailscale Serve or directly on the server's
// Tailscale IP, never on a public address. Every change goes through the same store, config and command functions WhatsApp uses.
package panel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"runtime/debug"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/health"
	"github.com/imlangley/rhinzero-go/internal/store"
)

const minPasswordLen = 16

// Options are the parts that exist before WhatsApp connects.
type Options struct {
	Env    config.Env
	Config *config.Manager
	DB     *store.DB
	// Chats keeps the messages of the chat page; nil keeps them in memory.
	Chats  *store.ChatLog
	Logger *slog.Logger
	// Root is the bot's working directory (storage, cookies, backups).
	Root string
	// Logs is the shared in-memory log tail; nil shows an empty log.
	Logs *LogRing
	// WhatsAppState is "" until the service exists.
	WhatsAppState func() string
	// Session controls the WhatsApp connection; nil until it exists.
	Session func() Session
	// Restart ends the process so the service manager starts it again.
	Restart func()
	// Queues reports the download queues, Preflight the boot checks.
	Queues    func() []health.QueueStatus
	Preflight func() *health.PreflightReport
	// OnSignIn tells the owner about a new browser; nil skips it.
	OnSignIn func(device string)
	// TellOwner sends one text to the first owner; nil sends no alerts.
	TellOwner func(ctx context.Context, text string) error
}

// Server is the running panel.
type Server struct {
	opts    Options
	auth    *auth
	handler http.Handler
	http    *http.Server
	hub     *hub
	stats   *Recorder
	started time.Time
	runtime atomic.Pointer[Runtime]
	replays *replayCache
	groups  groupCache
	views   chatViews
	history atomic.Int64 // messages the phone sent since this start
	// snapshots holds each group's live state for a minute, by group id.
	snapshots sync.Map
	// overrides holds the commands switched off for every chat.
	overrides atomic.Pointer[map[string]store.CommandOverride]
	// recordRead admits one diagnostic read at a time.
	recordRead sync.Mutex

	// sizes is the last storage count; counting admits one count at a time.
	sizes     atomic.Pointer[storageView]
	counting  atomic.Bool
	backingUp sync.Mutex

	// draft is the file waiting for a broadcast.
	draftMu sync.Mutex
	sending atomic.Bool // one panel broadcast at a time
	draft   *mediaDraft

	drawing chan struct{} // bounds sticker previews
	looking sync.Mutex    // one twin search at a time
	twins   twinSearch

	life    context.Context // ends with the panel
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	addr    string
	unclean bool // the previous process ended without a shutdown
}

// ErrMisconfigured lists why an enabled panel refuses to start.
var ErrMisconfigured = errors.New("panel: not configured")

var hostShape = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:\d{1,5})?$`)

// New checks the configuration and builds the panel without starting it.
func New(opts Options) (*Server, error) {
	switch {
	case opts.Env.PanelHost == "":
		return nil, fmt.Errorf("%w: PANEL_HOST is empty", ErrMisconfigured)
	case net.ParseIP(opts.Env.PanelHost) != nil && !tailscaleIP(opts.Env.PanelHost):
		return nil, fmt.Errorf("%w: PANEL_HOST is an IP outside Tailscale (100.64.0.0/10)", ErrMisconfigured)
	case !hostShape.MatchString(opts.Env.PanelHost) && net.ParseIP(opts.Env.PanelHost) == nil:
		return nil, fmt.Errorf("%w: PANEL_HOST must be one IP or host name, such as 100.64.0.9 or bot.example.ts.net", ErrMisconfigured)
	case len(opts.Env.PanelPassword) < minPasswordLen:
		return nil, fmt.Errorf("%w: PANEL_PASSWORD needs at least %d characters", ErrMisconfigured, minPasswordLen)
	case len(opts.Env.PanelAllowedUsers) == 0 && !tailscaleIP(opts.Env.PanelHost):
		return nil, fmt.Errorf("%w: PANEL_ALLOWED_USERS is empty", ErrMisconfigured)
	case opts.DB == nil:
		return nil, fmt.Errorf("%w: no database", ErrMisconfigured)
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	a, err := newAuth(opts.Env, opts.DB)
	if err != nil {
		return nil, err
	}
	if opts.Chats == nil {
		if opts.Chats, err = store.OpenChatLog(context.Background(), ":memory:"); err != nil {
			return nil, err
		}
	}
	s := &Server{opts: opts, auth: a, hub: newHub(), started: time.Now(), replays: newReplayCache(), drawing: make(chan struct{}, 2), life: context.Background()}
	s.stats = newRecorder(opts.DB, s.hub)
	if opts.Logs != nil {
		opts.Logs.attach(s.hub)
	}
	s.handler = s.routes()
	return s, nil
}

// Handler is the full panel handler, for tests and Start.
func (s *Server) Handler() http.Handler { return s.handler }

// Stats receives the bot's finished commands.
func (s *Server) Stats() *Recorder { return s.stats }

// Addr is the address Start listens on.
func (s *Server) Addr() string { return s.addr }

// host is what the browser must ask for.
func (s *Server) host() string {
	if s.auth.direct {
		return net.JoinHostPort(s.opts.Env.PanelHost, strconv.Itoa(s.opts.Env.PanelPort))
	}
	return s.opts.Env.PanelHost
}

// Start listens on loopback or the Tailscale IP and returns at once. A later failure is logged and
// never reaches the bot.
func (s *Server) Start(ctx context.Context) error {
	lc, addr := net.ListenConfig{}, fmt.Sprintf("127.0.0.1:%d", s.opts.Env.PanelPort)
	if s.auth.direct {
		lc.Control, addr = freeBind, s.host()
	}
	ln, err := lc.Listen(ctx, "tcp4", addr)
	if err != nil {
		return fmt.Errorf("panel: listen: %w", err)
	}
	if s.unclean, err = s.markStart(ctx); err != nil {
		_ = ln.Close()
		return err
	}
	s.addr = ln.Addr().String()
	ctx, s.cancel = context.WithCancel(ctx)
	s.life = ctx
	// Writes are bounded per request (see guard); the live stream has no end.
	s.http = &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ErrorLog:          slog.NewLogLogger(s.opts.Logger.Handler(), slog.LevelWarn),
	}
	s.wg.Go(func() {
		if err := s.http.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.opts.Logger.Error("panel_stopped", "err", err)
		}
	})
	s.wg.Go(func() {
		defer s.recovered("watch")
		s.watch(ctx)
	})
	return nil
}

// recovered keeps a panel bug from taking the bot down.
func (s *Server) recovered(where string) {
	if p := recover(); p != nil {
		s.opts.Logger.Error("panel_panic", "where", where, "panic", p, "stack", string(debug.Stack()))
	}
}

// Shutdown stops the panel before the store closes.
func (s *Server) Shutdown(ctx context.Context) error {
	if s.cancel == nil {
		return nil
	}
	s.cancel() // ends live streams and background jobs
	defer s.dropDraft("")
	err := s.http.Shutdown(ctx)
	if err != nil {
		err = errors.Join(err, s.http.Close())
	}
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return errors.Join(err, ctx.Err())
	}
	err = errors.Join(err, s.stats.Flush(ctx))
	if s.waState() != "" {
		err = errors.Join(err, s.opts.DB.AppendAudit(ctx, store.AuditEntry{Origin: store.OriginSystem, Action: actionWAState, After: stateStopped}))
	}
	return errors.Join(err, s.opts.DB.AppendAudit(ctx, store.AuditEntry{Origin: store.OriginSystem, Action: actionBotStop}))
}

const (
	actionBotStart = "bot.start"
	actionBotStop  = "bot.stop"
	actionWAState  = "whatsapp.state"

	// States the panel adds to the ones WhatsApp reports.
	stateStopped = "stopped"
	stateCrashed = "crashed"
)

// markStart records this start and reports whether the last run ended badly.
func (s *Server) markStart(ctx context.Context) (bool, error) {
	last, err := s.opts.DB.ListAudit(ctx, store.AuditQuery{Origin: store.OriginSystem, Action: "bot.", Limit: 1})
	if err != nil {
		return false, err
	}
	if err := s.opts.DB.InterruptBroadcastRuns(ctx); err != nil {
		return false, err
	}
	if err := s.opts.DB.InterruptPlans(ctx, "Bot mati waktu siaran ini mau dikirim, jadi tidak dikirim."); err != nil {
		return false, err
	}
	if err := s.loadOverrides(ctx); err != nil {
		return false, err
	}
	unclean := len(last) == 1 && last[0].Action == actionBotStart
	before := ""
	if unclean {
		before = "unclean"
		if err := s.opts.DB.AppendAudit(ctx, store.AuditEntry{Origin: store.OriginSystem, Action: actionWAState, After: stateCrashed}); err != nil {
			return false, err
		}
	}
	return unclean, s.opts.DB.AppendAudit(ctx, store.AuditEntry{Origin: store.OriginSystem, Action: actionBotStart, Before: before})
}

// watch follows the WhatsApp state and flushes the counters.
func (s *Server) watch(ctx context.Context) {
	state := time.NewTicker(3 * time.Second)
	defer state.Stop()
	minute := time.NewTicker(time.Minute)
	defer minute.Stop()
	last, trouble := "", &alerts{}
	var sampled time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-state.C:
			now := s.waState()
			if now == last {
				continue
			}
			if err := s.opts.DB.AppendAudit(ctx, store.AuditEntry{Origin: store.OriginSystem, Action: actionWAState, Before: last, After: now}); err != nil {
				s.opts.Logger.Warn("panel_state_log_failed", "err", err)
			}
			last = now
			s.hub.publish("state", map[string]string{"whatsapp": now})
		case now := <-minute.C:
			warn := func(msg string, err error) {
				if err != nil && ctx.Err() == nil {
					s.opts.Logger.Warn(msg, "err", err)
				}
			}
			warn("panel_metrics_flush_failed", s.stats.Flush(ctx))
			// Uploading its picture may take a while; the claim in the database keeps two runs apart.
			s.background("due", broadcastBound, func(ctx context.Context) { warn("panel_due_broadcast_failed", s.sendDue(ctx, now)) })
			warn("panel_alert_failed", s.checkAlerts(ctx, trouble, now))
			if now.Sub(sampled) >= sampleEvery {
				sampled = now
				warn("panel_health_sample_failed", s.sample(ctx, now))
				warn("panel_chat_purge_failed", s.purgeChats(ctx, now))
			}
		}
	}
}

func (s *Server) waState() string {
	if s.opts.WhatsAppState == nil {
		return ""
	}
	return s.opts.WhatsAppState()
}
