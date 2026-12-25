// Package store persists rhinzero-go application state in SQLite.
//
// Design mandates (ADR-0003, Blueprint §7b):
//   - driver `modernc.org/sqlite` (pure Go, no cgo), dialect "sqlite" for
//     whatsmeow's sqlstore (dbutil matches the dialect by prefix).
//   - Split-file topology: `.auth/whatsmeow-<session>.sqlite` holds WA crypto
//     session state (sqlstore) and `.auth/app-data.sqlite` holds app data.
//     Splitting beats a unified file: SQLite WAL admits one writer at a time,
//     so a Signal-ratchet burst from whatsmeow would contend with credit-ledger
//     writes on the same single-writer lock; separate files give each workload
//     its own WAL and lock. Backing up or resetting WA pairing (delete the
//     whatsmeow file, re-pair) never touches user credits/XP.
//   - Reader/writer pool split on the app-data file: writes go through a
//     single-connection handle whose transactions start with BEGIN IMMEDIATE
//     (modernc `_txlock=immediate` DSN option), reads go through a query_only
//     pool of runtime.NumCPU() connections. SQLITE_BUSY never surfaces in app
//     code because there is exactly one writer connection, BEGIN IMMEDIATE
//     never upgrades a read lock into a write lock, and busy_timeout(10000)
//     covers the file handoff with the query_only readers.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver

	"go.mau.fi/whatsmeow/store/sqlstore"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// dsnPragmas is the shared DSN suffix for every SQLite file (proven in the
// M0.2 spike, ADR-0003). The writer handle additionally gets _txlock=immediate.
const dsnPragmas = "_pragma=foreign_keys(ON)" +
	"&_pragma=busy_timeout(10000)" +
	"&_pragma=journal_mode(WAL)" +
	"&_pragma=synchronous(NORMAL)" +
	"&_pragma=cache_size(-16000)" +
	"&_pragma=temp_store(MEMORY)"

// Options configures Open. The recommended topology is two separate files:
// AppDataPath=".auth/app-data.sqlite" and WhatsmeowPath=".auth/whatsmeow-<session>.sqlite".
// Passing the same path for both yields the unified single-file topology.
type Options struct {
	// AppDataPath is the app-data SQLite file path. Required.
	AppDataPath string
	// WhatsmeowPath, when non-empty, opens a whatsmeow sqlstore.Container.
	WhatsmeowPath string
	// ReaderConns overrides the reader pool size (default runtime.NumCPU(),
	// minimum 2).
	ReaderConns int
}

// DB owns the app-data SQLite handles (single writer + reader pool) and
// optionally the whatsmeow session container.
type DB struct {
	writer *sql.DB // single connection, BEGIN IMMEDIATE transactions
	reader *sql.DB // query_only pool; equals writer for :memory: databases
	path   string  // the app-data file, for Backup

	// affinityTiers is the boot-static XP ladder copied by SetAffinityThresholds;
	// nil means the v1 defaults. Immutable after each Store call.
	affinityTiers atomic.Pointer[map[string]int]

	whatsmeow *sqlstore.Container
	// whatsmeowSQL is the container's own handle, for the retry buffer cleanup.
	whatsmeowSQL *sql.DB
}

// openSQLite opens one database/sql handle over path with the shared pragmas.
func openSQLite(path string, immediate bool) (*sql.DB, error) {
	dsn := path + "?" + dsnPragmas
	if immediate {
		dsn += "&_txlock=immediate"
	} else {
		// In the DSN so every pooled reader gets it, not only the first one.
		dsn += "&_pragma=query_only(1)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	return db, nil
}

// Open opens (creating if needed) the app-data database, applies migrations
// atomically, and opens the whatsmeow container when a path is given.
func Open(ctx context.Context, opts Options) (*DB, error) {
	if opts.AppDataPath == "" {
		return nil, fmt.Errorf("store: AppDataPath is required")
	}
	mem := opts.AppDataPath == ":memory:"
	if !mem {
		if dir := filepath.Dir(opts.AppDataPath); dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("store: create db dir: %w", err)
			}
		}
	}

	writer, err := openSQLite(opts.AppDataPath, true)
	if err != nil {
		return nil, err
	}
	writer.SetMaxOpenConns(1) // single-writer invariant

	db := &DB{writer: writer, path: opts.AppDataPath}
	if mem {
		// Each :memory: connection is its own database, so the reader must be
		// the same single connection as the writer. Fine for tests.
		db.reader = writer
	} else {
		readers := opts.ReaderConns
		if readers <= 0 {
			readers = runtime.NumCPU()
			if readers < 2 {
				readers = 2
			}
		}
		reader, err := openSQLite(opts.AppDataPath, false)
		if err != nil {
			writer.Close()
			return nil, err
		}
		reader.SetMaxOpenConns(readers)
		reader.SetMaxIdleConns(readers)
		reader.SetConnMaxIdleTime(5 * time.Minute)
		db.reader = reader
	}

	if err := migrate(ctx, db); err != nil {
		db.Close()
		return nil, err
	}

	if opts.WhatsmeowPath != "" {
		container, handle, err := openWhatsmeow(ctx, opts.WhatsmeowPath, nil)
		if err != nil {
			db.Close()
			return nil, err
		}
		db.whatsmeow, db.whatsmeowSQL = container, handle
	}
	return db, nil
}

