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
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/diagnostics"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/health"
	"github.com/imlangley/rhinzero-go/internal/jobs"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/panel"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/toolsupdate"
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
	// diag is the optional private diagnostic recorder (nil when disabled or
	// when opening failed). Set once during Boot before any worker starts.
	diag *diagnostics.Recorder
	// diagBase is the un-wrapped logger used only to report recorder failures, so
	// reporting can never recurse through the diagHandler.
	diagBase *slog.Logger
	// panel is the optional web panel; panelLogs is its log tail.
	panel     *panel.Server
	chats     *store.ChatLog
	panelLogs *panel.LogRing
	// Addr is the actual listen address after Boot (useful with :0).
	Addr string

	// Runtime pipeline (set by Boot; nil until wired).
	Router       *dispatch.Router
	Dispatcher   *dispatch.Dispatcher
	Deduper      *ingest.Deduper
	YTQueue      *download.Queue
	GalleryQueue *download.Queue
	packCache    *pack.Store
	// followUp owns the global 12%/3-minute replay decision state.
	followUp stickerFollowUp
	// sched is the fixed-lane inbound scheduler (nil in tests that never Boot).
	sched *scheduler
	// toolUpdater refreshes yt-dlp/gallery-dl on a schedule (nil when off).
	toolUpdater *toolsupdate.Updater
	// ownerCheck answers "is this sender an owner?" from the live config
	// (Env.BotOwnerNumbers + current FileConfig.Owner); used by the auto-AI
	// owner bypass. Set at wire time.
	ownerCheck func(senderJID, senderLID string) bool
	// aiVoice carries the v1 transient voice-provider breaker (chat+sender
	// scoped, five minutes). It is trusted runtime state, never model input.
	aiVoice aiVoiceState

	opts             Options
	lifecycleGate    chan struct{}
	shutdownComplete bool
	shutdownErr      error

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
	var logs *panel.LogRing
	if opts.Env.PanelEnabled {
		logs = panel.NewLogRing()
		opts.Logger = logs.Tee(opts.Logger, opts.Env.LogLevel)
	}
	return &App{Env: opts.Env, Logger: opts.Logger, panelLogs: logs, opts: opts, terminal: make(chan string, 1), lifecycleGate: make(chan struct{}, 1)}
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
func (a *App) Boot(ctx context.Context) (bootErr error) {
	select {
	case a.lifecycleGate <- struct{}{}:
		defer func() { <-a.lifecycleGate }()
	case <-ctx.Done():
		return fmt.Errorf("app: boot waiting: %w", ctx.Err())
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("app: boot canceled: %w", err)
	}
	a.mu.Lock()
	if a.shuttingDown {
		a.mu.Unlock()
		return errors.New("app: cannot boot after shutdown")
	}
	if a.booted {
		a.mu.Unlock()
		return nil
	}
	a.mu.Unlock()
	defer func() {
		if r := recover(); r != nil {
			a.shutdownQuiet()
			panic(r)
		}
		if bootErr != nil {
			a.shutdownQuiet()
		}
	}()
	start := time.Now()

	// 1) GOMEMLIMIT + TempRoot.
	// Empty keeps the limit the service unit set through GOMEMLIMIT.
	if v := a.Env.GOMemLimit; v != "" {
		if n, err := strconv.ParseInt(strings.TrimSuffix(v, "MiB"), 10, 64); err == nil && n > 0 {
			debug.SetMemoryLimit(n << 20)
		} else {
			a.Logger.Warn("go_mem_limit_ignored", "value", v, "want", "512MiB")
		}
	}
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
	ytQueue := download.NewQueue("yt-dlp", a.Env.YTDLPConcurrency, a.Env.YTDLPMaxQueue)
	galQueue := download.NewQueue("gallery-dl", a.Env.GalleryDLConcurrency, a.Env.GalleryDLMaxQueue)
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
	queueStatuses := func() []health.QueueStatus {
		return []health.QueueStatus{ytQueue.Status(), galQueue.Status()}
	}
	a.Health = health.NewHandler(start, health.Dependencies{
		IsShuttingDown:    shuttingDown,
		WhatsAppState:     waState,
		StorePing:         storePing,
		PreflightSnapshot: preflightSnap,
		QueueStatuses:     queueStatuses,
		ReadinessTTL:      a.Env.HealthReadinessCacheTTL,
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

	select {
	case err := <-httpErr:
		return fmt.Errorf("app: health server failed: %w", err)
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
		return fmt.Errorf("app: open store: %w", err)
	}
	a.mu.Lock()
	a.Store = db
	a.mu.Unlock()
	packCache, err := OpenPackCache(stickerDir(authDir))
	if err != nil {
		return fmt.Errorf("app: open sticker cache: %w", err)
	}
	a.packCache = packCache

	// 3.5) Private diagnostic recorder (opt-in). Fail-open: a recorder that
	// cannot open is disabled with an explicit status line; recording never
	// blocks boot or changes a runtime outcome. The logger is wrapped so the
	// allowlisted InfoContext runtime events can be mirrored into the transcript.
	if a.Env.DiagnosticRecording {
		if rec, derr := diagnostics.Open(filepath.Join(authDir, "diagnostics")); derr != nil {
			a.Logger.Warn("diagnostic_recorder_open_failed", "status", "disabled", "err", derr)
		} else {
			a.diag = rec
			a.diagBase = a.Logger
			a.Logger = slog.New(newDiagHandler(a.Logger.Handler(), rec))
			a.Logger.Info("diagnostic_recording_enabled", "status", "enabled")
		}
	}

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
	default: // ErrConfigInvalidPreserved or read failure - fail fast
		return fmt.Errorf("app: config: %w", err)
	}
	if cfg != nil {
		a.ConfigMgr = config.NewManager(cfgPath, cfg)
		credits.SetPrices(cfg.Cfg.Prices)
		a.ConfigMgr.SetOnChange(func(origin string, before, after *config.FileConfig) {
			credits.SetPrices(after.Cfg.Prices)
			a.auditConfig(origin, before, after)
		})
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
		cfgMap["owner"] = strings.Join(cfg.Owner, ", ")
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
		// `-check` runs before every service start and executes these tools;
		// starting them again here only delays boot by about a second.
		OptionalDeps: []health.DependencyProbe{{Name: "ffmpeg"}, {Name: "yt-dlp"}, {Name: "gallery-dl"}},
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
			return fmt.Errorf("app: %w", strictErr)
		}
	}

	// 5.5) Web panel: up before WhatsApp so a slow connect can be watched.
	a.startPanel(ctx, panel.Options{WhatsAppState: waState, Queues: queueStatuses, Preflight: preflightSnap})

	// 6) WhatsApp (skipped for headless smoke & CI tests).
	var waSvc *wa.Service
	if !a.opts.SkipWhatsApp {
		svc, err := wa.New(wa.Options{
			Store:      db,
			Env:        a.Env,
			Logger:     a.Logger,
			OnTerminal: a.notifyTerminal,
			OnHistory:  a.panelHistory,
			HistoryDays: func() int {
				if a.ConfigMgr == nil {
					return config.DefaultChatDays
				}
				return a.ConfigMgr.Snapshot().Cfg.KeepChatDays()
			}(),
			CallPolicy: func() (block, reject bool) {
				if a.ConfigMgr == nil {
					return false, false
				}
				c := a.ConfigMgr.Snapshot().Cfg.Call
				return c.Block, c.Reject
			},
		})
		if err != nil {
			return fmt.Errorf("app: wa: %w", err)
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
			return fmt.Errorf("app: wa boot: %w", err)
		}
		waSvc = svc
	}

	// 6.5) Runtime pipeline: credits, AI stack, command registry → freeze →
	// dispatcher, ephemeral send hook, inbound handler subscription. Built
	// even in SkipWhatsApp mode so the headless smoke tests dispatch for real.
	if err := a.wireRuntime(ctx, deduper, ytQueue, galQueue); err != nil {
		return err
	}
	// 6.51) Inbound scheduler: fixed bounded lanes for admitted frames, so the
	// live whatsmeow stream callback never blocks on a media/AI turn. Live only:
	// headless runs HandleInboundMessage inline (no stream to decouple from), so
	// it still exercises the same normalize→admit→dispatch core, synchronously.
	// It inherits the Boot ctx so a cancelled boot context stops its workers.
	var sched *scheduler
	if waSvc != nil {
		sched = newScheduler(ctx, a.Logger)
		a.sched = sched
	}
	// Owner diagnostic closure: bound after the scheduler exists and before any
	// inbound dispatch, capturing components directly so a request never reads
	// mutable App fields across goroutines. Nil components stay honestly absent.
	if a.pending != nil && a.pending.cmdDeps != nil {
		deps := a.pending.cmdDeps
		var catalog *aitools.Catalog
		if deps.AI != nil {
			catalog = deps.AI.Tools
		}
		startedAt := deps.StartedAt
		healthH := a.Health
		deps.Diagnostics = func() commands.RuntimeDiagnostics {
			var ready *health.ReadinessSnapshot
			if healthH != nil {
				ready = healthH.CachedSnapshot()
			}
			return buildRuntimeDiagnostics(time.Now(), startedAt, sched, catalog, ready)
		}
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
	a.mu.Lock()
	a.Janitor = jan
	a.mu.Unlock()
	jan.Register("ingest_dedupe_prune", func(jctx context.Context) { deduper.Prune(time.Now()) })
	// TTL sweep: expiry is at most TTL + SweepInterval (+ cleanup timeout).
	a.mu.Lock()
	var viewOnce *viewOnceCache
	if a.pending != nil {
		viewOnce = a.pending.viewOnce
	}
	a.mu.Unlock()
	jan.Register("viewonce_prune", func(jctx context.Context) {
		if err := viewOnce.prune(jctx); err != nil {
			a.Logger.Warn("viewonce_prune_failed", "err", err)
		}
	})
	// Result references expire logically after one hour on every read; this only
	// reclaims rows on the next successful sweep; shutdown/store failure can delay
	// physical cleanup but never extend the read paths' logical TTL.
	jan.Register("result_refs_prune", func(jctx context.Context) {
		if _, err := db.DeleteExpiredResultRefs(jctx, time.Now()); err != nil {
			a.Logger.Warn("result_refs_prune_failed", "err", err)
		}
	})
	jan.Register("download_cookie_sync", func(jctx context.Context) {
		if _, err := cookieCache.SyncIfNeeded(); err != nil {
			a.Logger.Warn("cookie_sync_failed", "err", err.Error())
		}
	})
	// Retention sweep for the private transcript: 7-day TTL and the 100 MiB cap
	// are enforced here (and again before every Append). A sweep failure is
	// logged, never fatal.
	if a.diag != nil {
		jan.Register("diagnostic_sweep", func(jctx context.Context) {
			if err := a.diag.Sweep(jctx, time.Now()); err != nil {
				a.Logger.Warn("diagnostic_sweep_failed", "status", diagErrStatus(err), "err", err)
			}
		})
	}
	if waSvc != nil {
		jan.Register("personal_reminders", func(jctx context.Context) {
			deliver := reminderOccurrenceDelivery(waSvc.Sender().SendProto, personalReminderPrefix(a))
			_, err := jobs.DispatchDueReminderOccurrences(jctx, db, deliver, time.Now())
			if err != nil {
				a.Logger.Warn("reminder_dispatch_failed", "err", err)
			}
		})
		deliverSchedule := groupScheduleDelivery(a.pending.cmdDeps.GroupsTransport, waSvc.Sender().SendText)
		jan.Register("group_schedules", func(jctx context.Context) {
			_, err := jobs.DispatchDueGroupSchedules(jctx, db, deliverSchedule, time.Now())
			if err != nil {
				a.Logger.Warn("group_schedule_dispatch_failed", "err", err)
			}
		})
		jan.Register("bot_labels", func(jctx context.Context) {
			lctx, cancel := context.WithTimeout(jctx, time.Minute)
			defer cancel()
			if err := a.pending.cmdDeps.BotLabels.Tick(lctx, time.Now()); err != nil {
				a.Logger.Warn("bot_label_update_failed", "err", err.Error())
			}
		})
		jan.Register("groups_archive_prune", func(jctx context.Context) {
			// Bound the whole sweep: one IQ per candidate can otherwise hold the
			// single janitor goroutine (and every other cleanup) for minutes.
			pctx, cancel := context.WithTimeout(jctx, 30*time.Second)
			defer cancel()
			known, err := a.Store.ListKnownGroupJIDs(pctx)
			if err != nil || len(known) == 0 {
				return
			}
			report, err := groups.PruneStaleGroups(pctx, a.Store, known, pruneInspector{
				client:     waSvc.Client(),
				listGroups: a.pending.cmdDeps.GroupLister.ListGroups,
			})
			if err != nil {
				a.Logger.Warn("groups_archive_prune_failed", "err", err.Error())
				return
			}
			if len(report.Pruned) > 0 {
				a.Logger.Info("groups_archive_pruned", "count", len(report.Pruned))
			}
		})
	}
	jan.Register("plan_ends", func(jctx context.Context) {
		if n, err := db.EndPlans(jctx, time.Now()); err != nil {
			a.Logger.Warn("plan_end_failed", "err", err)
		} else if n > 0 {
			a.Logger.Info("plans_ended", "count", n)
		}
	})
	var pruned string
	jan.Register("panel_data_prune", func(jctx context.Context) {
		now := time.Now()
		if day := store.WIBDay(now); day != pruned {
			if err := db.PrunePanelData(jctx, now); err != nil {
				a.Logger.Warn("panel_data_prune_failed", "err", err)
				return
			}
			pruned = day
		}
	})
	jan.Start(ctx)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("app: boot canceled: %w", err)
	}
	a.mu.Lock()
	a.booted = true
	a.mu.Unlock()

	// 8) Downloader auto-update: periodic yt-dlp/gallery-dl refresh, started
	// after readiness so its first network check never delays boot (each
	// schedule already defers that first check by its Initial delay).
	if upd := newToolUpdater(a.Env, a.Logger); upd != nil {
		a.mu.Lock()
		a.toolUpdater = upd
		a.mu.Unlock()
		upd.Start(ctx)
	}
	a.attachPanel(sched)

	a.Logger.Info("boot_complete", "elapsed_ms", time.Since(start).Milliseconds(), "addr", a.Addr)
	return nil
}

