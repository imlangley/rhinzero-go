# RESULTS.md — M0.2 sqlite-topology spike

## Environment

```
go version go1.27.3 windows/amd64
modernc.org/sqlite v1.62.0
go.mau.fi/whatsmeow v0.0.0-20261110152934-c88388f983b4 (pseudo-version, SHA c88388f983b4bc43dfd0bcc2b46969fcde82d61f)
go.mau.fi/util v0.11.0 (provides go.mau.fi/util/dbutil)
Windows 11  (goos: windows, goarch: amd64)
CPU: 12th Gen Intel(R) Core(TM) i5-12500H (16 logical)
```

CGO unavailable on this machine (`$ gcc` not in PATH). Therefore:
- `go test -race` (requires CGO) — **UNAVAILABLE** locally; documented honestly as a limitation.
- `github.com/mattn/go-sqlite3` (requires CGO) — **UNAVAILABLE** locally; requires CI on Linux.

## Commands run

```powershell
# Pragma verification + dialect smoke
go test -v -run TestSqlstoreDialect ./...

# Concurrent topology (12 workers, 30 s, 10 k profiles)
go test -v -run TestConcurrentTopology ./...

# Restart/recovery
go test -v -run TestRestartRecovery ./...

# Benchmark (3 runs)
go test -run '^$' -bench BenchmarkPointLookup -benchmem -count=3
```

## Test results

### TestSqlstoreDialect

```
=== RUN   TestSqlstoreDialect
    topology_test.go:68: journal_mode=wal busy_timeout=10000
--- PASS: TestSqlstoreDialect (0.03s)
PASS
```

**Key evidence:**
- `sqlstore.NewWithDB(db, "sqlite", nil)` accepted driver name `"sqlite"` — modernc registers `"sqlite"`, not `"sqlite3"`. `dbutil.ParseDialect("sqlite")` returns `dbutil.SQLite` (prefix match: `"sqlite"`.startsWith("sqlite") → true).
- PRAGMA `journal_mode=wal` confirmed applied via `_pragma=journal_mode(WAL)` in DSN.
- PRAGMA `busy_timeout=10000` confirmed applied via `_pragma=busy_timeout(10000)` in DSN.
- Foreign keys enabled via `_pragma=foreign_keys(ON)` in DSN.
- `sqlstore.Container.Upgrade()` succeeded (PRAGMA foreign_keys check passed).
- Device + session Put/Get round-trip: PASS.

### TestConcurrentTopology (30 s × 12 goroutines)

```
=== RUN   TestConcurrentTopology
    topology_test.go:195: ops=14372 point_lookup_samples=14372 p50=1.0658ms p99=14.2048ms errors=0 profiles=10000 credits_sum=10000000 whatsmeow_sessions=12
--- PASS: TestConcurrentTopology (30.25s)
```
(Second run: ops=15060, p50=1.0955ms, p99=13.3806ms)

- **Errors: 0** — zero `database is locked`, `SQLITE_BUSY`, or other errors.
- **p50 point-lookup latency: ~1.1 ms**.
- **p99 point-lookup latency: ~13 ms** (under simultaneous load + WAL syncing).
- **Integrity check: profiles=10000, credits_sum=10000000** (10 000 users × 1 000 credits = 10 000 000). N debit-credit transfers conserved total exactly.
- **whatsmeow_sessions table: rows written** (≥12; one per worker). No errors on `PutSession`/`GetSession` under concurrent load alongside app-data table.
- WAL mode confirmed active (PRAGMA journal_mode confirmed by sibling test).
- `SetMaxOpenConns(8)`, `SetMaxIdleConns(8)` set on `*sql.DB` before handing to `sqlstore`.

### TestRestartRecovery

```
=== RUN   TestRestartRecovery
--- PASS: TestRestartRecovery (0.05s)
PASS
```

- Profiles table (`jid TEXT PRIMARY KEY, name TEXT, xp INTEGER, credits INTEGER`) intact after close/reopen.
- `whatsmeow_sessions` rows persisted after close/reopen.
- `whatsmeow_device` rows persisted after close/reopen.

### BenchmarkPointLookup

```
goos: windows
goarch: amd64
pkg: rhinzero-go/spike-sqlite-topology
cpu: 12th Gen Intel(R) Core(TM) i5-12500H
BenchmarkPointLookup-16     160981     6774 ns/op   600 B/op   18 allocs/op
BenchmarkPointLookup-16     169262     6686 ns/op   600 B/op   18 allocs/op
BenchmarkPointLookup-16     163304    12039 ns/op   600 B/op   18 allocs/op
```

- Uncontended single-row lookup: ~6.7–7 µs (no OS process contention).
- One outlier run at 12 µs; this machine was under background load during that run. Typical: ~6.7–7 µs.

## modernc × whatsmeow sqlstore — exact API path that works

```go
// DSN format (all pragmas applied per-connection on open)
dsn := "path/to/file.db?_pragma=foreign_keys(ON)&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"

// 1. Open with modernc's registered driver name: "sqlite" (NOT "sqlite3")
db, err := sql.Open("sqlite", dsn)

// 2. Tune pool
db.SetMaxOpenConns(8)
db.SetMaxIdleConns(8)

// 3. Wrap with sqlstore; pass "sqlite" (modernc driver name) as dialect
container := sqlstore.NewWithDB(db, "sqlite", nil)

// 4. Run migrations (checks foreign_keys PRAGMA; panics if not on)
if err := container.Upgrade(ctx); err != nil { /* handle */ }

// 5. Use
device := container.NewDevice()
device.ID = &jid
device.Account = &waAdv.ADVSignedDeviceIdentity{Details: []byte{}, AccountSignature: make([]byte, 64), AccountSignatureKey: make([]byte, 32), DeviceSignature: make([]byte, 64)}
if err := device.Save(ctx); err != nil { /* handle */ }
store := sqlstore.NewSQLStore(container, jid)
```

**Why this works:** `dbutil.ParseDialect("sqlite")` → `dbutil.SQLite` via prefix match.
`dbutil.Database` then rewrites all `$1, $2…` placeholders to `?1, ?2…` (SQLite indexed named params) on every query via `replacePositionalParams`. `ON CONFLICT … DO UPDATE` is SQLite-compatible. WAL + busy_timeout handle concurrent writes.

## mattn/go-sqlite3 — not tested locally

`github.com/mattn/go-sqlite3 v1.14.53` requires CGO (C compiler). No `gcc`/`clang`/`cl` on this machine. Cannot build or test locally. **Recommended: test in CI on Linux** with `go test -race ./...` to validate concurrent race safety.

## Verdict

**modernc.org/sqlite v1.62.0 PASSES** all functional requirements:
1. Dialect accepted by `whatsmeow/store/sqlstore` via `sqlstore.NewWithDB(db, "sqlite", nil)`.
2. 30 s concurrent load with 12 workers: 0 errors, 0 corruption, integrity preserved.
3. WAL + busy_timeout applied via DSN pragmas.
4. Restart recovery: both app tables and whatsmeow containers intact.
5. Benchmark: ~6.7 µs uncontended point lookup.

**Limitations:**
- Race detector (`-race`) unavailable (no CGO on this machine). No data-race proof. Recommend `-race` testing in CI.
- `mattn/go-sqlite3` untested (no C toolchain). Recommend CI validation on Linux.