// Whatsmeow returns the session container opened by Open, or nil.
func (db *DB) Whatsmeow() *sqlstore.Container { return db.whatsmeow }

// OpenWhatsmeowContainer opens a whatsmeow sqlstore.Container on a dedicated
// SQLite file. ADR-0003 proved the modernc "sqlite" dialect works with
// sqlstore's dbutil dialect parser (prefix match on "sqlite").
func OpenWhatsmeowContainer(ctx context.Context, path string, log waLog.Logger) (*sqlstore.Container, error) {
	container, _, err := openWhatsmeow(ctx, path, log)
	return container, err
}

func openWhatsmeow(ctx context.Context, path string, log waLog.Logger) (*sqlstore.Container, *sql.DB, error) {
	if path == "" {
		return nil, nil, fmt.Errorf("store: whatsmeow path is required")
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, nil, fmt.Errorf("store: create whatsmeow db dir: %w", err)
		}
	}
	sqlDB, err := sql.Open("sqlite", path+"?"+dsnPragmas)
	if err != nil {
		return nil, nil, fmt.Errorf("store: open whatsmeow db: %w", err)
	}
	sqlDB.SetMaxOpenConns(8)
	sqlDB.SetMaxIdleConns(8)
	container := sqlstore.NewWithDB(sqlDB, "sqlite", log)
	if err := container.Upgrade(ctx); err != nil {
		sqlDB.Close()
		return nil, nil, fmt.Errorf("store: upgrade whatsmeow store: %w", err)
	}
	return container, sqlDB, nil
}

// Ping checks both handles; used by /readyz.
func (db *DB) Ping(ctx context.Context) error {
	if err := db.reader.PingContext(ctx); err != nil {
		return fmt.Errorf("store: reader ping: %w", err)
	}
	if db.writer != db.reader {
		if err := db.writer.PingContext(ctx); err != nil {
			return fmt.Errorf("store: writer ping: %w", err)
		}
	}
	return nil
}

// Query runs a read query on the reader pool.
func (db *DB) Query(q string, args ...any) (*sql.Rows, error) {
	return db.reader.Query(q, args...)
}

// QueryRow runs a single-row read on the reader pool.
func (db *DB) QueryRow(q string, args ...any) *sql.Row {
	return db.reader.QueryRow(q, args...)
}

// QueryContext runs a read query with context on the reader pool.
func (db *DB) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return db.reader.QueryContext(ctx, q, args...)
}

// QueryRowContext runs a single-row read with context on the reader pool.
func (db *DB) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	return db.reader.QueryRowContext(ctx, q, args...)
}

// WriteTx runs fn inside one BEGIN IMMEDIATE transaction on the writer.
func (db *DB) WriteTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := db.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin tx: %w", err)
	}
	if err := fn(tx); err != nil {
		if rbErr := tx.Rollback(); rbErr != nil {
			return fmt.Errorf("store: tx: %w (rollback: %w)", err, rbErr)
		}
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit: %w", err)
	}
	return nil
}

// Close runs PRAGMA optimize (best-effort planner housekeeping), then closes
// the reader pool before the writer.
func (db *DB) Close() error {
	var firstErr error
	for _, h := range []*sql.DB{db.reader, db.writer} {
		if h == nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _ = h.ExecContext(ctx, "PRAGMA optimize")
		cancel()
		if err := h.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		if db.reader == db.writer {
			break // same handle for :memory:
		}
	}
	if db.whatsmeow != nil {
		if err := db.whatsmeow.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