// Shutdown runs the ordered graceful shutdown with a 25s bound (v1
// createGracefulShutdown order: flag → timers → WA socket → store → HTTP).
func (a *App) Shutdown(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, ShutdownBound)
	defer cancel()
	select {
	case a.lifecycleGate <- struct{}{}:
		defer func() { <-a.lifecycleGate }()
	case <-ctx.Done():
		return fmt.Errorf("app: shutdown waiting: %w", ctx.Err())
	}
	return a.shutdown(ctx)
}

// shutdown runs with exclusive lifecycle ownership, including Boot rollback.
func (a *App) shutdown(ctx context.Context) error {
	if a.shutdownComplete {
		return a.shutdownErr
	}
	a.mu.Lock()
	if !a.shuttingDown {
		a.shuttingDown = true
		a.record("flag")
	}
	a.mu.Unlock()

	// 1.5) The panel first, so nothing changes while the bot winds down.
	a.stopPanel(ctx)

	// 2) Stop janitor & background timers (wait for goroutine exit).
	a.mu.Lock()
	jan := a.Janitor
	a.mu.Unlock()
	if jan != nil {
		if err := jan.StopContext(ctx); err != nil {
			return fmt.Errorf("app: stop janitor: %w", err)
		}
	}
	// 2.1) Stop downloader auto-update: cancel its timers and wait for any
	// in-flight check so no .new staging file outlives shutdown.
	a.mu.Lock()
	upd := a.toolUpdater
	a.mu.Unlock()
	if upd != nil {
		if err := upd.StopContext(ctx); err != nil {
			return fmt.Errorf("app: stop tool updater: %w", err)
		}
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
		if err := yt.CloseContext(ctx); err != nil {
			return fmt.Errorf("app: close yt queue: %w", err)
		}
	}
	if gal != nil {
		if err := gal.CloseContext(ctx); err != nil {
			return fmt.Errorf("app: close gallery queue: %w", err)
		}
	}

	// 2.7) Close the diagnostic recorder LAST among the runtime workers: the
	// scheduler, WA senders and janitor are all joined above, so no send can
	// observe into a closed recorder. A close failure is logged, never fatal.
	if a.diag != nil {
		if err := a.diag.Close(); err != nil {
			a.Logger.Warn("diagnostic_close_failed", "status", diagErrStatus(err), "err", err)
		}
	}

	// 4) Close store (PRAGMA optimize + WAL checkpoint/close inside Close).
	a.mu.Lock()
	db := a.Store
	a.mu.Unlock()
	var storeErr error
	if db != nil {
		storeErr = db.Close()
	}
	if a.packCache != nil {
		storeErr = errors.Join(storeErr, a.packCache.Close())
	}
	if a.pending != nil && a.pending.search != nil {
		a.pending.search.Close()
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
			storeErr = errors.Join(storeErr, err, srv.Close())
		}
	}
	a.mu.Lock()
	a.record("http_stopped")
	a.mu.Unlock()

	a.Logger.Info("shutdown_complete", "steps", strings.Join(a.Steps(), ", "))
	a.shutdownComplete = true
	a.shutdownErr = storeErr
	return storeErr
}

// record appends one step to the shutdown order log. Caller holds a.mu.
func (a *App) record(step string) { a.steps = append(a.steps, step) }

// shutdownQuiet uses the same bounded teardown for Boot failures. Boot already
// owns the lifecycle gate; a failed join keeps resources open for Shutdown retry.
func (a *App) shutdownQuiet() {
	ctx, cancel := context.WithTimeout(context.Background(), ShutdownBound)
	defer cancel()
	if err := a.shutdown(ctx); err != nil {
		a.Logger.Error("boot_cleanup_failed", "err", err)
	}
}
