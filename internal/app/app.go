// Package app wires every subsystem into one explicit App struct — zero
// package-level mutable state. Boot order matches v1 index.js: HTTP health
// server first (so /livez answers during heavy init), then store, config,
// preflight, WhatsApp, janitor, and only then readiness flips to ready.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/health"
	"github.com/imlangley/rhinzero-go/internal/jobs"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// ShutdownBound caps the whole graceful shutdown (v1 used a 30s force-exit
// timer; v2 tests assert the ordered steps complete well inside 25s).
const ShutdownBound = 25 * time.Second

// Options configures New.
type Options struct {
	Env config.Env
	// ConfigPath is the config.json path (default "config.json").
	ConfigPath string
	// Logger (nil → observability.NewLogger from Env.LogLevel).
	Logger *slog.Logger
	// SkipWhatsApp (or Env-driven dry-run) boots headless for CI smoke tests.
	SkipWhatsApp bool
	// BindAddr overrides the HTTP listen address (default "127.0.0.1:<Port>";
	// "127.0.0.1:0" picks a random free port for tests).
	BindAddr string
	// TempRoot overrides the .tmp dir (default Env.TempRoot or ".tmp").
	TempRoot string
}

// App holds every subsystem explicitly. No globals.
type App struct {
	Env        config.Env
	Logger     *slog.Logger
	ConfigMgr  *config.Manager
	Store      *store.DB
	WA         *wa.Service
	Health     *health.Handler
	Janitor    *jobs.Janitor
	HTTPServer *http.Server
	// Addr is the actual listen address after Boot (useful with :0).
	Addr string

	// Runtime pipeline (set by Boot; nil until wired).
	Router       *dispatch.Router
	Dispatcher   *dispatch.Dispatcher
	Deduper      *ingest.Deduper
	YTQueue      *download.Queue
	GalleryQueue *download.Queue
	// sched is the fixed-lane inbound scheduler (nil in tests that never Boot).
	sched *scheduler
	// ownerCheck answers "is this sender an owner?" from the live config
	// (Env.BotOwnerNumbers + current FileConfig.Owner); used by the auto-AI
	// owner bypass. Set at wire time.
	ownerCheck func(senderJID, senderLID string) bool

	opts Options

	mu           sync.Mutex
	booted       bool
	shuttingDown bool
	steps        []string // shutdown step log (test spy)

	// terminal carries the one-shot WhatsApp terminal condition to the main
	// run loop (logged_out / replaced / max_reconnect). Buffered so the
	// whatsmeow callback never blocks; a duplicate is dropped, not queued.
	terminal chan string

	preflight *health.PreflightReport
	// pending holds the boot-built command deps whose live WhatsApp
	// surfaces attach in attachWhatsAppRuntime.
	pending *pendingWiring
}

// Steps returns the recorded shutdown step order (test spy).
func (a *App) Steps() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string{}, a.steps...)
}

// New builds an App without side effects.
func New(opts Options) *App {
	if opts.Logger == nil {
		opts.Logger = observability.NewLogger(observability.Options{Level: opts.Env.LogLevel})
	}
	if opts.ConfigPath == "" {
		opts.ConfigPath = "config.json"
	}
	return &App{Env: opts.Env, Logger: opts.Logger, opts: opts, terminal: make(chan string, 1)}
}

// TerminalNotify returns the channel the main run loop selects on alongside OS
// signals. It receives at most one reason ("logged_out", "replaced",
// "max_reconnect"); the receive side maps it to a nonzero exit so systemd
// Restart=on-failure owns recovery. Buffered + one-shot: the whatsmeow callback
// never blocks, and a duplicate terminal condition is dropped.
func (a *App) TerminalNotify() <-chan string { return a.terminal }

// notifyTerminal is the wa.OnTerminal callback: never blocks, never calls
// Shutdown (the event goroutine joins itself on Disconnect).
func (a *App) notifyTerminal(reason string) {
	select {
	case a.terminal <- reason:
	default: // already delivered; drop the duplicate
	}
}

