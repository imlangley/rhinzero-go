// Command rhinzero is the WhatsApp automation bot runtime (v2, Go).
//
// Boot: dotenv → typed env → logger → App (health server, store, config,
// preflight, WhatsApp, janitor) → run until SIGINT/SIGTERM → ordered shutdown.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/imlangley/rhinzero-go/internal/app"
	"github.com/imlangley/rhinzero-go/internal/buildinfo"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/health"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		// Logger may not exist yet; plain stderr is fine for fatal.
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("rhinzero", flag.ContinueOnError)
	showVersion := fs.Bool("version", false, "print build version and exit")
	envFile := fs.String("env-file", ".env", "path to the dotenv file loaded before env parsing")
	configPath := fs.String("config", "config.json", "path to config.json")
	checkOnly := fs.Bool("check", false, "validate config + preflight + store open/close, then exit 0 (systemd ExecStartPre / deploy smoke)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ver, commit, goVer := buildinfo.Summary()
	if *showVersion {
		_, err := fmt.Fprintf(os.Stdout, "rhinzero %s (commit=%s, %s)\n", ver, commit, goVer)
		return err
	}

	// dotenv first so file values feed LoadEnv (real env still wins).
	if err := config.LoadDotEnvFile(*envFile); err != nil {
		return fmt.Errorf("env-file: %w", err)
	}
	// The panel's own settings win over .env. A damaged file must not stop the bot.
	if err := config.ApplyEnvOverrides(config.EnvOverridesPath); err != nil {
		fmt.Fprintln(os.Stderr, "warning: panel settings are ignored:", err)
	}
	env := config.LoadEnv(os.LookupEnv)
	if err := env.Validate(); err != nil {
		return err
	}
	logger := observability.NewLogger(observability.Options{Level: env.LogLevel})
	slog.SetDefault(logger) // package-level slog calls get the same redaction

	if *checkOnly {
		return runCheck(env, *configPath)
	}

	// Temporary root (v1 sets TMPDIR/TEMP to <cwd>/.tmp before anything else).
	tempRoot := env.TempRoot
	if tempRoot == "" {
		tempRoot = ".tmp"
	}
	env.TempRoot = tempRoot

	a := app.New(app.Options{Env: env, ConfigPath: *configPath, Logger: logger})
	slog.SetDefault(a.Logger)
	if err := a.Boot(context.Background()); err != nil {
		return err
	}

	// Run until SIGINT/SIGTERM or a WhatsApp terminal condition. A terminal
	// condition (logged_out / replaced / max_reconnect) means this process can
	// never resume the session, so we shut down in order and return a nonzero
	// error: systemd Restart=on-failure owns the relaunch. The whatsmeow
	// callback never calls Shutdown itself (it would join its own goroutine).
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger.Info("running", "addr", a.Addr, "mode", env.Mode)

	var terminal string
	select {
	case <-sigCtx.Done():
		logger.Info("shutdown_signal_received")
	case terminal = <-a.TerminalNotify():
		logger.Error("wa_terminal", "reason", terminal)
	}

	shutdownErr := a.Shutdown(context.Background())
	if terminal != "" {
		if shutdownErr != nil {
			return fmt.Errorf("%w (shutdown: %v)", terminalError(terminal), shutdownErr)
		}
		return terminalError(terminal)
	}
	return shutdownErr
}

// terminalError maps a terminal reason onto the exit error. Non-nil for every
// terminal reason: the process must exit nonzero so systemd restarts it.
func terminalError(reason string) error {
	switch reason {
	case "logged_out":
		return wa.ErrTerminalLoggedOut
	case "replaced":
		return wa.ErrTerminalReplaced
	case "max_reconnect":
		return wa.ErrTerminalMaxReconnect
	default:
		return fmt.Errorf("wa: terminal condition %q", reason)
	}
}

// runCheck implements -check: config load, preflight, store open/close — exit
// 0 on success so deploy smoke / systemd ExecStartPre can gate on it.
func runCheck(env config.Env, configPath string) error {
	tempRoot := env.TempRoot
	if tempRoot == "" {
		tempRoot = ".tmp"
	}

	cfg, recovery, err := config.LoadFileWithRecovery(configPath)
	switch {
	case err == nil:
		fmt.Println("check: config OK", configPath)
		if recovery == config.RecoveryRestoredFromBackup {
			fmt.Println("check: config restored from backup")
		}
	case errors.Is(err, config.ErrConfigMissing):
		fmt.Println("check: config missing (boot would bootstrap in dev):", configPath)
	default:
		return fmt.Errorf("check: config: %w", err)
	}
	if err := os.MkdirAll(tempRoot, 0o700); err != nil {
		return fmt.Errorf("check: temp root: %w", err)
	}

	cfgMap := map[string]string{}
	if cfg != nil {
		cfgMap["owner"] = fmt.Sprint(len(cfg.Owner))
		cfgMap["botname"] = cfg.BotName
		cfgMap["cfg"] = cfg.Locale
	} else {
		cfgMap = nil
	}
	envMap := map[string]string{"WA_PHONE_NUMBER": env.WAPhoneNumber}
	report := health.RunPreflight(context.Background(), health.PreflightInput{
		Env: envMap, Config: cfgMap, TempDir: tempRoot,
	})
	fmt.Println("check: preflight", report.Status)
	if env.StrictPreflight {
		if strictErr := report.StrictError(); strictErr != nil {
			return strictErr
		}
	}

	// Store open/close proves migrations + WAL pragmas are healthy. Each run gets
	// its own dir under TempRoot so -check never touches CWD or AuthDir state.
	checkDir, err := os.MkdirTemp(tempRoot, "rhinzero-check-*")
	if err != nil {
		return fmt.Errorf("check: temp store: %w", err)
	}
	defer func() { _ = os.RemoveAll(checkDir) }()
	db, err := store.Open(context.Background(), store.Options{
		AppDataPath:   filepath.Join(checkDir, "app-data.sqlite"),
		WhatsmeowPath: filepath.Join(checkDir, "whatsmeow.sqlite"),
	})
	if err != nil {
		return fmt.Errorf("check: store: %w", err)
	}
	if err := db.Ping(context.Background()); err != nil {
		db.Close()
		return fmt.Errorf("check: store ping: %w", err)
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("check: store close: %w", err)
	}
	fmt.Println("check: store OK")
	fmt.Println("check: OK")
	return nil
}
