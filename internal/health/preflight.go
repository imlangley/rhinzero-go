// Package health implements runtime preflight checks and the HTTP health
// endpoints (/health, /livez, /readyz) with the v1 JSON contract.
package health

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Preflight status values.
const (
	StatusPass = "pass"
	StatusWarn = "warn"
	StatusFail = "fail"
)

// Typed preflight codes (v1 PREFLIGHT_CODES adapted to Go v2).
const (
	CodeGoVersionUnsupported      = "PREFLIGHT_GO_VERSION_UNSUPPORTED"
	CodeEnvMissing                = "PREFLIGHT_ENV_MISSING"
	CodeConfigMissing             = "PREFLIGHT_CONFIG_MISSING"
	CodeConfigInvalid             = "PREFLIGHT_CONFIG_INVALID"
	CodeTempUnwritable            = "PREFLIGHT_TEMP_UNWRITABLE"
	CodeOptionalDependencyMissing = "PREFLIGHT_OPTIONAL_DEPENDENCY_MISSING"
	CodeStartupModeWarn           = "PREFLIGHT_STARTUP_MODE_WARN"
)

// Check is one preflight result (mirrors the v1 check shape).
type Check struct {
	Name     string         `json:"name"`
	Status   string         `json:"status"` // pass | warn | fail
	Required bool           `json:"required"`
	Code     string         `json:"code,omitempty"`
	Message  string         `json:"message,omitempty"`
	Details  map[string]any `json:"details,omitempty"`
}

// PreflightReport is the aggregate preflight result (v1 snapshot shape).
type PreflightReport struct {
	Status string  `json:"status"` // pass | warn | fail
	Checks []Check `json:"checks"`
}

// PreflightInput configures RunPreflight. Zero values select defaults:
// required env "WA_PHONE_NUMBER", required config keys "owner"/"botname"/"cfg",
// minimum Go 1.27, and the standard optional deps (ffmpeg, yt-dlp, gallery-dl).
type PreflightInput struct {
	GoVersion    string            // defaults to runtime.Version()
	MinGoMajor   int               // default 1
	MinGoMinor   int               // default 27
	Env          map[string]string // defaults to os.Environ when nil
	RequiredEnv  []string          // default ["WA_PHONE_NUMBER"]
	Config       map[string]string
	RequiredConf []string          // default ["owner","botname","cfg"]
	TempDir      string            // default os.TempDir()
	OptionalDeps []DependencyProbe // default ffmpeg, yt-dlp, gallery-dl
	StartupMode  string            // e.g. "pairing" — emits STARTUP_MODE_WARN when non-empty
}

// DependencyProbe describes an optional external binary.
type DependencyProbe struct {
	Name       string // check name, e.g. "ffmpeg"
	Binary     string // executable to LookPath (defaults to Name)
	VersionArg string // version flag, e.g. "--version"; empty skips the exec
}

// DefaultOptionalDeps matches v1's optional media/download tooling.
func DefaultOptionalDeps() []DependencyProbe {
	return []DependencyProbe{
		{Name: "ffmpeg", VersionArg: "--version"},
		{Name: "yt-dlp", VersionArg: "--version"},
		{Name: "gallery-dl", VersionArg: "--version"},
	}
}

// RunPreflight executes all checks. Required failures produce "fail", optional
// ones "warn". It never returns an error; inspect StrictError instead.
func RunPreflight(ctx context.Context, cfg PreflightInput) PreflightReport {
	env := cfg.Env
	if env == nil {
		env = environMap()
	}
	goVersion := cfg.GoVersion
	if goVersion == "" {
		goVersion = runtime.Version()
	}
	minMajor, minMinor := cfg.MinGoMajor, cfg.MinGoMinor
	if minMajor == 0 && minMinor == 0 {
		minMajor, minMinor = 1, 27
	}
	requiredEnv := cfg.RequiredEnv
	if requiredEnv == nil {
		requiredEnv = []string{"WA_PHONE_NUMBER"}
	}
	requiredConf := cfg.RequiredConf
	if requiredConf == nil {
		requiredConf = []string{"owner", "botname", "cfg"}
	}
	deps := cfg.OptionalDeps
	if deps == nil {
		deps = DefaultOptionalDeps()
	}

	var checks []Check
	checks = append(checks, checkGoVersion(goVersion, minMajor, minMinor))
	checks = append(checks, checkRequiredEnv(env, requiredEnv)...)
	checks = append(checks, checkRequiredConfig(cfg.Config, requiredConf)...)
	checks = append(checks, checkTempDir(cfg.TempDir))
	checks = append(checks, checkOptionalDeps(ctx, deps)...)
	if cfg.StartupMode != "" {
		checks = append(checks, Check{
			Name:     "startup_mode",
			Status:   StatusWarn,
			Required: false,
			Code:     CodeStartupModeWarn,
			Message:  "Non-default startup mode is active: " + cfg.StartupMode,
			Details:  map[string]any{"mode": cfg.StartupMode},
		})
	}

	status := StatusPass
	for _, c := range checks {
		if c.Status == StatusFail {
			status = StatusFail
			break
		}
		if c.Status == StatusWarn {
			status = StatusWarn
		}
	}
	return PreflightReport{Status: status, Checks: checks}
}

// StrictError returns an error describing required failures, mirroring v1's
// RUNTIME_PREFLIGHT_STRICT=1 behavior. Nil when every required check passed.
func (r PreflightReport) StrictError() error {
	var failed []Check
	for _, c := range r.Checks {
		if c.Required && c.Status == StatusFail {
			failed = append(failed, c)
		}
	}
	if len(failed) == 0 {
		return nil
	}
	names := make([]string, 0, len(failed))
	for _, c := range failed {
		names = append(names, c.Name+" ("+c.Code+")")
	}
	return fmt.Errorf("%w: %s", ErrStrict, strings.Join(names, ", "))
}