// Boot runs the v1 boot sequence. On error everything opened so far is torn
// down before returning.
func (a *App) Boot(ctx context.Context) error {
	a.mu.Lock()
	if a.booted {
		a.mu.Unlock()
		return nil
	}
	a.mu.Unlock()
	start := time.Now()

	// 1) GOMEMLIMIT + TempRoot.
	limitBytes := int64(0)
	if a.Env.GOMemLimit != "" {
		if n, err := strconv.ParseInt(strings.TrimSuffix(a.Env.GOMemLimit, "MiB"), 10, 64); err == nil {
			limitBytes = n << 20
		}
	}
	jobs.ApplyMemoryLimit(limitBytes)
	tempRoot := a.opts.TempRoot
	if tempRoot == "" {
		tempRoot = a.Env.TempRoot
	}
	if tempRoot == "" {
		tempRoot = ".tmp"
	}
	if err := os.MkdirAll(tempRoot, 0o755); err != nil {
		return fmt.Errorf("app: create temp root %s: %w", tempRoot, err)
	}

	// 1.5) Download queues + deduper — pure in-memory, cheap, and the health
	// hook below reports their live saturation on /readyz.
	deduper := ingest.NewDeduper(0, 0, 0)
	ytQueue := download.NewQueue("yt-dlp", download.DefaultConcurrency, download.DefaultMaxQueue)
	galQueue := download.NewQueue("gallery-dl", download.DefaultConcurrency, download.DefaultMaxQueue)
	a.mu.Lock()
	a.Deduper, a.YTQueue, a.GalleryQueue = deduper, ytQueue, galQueue
	a.mu.Unlock()

	// 2) HTTP health server FIRST — /livez answers during heavy init, and
	// /readyz reports not_ready (store ping hook fails pre-boot) until done.
	shuttingDown := func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.shuttingDown
	}
	storePing := func() error {
		a.mu.Lock()
		db, booted := a.Store, a.booted
		a.mu.Unlock()
		if !booted || db == nil {
			return errors.New("store: not booted yet")
		}
		pctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return db.Ping(pctx)
	}
	waState := func() string {
		a.mu.Lock()
		svc := a.WA
		a.mu.Unlock()
		if svc == nil {
			return "" // skipped or not yet booted: check not surfaced
		}
		return svc.State()
	}
	preflightSnap := func() *health.PreflightReport {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.preflight
	}
	a.Health = health.NewHandler(start, health.Dependencies{
		IsShuttingDown:    shuttingDown,
		WhatsAppState:     waState,
		StorePing:         storePing,
		PreflightSnapshot: preflightSnap,
		QueueStatuses: func() []health.QueueStatus {
			a.mu.Lock()
			yt, gal := a.YTQueue, a.GalleryQueue
			a.mu.Unlock()
			if yt == nil || gal == nil {
				return nil
			}
			return []health.QueueStatus{yt.Status(), gal.Status()}
		},
		ReadinessTTL: a.Env.HealthReadinessCacheTTL,
	})
	bind := a.opts.BindAddr
	if bind == "" {
		bind = fmt.Sprintf("127.0.0.1:%d", a.Env.Port)
	}
	listener, err := net.Listen("tcp", bind)
	if err != nil {
		return fmt.Errorf("app: listen %s: %w", bind, err)
	}
	a.HTTPServer = &http.Server{
		Handler:           a.Health,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	a.Addr = listener.Addr().String()
	httpErr := make(chan error, 1)
	go func() {
		if err := a.HTTPServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			httpErr <- err
		}
		close(httpErr)
	}()
	a.Logger.Info("http_health_listening", "addr", a.Addr)

	defer func() {
		if r := recover(); r != nil {
			a.shutdownQuiet()
			panic(r)
		}
	}()
	bootFailed := func(err error) error {
		a.shutdownQuiet()
		return err
	}
	select {
	case err := <-httpErr:
		return bootFailed(fmt.Errorf("app: health server failed: %w", err))
	default:
	}

	// 3) Store (migrations run atomically inside store.Open).
	authDir := a.Env.AuthDir
	sessionID := a.Env.SessionID
	db, err := store.Open(ctx, store.Options{
		AppDataPath:   filepath.Join(authDir, "app-data.sqlite"),
		WhatsmeowPath: filepath.Join(authDir, "whatsmeow-"+sessionID+".sqlite"),
	})
	if err != nil {
		return bootFailed(fmt.Errorf("app: open store: %w", err))
	}
	a.Store = db

	// 4) Config (recovery semantics; corrupt live config never clobbered).
	cfgPath := a.opts.ConfigPath
	cfg, recovery, err := config.LoadFileWithRecovery(cfgPath)
	switch {
	case err == nil:
		if recovery == config.RecoveryRestoredFromBackup {
			a.Logger.Warn("config_restored_from_backup", "path", cfgPath)
		}
	case errors.Is(err, config.ErrConfigMissing):
		if a.Env.Mode == "development" && !a.Env.StrictPreflight {
			a.Logger.Warn("config_missing_dev_mode",
				"path", cfgPath,
				"hint", "copy configs/config.example.json to config.json")
		}
		// Bootstrapping with defaults is allowed; the missing file is
		// reported in preflight below.
	default: // ErrConfigInvalidPreserved or read failure — fail fast
		return bootFailed(fmt.Errorf("app: config: %w", err))
	}
	if cfg != nil {
		a.ConfigMgr = config.NewManager(cfgPath, cfg)
	}

	// 5) Preflight. Strict mode fails fast. The env map is built from the
	// typed Env (not os.Environ) so tests stay hermetic.
	envMap := map[string]string{
		"WA_PHONE_NUMBER": a.Env.WAPhoneNumber,
		"ENV_MODE":        a.Env.Mode,
		"LOG_LEVEL":       a.Env.LogLevel,
	}
	cfgMap := map[string]string{}
	if cfg != nil {
		cfgMap["owner"] = strings.Join(cfg.Owner, ",")
		cfgMap["botname"] = cfg.BotName
		cfgMap["cfg"] = cfg.Locale // non-empty marker; detailed keys live in cfg
	}
	if errors.Is(err, config.ErrConfigMissing) {
		// Surface the missing config as a preflight warning (dev bootstrap).
		cfgMap = nil
	}
	report := health.RunPreflight(ctx, health.PreflightInput{
		Env:     envMap,
		Config:  cfgMap,
		TempDir: tempRoot,
	})
	a.mu.Lock()
	a.preflight = &report
	a.mu.Unlock()
	switch report.Status {
	case health.StatusFail:
		a.Logger.Error("preflight", "status", report.Status)
	case health.StatusWarn:
		a.Logger.Warn("preflight", "status", report.Status)
	default:
		a.Logger.Info("preflight", "status", report.Status)
	}
	if a.Env.StrictPreflight {
		if strictErr := report.StrictError(); strictErr != nil {
			return bootFailed(fmt.Errorf("app: %w", strictErr))
		}
	}

	// 6) WhatsApp (skipped for headless smoke & CI tests).
	var waSvc *wa.Service
	if !a.opts.SkipWhatsApp {
		svc, err := wa.New(wa.Options{
			Store:      db,
			Env:        a.Env,
			Logger:     a.Logger,
			OnTerminal: a.notifyTerminal,
			CallPolicy: func() (block, reject bool) {
				if a.ConfigMgr == nil {
					return false, false
				}
				c := a.ConfigMgr.Snapshot().Cfg.Call
				return c.Block, c.Reject
			},
		})
		if err != nil {
			return bootFailed(fmt.Errorf("app: wa: %w", err))
		}
		// Retain the service BEFORE Boot so a failing Boot still reaches
		// shutdownQuiet, which cancels + joins its workers before the store
		// closes (otherwise a boot error leaks the pump over a closed DB).
		a.mu.Lock()
		a.WA = svc
		a.mu.Unlock()
		svc.SetStatusStoryPolicy(func() (reactOn bool, emojis []string, readSW bool) {
			if a.ConfigMgr == nil {
				return false, nil, false
			}
			cfg := a.ConfigMgr.Snapshot().Cfg
			if cfg.ReactSW.On {
				return true, cfg.ReactSW.Emojis, false
			}
			return false, nil, cfg.AutoReadSW
		})
		if err := svc.Boot(ctx); err != nil {
			return bootFailed(fmt.Errorf("app: wa boot: %w", err))
		}
		waSvc = svc
	}

	// 6.5) Runtime pipeline: credits, AI stack, command registry → freeze →
	// dispatcher, ephemeral send hook, inbound handler subscription. Built
	// even in SkipWhatsApp mode so the headless smoke tests dispatch for real.
	if err := a.wireRuntime(ctx, deduper, ytQueue, galQueue); err != nil {
		return bootFailed(err)
	}
	// 6.51) Inbound scheduler: fixed bounded lanes for admitted frames, so the
	// live whatsmeow stream callback never blocks on a media/AI turn. Live only:
	// headless runs HandleInboundMessage inline (no stream to decouple from), so
	// it still exercises the same normalize→admit→dispatch core, synchronously.
	// It inherits the Boot ctx so a cancelled boot context stops its workers.
	if waSvc != nil {
		a.sched = newScheduler(ctx, a.Logger)
	}

	// 6.55) Cookie cache (v1 galleryDl.js#syncProviderCookieFiles): the
	// downloader hot path reads provider cookie files; this sync regenerates
	// them from the merged yt-dlp exports when their mtime changed. Root is
	// the process working directory (v1 ROOT_DIR); v2 has no cookie-dir
	// config, so ".cookies" beside the bot is the wired location.
	cookieCache := download.NewCookieCache(".")
	if _, err := cookieCache.SyncIfNeeded(); err != nil {
		a.Logger.Warn("cookie_sync_initial_failed", "err", err.Error())
	}

	// 6.6) Attach the live WhatsApp surfaces (media messenger, group
	// transport, dispatcher Reply/Groups/AbortReaction, ephemeral hook,
	// inbound subscription) — needs the pending wiring built above.
	if waSvc != nil {
		attachWhatsAppRuntime(a, waSvc)
	}

	// 7) Janitor + ready (dedupe prune + stale-group prune registered before
	// start). The group prune uses the stored group archive as candidates and
	// the live joined-group list plus a per-group GetGroupInfo check as
	// confirmation (v1 ephemeralPolicy#pruneStaleGroups: raw 400/403 must NOT
	// prune).
	jan := jobs.New(jobs.Options{
		Store:  db,
		Logger: a.Logger,
	})
	jan.Register("ingest_dedupe_prune", func(jctx context.Context) { deduper.Prune(time.Now()) })
	jan.Register("download_cookie_sync", func(jctx context.Context) {
		if _, err := cookieCache.SyncIfNeeded(); err != nil {
			a.Logger.Warn("cookie_sync_failed", "err", err.Error())
		}
	})
	if waSvc != nil {
		jan.Register("groups_archive_prune", func(jctx context.Context) {
			known, err := a.Store.ListKnownGroupJIDs(jctx)
			if err != nil || len(known) == 0 {
				return
			}
			report, err := groups.PruneStaleGroups(jctx, a.Store, known, pruneInspector{client: waSvc.Client()})
			if err != nil {
				a.Logger.Warn("groups_archive_prune_failed", "err", err.Error())
				return
			}
			if len(report.Pruned) > 0 {
				a.Logger.Info("groups_archive_pruned", "count", len(report.Pruned))
			}
		})
	}
	jan.Start(ctx)
	a.mu.Lock()
	a.Janitor = jan
	a.booted = true
	a.mu.Unlock()

	a.Logger.Info("boot_complete", "elapsed_ms", time.Since(start).Milliseconds(), "addr", a.Addr)
	return nil
}

