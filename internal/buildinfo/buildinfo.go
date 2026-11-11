// Package buildinfo holds build-time metadata injected via -ldflags.
package buildinfo

import "runtime/debug"

var (
	// Version is semantic version injected at release time (e.g. "0.1.0").
	Version = "dev"
	// Commit is the git SHA injected at build time.
	Commit = "unknown"
	// Date is the RFC3339 build timestamp injected at build time.
	Date = "unknown"
)

// Summary returns effective version, commit, and Go toolchain version,
// falling back to Go's embedded VCS build info during local `go build`.
func Summary() (version, commit, goVersion string) {
	version, commit = Version, Commit
	if bi, ok := debug.ReadBuildInfo(); ok {
		goVersion = bi.GoVersion
		if commit == "unknown" {
			for _, s := range bi.Settings {
				if s.Key == "vcs.revision" && s.Value != "" {
					commit = s.Value
					if len(commit) > 12 {
						commit = commit[:12]
					}
				}
			}
		}
	}
	return version, commit, goVersion
}
