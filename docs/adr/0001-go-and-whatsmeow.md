# ADR-0001 — Go 1.27 + whatsmeow as the v2 runtime stack

- **Status:** Accepted
- **Date:** 2026-11-11
- **Deciders:** imlangley

## Context

`rhinzero` v1 runs on Node.js 22 (`zapo-js` 1.11.0, ~91k LOC JS, 239 test files) under a
`--max-old-space-size=768` cap with observed OOM restart risk, an O(N) JSON-blob document
emulation layer on SQLite, per-command handler re-registration with serial per-file queues,
and 391 `global.*` injections.

Rather than rewriting v1 in place (which forces maintaining two live trees in lockstep while
losing 2,372 JS tests), `rhinzero-go` is built as a separate greenfield v2 repository while
v1 stays on production until cutover.

## Decision

1. **Language & runtime:** Go **1.27.4** (`toolchain go1.27.4` locked in `go.mod`), built with
   `CGO_ENABLED=0` into a single static Linux binary deployed under `systemd`, with `GOMEMLIMIT`
   set to ~80% of the memory budget.
2. **WhatsApp transport:** `go.mau.fi/whatsmeow` pinned by full pseudo-version + 40-hex commit
   SHA (upstream publishes no semver tags; see `plans/STACK.md`).
3. **Explicit dependency graph:** a single `internal/app.App` struct wired in `cmd/rhinzero`;
   zero package-level mutable runtime globals.

## Consequences

- **Positive:** target steady-state RSS drops to ~40–80 MB (<150 MB hard budget); single-binary
  deploy; native goroutine concurrency; compile-time type safety across the entire codebase.
- **Negative / trade-offs:** `whatsmeow` is lower-level than `zapo-js` — interactive buttons,
  lists, carousels, and `<biz>`/`<bot>` stanza nodes must be constructed explicitly in
  `internal/wa/interactive` and verified on real devices during QA/cutover (validated at
  compile+marshal level in spike M0.4).