// Shutdown runs the ordered graceful shutdown with a 25s bound (v1
// createGracefulShutdown order: flag → timers → WA socket → store → HTTP).
func (a *App) Shutdown(ctx context.Context) error {
	a.mu.Lock()
	if a.shuttingDown {
		a.mu.Unlock()
		return nil
	}
	a.shuttingDown = true
	a.record("flag")
	a.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, ShutdownBound)
	defer cancel()

	// 2) Stop janitor & background timers (wait for goroutine exit).
	a.mu.Lock()
	jan := a.Janitor
	a.mu.Unlock()
	if jan != nil {
		jan.Stop()
	}
	a.mu.Lock()
	a.record("janitor_stopped")
	a.mu.Unlock()

	// 2.4) Stop the inbound scheduler: cancels admissions and in-flight jobs,
	// then joins every lane worker BEFORE the DB closes. On a join timeout the
	// store stays open (return early) rather than closing underneath live work.
	// No step is recorded — an internal teardown, like the download queues.
	if a.sched != nil {
		if err := a.sched.close(ctx); err != nil {
			a.mu.Lock()
			a.record("scheduler_timeout")
			a.mu.Unlock()
			a.Logger.Error("scheduler_timeout", "err", err)
			return err
		}
	}

	// 2.5) Disconnect WA FIRST (cancel in-flight work, join service workers)
	// so no worker is still touching the store when it closes. Queues close
	// after, then the store.
	a.mu.Lock()
	svc := a.WA
	a.mu.Unlock()
	if svc != nil {
		if err := svc.DisconnectContext(ctx); err != nil {
			// Workers did not join inside the shutdown bound: leave the store
			// open rather than pull it out from under live workers.
			a.mu.Lock()
			a.record("wa_disconnect_timeout")
			a.mu.Unlock()
			a.Logger.Error("wa_disconnect_timeout", "err", err)
			return err
		}
	}
	a.mu.Lock()
	a.record("wa_disconnected")
	a.mu.Unlock()

	// 2.6) Close the download queues: workers drain remaining jobs and exit
	// (no step recorded — an internal teardown, not part of the v1 order).
	a.mu.Lock()
	yt, gal := a.YTQueue, a.GalleryQueue
	a.mu.Unlock()
	if yt != nil {
		yt.Close()
	}
	if gal != nil {
		gal.Close()
	}

	// 4) Close store (PRAGMA optimize + WAL checkpoint/close inside Close).
	a.mu.Lock()
	db := a.Store
	a.mu.Unlock()
	var storeErr error
	if db != nil {
		storeErr = db.Close()
	}
	a.mu.Lock()
	a.record("store_closed")
	a.mu.Unlock()

	// 5) HTTP server last (probes see SHUTDOWN_ACTIVE 503s until the end).
	a.mu.Lock()
	srv := a.HTTPServer
	a.mu.Unlock()
	if srv != nil {
		if err := srv.Shutdown(ctx); err != nil {
			a.Logger.Error("http_shutdown_failed", "err", err)
		}
	}
	a.mu.Lock()
	a.record("http_stopped")
	a.mu.Unlock()

	a.Logger.Info("shutdown_complete", "steps", strings.Join(a.Steps(), ","))
	return storeErr
}

// record appends one step to the shutdown order log. Caller holds a.mu.
func (a *App) record(step string) { a.steps = append(a.steps, step) }

// shutdownQuiet is the boot-failure teardown path: same order, no step log.
func (a *App) shutdownQuiet() {
	a.mu.Lock()
	was := a.shuttingDown
	a.shuttingDown = true
	jan, svc, db, srv := a.Janitor, a.WA, a.Store, a.HTTPServer
	yt, gal := a.YTQueue, a.GalleryQueue
	sched := a.sched
	a.mu.Unlock()
	if was {
		return
	}
	if jan != nil {
		jan.Stop()
	}
	// Scheduler + service workers join BEFORE the store closes, so a boot
	// failure can never leave a lane or pump running over a closed DB.
	if sched != nil {
		_ = sched.close(context.Background())
	}
	if svc != nil {
		svc.Disconnect()
	}
	if yt != nil {
		yt.Close()
	}
	if gal != nil {
		gal.Close()
	}
	if db != nil {
		_ = db.Close()
	}
	if srv != nil {
		shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shCtx)
	}
}
