# ADR-0002 — Module path without `/v2` and independent SemVer (`v0.x` → `v1.0.0`)

- **Status:** Accepted
- **Date:** 2026-11-11
- **Deciders:** imlangley

## Context

Product-wise, `rhinzero-go` is generation 2 ("v2") of the `rhinzero` WhatsApp bot, living in
its own repository (`github.com/imlangley/rhinzero-go`). In Go modules, a `/v2` path suffix is
required **only** when a module publishes importable packages at major version `>= v2.0.0`.
Using `/v2` from day one on a standalone application repository adds noise to every internal
import while buying nothing.

## Decision

1. **Module path:** `github.com/imlangley/rhinzero-go` (no `/v2` suffix). All non-entrypoint
   packages live under `internal/` so external consumers cannot depend on unstable internals.
2. **Repository SemVer:** tracks **this repository's own lifecycle**, independent of the "v2"
   product generation name:
   - `v0.1.0`, `v0.2.0`, … during M1–M7 construction (`bump-minor-pre-major: true` in
     `release-please-config.json`).
   - `v1.0.0` at M8 production cutover once core go-live parity & performance budgets pass.
3. **Release pipeline:** Conventional Commits → `release-please` maintains `CHANGELOG.md` and
   opens reviewed release PRs → merging tags `vX.Y.Z` → GoReleaser v2.20.1 publishes static
   archives, `checksums.txt`, and SPDX SBOMs with `-ldflags` build metadata.

## Consequences

- Clean import paths (`github.com/imlangley/rhinzero-go/internal/...`), zero Go module major
  suffix friction, and auditable releases from the very first milestone.
