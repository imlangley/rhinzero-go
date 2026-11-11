# ADR-0003 — SQLite driver for rhinzero-go v2 (modernc vs mattn)

**Status:** Accepted
**Date:** 2026-11-11
**Deciders:** rhinzero-go maintainers
**Evidence source:** `spikes/sqlite-topology/RESULTS.md` (M0.2)

## Context

rhinzero-go v2 stores WhatsApp session state via `go.mau.fi/whatsmeow/store/sqlstore` and
application data (profiles, credits, XP) in the same SQLite database file, inside one Go
process. The bot must cross-compile from Windows to Linux/ARM targets without a C
toolchain, so the SQLite driver choice is between:

1. **`modernc.org/sqlite` v1.62.0** — pure Go, transpiled C, no cgo. Driver name: `"sqlite"`.
2. **`github.com/mattn/go-sqlite3` v1.14.53** — cgo wrapper. Driver name: `"sqlite3"`.
   Requires GCC/Clang at build time (not available on the primary dev machine).

**Risk prior to this spike:** whatsmeow's `sqlstore` historically documented the driver
name `"sqlite3"`; docs didn't say whether `modernc.org/sqlite`'s driver name `"sqlite"`
works. The upstream whatsmeow SQL layer is `go.mau.fi/util/dbutil`, which parses the
dialect string and rewrites `$1, $2…` placeholders to `?1, ?2…` for SQLite. Unclear
whether "sqlite" (modernc) is accepted as an alias of "sqlite3" (mattn).

## Decision

**Use `modernc.org/sqlite` v1.62.0 as the production SQLite driver.**

Call `sqlstore.NewWithDB(db, "sqlite", nil)` where `db` is opened via
`sql.Open("sqlite", dsn)` with pragmas in the DSN:

```
?_pragma=foreign_keys(ON)&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)
```

`dbutil.ParseDialect("sqlite")` matches by prefix (`strings.HasPrefix("sqlite", "sqlite")`)
and selects `dbutil.SQLite`, so modernc works without forking sqlstore or patching dbutil.
Set `db.SetMaxOpenConns(8)` + `db.SetMaxIdleConns(8)` before wrapping.

mattn stays a **lifetime fallback pin** in `plans/STACK.md` — only revisited if a future
whatsmeow or dbutil change breaks modernc (see "Consequences").

## Evidence (summarized; full numbers in RESULTS.md)

| Check | Result |
| --- | --- |
| `sqlstore.NewWithDB(db, "sqlite", nil)` accepted | PASS (via `dbutil.ParseDialect` prefix match) |
| `container.Upgrade()` (whatsmeow schema v1→latest) | PASS |
| PRAGMA journal_mode / busy_timeout / foreign_keys via modernc DSN | WAL / 10000 / ON — confirmed by PRAGMA read-back |
| 30 s × 12-worker concurrent load (10 k profile rows, app-table + whatsmeow-store writes) | **0 errors**, no `SQLITE_BUSY`, no deadlock |
| Point-lookup latency | **p50 ≈ 1.1 ms**, **p99 ≈ 13 ms** under concurrent load; ~6.7 µs uncontended |
| Deterministic integrity (N credit transfers, SUM(credits) invariant) | profiles=10000, credits_sum=10000000 — exact match |
| Clean close → reopen recovery (app table + `whatsmeow_device` + `whatsmeow_sessions`) | PASS |
| Cross-compile from Windows | No cgo required (modernc is pure Go; `-race` is orthogonal) |
| `-race` concurrency proof | **NOT RUN** — no C compiler on dev machine (cgo required by race runtime). CI follow-up needed. |
| `mattn/go-sqlite3` comparison run | **NOT RUN** — cgo toolchain missing locally. CI follow-up needed. |

## Consequences

**Positive**
- No C toolchain needed on Windows dev machine or Linux/ARM CI runners — a single
  `GOOS=darwin GOARCH=arm64` cross-compile works out of the box.
- `whatsmeow`'s SQL layer is dialect-prefixed (`dbutil`), so modernc works unchanged.
- WAL + busy_timeout + per-connection PRAGMAs via DSN are all supported by modernc
  (verified by PRAGMA read-back in `TestSqlstoreDialect`).
- Integrity is preserved under concurrent load — 30 s × 12 workers × mixed read/write
  transactions produced 0 errors and an exact SUM(credits) match.

**Negative / Risks**
- No `-race` proof on this machine. The race detector requires cgo. **Recommended
  follow-up:** add a CI job on Linux with CGO_ENABLED=1 to run
  `go test -race ./spikes/sqlite-topology/...` and catch any data race.
- modernc is a transpiled C codebase; historically it has trailed upstream SQLite
  releases. Performance in this spike (~1.1 ms p50 under load) is well within blueprint
  targets, but if a future profile shows modernc as a hot spot, mattn (cgo) remains
  pinned as an escape hatch.
- mattn/go-sqlite3 never tested on this machine (cgo unavailable). Treat as
  fallback-only; if we ever switch, the replacement surface is `sql.Open("sqlite3", …)` +
  driver-name literal in `NewWithDB` — a single-file change.

**Fallback trigger:** revisit only if (a) `-race` in CI surfaces a real bug, (b) a
whatsmeow/dbutil release hard-depends on a sqlite3-only feature, or (c) production
profiling shows modernc as the bottleneck at blueprint target traffic.