// ErrStrict is the sentinel wrapped by StrictError for errors.Is callers.
var ErrStrict = errors.New("preflight strict failure")

func checkGoVersion(version string, minMajor, minMinor int) Check {
	name := "go_version"
	major, minor, ok := parseGoVersion(version)
	if !ok {
		return Check{Name: name, Status: StatusFail, Required: true, Code: CodeGoVersionUnsupported,
			Message: "Cannot parse Go runtime version: " + version}
	}
	if major < minMajor || (major == minMajor && minor < minMinor) {
		return Check{Name: name, Status: StatusFail, Required: true, Code: CodeGoVersionUnsupported,
			Message: fmt.Sprintf("Go %d.%d+ required, running %s", minMajor, minMinor, version),
			Details: map[string]any{"runtime": version, "minMajor": minMajor, "minMinor": minMinor},
		}
	}
	return Check{Name: name, Status: StatusPass, Required: true,
		Details: map[string]any{"runtime": version}}
}

// parseGoVersion handles both "go1.27.4" (runtime.Version) and "1.27.4".
func parseGoVersion(v string) (major, minor int, ok bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "go")
	if i := strings.IndexAny(v, "rcbeta+-"); i >= 0 && i > 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	if len(parts) < 2 {
		return 0, 0, false
	}
	var nums [2]int
	for i, p := range parts[:2] {
		n := 0
		for _, r := range p {
			if r < '0' || r > '9' {
				return 0, 0, false
			}
			n = n*10 + int(r-'0')
		}
		nums[i] = n
	}
	return nums[0], nums[1], true
}

// environMap converts os.Environ into a lookup map.
func environMap() map[string]string {
	m := make(map[string]string, 32)
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

func checkRequiredEnv(env map[string]string, keys []string) []Check {
	for _, key := range keys {
		if strings.TrimSpace(env[key]) == "" {
			return []Check{{Name: "env", Status: StatusFail, Required: true, Code: CodeEnvMissing,
				Message: "Missing required environment variable: " + key,
				Details: map[string]any{"key": key}}}
		}
	}
	return []Check{{Name: "env", Status: StatusPass, Required: true,
		Details: map[string]any{"keys": keysAny(keys)}}}
}

func keysAny(keys []string) []any {
	out := make([]any, len(keys))
	for i, k := range keys {
		out[i] = k
	}
	return out
}

func checkRequiredConfig(cfg map[string]string, keys []string) []Check {
	if cfg == nil {
		// Config layer is not wired in v2 yet; absence is not a failure.
		return nil
	}
	for _, key := range keys {
		if strings.TrimSpace(cfg[key]) == "" {
			return []Check{{Name: "config", Status: StatusFail, Required: true, Code: CodeConfigMissing,
				Message: "Missing required config key: " + key,
				Details: map[string]any{"key": key}}}
		}
	}
	return []Check{{Name: "config", Status: StatusPass, Required: true,
		Details: map[string]any{"keys": keysAny(keys)}}}
}

func checkTempDir(dir string) Check {
	if dir == "" {
		dir = os.TempDir()
	}
	probe, err := os.CreateTemp(dir, "preflight-*")
	if err != nil {
		return Check{Name: "temp_dir", Status: StatusFail, Required: true, Code: CodeTempUnwritable,
			Message: "Temp directory is not writable: " + dir,
			Details: map[string]any{"path": dir, "err": err.Error()}}
	}
	name := probe.Name()
	_ = probe.Close()
	if err := os.Remove(name); err != nil {
		return Check{Name: "temp_dir", Status: StatusFail, Required: true, Code: CodeTempUnwritable,
			Message: "Temp file cannot be removed: " + name,
			Details: map[string]any{"path": filepath.Base(name), "err": err.Error()}}
	}
	return Check{Name: "temp_dir", Status: StatusPass, Required: true,
		Details: map[string]any{"path": dir}}
}

// probeTimeout bounds each dependency's LookPath/version exec.
const probeTimeout = 3 * time.Second

func checkOptionalDeps(ctx context.Context, deps []DependencyProbe) []Check {
	checks := make([]Check, 0, len(deps))
	deadline, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	for _, dep := range deps {
		checks = append(checks, checkOneDep(deadline, dep))
	}
	return checks
}

func checkOneDep(ctx context.Context, dep DependencyProbe) Check {
	binary := dep.Binary
	if binary == "" {
		binary = dep.Name
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		return Check{Name: dep.Name, Status: StatusWarn, Required: false,
			Code:    CodeOptionalDependencyMissing,
			Message: fmt.Sprintf("Optional dependency %q not found in PATH", binary),
			Details: map[string]any{"binary": binary}}
	}
	details := map[string]any{"path": path}
	if dep.VersionArg != "" {
		// Bounded version probe: binary exists but may be broken — record,
		// never fail on it (optional deps are warn-only by design).
		if err := probeVersion(ctx, path, dep.VersionArg); err != nil {
			details["probe"] = "failed: " + err.Error()
		} else {
			details["probe"] = "ok"
		}
	}
	return Check{Name: dep.Name, Status: StatusPass, Required: false, Details: details}
}

func probeVersion(ctx context.Context, path, versionArg string) error {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return exec.CommandContext(cctx, path, versionArg).Run()
}
